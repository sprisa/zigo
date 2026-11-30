package ghostty

import (
	"bytes"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

// cellReader reads cells with a call from Go for each thing, as code without
// a stream would.
type cellReader struct {
	rows, cells unsafe.Pointer
	buf         [256]byte
	out         struct { // A GhosttyBuffer.
		ptr      *byte
		cap, len uint
	}
	rgb [3]uint8
}

func newCellReader(t testing.TB) *cellReader {
	r := &cellReader{}
	if RenderStateRowIteratorNew(nil, unsafe.Pointer(&r.rows)) != resultSuccess ||
		RenderStateRowCellsNew(nil, unsafe.Pointer(&r.cells)) != resultSuccess {
		t.Fatal("cannot make the iterators")
	}
	t.Cleanup(func() {
		RenderStateRowCellsFree(r.cells)
		RenderStateRowIteratorFree(r.rows)
	})
	return r
}

func (r *cellReader) color(data uint32) int32 {
	if RenderStateRowCellsGet(r.cells, data, unsafe.Pointer(&r.rgb)) != resultSuccess {
		return -1
	}
	return int32(r.rgb[0])<<16 | int32(r.rgb[1])<<8 | int32(r.rgb[2])
}

func (r *cellReader) read(t testing.TB, state unsafe.Pointer, yield func(Cell)) {
	if RenderStateGet(state, 4, unsafe.Pointer(&r.rows)) != resultSuccess {
		t.Fatal("cannot read the rows")
	}
	for y := uint16(0); RenderStateRowIteratorNext(r.rows); y++ {
		if RenderStateRowGet(r.rows, 3, unsafe.Pointer(&r.cells)) != resultSuccess {
			t.Fatal("cannot read the cells")
		}
		for x := uint16(0); RenderStateRowCellsNext(r.cells); x++ {
			r.out.ptr, r.out.cap, r.out.len = &r.buf[0], uint(len(r.buf)), 0
			if RenderStateRowCellsGet(r.cells, 9, unsafe.Pointer(&r.out)) != resultSuccess {
				t.Fatal("cannot read the text")
			}
			yield(Cell{Text: string(r.buf[:r.out.len]), X: x, Y: y, Foreground: r.color(6), Background: r.color(5)})
		}
	}
}

func newState(t testing.TB, term *Terminal) unsafe.Pointer {
	t.Helper()
	var state unsafe.Pointer
	if RenderStateNew(nil, unsafe.Pointer(&state)) != resultSuccess || RenderStateUpdate(state, term.t) != resultSuccess {
		t.Fatal("cannot make the render state")
	}
	t.Cleanup(func() { RenderStateFree(state) })
	return state
}

func TestCells(t *testing.T) {
	requireZig(t)
	for _, size := range [][2]uint16{{1, 1}, {5, 2}, {80, 24}, {200, 60}} {
		term := newTerminal(t, size[0], size[1])
		var text bytes.Buffer
		for i := range 300 {
			fmt.Fprintf(&text, "\033[3%dm\033[48;2;%d;2;3mline %d 漢字 é👍🏽\033[0m plain\r\n", i%8, i%256, i)
		}
		// A character with so many that combine with it that it needs more
		// room, then the start of the screen.
		text.WriteString("\033[H" + "a" + strings.Repeat("́", 60) + "b")
		term.Write(text.Bytes())

		var want, got []Cell
		newCellReader(t).read(t, newState(t, term), func(c Cell) { want = append(want, c) })
		for range 2 {
			got = got[:0]
			for c, err := range term.Cells() {
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, c)
			}
			runtime.GC()
			if len(got) != int(size[0])*int(size[1]) || !slices.Equal(got, want) {
				t.Fatalf("%v: got %d cells, which are not the same as the %d that calls return", size, len(got), len(want))
			}
		}
		if size[0] < 80 {
			continue
		}
		if c := got[0]; c.Text != "a"+strings.Repeat("́", 60) || c.Foreground != -1 {
			t.Errorf("the first cell is %+v", c)
		}
		if c := got[int(size[0])]; c.Text != "l" || c.X != 0 || c.Y != 1 || c.Foreground < 0 || c.Background&0xffff != 0x0203 {
			t.Errorf("the second row starts with %+v", c)
		}
		n := 0
		for range term.Cells() {
			if n++; n == 100 {
				break
			}
		}
		if n != 100 {
			t.Errorf("stopped after %d cells", n)
		}
	}
	term := newTerminal(t, 10, 5)
	term.Close()
	for _, err := range term.Cells() {
		if err != errClosed {
			t.Errorf("a closed terminal's cells: %v", err)
		}
	}
}

// Reading a full 80 by 24 screen.
func BenchmarkCells(b *testing.B) {
	requireZig(b)
	term := newTerminal(b, 80, 24)
	for i := range 100 {
		fmt.Fprintf(term, "\033[3%dm%s\033[0m\r\n", i%8, strings.Repeat("text ", 15))
	}
	state := newState(b, term)
	n := 0
	b.Run("calls", func(b *testing.B) {
		r := newCellReader(b)
		for b.Loop() {
			r.read(b, state, func(c Cell) { n += len(c.Text) })
		}
	})
	b.Run("stream", func(b *testing.B) {
		for b.Loop() {
			var cells unsafe.Pointer
			if !CellsNew(state, unsafe.Pointer(&cells)) {
				b.Fatal("cannot read the cells")
			}
			for c, err := range ReadCells(cells) {
				if err != nil {
					b.Fatal(err)
				}
				n += len(c.Text)
			}
			CellsFree(cells)
		}
	})
}
