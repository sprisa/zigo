package values

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// What a real library's API looks like.
var (
	_ func(dir string, options Options, diagnostics *Diagnostics) ([]Snapshot, error) = List
	_ func(phase Phase) (Phase, bool)                                                 = Next
	_ func(snapshots []Snapshot, id string) (Snapshot, bool, error)                   = Find
)

func requireZig(t testing.TB) {
	t.Helper()
	if !zigoLib.Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func ptr[T any](v T) *T { return &v }

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", what, got, want)
	}
}

func TestList(t *testing.T) {
	requireZig(t)
	options := Options{Prefix: ptr("s"), Phases: []Phase{PhaseWaiting, PhaseCloning, PhaseDone, PhaseDone}}
	options.Range.First, options.Range.Count = 1, ptr(uint(2))
	d := Diagnostics{Path: "before", Calls: 5}
	old := d.Path
	got, err := List("/project", options, &d)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "List", got, []Snapshot{
		{Id: "s1", Path: "/project/s1", Phase: PhaseCloning},
		{Id: "s2", Path: "/project/s2", Phase: PhaseDone, Size: ptr(uint64(2000))},
	})
	equal(t, "its diagnostics", d, Diagnostics{Path: "before", Calls: 6})
	options.Range.Count = ptr(uint(0))
	got, err = List("/project", options, nil)
	if got == nil || len(got) != 0 || err != nil {
		t.Errorf("an empty List is %#v, %v", got, err)
	}
	// What a failure changes must get to Go.
	got, err = List("/missing", Options{}, &d)
	if got != nil || err != ErrNotFound {
		t.Errorf("List = %v, %v", got, err)
	}
	equal(t, "its diagnostics", d, Diagnostics{Path: "/missing/clonetree", Calls: 7})
	if old != "before" {
		t.Errorf("Zig changed a string to %q", old)
	}
	if _, err = List("/missing", Options{}, nil); err != ErrNotFound {
		t.Errorf("List = %v", err)
	}
}

func TestOptional(t *testing.T) {
	requireZig(t)
	phase, ok := Next(PhaseWaiting)
	equal(t, "Next", []any{phase, ok}, []any{PhaseCloning, true})
	phase, ok = Next(PhaseDone)
	equal(t, "Next after the last", []any{phase, ok}, []any{PhaseWaiting, false})

	snapshots := []Snapshot{{Id: "a"}, {Id: "b", Path: "/b", Phase: PhaseDone, Size: ptr(uint64(0))}}
	s, ok, err := Find(snapshots, "b")
	equal(t, "Find", []any{s, ok, err}, []any{snapshots[1], true, error(nil)})
	if s.Size == snapshots[1].Size || unsafe.StringData(s.Path) == unsafe.StringData(snapshots[1].Path) {
		t.Error("Find returned Go's own memory, rather than a copy")
	}
	s, ok, err = Find(snapshots, "c")
	equal(t, "Find for a missing one", []any{s, ok, err}, []any{Snapshot{}, false, error(nil)})
	s, ok, err = Find(nil, "")
	equal(t, "Find that fails", []any{s, ok, err}, []any{Snapshot{}, false, error(ErrEmptyId)})

	for which, want := range []struct {
		list []uint16
		ok   bool
	}{{nil, false}, {[]uint16{}, true}, {[]uint16{1, 2}, true}} {
		list, ok := OptionalNumbers(uint8(which))
		equal(t, fmt.Sprint("OptionalNumbers ", which), []any{list, ok}, []any{want.list, want.ok})
	}
	for which, want := range []struct {
		text string
		ok   bool
		err  error
	}{{}, {ok: true}, {text: "text", ok: true}, {err: ErrFailed}} {
		text, ok, err := OptionalText(uint8(which))
		equal(t, fmt.Sprint("OptionalText ", which), []any{text, ok, err}, []any{want.text, want.ok, want.err})
	}
	equal(t, "IsNull of nothing", IsNull(nil, nil, nil, nil, nil), uint8(31))
	equal(t, "IsNull of zeros", IsNull(ptr(""), []Inner{}, ptr(uint32(0)), &Inner{}, &Inner{}), uint8(0))
	equal(t, "IsNull of some", IsNull(ptr(""), nil, ptr(uint32(0)), nil, &Inner{}), uint8(2|8))
}

