// Package ghostty runs libghostty-vt, Ghostty's terminal emulator library,
// through zigo instead of cgo.
//
// zigo builds it with build.zig, which fetches Ghostty at the commit
// go.mitchellh.com/libghostty uses, and generates a Go function for each C
// API function it supports (see zigo.go). This file is a small Go API on top
// of them, shaped like go.mitchellh.com/libghostty's, enough to run its README
// example: see readme/main.go.
package ghostty

//go:generate go run ../.. -export ghostty_ -trim ghostty_ -add cells.zig .

import (
	"errors"
	"fmt"
	"iter"
	"runtime"
	"unsafe"

	"github.com/sprisa/zigo/examples/ghostty/__zigo__"
	"github.com/sprisa/zigo/examples/ghostty/__zigo__/zig"
)

// Available reports whether this platform can call the library.
func Available() bool { return zigoLib.Available() }

// GhosttyResult values.
const (
	resultSuccess    = 0
	resultOutOfSpace = -3
)

var errClosed = errors.New("ghostty: terminal is closed")

func resultError(op string, r int32) error {
	names := map[int32]string{-1: "out of memory", -2: "invalid value", -3: "out of space", -4: "no value", -8: "unsupported"}
	if name, ok := names[r]; ok {
		return fmt.Errorf("ghostty: %s: %s", op, name)
	}
	return fmt.Errorf("ghostty: %s: result %d", op, r)
}

// Terminal is a libghostty-vt terminal. It is not safe for concurrent use;
// separate terminals can be used from separate goroutines.
type Terminal struct {
	t unsafe.Pointer
}

// TerminalOption configures NewTerminal.
type TerminalOption func(*terminalOptions)

type terminalOptions struct {
	cols, rows uint16
}

// WithSize sets the terminal's size in cells. The default is 80 by 24.
func WithSize(cols, rows uint16) TerminalOption {
	return func(o *terminalOptions) { o.cols, o.rows = cols, rows }
}

// NewTerminal returns a terminal, using Ghostty's default allocator.
func NewTerminal(opts ...TerminalOption) (*Terminal, error) {
	o := terminalOptions{cols: 80, rows: 24}
	for _, opt := range opts {
		opt(&o)
	}
	var t unsafe.Pointer
	if r := TerminalNew(nil, unsafe.Pointer(&t), o.cols, o.rows); r != resultSuccess {
		return nil, resultError("terminal_new", r)
	}
	return &Terminal{t: t}, nil
}

// fastWriteMax is the largest write that takes zigo's fast path, which
// skips the scheduler handoff: about 2 µs of Ghostty's time.
const fastWriteMax = 4 << 10

// Write feeds VT data to the terminal, as a program's output would.
func (t *Terminal) Write(p []byte) (int, error) {
	if t.t == nil {
		return 0, errClosed
	}
	if len(p) <= fastWriteMax {
		// TerminalVtWrite, through the fast path.
		zigoLib.Fast3(__zigo__.Fn_ghostty_terminal_vt_write, uintptr(t.t),
			zig.Ptr(unsafe.Pointer(unsafe.SliceData(p))), uintptr(len(p)))
		runtime.KeepAlive(p)
	} else {
		TerminalVtWrite(t.t, unsafe.SliceData(p), uint(len(p)))
	}
	return len(p), nil
}

// Close frees the terminal.
func (t *Terminal) Close() error {
	if t.t != nil {
		TerminalFree(t.t)
		t.t = nil
	}
	return nil
}

// Cells returns the cells on the screen, a row at a time from the top. Each
// loop over them reads the terminal at its start.
func (t *Terminal) Cells() iter.Seq2[Cell, error] {
	return func(yield func(Cell, error) bool) {
		if t.t == nil {
			yield(Cell{}, errClosed)
			return
		}
		var state, cells unsafe.Pointer
		if r := RenderStateNew(nil, unsafe.Pointer(&state)); r != resultSuccess {
			yield(Cell{}, resultError("render_state_new", r))
			return
		}
		defer RenderStateFree(state)
		if r := RenderStateUpdate(state, t.t); r != resultSuccess {
			yield(Cell{}, resultError("render_state_update", r))
			return
		}
		if !CellsNew(state, unsafe.Pointer(&cells)) {
			yield(Cell{}, errors.New("ghostty: cannot read the cells"))
			return
		}
		defer CellsFree(cells)
		ReadCells(cells)(yield)
	}
}

// OutputFormat is a Formatter's output format. libghostty calls it
// FormatterFormat, but that is a generated function here.
type OutputFormat int32

// GhosttyFormatterFormat values.
const (
	FormatterFormatPlain OutputFormat = 0
	FormatterFormatVT    OutputFormat = 1
	FormatterFormatHTML  OutputFormat = 2
)

// GhosttyFormatterOption values.
const (
	formatterOptEmit = 1
	formatterOptTrim = 3
)

// Formatter formats a terminal's contents.
type Formatter struct {
	f unsafe.Pointer
}

// FormatterOption configures NewFormatter.
type FormatterOption func(*Formatter) error

// WithFormatterFormat sets the output format. The default is plain text.
func WithFormatterFormat(format OutputFormat) FormatterOption {
	return func(f *Formatter) error {
		v := int32(format)
		if r := FormatterSet(f.f, formatterOptEmit, unsafe.Pointer(&v)); r != resultSuccess {
			return resultError("formatter_set", r)
		}
		return nil
	}
}

// WithFormatterTrim sets whether trailing spaces are removed. The default is
// true.
func WithFormatterTrim(trim bool) FormatterOption {
	return func(f *Formatter) error {
		if r := FormatterSet(f.f, formatterOptTrim, unsafe.Pointer(&trim)); r != resultSuccess {
			return resultError("formatter_set", r)
		}
		return nil
	}
}

// NewFormatter returns a formatter for t. Each format call reflects the
// terminal at the time of that call.
func NewFormatter(t *Terminal, opts ...FormatterOption) (*Formatter, error) {
	if t.t == nil {
		return nil, errClosed
	}
	f := &Formatter{}
	if r := FormatterTerminalNew(nil, unsafe.Pointer(&f.f), t.t); r != resultSuccess {
		return nil, resultError("formatter_terminal_new", r)
	}
	for _, opt := range opts {
		if err := opt(f); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// FormatString formats the terminal's contents.
func (f *Formatter) FormatString() (string, error) {
	// The first call reports the size needed.
	var n uint
	if r := FormatterFormatBuf(f.f, nil, 0, &n); r != resultSuccess && r != resultOutOfSpace {
		return "", resultError("formatter_format_buf", r)
	}
	if n == 0 {
		return "", nil
	}
	buf := make([]byte, n)
	if r := FormatterFormatBuf(f.f, &buf[0], n, &n); r != resultSuccess {
		return "", resultError("formatter_format_buf", r)
	}
	return string(buf[:n]), nil
}

// Close frees the formatter.
func (f *Formatter) Close() error {
	if f.f != nil {
		FormatterFree(f.f)
		f.f = nil
	}
	return nil
}
