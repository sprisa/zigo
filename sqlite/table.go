package sqlite

import (
	"encoding/binary"
	"iter"
	"math"
	"runtime"
	"strconv"
	"unsafe"

	"github.com/sprisa/zigo/sqlite/lib"
)

// Table is all of a query's rows, in memory outside Go's heap. Keeping them
// there is several times cheaper than keeping them in Go: there is nothing
// for the garbage collector to scan, and the memory grows without being
// copied. See Stmt.Table.
//
// Any number of goroutines can read a Table at once. It does not depend on
// its statement or connection, which can be closed.
//
// Close it to free its memory. Otherwise, that happens some time after the
// garbage collector finds it unreachable, but do not rely on it: the
// collector does not know how much memory Tables use, so it may not run soon
// enough, and Tables that are never closed can use all of the machine's
// memory. GOMEMLIMIT does not count them either.
type Table struct {
	// These refer to the memory outside Go's heap. Every method that uses
	// them must keep the Table alive until it has finished, or its cleanup
	// could free the memory first.
	columns []tableColumn
	text    []byte

	rows  int
	names []string
	size  int

	memory  tableBlocks
	cleanup runtime.Cleanup

	strings *stringBlock // For Collect, or nil.
}

// stringBlock makes short strings that share blocks of memory, which is much
// faster than allocating each one. A block stays while any of its strings is
// in use. So blocks are small, and long strings have their own memory. The
// first blocks are smaller still, for when there are only a few strings.
type stringBlock struct {
	free []byte // The rest of the current block.
	size int    // The current block's size.
}

const (
	minStringBlock  = 64
	maxStringBlock  = 4 << 10
	maxSharedString = 256
	// With fewer rows, allocating each string is as fast.
	minSharedRows = 8
)

func (b *stringBlock) string(p []byte) string {
	if len(p) == 0 || len(p) > maxSharedString {
		return string(p)
	}
	if len(p) > len(b.free) {
		b.size = min(max(2*b.size, minStringBlock, len(p)), maxStringBlock)
		b.free = make([]byte, b.size)
	}
	s := b.free[:copy(b.free, p)]
	b.free = b.free[len(p):] // So nothing writes to s again.
	return unsafe.String(&s[0], len(s))
}

// tableMemory must match zigo_table in lib/src/sqlite.c, which documents it.
type tableMemory struct {
	tableBlocks
	rows                   int64
	columnsLen, columnsCap int64
	dataLen, dataCap       int64
	textLen, textCap       int64
	ncolumns, reprepares   int32
}

// tableBlocks are the addresses of a Table's memory.
type tableBlocks struct {
	columns, data, text uintptr
}

func (b tableBlocks) free() {
	lib.ZigoTableFree(pointer(b.columns), pointer(b.data), pointer(b.text))
}

// tableBlockRows is how many rows are in each of a Table's blocks, except
// the last. It must match ZIGO_BLOCK_ROWS in lib/src/sqlite.c.
const tableBlockRows = 1024

// tableColumn is a column's values in a block. It must match zigo_column in
// lib/src/sqlite.c, which documents it.
type tableColumn struct {
	base            int64
	data            unsafe.Pointer // Outside Go's heap.
	mask            uint64
	types           unsafe.Pointer // Also outside it.
	typeMask, width uint32
}

// Table runs the statement with its parameters, and returns all its rows. It
// resets the statement first if it is running, and when it has finished.
func (s *Stmt) Table() (*Table, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	s.Reset()
	var m tableMemory
	defer s.conn.checkCall()
	s.conn.calling = true
	rc := lib.ZigoTable(s.stmt, unsafe.Pointer(unsafe.SliceData(s.params)), int32(len(s.params)), unsafe.Pointer(&m))
	s.conn.calling = false
	runtime.KeepAlive(s)
	if rc != 0 {
		return nil, s.conn.error(rc)
	}
	if m.reprepares != s.batch.reprepares {
		s.batch.reprepares = m.reprepares
		s.names, s.declTypes, s.kinds = nil, nil, nil
	}
	s.columns = int(m.ncolumns)
	t := &Table{
		columns: unsafe.Slice((*tableColumn)(pointer(m.columns)), int(m.columnsLen)),
		text:    unsafe.Slice((*byte)(pointer(m.text)), int(m.textLen)),
		rows:    int(m.rows),
		names:   s.columnNames(),
		size:    int(m.columnsCap)*int(unsafe.Sizeof(tableColumn{})) + int(m.dataCap+m.textCap),
		memory:  m.tableBlocks,
	}
	t.cleanup = runtime.AddCleanup(t, tableBlocks.free, t.memory)
	return t, nil
}

// Close frees the table's memory. Using its rows afterwards panics, and
// bytes from Row.Raw are no longer valid. Nothing else may be using the
// table meanwhile.
func (t *Table) Close() {
	if t.memory == (tableBlocks{}) {
		return
	}
	t.cleanup.Stop()
	t.memory.free()
	t.memory = tableBlocks{}
	t.columns, t.text, t.rows, t.size = nil, nil, 0, 0
}

// NumRows returns the number of rows.
func (t *Table) NumRows() int { return t.rows }

// NumColumns returns the number of columns.
func (t *Table) NumColumns() int { return len(t.names) }