func full(n int) Supported {
	inner := func(s string) Inner {
		return Inner{Small: n%2 == 0, Name: s + strings.Repeat("x", n), Wide: float64(n) / 3, Level: LevelHigh}
	}
	return Supported{
		A: true, B: math.MaxUint64 - uint64(n), C: -128, D: fmt.Sprint("text ", n), E: ptr(uint8(n)), F: 1.5,
		G: ptr(strings.Repeat("long ", 100+n)), H: [3]uint16{1, 2, uint16(n)}, I: [2]Inner{inner("i"), inner("j")},
		J: []uint32{1, math.MaxUint32, uint32(n)}, K: []string{"", "k\x00\xff", fmt.Sprint(n)},
		L: []Inner{inner("l"), inner("m"), inner("")}, M: ptr(inner("m")), N: []Inner{inner("n")},
		O: 0x10ffff, P: -16, Q: LevelLow, R: uint(n), S: 1 | 5<<1,
		T: []*Inner{nil, ptr(inner("t")), nil}, V: [][2]Level{{LevelLow, LevelHigh}, {LevelMedium, LevelLow}}, Type: 9,
	}
}

// empty is what a zero value becomes: slices that are not optional are never
// nil.
func empty() Supported {
	return Supported{J: []uint32{}, K: []string{}, L: []Inner{}, T: []*Inner{}, V: [][2]Level{}}
}

func TestEcho(t *testing.T) {
	requireZig(t)
	equal(t, "Echo", Echo(full(7)), full(7))
	equal(t, "Echo of zeros", Echo(Supported{}), empty())
	values := []Supported{full(0), {}, full(300)}
	want := []Supported{full(0), empty(), full(300)}
	got, err := EchoAll(values)
	equal(t, "EchoAll", []any{got, err}, []any{want, error(nil)})
	got, err = EchoAll(nil)
	equal(t, "EchoAll of nothing", []any{got, err}, []any{[]Supported(nil), error(ErrEmpty)})
	for _, v := range []*Supported{nil, ptr(full(3))} {
		got, ok := EchoOptional(v)
		if ok != (v != nil) {
			t.Errorf("EchoOptional(%v) is %v", v, ok)
		}
		if v != nil {
			equal(t, "EchoOptional", got, *v)
		} else {
			equal(t, "EchoOptional of nil", got, Supported{})
		}
	}
	// It has nothing of the original's.
	v := full(5)
	got2 := Echo(v)
	v.H[0], v.J[0], v.K[2], v.L[0].Name, v.M.Small, *v.E = 99, 99, "changed", "changed", true, 99
	equal(t, "Echo's copy", got2, full(5))
}

func TestPointers(t *testing.T) {
	requireZig(t)
	v, other := full(1), full(2)
	EchoPointer(&v, &other)
	want := full(1)
	want.D, want.B = "text 2", want.B+other.B
	equal(t, "what Zig changed", v, want)
	equal(t, "what is const", other, full(2))

	c, by := Counter{N: 1, Padding: 2}, Counter{N: 4}
	if err := AddCounter(&c, &by); err != nil || c != (Counter{5, 2}) {
		t.Errorf("AddCounter made it %v, %v", c, err)
	}
	if err := AddCounter(&c, &c); err != nil || c.N != 10 {
		t.Errorf("AddCounter made it %v, %v", c, err)
	}
	if err := AddCounter(&c, &Counter{}); err != ErrZero || c.N != 10 {
		t.Errorf("AddCounter made it %v, %v", c, err)
	}
	if s := new(Same); AddressOf(s) != uint(uintptr(unsafe.Pointer(s))) {
		t.Error("a struct with the same layout was copied")
	}
	// Plain is like a Handle, since Zig returns pointers to it.
	p := struct{ x, y, total uint64 }{}
	if AddPlain(unsafe.Pointer(&p), nil2()) != uintptr(unsafe.Pointer(&p)) {
		t.Error("a handle changed")
	}

	for _, f := range []func(){func() { AddCounter(nil, &c) }, func() { AddCounter(&c, nil) }, func() { EchoPointer(nil, &other) }} {
		mustPanic(t, "is nil, but it is not optional", f)
	}
}

