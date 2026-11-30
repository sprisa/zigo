//go:build !zigo_no_rows

package zig

import (
	"runtime"
	"time"
	"unsafe"
)

// Error is an error that Zig code returned: its name, such as "OutOfMemory".
// To check for one, compare it with errors.Is(err, Error("OutOfMemory")).
type Error string

func (e Error) Error() string { return "zig: " + string(e) }

// batch is what one call reads or writes. It must match Batch in rows.zig,
// which has comments for its fields.
type batch struct {
	rows, text, held             unsafe.Pointer
	textSize, textLimit, maxRows int
	rowsLen, textLen             int
	status                       uint64
	need                         int
	errorName                    uintptr // In the image.
	errorLen                     int
}

// These do not compile if the struct does not match the layout.
var (
	_ = [1]struct{}{}[unsafe.Sizeof(batch{})-rowsBatchSize]
	_ = [1]struct{}{}[unsafe.Offsetof(batch{}.status)-rowsStatusAt]
)

func (b *batch) err() error {
	if b.status != rowsFailed {
		return nil
	}
	name := *(*unsafe.Pointer)(unsafe.Pointer(&b.errorName))
	return Error(append([]byte(nil), unsafe.Slice((*byte)(name), b.errorLen)...))
}

// Batches of a stream's rows start at one row, and grow while they are quick,
// so rows that take a while each reach Go soon after Zig returns them. The
// buffer for their text grows as they need it.
const (
	quickBatch  = 50 * time.Microsecond
	slowBatch   = 200 * time.Microsecond
	minTextSize = 1 << 10
	maxTextSize = 64 << 10
)

// Text is where a string in a stream's row is, in its batch's text.
type Text struct{ offset, length int }

// Stream reads the rows of a zigo.stream in batches. R is a row as Zig
// writes it: it has no pointers, so strings in it are Text. Generated code
// uses it.
type Stream[R any] struct {
	stream
	rows []R
	row  int // The current row.
}

type stream struct {
	lib      *Library
	fn       uintptr
	context  unsafe.Pointer
	maxRows  int
	heldSize int // 0 if rows have no text.

	batch batch
	// n is how many rows the batch has, and text is their text.
	n    int
	text string

	size     int // How many rows to ask for next.
	textSize int
	buf      []byte // Reused: text is a copy of it.
	started  bool
	// calling is whether a call is running, or panicked.
	calling bool
	// done is whether Zig returned the last row, or err, which is for after
	// the batch's rows. Either way, Go must not ask for more.
	done bool
	err  error
}

// NewStream returns a Stream of the iterator at context, whose rows the
// function at offset fn reads.
func NewStream[R any](lib *Library, fn uintptr, context unsafe.Pointer, maxRows, heldSize int) *Stream[R] {
	return &Stream[R]{row: -1, stream: stream{
		lib: lib, fn: fn, context: context, maxRows: maxRows, heldSize: heldSize,
		size: 1, textSize: minTextSize,
	}}
}

// Next moves to the next row. It returns false after the last one.
func (s *Stream[R]) Next() bool {
	if s.row+1 < s.n {
		s.row++
		return true
	}
	return s.fetch()
}

// Row returns the current row, until the next call to Next.
func (s *Stream[R]) Row() *R { return &s.rows[s.row] }

// Text returns a string in the current row. It shares its memory with those
// of the batch's other rows, so it stays valid, and costs no allocation.
func (s *Stream[R]) Text(t Text) string { return s.text[t.offset : t.offset+t.length] }

// Err returns the error that ended the stream, or nil.
func (s *Stream[R]) Err() error { return s.err }

func (s *Stream[R]) fetch() bool {
	if s.calling {
		panic("zigo: a stream was used after it panicked, or by two goroutines at once")
	}
	if s.done {
		return false
	}
	if s.size > len(s.rows) {
		s.rows = make([]R, s.size)
	}
	s.row = -1
	s.batch.rows = unsafe.Pointer(unsafe.SliceData(s.rows))
	s.fill()
	if s.n == 0 {
		return false
	}
	s.row = 0
	return true
}

