package sqlite

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"time"
	"unsafe"

	"github.com/sprisa/zigo/sqlite/lib"
)

// Type is the type of a value in SQLite.
type Type int32

// SQLite's types.
const (
	Integer Type = 1
	Float   Type = 2
	Text    Type = 3
	Blob    Type = 4
	Null    Type = 5
)

// value is a parameter or a column's value. It must match zigo_value in
// lib/src/sqlite.c.
type value struct {
	// v is an integer, a float's bits, or where a string or blob's bytes
	// are: an address, or an offset into a batch's buffer.
	v   int64
	n   int32 // A string or blob's length.
	typ Type  // The zero value means null.
}

// batch is the rows one call fetched. It must match zigo_batch in
// lib/src/sqlite.c, which documents it. It holds addresses of Go memory as
// integers, so whoever passes it to C must keep that memory alive.
type batch struct {
	params, cells, buf                 uintptr
	nparams, columns, maxRows, bufSize int32
	rows, direct, pending              int32
	started, reprepares                int32
}

// Fetching rows in batches saves a call per row. Batches start at one row,
// and grow while they are quick to fetch, so a query whose rows are slow to
// find returns each soon after SQLite finds it.
const (
	maxBatchRows  = 64
	maxBatchCells = 1024
	minBufSize    = 1 << 10
	maxBufSize    = 64 << 10
	quickBatch    = 50 * time.Microsecond
	slowBatch     = 200 * time.Microsecond
)

// Stmt is a prepared statement. To read rows, set its parameters, and call
// Step and the Column methods; then call Reset to run it again. To run it
// for its effects, use Exec.
//
// SQLite may find rows before Step returns them. Changing a table while
// reading from it on the same connection may or may not affect later rows,
// as SQLite itself says.
type Stmt struct {
	conn     *Conn
	query    string
	stmt     unsafe.Pointer
	open     bool
	reusable bool

	// Parameters. refs keeps the memory of strings and blobs alive.
	params []value
	refs   []unsafe.Pointer
	err    error // From setting a parameter.

	// Rows.
	columns   int
	batch     batch
	cells     []value
	buf       []byte
	growBuf   bool    // Use a larger buffer for the next batch.
	batchRows int     // How many rows to fetch next.
	row       int     // The current row in the batch.
	current   []value // Its columns, or nil without a row.
	running   bool
	finished  bool // SQLite has no more rows than the batch's.
	result    error

	names     []string
	declTypes []string
	kinds     []columnKind
	execOut   [2]int64
}

func (s *Stmt) init() {
	n := int(lib.BindParameterCount(s.stmt))
	s.params = make([]value, n)
	s.refs = make([]unsafe.Pointer, n)
	s.columns = int(lib.ColumnCount(s.stmt))
	s.batchRows = 1
}

func (s *Stmt) finalize() {
	if s.stmt != nil {
		s.conn.finalize(s.stmt)
		s.stmt = nil
	}
}

// Close ends the statement's use, keeping it for a later Prepare of the same
// query. It must not be used afterwards.
func (s *Stmt) Close() error {
	if !s.open {
		return nil
	}
	s.Reset()
	s.ClearBindings()
	s.batchRows = 1
	s.open = false
	if len(s.buf) > minBufSize {
		s.buf = nil
	}
	s.conn.release(s)
	return nil
}

// Reset ends reading the statement's rows, so that it can run again. It
// keeps its parameters.
func (s *Stmt) Reset() {
	if s.running && !s.finished && !s.conn.broken {
		s.reset()
	}
	s.running, s.finished, s.result = false, false, nil
	s.batch.rows, s.batch.pending, s.row, s.current = 0, 0, 0, nil
}

// reset resets SQLite's statement, which can end a transaction.
func (s *Stmt) reset() {
	defer s.conn.checkCall()
	s.conn.calling = true
	lib.Reset(s.stmt)
	s.conn.calling = false
}

// ready returns an error if the statement cannot run.
func (s *Stmt) ready() error {
	switch {
	case s.conn.broken:
		return ErrBroken
	case !s.open:
		return ErrClosed
	}
	return s.err
}

// ClearBindings sets every parameter to null.
func (s *Stmt) ClearBindings() {
	clear(s.params)
	clear(s.refs)
	s.err = nil
}

// NumParams returns the number of parameters.
func (s *Stmt) NumParams() int { return len(s.params) }

// ParamIndex returns the index of the parameter with the name, which starts
// with ":", "@" or "$", or 0 if there is none.
func (s *Stmt) ParamIndex(name string) int {
	for i := range s.params {
		if s.paramName(i+1) == name {
			return i + 1
		}
	}
	return 0
}

// paramName returns parameter i's name, or "".
func (s *Stmt) paramName(i int) string {
	if s.conn.broken {
		return ""
	}
	return goString(lib.BindParameterName(s.stmt, int32(i)))
}