func nil2() unsafe.Pointer { return unsafe.Pointer(new([2]uint64)) }

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		p, ok := recover().(*Panic)
		if !ok || !strings.Contains(p.Message, want) {
			t.Errorf("panicked with %v, want %q", p, want)
		}
		for _, frame := range p.Frames {
			if strings.Contains(frame.File, "functions.zig") {
				t.Errorf("the stack has zigo's %s", frame.Function)
			}
		}
	}()
	f()
}

// Values from Go that a Zig type does not have are panics, wherever they are.
func TestInvalidValues(t *testing.T) {
	requireZig(t)
	for _, c := range []struct {
		want   string
		change func(v *Supported)
	}{
		{"does not fit in u21", func(v *Supported) { v.O = 1 << 21 }},
		{"does not fit in i5", func(v *Supported) { v.P = 16 }},
		{"not in values.Level", func(v *Supported) { v.Q = 1 }},
		{"not in values.Level", func(v *Supported) { v.L[2].Level = 7 }},
		{"not in values.Level", func(v *Supported) { v.T[1].Level = 7 }},
		{"not in values.Level", func(v *Supported) { v.V[1][1] = 7 }},
	} {
		v := full(1)
		c.change(&v)
		mustPanic(t, c.want, func() { Echo(v) })
	}
	mustPanic(t, "not in values.Phase", func() { Next(3) })
	equal(t, "Echo after panics", Echo(full(1)), full(1))
}

func TestRecursive(t *testing.T) {
	requireZig(t)
	tree, err := MakeTree(5, 4)
	if err != nil {
		t.Fatal(err)
	}
	var check func(n Node, depth int) uint
	check = func(n Node, depth int) uint {
		if n.Name != fmt.Sprint("depth ", depth) || n.Children == nil {
			t.Fatalf("a node is %q, %v", n.Name, n.Children)
		}
		count := uint(1)
		for _, c := range n.Children {
			count += check(c, depth-1)
		}
		return count
	}
	if n := check(tree, 5); n != 1365 || CountNodes(tree) != n {
		t.Errorf("the tree has %d nodes, and CountNodes returns %d", n, CountNodes(tree))
	}
	left := Left{Rights: []Right{{N: 1, Lefts: []Left{{Rights: []Right{{N: 2, Lefts: []Left{}}}}}}}}
	right, ok := RightOf(left)
	equal(t, "RightOf", []any{right, ok}, []any{left.Rights[0], true})
	equal(t, "LeftOf", LeftOf(right), left.Rights[0].Lefts[0])
	if _, ok := RightOf(Left{}); ok {
		t.Error("RightOf found something")
	}
}

func TestSlices(t *testing.T) {
	requireZig(t)
	text := strings.Repeat(" ", 10) + "text" + strings.Repeat(" ", 10)
	if got := Trim(text); got != "text" || unsafe.StringData(got) == unsafe.StringData(text[10:]) {
		t.Errorf("Trim = %q, which may share Go's memory", got)
	}
	equal(t, "Trim of nothing", Trim("   "), "")
	parts, err := Fields(" a  bc " + strings.Repeat("d", 5000))
	equal(t, "Fields", []any{parts, err}, []any{[]string{"a", "bc", strings.Repeat("d", 5000)}, error(nil)})
	parts, err = Fields("")
	equal(t, "Fields of nothing", []any{parts, err}, []any{[]string{}, error(nil)})
	for _, n := range []uint{0, 1, 1000, 100_000} {
		repeated, err := Repeat("abc", n)
		equal(t, "Repeat", []any{string(repeated), err}, []any{strings.Repeat("abc", int(n)), error(nil)})
		numbers, err := Numbers(n)
		if err != nil || uint(len(numbers)) != n || n > 0 && numbers[n-1] != uint64(n-1) {
			t.Errorf("Numbers(%d) has %d: %v", n, len(numbers), err)
		}
	}
	equal(t, "AddArrays", AddArrays([4]uint32{1, 2, 3, 4}, [4]uint32{10, 20, 30, 40}), [4]uint32{11, 22, 33, 44})
}

