package ghostty

import (
	"fmt"
	"math"
	"testing"
	"unsafe"
)

// zigo calls these functions, which take or return floats or structs,
// through adapters.

func TestColors(t *testing.T) {
	requireZig(t)
	black, white := [3]uint8{}, [3]uint8{255, 255, 255}
	if got := ColorContrast(unsafe.Pointer(&black), unsafe.Pointer(&white)); math.Abs(got-21) > 1e-9 {
		t.Errorf("black and white's contrast is %v, want 21", got)
	}
	if got := ColorLuminance(unsafe.Pointer(&white)); math.Abs(got-1) > 1e-9 {
		t.Errorf("white's luminance is %v, want 1", got)
	}
}

func TestKeyEvent(t *testing.T) {
	requireZig(t)
	var event unsafe.Pointer
	if r := KeyEventNew(nil, unsafe.Pointer(&event)); r != resultSuccess {
		t.Fatal(resultError("key_event_new", r))
	}
	defer KeyEventFree(event)
	KeyEventSetMods(event, 0b101)
	KeyEventSetConsumedMods(event, 0b10)
	if mods, consumed := KeyEventGetMods(event), KeyEventGetConsumedMods(event); mods != 0b101 || consumed != 0b10 {
		t.Errorf("mods are %#b and %#b, want 0b101 and 0b10", mods, consumed)
	}
	text := "é!"
	KeyEventSetUtf8(event, String{unsafe.Pointer(unsafe.StringData(text)), uint(len(text))})
	got := KeyEventGetUtf8(event)
	if s := unsafe.String((*byte)(got.Ptr), int(got.Len)); s != text {
		t.Errorf("the text is %q, want %q", s, text)
	}
}

func TestMouseEvent(t *testing.T) {
	requireZig(t)
	var event unsafe.Pointer
	if r := MouseEventNew(nil, unsafe.Pointer(&event)); r != resultSuccess {
		t.Fatal(resultError("mouse_event_new", r))
	}
	defer MouseEventFree(event)
	want := Pos{X: 12.5, Y: -3}
	MouseEventSetPosition(event, want)
	if got := MouseEventGetPosition(event); got != want {
		t.Errorf("the position is %+v, want %+v", got, want)
	}
}

// The union's members choose a point in, or a move through, the terminal.
func TestPoints(t *testing.T) {
	requireZig(t)
	term := newTerminal(t, 10, 3)
	for i := range 20 {
		fmt.Fprintf(term, "%c line\r\n", 'a'+i)
	}
	const active, viewport, screen = 0, 1, 2
	letter := func(tag, y uint32) string {
		t.Helper()
		pt := TerminalGridRefPt{Tag: tag}
		*pt.Value.Active() = Coordinate{X: 0, Y: y}
		// A GhosttyGridRef.
		var ref struct {
			node unsafe.Pointer
			x, y uint16
		}
		if r := TerminalGridRef(term.t, pt, unsafe.Pointer(&ref)); r != resultSuccess {
			t.Fatal(resultError("terminal_grid_ref", r))
		}
		var text [4]uint32
		var n uint
		if r := GridRefGraphemes(unsafe.Pointer(&ref), &text[0], uint(len(text)), &n); r != resultSuccess {
			t.Fatal(resultError("grid_ref_graphemes", r))
		}
		return string(rune(text[0]))
	}
	// The cursor is on an empty line, after t.
	if got := letter(active, 0) + letter(active, 1) + letter(screen, 0) + letter(screen, 7); got != "stah" {
		t.Errorf("found %q, want stah", got)
	}
	const top, delta = 0, 2
	TerminalScrollViewport(term.t, TerminalScrollViewportBehavior{Tag: top})
	if got := letter(viewport, 0); got != "a" {
		t.Errorf("the top is at %q, want a", got)
	}
	down := TerminalScrollViewportBehavior{Tag: delta}
	*down.Value.Delta() = 5
	TerminalScrollViewport(term.t, down)
	if got := letter(viewport, 0); got != "f" {
		t.Errorf("5 lines down from the top is %q, want f", got)
	}
}