func (s *Stmt) bind(i int, v value, ref unsafe.Pointer) {
	if i < 1 || i > len(s.params) {
		if s.err == nil {
			s.err = fmt.Errorf("sqlite: there is no parameter %d; the statement has %d", i, len(s.params))
		}
		return
	}
	s.params[i-1] = v
	s.refs[i-1] = ref
}

func (s *Stmt) bindBytes(i int, typ Type, p *byte, n int) {
	if n > math.MaxInt32 {
		if s.err == nil {
			s.err = errors.New("sqlite: a string or blob is too long")
		}
		return
	}
	// refs keeps p's memory alive, and the heap never moves it.
	ref := unsafe.Pointer(p)
	s.bind(i, value{v: int64(uintptr(ref)), n: int32(n), typ: typ}, ref)
}

// BindInt64 sets parameter i, counting from 1.
func (s *Stmt) BindInt64(i int, v int64) { s.bind(i, value{v: v, typ: Integer}, nil) }

// BindFloat sets parameter i, counting from 1.
func (s *Stmt) BindFloat(i int, v float64) {
	s.bind(i, value{v: int64(math.Float64bits(v)), typ: Float}, nil)
}

// BindBool sets parameter i, counting from 1, to 1 or 0.
func (s *Stmt) BindBool(i int, v bool) {
	n := int64(0)
	if v {
		n = 1
	}
	s.BindInt64(i, n)
}

// BindText sets parameter i, counting from 1.
func (s *Stmt) BindText(i int, v string) { s.bindBytes(i, Text, unsafe.StringData(v), len(v)) }

// BindBlob sets parameter i, counting from 1. Do not change v until the
// statement's first Step, or Exec, returns.
func (s *Stmt) BindBlob(i int, v []byte) { s.bindBytes(i, Blob, unsafe.SliceData(v), len(v)) }

// BindNull sets parameter i, counting from 1.
func (s *Stmt) BindNull(i int) { s.bind(i, value{}, nil) }

// Result is what a statement changed.
type Result struct {
	// LastInsertRowID is the rowid of the connection's last insert.
	LastInsertRowID int64
	// Changes is the number of rows the last INSERT, UPDATE or DELETE
	// changed.
	Changes int64
}

// Exec runs the statement to its end, ignoring any rows.
func (s *Stmt) Exec() (Result, error) {
	if err := s.ready(); err != nil {
		return Result{}, err
	}
	s.Reset()
	defer s.conn.checkCall()
	s.conn.calling = true
	rc := lib.ZigoExec(s.stmt, unsafe.Pointer(unsafe.SliceData(s.params)), int32(len(s.params)), &s.execOut[0])
	s.conn.calling = false
	runtime.KeepAlive(s)
	if rc != 0 {
		return Result{}, s.conn.error(rc)
	}
	return Result{LastInsertRowID: s.execOut[0], Changes: s.execOut[1]}, nil
}

// Step advances to the next row, and reports whether there is one. After the
// last, it returns false until Reset.
func (s *Stmt) Step() (bool, error) {
	if s.row+1 < int(s.batch.rows) {
		s.row++
		s.setCurrent()
		return true, nil
	}
	s.current = nil
	return s.fetch()
}

func (s *Stmt) setCurrent() {
	start := s.row * s.columns
	s.current = s.cells[start : start+s.columns]
}

// fetch gets the next batch of rows, and moves to its first.
func (s *Stmt) fetch() (bool, error) {
	if s.conn.broken {
		return false, ErrBroken
	}
	if !s.open {
		return false, ErrClosed
	}
	b := &s.batch
	if s.finished {
		b.rows, s.row = 0, 0
		return false, s.result
	}
	if s.err != nil {
		return false, s.err
	}
	if !s.running {
		s.running = true
		b.started = 0
		b.params, b.nparams = uintptr(unsafe.Pointer(unsafe.SliceData(s.params))), int32(len(s.params))
	}
	reprepares := b.reprepares
	if n := s.batchRows * s.columns; n > len(s.cells) {
		s.cells = make([]value, n)
	}
	if s.buf == nil {
		s.buf = make([]byte, minBufSize)
	} else if s.growBuf {
		s.buf = make([]byte, min(4*len(s.buf), maxBufSize))
	}
	s.growBuf = false
	b.cells, b.columns, b.maxRows = uintptr(unsafe.Pointer(unsafe.SliceData(s.cells))), int32(s.columns), int32(s.batchRows)
	b.buf, b.bufSize = uintptr(unsafe.Pointer(&s.buf[0])), int32(len(s.buf))

	// One row is too few to time: most of it could be starting the query.
	var start time.Time
	timed := s.batchRows > 1
	if timed {
		start = time.Now()
	}
	defer s.conn.checkCall()
	s.conn.calling = true
	rc := lib.ZigoFetch(s.stmt, unsafe.Pointer(b))
	s.conn.calling = false
	runtime.KeepAlive(s)
	s.row = 0
	if b.reprepares != reprepares {
		s.names, s.declTypes, s.kinds = nil, nil, nil
	}
	if int(b.columns) != s.columns {
		s.columns = int(b.columns)
		if rc == codeRow {
			return s.fetch() // The row is pending, waiting for more cells.
		}
	}
	if rc != codeRow {
		s.finished = true
		if rc != codeDone {
			s.result = s.conn.error(rc)
		}
	} else {
		var took time.Duration
		if timed {
			took = time.Since(start)
		}
		s.resize(took)
	}
	if b.rows == 0 {
		return false, s.result
	}
	s.setCurrent()
	return true, nil
}