// What Zig returns or changes can point into a struct it was given, even if
// zigo copied that.
func TestPointersIntoParameters(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	for g := range 64 {
		wg.Go(func() {
			want := strings.Repeat(string(rune('a'+g%26)), 64)
			v := Inline{Len: 64, Text: want}
			copy(v.Buf[:], want)
			other := v
			for i := range 20_000 {
				if got := InlineText(&v); got != want {
					t.Errorf("InlineText = %q, want %q", got, want)
					return
				}
				if got, ok, err := InlineTexts(&v); err != nil || !ok || len(got) != 1 || got[0] != v.Text {
					t.Errorf("InlineTexts = %q, %v, %v", got, ok, err)
					return
				}
				v.Small, v.Text = i%2 == 0, "before"
				if PointInside(&v, &other); v.Text != want {
					t.Errorf("PointInside made it %q, want %q", v.Text, want)
					return
				}
				v.Small = false
				var b Buffer
				if got := FillBuffer(&b, want[0]); got != want || string(b.Buf[:]) != want {
					t.Errorf("FillBuffer = %q, and made it %q, want %q", got, b.Buf, want)
					return
				}
				if got, ok := OptionalBufferText(&b); !ok || got != want {
					t.Errorf("OptionalBufferText = %q, %v, want %q", got, ok, want)
					return
				}
				if got := LastBufferText([]Buffer{{}, b}); got.Text != want {
					t.Errorf("LastBufferText = %q, want %q", got.Text, want)
					return
				}
			}
		})
	}
	wg.Wait()
}

// Results in a block have their types already, so a bool was once converted
// twice, and whether there was an error had the wrong type.
func TestManyParameters(t *testing.T) {
	requireZig(t)
	equal(t, "ManyBool", []bool{ManyBool(1, 2, 3, 4, 5, 6, 21), ManyBool(1, 2, 3, 4, 5, 6, 22)}, []bool{true, false})
	equal(t, "ManyLevel", []Level{ManyLevel(0, 0, 0, 0, 0, 0, LevelHigh), ManyLevel(1, 0, 0, 0, 0, 0, LevelHigh)}, []Level{LevelHigh, LevelLow})
	equal(t, "ManyFloat", ManyFloat(1, 2, 3, 4, 5, 6, 0.5), float32(21.5))
	equal(t, "ManyCheck", []error{ManyCheck(1, 2, 3, 4, 5, 6, 21), ManyCheck(1, 2, 3, 4, 5, 6, 22)}, []error{nil, ErrWrong})
	for _, c := range []struct {
		a    uint64
		g    string
		want []any
	}{
		{1, "text", []any{"text", true, error(nil)}},
		{1, "", []any{"", false, error(nil)}},
		{0, "text", []any{"", false, error(ErrWrong)}},
	} {
		text, ok, err := ManyOptional(c.a, 0, 0, 0, 0, 0, c.g)
		equal(t, "ManyOptional", []any{text, ok, err}, c.want)
	}
}

func TestHandles(t *testing.T) {
	requireZig(t)
	doubler := Doubler()
	if n, err := Apply(*(*unsafe.Pointer)(unsafe.Pointer(&doubler)), 21); n != 42 || err != nil {
		t.Errorf("Apply = %d, %v", n, err)
	}
	address, err := Open(41)
	if err != nil {
		t.Fatal(err)
	}
	h := *(*unsafe.Pointer)(unsafe.Pointer(&address))
	if n := Increment(h); n != 42 {
		t.Errorf("Increment = %d", n)
	}
	text, err := Describe(h)
	equal(t, "Describe", []any{string(text), err}, []any{"handle 42", error(nil)})
	Close(h)
}

func TestNames(t *testing.T) {
	requireZig(t)
	var new, out, i Diagnostics
	inner, ok, err := Names(&new, &out, ptr(uint8(0)), []Inner{{Name: "first"}}, &i, Node{Name: "r"})
	equal(t, "Names", []any{inner, ok, err}, []any{Inner{Name: "first"}, true, error(nil)})
	equal(t, "what it changed", []string{new.Path, out.Path, i.Path}, []string{"new", "out", "r"})
	out.Path = ""
	inner, ok, err = Names(nil, &out, nil, nil, &i, Node{})
	equal(t, "Names", []any{inner, ok, err, out.Path}, []any{Inner{}, false, error(ErrFailed), "out"})
}

func TestAllocator(t *testing.T) {
	requireZig(t)
	for seed := range uint64(50) {
		if sum, err := StressAllocator(seed); sum == 0 || err != nil {
			t.Fatalf("StressAllocator(%d) = %d, %v", seed, sum, err)
		}
	}
	if n, err := GrowBlock(); n == 0 || err != nil {
		t.Errorf("GrowBlock = %d, %v", n, err)
	}
	if err := FailToAllocate(); err != ErrOutOfMemory {
		t.Errorf("FailToAllocate = %v", err)
	}
}

