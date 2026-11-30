package sqlite

import (
	"fmt"
	"iter"
	"runtime"
	"unsafe"

	"github.com/sprisa/zigo/sqlite/lib"
)

// RowError is the error from one of ExecAll's rows.
type RowError struct {
	// Row is which row it was, counting from 0. It is also how many rows ran
	// before it.
	Row int
	Err error
}

func (e *RowError) Error() string { return fmt.Sprintf("row %d: %v", e.Row, e.Err) }

func (e *RowError) Unwrap() error { return e.Err }

// ExecAll runs a statement, such as an INSERT, once for each of rows. For
// each, it calls bind to set the parameters. It does the same as calling
// bind and then Exec for each row, but is faster, since it runs up to 64 rows
// in each call to SQLite.
//
//	result, err := sqlite.ExecAll(insert, slices.Values(users), func(s *sqlite.Stmt, u User) {
//		s.BindInt64(1, u.ID)
//		s.BindText(2, u.Name)
//	})
//
// As with Exec, parameters keep their values from one row to the next, and
// each row is a transaction of its own unless you begin one, which is much
// faster. Result.Changes is the total for all the rows.
//
// It stops at the first row that fails, with a *RowError. The rows before it
// have run, and the rows after it have not, though ExecAll may have already
// called bind for some of them. Unless they are in a transaction that you
// roll back, the rows before it stay. The result is for those rows.
//
// A row may run after bind has been called for later ones, so queries that
// rows or bind make may not see it yet. If either panics, some of the rows
// before may not run. Bytes set with BindBlob must not change until ExecAll
// asks rows for the next one, or returns. After that, rows can reuse them.
func ExecAll[T any](s *Stmt, rows iter.Seq[T], bind func(s *Stmt, row T)) (Result, error) {
	if err := s.ready(); err != nil {
		return Result{}, err
	}
	q := newExecQueue(s)
	for row := range rows {
		bind(s, row)
		if err := q.add(); err != nil {
			return q.result, err
		}
	}
	err := q.run() // Before reading the result, which it changes.
	return q.result, err
}

// execQueue holds rows of parameters until they run.
type execQueue struct {
	s       *Stmt
	maxRows int
	// values and refs are as in Stmt, for each row, with room for more. Past
	// the queued rows, refs are nil.
	values []value
	refs   []unsafe.Pointer
	rows   int
	// bytes is the size of the rows' strings and blobs. To not use much
	// memory, rows run when it is more than maxBufSize.
	bytes int
	// blobs has room for copies of blobs. refs keep what it replaces alive.
	blobs []byte

	ran        int // How many rows have run.
	result     Result
	interrupts uint32       // Conn's, from the start.
	out        *execAllInfo // On the heap, for C.
}

// execAllInfo is what sqlite3_zigo_exec_all returns. It must match
// zigo_exec_all_info in lib/src/sqlite.c.
type execAllInfo struct {
	lastInsertRowID, changes, rows int64
}

func newExecQueue(s *Stmt) *execQueue {
	return &execQueue{
		s:          s,
		maxRows:    max(1, min(maxBatchRows, maxBatchCells/max(1, len(s.params)))),
		interrupts: s.conn.interrupts.Load(),
		out:        new(execAllInfo),
	}
}

// add queues the statement's parameters as a row, and runs the rows if they
// cannot wait for more.
func (q *execQueue) add() error {
	s := q.s
	if err := s.ready(); err != nil {
		return q.failed(err)
	}
	start := q.rows * len(s.params)
	if start+len(s.params) > len(q.values) {
		q.grow()
	}
	values, refs := q.values[start:][:len(s.params)], q.refs[start:][:len(s.params)]
	blobs := false
	for i, v := range s.params {
		values[i] = v
		if ref := s.refs[i]; ref != nil { // It is nil already.
			refs[i] = ref
		}
		q.bytes += int(v.n)
		blobs = blobs || v.typ == Blob
	}
	q.rows++
	if q.bytes > maxBufSize || q.rows == q.maxRows {
		return q.run()
	}
	if !blobs {
		return nil
	}
	for i := range s.params {
		if v := &q.values[start+i]; v.typ == Blob && v.n > 0 {
			p := q.copyBlob(unsafe.Slice((*byte)(s.refs[i]), int(v.n)))
			v.v, q.refs[start+i] = int64(uintptr(p)), p
		}
	}
	return nil
}

// grow makes room for more rows, but not for all of them at once, since there
// may be only a few.
func (q *execQueue) grow() {
	n := min(max(4, 4*q.rows), q.maxRows) * len(q.s.params)
	q.values = append(make([]value, 0, n), q.values...)[:n]
	q.refs = append(make([]unsafe.Pointer, 0, n), q.refs...)[:n]
}

// copyBlob returns a copy of b, which is valid while something refers to it
// and until the rows run.
func (q *execQueue) copyBlob(b []byte) unsafe.Pointer {
	if len(b) > cap(q.blobs)-len(q.blobs) {
		q.blobs = make([]byte, 0, max(len(b), min(2*cap(q.blobs), maxBufSize), minBufSize))
	}
	at := len(q.blobs)
	q.blobs = append(q.blobs, b...)
	return unsafe.Pointer(&q.blobs[at])
}

// failed runs the rows in the queue, as if each had run when it was added,
// and then returns err for the row after them.
func (q *execQueue) failed(err error) error {
	if q.s.open && !q.s.conn.broken {
		if err := q.run(); err != nil {
			return err
		}
	}
	return &RowError{Row: q.ran, Err: err}
}

// run runs the rows in the queue, and empties it.
func (q *execQueue) run() error {
	s := q.s
	if q.rows == 0 {
		return nil
	}
	if s.conn.broken {
		return &RowError{Row: q.ran, Err: ErrBroken}
	}
	if !s.open {
		return &RowError{Row: q.ran, Err: ErrClosed}
	}
	// SQLite forgets an interrupt that comes between two statements, which
	// is likely when they are quick. C checks for one between rows.
	if s.conn.interrupts.Load() != q.interrupts {
		return &RowError{Row: q.ran, Err: errInterrupted()}
	}
	s.Reset()
	defer s.conn.checkCall()
	s.conn.calling = true
	rc := lib.ZigoExecAll(s.stmt, unsafe.Pointer(unsafe.SliceData(q.values)), int32(len(s.params)), int32(q.rows), unsafe.Pointer(q.out))
	s.conn.calling = false
	runtime.KeepAlive(q)
	q.ran += int(q.out.rows)
	q.result.Changes += q.out.changes
	if q.out.rows > 0 {
		q.result.LastInsertRowID = q.out.lastInsertRowID
	}
	clear(q.refs[:q.rows*len(s.params)])
	q.blobs = q.blobs[:0]
	q.rows, q.bytes = 0, 0
	switch rc {
	case 0:
		return nil
	case codeInterrupt: // If C found it, the connection has no message.
		return &RowError{Row: q.ran, Err: errInterrupted()}
	}
	return &RowError{Row: q.ran, Err: s.conn.error(rc)}
}

func errInterrupted() error {
	return &Error{Code: codeInterrupt, Message: goString(lib.Errstr(codeInterrupt))}
}