// resize sets the next batch's size, given how long this one took.
func (s *Stmt) resize(took time.Duration) {
	switch {
	case took > slowBatch:
		s.batchRows = max(1, s.batchRows/4)
	case took > quickBatch:
	case s.batch.pending != 0:
		// The rows did not fit. This batch still uses the buffer, so replace
		// it at the next fetch.
		if len(s.buf) < maxBufSize {
			s.growBuf = true
		}
	default:
		most := maxBatchRows
		if s.columns > 0 {
			most = min(most, max(1, maxBatchCells/s.columns))
		}
		s.batchRows = min(4*s.batchRows, most)
	}
}

// NumColumns returns the number of columns in the statement's rows. If the
// database's schema changes after Prepare, this and the columns' names can
// change at the first Step.
func (s *Stmt) NumColumns() int { return s.columns }

// ColumnName returns the name of column i, counting from 0.
func (s *Stmt) ColumnName(i int) string { return s.columnNames()[i] }

func (s *Stmt) columnNames() []string {
	if s.names == nil {
		s.names = make([]string, s.columns)
		for i := range s.names {
			if s.conn.broken {
				break
			}
			s.names[i] = goString(lib.ColumnName(s.stmt, int32(i)))
		}
	}
	return s.names
}

func (s *Stmt) columnDeclTypes() []string {
	if s.declTypes == nil {
		s.declTypes = make([]string, s.columns)
		for i := range s.declTypes {
			if s.conn.broken {
				break
			}
			s.declTypes[i] = goString(lib.ColumnDecltype(s.stmt, int32(i)))
		}
	}
	return s.declTypes
}

// cell returns column i of the current row. It panics if there is no such
// column, or no row. It runs for every column read, so it must stay small
// enough for the compiler to inline: see TestInlining.
func (s *Stmt) cell(i int) *value { return &s.current[i] }

// bytes returns a string or blob's bytes, which are valid until the next
// Step or Reset.
func (s *Stmt) bytes(c *value) []byte {
	switch {
	case c.n == 0:
		return []byte{}
	case s.batch.direct != 0:
		return unsafe.Slice((*byte)(pointer(uintptr(c.v))), int(c.n))
	}
	return s.buf[c.v : c.v+int64(c.n) : c.v+int64(c.n)]
}

// ColumnType returns the type of column i of the current row, counting from
// 0.
func (s *Stmt) ColumnType(i int) Type { return s.cell(i).typ }

// ColumnInt64 returns column i of the current row, counting from 0. It
// truncates a float, and returns 0 for other types.
func (s *Stmt) ColumnInt64(i int) int64 {
	switch c := s.cell(i); c.typ {
	case Integer:
		return c.v
	case Float:
		return int64(c.float())
	}
	return 0
}

func (v *value) float() float64 { return math.Float64frombits(uint64(v.v)) }

// ColumnBool reports whether column i of the current row, counting from 0,
// is a number other than 0.
func (s *Stmt) ColumnBool(i int) bool { return s.ColumnFloat(i) != 0 }

// ColumnFloat returns column i of the current row, counting from 0, or 0 if
// it is not a number.
func (s *Stmt) ColumnFloat(i int) float64 {
	switch c := s.cell(i); c.typ {
	case Integer:
		return float64(c.v)
	case Float:
		return c.float()
	}
	return 0
}

// ColumnText returns column i of the current row, counting from 0. It
// formats numbers, and returns "" for null.
func (s *Stmt) ColumnText(i int) string {
	switch c := s.cell(i); c.typ {
	case Text, Blob:
		return string(s.bytes(c))
	case Integer:
		return strconv.FormatInt(c.v, 10)
	case Float:
		return strconv.FormatFloat(c.float(), 'g', -1, 64)
	}
	return ""
}

// ColumnBytes returns a copy of column i of the current row, counting from
// 0, if it is a string or blob, or else nil.
func (s *Stmt) ColumnBytes(i int) []byte {
	if c := s.cell(i); c.typ == Text || c.typ == Blob {
		return append([]byte{}, s.bytes(c)...)
	}
	return nil
}

// ColumnRaw is ColumnBytes without the copy: do not change the bytes, or use
// them after the next Step, Reset, Exec or Close.
func (s *Stmt) ColumnRaw(i int) []byte {
	if c := s.cell(i); c.typ == Text || c.typ == Blob {
		return s.bytes(c)
	}
	return nil
}