// Memory is freed after the call, even if it panics.
func TestMemoryIsFreed(t *testing.T) {
	requireZig(t)
	const size, calls = 16 << 20, 200
	before := residentMemory(t)
	for range calls {
		if n, err := Numbers(size / 8); len(n) != size/8 || err != nil {
			t.Fatal(len(n), err)
		}
		runtime.GC()
	}
	for range calls {
		mustPanic(t, "after allocating", func() { PanicAfterAllocating(size) })
	}
	for range calls {
		mustPanic(t, "after allocating", func() { PanicAfterAllocating(100) })
	}
	if after := residentMemory(t); after > before+400<<20 {
		t.Errorf("memory grew from %d MiB to %d MiB", before>>20, after>>20)
	}
}

func TestConcurrent(t *testing.T) {
	requireZig(t)
	stop := make(chan struct{})
	var collector, wg sync.WaitGroup
	collector.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	})
	for g := range 16 {
		wg.Go(func() {
			var kept []Supported
			d := Diagnostics{Path: fmt.Sprint("start ", g)}
			for i := range 300 {
				grow(i%50, func() {
					v := full(i)
					if got := Echo(v); !reflect.DeepEqual(got, full(i)) {
						t.Errorf("Echo(full(%d)) is wrong", i)
					} else if i%50 == 0 {
						kept = append(kept, got)
					}
					previous := d.Path
					copied := strings.Clone(previous)
					dir := fmt.Sprintf("/missing/%d/%d", g, i)
					if _, err := List(dir, Options{}, &d); err != ErrNotFound || d.Path != dir+"/clonetree" {
						t.Errorf("List = %v, and its path is %q", err, d.Path)
					}
					runtime.KeepAlive(make([]byte, 64))
					if previous != copied {
						t.Errorf("a string changed from %q to %q", copied, previous)
					}
					if tree, err := MakeTree(3, 3); err != nil || CountNodes(tree) != 40 {
						t.Errorf("MakeTree: %v", err)
					}
					if sum, err := StressAllocator(uint64(i)); sum == 0 || err != nil {
						t.Errorf("StressAllocator: %v", err)
					}
				})
			}
			for i, v := range kept {
				if !reflect.DeepEqual(v, full(i*50)) {
					t.Errorf("a result changed later")
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	collector.Wait()
}

func grow(depth int, f func()) {
	var space [256]byte
	if depth > 0 {
		grow(depth-1, f)
	} else {
		f()
	}
	runtime.KeepAlive(&space)
}

func TestUnsupportedPlatform(t *testing.T) {
	if zigoLib.Available() {
		t.Skip("platform is supported")
	}
	if s, err := List("", Options{}, &Diagnostics{}); s != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("List = %v, %v", s, err)
	}
	if _, ok, err := Find(nil, "x"); ok || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Find = %v, %v", ok, err)
	}
	defer func() {
		if err, ok := recover().(error); !ok || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("CountNodes panicked with %v", err)
		}
	}()
	CountNodes(Node{})
	t.Error("CountNodes did not panic")
}

func BenchmarkCalls(b *testing.B) {
	requireZig(b)
	phases := make([]Phase, 1000)
	d := new(Diagnostics)
	for _, c := range []struct {
		name string
		call func()
	}{
		{"enum", func() { Next(PhaseWaiting) }},
		{"same layout", func() { AddressOf(same) }},
		{"converted pointer", func() { AddCounter(counter, one) }},
		{"string result", func() { Trim(" text ") }},
		{"allocator and string", func() { Repeat("x", 20) }},
		{"diagnostics", func() { List("/missing", Options{}, d) }},
		{"list of 10", func() { List("/project", Options{Phases: phases[:10]}, nil) }},
		{"list of 1000", func() { List("/project", Options{Phases: phases}, nil) }},
		{"8 KB of numbers", func() { Numbers(1000) }},
		{"800 KB of numbers", func() { Numbers(100_000) }},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.call()
			}
		})
	}
}

var (
	same    = new(Same)
	counter = new(Counter)
	one     = &Counter{N: 1}
)