// ColumnName returns the name of column i, counting from 0.
func (t *Table) ColumnName(i int) string { return t.names[i] }

// Size returns how many bytes of memory the table reserved outside Go's
// heap. Some may be unused, and not take up any memory.
func (t *Table) Size() int { return t.size }

// Row returns row i, counting from 0.
func (t *Table) Row(i int) Row {
	if i < 0 || i >= t.rows {
		panic("sqlite: no row " + strconv.Itoa(i) + " in a table of " + strconv.Itoa(t.rows))
	}
	return Row{t: t, start: i / tableBlockRows * len(t.names), row: i % tableBlockRows}
}

// All returns an iterator over the rows.
func (t *Table) All() iter.Seq[Row] {
	return func(yield func(Row) bool) {
		for i := range t.rows {
			if !yield(t.Row(i)) {
				return
			}
		}
	}
}

// Row is a row of a Table. It is valid until the Table is closed. Its
// methods count columns from 0, and panic if there is no such column.
type Row struct {
	t     *Table
	start int // Where its block's columns start in t's.
	row   int // Which row it is in the block.
}

// Type returns the type of column i.
func (r Row) Type(i int) Type {
	_, typ := r.value(i)
	return typ
}

// value returns column i's value and type. It has no branches for widths, so
// columns of different widths are as fast as each other. If the table is
// closed, it has no columns, so this panics.
func (r Row) value(i int) (int64, Type) {
	_ = r.t.names[i] // Panics, rather than reading another block's column.
	c := &r.t.columns[r.start+i]
	v := c.base + int64(*(*uint64)(unsafe.Add(c.data, r.row*int(c.width)))&c.mask)
	typ := *(*uint8)(unsafe.Add(c.types, r.row&int(c.typeMask)))
	runtime.KeepAlive(r.t)
	return v, Type(typ)
}

// Int64 returns column i. It truncates a float, and returns 0 for other
// types.
func (r Row) Int64(i int) int64 {
	v, typ := r.value(i)
	if typ == Integer {
		return v
	}
	if typ == Float {
		return int64(math.Float64frombits(uint64(v)))
	}
	return 0
}

// Float returns column i, or 0 if it is not a number.
func (r Row) Float(i int) float64 {
	v, typ := r.value(i)
	if typ == Float {
		return math.Float64frombits(uint64(v))
	}
	if typ == Integer {
		return float64(v)
	}
	return 0
}

// Bool reports whether column i is a number other than 0.
func (r Row) Bool(i int) bool { return r.Float(i) != 0 }

// Text returns column i. It formats numbers, and returns "" for null.
func (r Row) Text(i int) string {
	v, typ := r.value(i)
	switch typ {
	case Text, Blob:
		var s string
		if b := r.t.strings; b != nil {
			s = b.string(r.t.bytes(v))
		} else {
			s = string(r.t.bytes(v))
		}
		runtime.KeepAlive(r.t)
		return s
	case Integer:
		return strconv.FormatInt(v, 10)
	case Float:
		return strconv.FormatFloat(math.Float64frombits(uint64(v)), 'g', -1, 64)
	}
	return ""
}

// Bytes returns a copy of column i if it is a string or blob, or else nil.
func (r Row) Bytes(i int) []byte {
	raw := r.Raw(i)
	if raw == nil {
		return nil
	}
	b := append([]byte{}, raw...)
	runtime.KeepAlive(r.t)
	return b
}

// Raw is Bytes without the copy. The bytes are in the table's memory: do not
// change them, or use them after the table is closed. They do not keep the
// table from being freed, so something else must, such as a deferred Close.
func (r Row) Raw(i int) []byte {
	if v, typ := r.value(i); typ == Text || typ == Blob {
		return r.t.bytes(v)
	}
	return nil
}

// bytes returns the string or blob at offset v in the table's text.
func (t *Table) bytes(v int64) []byte {
	start, n := v+1, int64(t.text[v])
	if n == 255 {
		n = int64(binary.NativeEndian.Uint32(t.text[start:]))
		start += 4
	}
	return t.text[start : start+n : start+n]
}

// Collect runs a statement, and returns a slice with the result of calling
// convert for each of its rows. It fetches all the rows before it allocates
// the slice, at its final size, so it is faster than appending to one while
// calling Step. Its peak memory is about the same. If you do not need a
// slice, Table is faster still, and uses much less memory.
//
//	users, err := sqlite.Collect(stmt, func(r *sqlite.Row) User {
//		return User{ID: r.Int64(0), Name: r.Text(1)}
//	})
//
// The row is only valid until convert returns, and so are bytes from
// Row.Raw. convert must not use it in other goroutines.
//
// Short strings from Row.Text share blocks of up to 4 KiB, and each block
// stays in memory while any of its strings does. To keep only a few of them
// for a long time, use strings.Clone.
func Collect[T any](s *Stmt, convert func(*Row) T) ([]T, error) {
	t, err := s.Table()
	if err != nil {
		return nil, err
	}
	defer t.Close()
	if t.rows >= minSharedRows {
		t.strings = new(stringBlock)
	}
	out := make([]T, t.rows)
	var row Row // Only one, since convert makes it escape to the heap.
	for i := range out {
		row = t.Row(i)
		out[i] = convert(&row)
	}
	return out, nil
}