// fill gets the next batch.
func (s *stream) fill() {
	b := &s.batch
	b.rowsLen, b.textLen, b.maxRows, b.status = 0, 0, s.size, rowsMore
	if s.heldSize > 0 {
		if b.held == nil {
			b.held = unsafe.Pointer(unsafe.SliceData(make([]uint64, (s.heldSize+7)/8)))
		}
		if len(s.buf) != s.textSize {
			s.buf = make([]byte, s.textSize)
		}
		b.text, b.textSize = unsafe.Pointer(unsafe.SliceData(s.buf)), len(s.buf)
		// Leaves room for another row, so that most fit.
		b.textLimit = len(s.buf) / 2
	}

	// Most of the first call can be Zig getting ready to return rows, and a
	// stream of one row should not pay for the clock.
	timed := s.started && s.maxRows > 1
	s.started = true
	var start time.Time
	if timed {
		start = time.Now()
	}
	s.calling = true
	s.call()
	held := b.status == rowsHeld
	if held {
		// Only Zig knows what the held row's text points to, and other calls
		// can change that. So copy it before returning any rows.
		buf := make([]byte, b.textLen+b.need)
		copy(buf, s.buf[:b.textLen])
		b.text, b.textSize = unsafe.Pointer(unsafe.SliceData(buf)), len(buf)
		s.call()
		s.text = unsafe.String(unsafe.SliceData(buf), b.textLen)
		b.text = nil // The buffer is not reused.
	} else if s.heldSize > 0 {
		s.text = string(s.buf[:b.textLen])
	}
	s.calling = false
	var took time.Duration
	if timed {
		took = time.Since(start)
	}

	s.n = b.rowsLen
	switch {
	case b.status == rowsEnd || b.status == rowsFailed:
		s.done, s.err = true, b.err()
	case took > slowBatch:
		s.size = max(1, s.size/4)
	case took > quickBatch:
	case held || s.heldSize > 0 && b.textLen >= b.textLimit:
		s.textSize = min(4*s.textSize, maxTextSize)
	default:
		s.size = min(4*s.size, s.maxRows)
	}
}

func (s *stream) call() {
	s.lib.Call2(s.fn, Ptr(s.context), Ptr(unsafe.Pointer(&s.batch)))
	runtime.KeepAlive(s)
}

// Input passes rows to a zigo.forEach in batches. T is the row's type, which
// Zig reads as it is, including strings. Generated code uses it.
type Input[T any] struct {
	lib     *Library
	fn      uintptr
	context unsafe.Pointer
	maxRows int

	batch batch
	rows  []T // Not passed to Zig yet.
	text  int // How much text they have.
	ran   int
	err   error
}

// NewInput returns an Input for the function at offset fn, which passes
// context and each row to the library's.
func NewInput[T any](lib *Library, fn uintptr, context unsafe.Pointer, maxRows int) *Input[T] {
	return &Input[T]{lib: lib, fn: fn, context: context, maxRows: maxRows}
}

// Add adds a row with this much text. It returns false if one failed, and
// then no more can be added.
func (in *Input[T]) Add(row T, text int) bool {
	if len(in.rows) == cap(in.rows) {
		// Not all at once: there may be only a few.
		rows := make([]T, len(in.rows), min(max(4, 4*len(in.rows)), in.maxRows))
		copy(rows, in.rows)
		in.rows = rows
	}
	in.rows = append(in.rows, row)
	in.text += text
	if len(in.rows) < in.maxRows && in.text < maxTextSize {
		return true
	}
	in.run()
	return in.err == nil
}

// Done passes the remaining rows to Zig. It returns how many rows succeeded,
// and the error from the one after them, if any.
func (in *Input[T]) Done() (int, error) {
	if len(in.rows) > 0 {
		in.run()
	}
	return in.ran, in.err
}

func (in *Input[T]) run() {
	b := &in.batch
	b.rows, b.maxRows, b.rowsLen, b.status = unsafe.Pointer(unsafe.SliceData(in.rows)), len(in.rows), 0, rowsMore
	in.lib.Call2(in.fn, Ptr(in.context), Ptr(unsafe.Pointer(b)))
	runtime.KeepAlive(in)
	in.ran += b.rowsLen
	in.err = b.err()
	if in.text >= maxTextSize {
		clear(in.rows) // Do not keep large strings alive.
	}
	in.rows, in.text = in.rows[:0], 0
}
