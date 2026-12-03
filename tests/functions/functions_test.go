package functions

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// What the whole API of a real library looks like.
var _ func(src, dst string) error = Clone

func requireZig(t testing.TB) {
	t.Helper()
	if !zigoLib.Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func TestErrors(t *testing.T) {
	requireZig(t)
	all := []error{ErrFileNotFound, ErrInsideItself, ErrInvalidPath, ErrPathAlreadyExists, ErrWrongType,
		fs.ErrNotExist, fs.ErrExist, fs.ErrPermission, errors.ErrUnsupported}
	for _, c := range []struct {
		src, dst string
		want     []error
	}{
		{"/project", "/copy", nil},
		{"/project", "/project2", nil},
		{"/caf\xff", "/invalid\xc3\x28utf8", nil},
		{"/café", "/copy", []error{ErrFileNotFound, fs.ErrNotExist}},
		{"/missing", "/copy", []error{ErrFileNotFound, fs.ErrNotExist}},
		{"/project", "/project/main.go", []error{ErrPathAlreadyExists, fs.ErrExist}},
		{"/project", "/project/copy", []error{ErrInsideItself}},
		{"/run/agent", "/copy", []error{ErrWrongType}},
		{"", "/copy", []error{ErrInvalidPath}},
		{"/project", "", []error{ErrInvalidPath}},
		{"", "", []error{ErrInvalidPath}},
		{"/project\x00", "/copy", []error{ErrInvalidPath}},
		{"/project", "/co\x00py", []error{ErrInvalidPath}},
	} {
		err := Clone(c.src, c.dst)
		if (err == nil) != (c.want == nil) {
			t.Errorf("Clone(%q, %q) = %v, want %v", c.src, c.dst, err, c.want)
		}
		wrapped := fmt.Errorf("cloning: %w", err)
		for _, target := range all {
			want := false
			for _, w := range c.want {
				want = want || w == target
			}
			if errors.Is(err, target) != want || err != nil && errors.Is(wrapped, target) != want {
				t.Errorf("Clone(%q, %q) = %v: errors.Is(%v) is not %v", c.src, c.dst, err, target, want)
			}
		}
	}
}

// Some errors match Go's, by name. Any error can be found by its own name,
// and all but those that Go could not name have a constant.
func TestErrorNames(t *testing.T) {
	requireZig(t)
	std := []error{fs.ErrNotExist, fs.ErrExist, errors.ErrUnsupported, fs.ErrPermission, fs.ErrInvalid, fs.ErrClosed}
	for n, c := range []struct{ err, std error }{
		{},
		{ErrFileNotFound, fs.ErrNotExist},
		{ErrPathAlreadyExists, fs.ErrExist},
		{ErrOperationUnsupported, errors.ErrUnsupported},
		{ErrAccessDenied, fs.ErrPermission},
		{ErrPermissionDenied, fs.ErrPermission},
		{ErrOutOfMemory, nil},
		{Error("not a Go name"), nil},
		{ErrUnexpected, nil},
	} {
		err := Fail(uint8(n))
		if err != c.err {
			t.Errorf("Fail(%d) = %v, want %v", n, err, c.err)
		}
		for _, target := range std {
			if errors.Is(err, target) != (target == c.std) {
				t.Errorf("errors.Is(%v, %v) is %v", err, target, target != c.std)
			}
		}
	}
	if n, err := FailWithAny(0); n != 7 || err != nil {
		t.Errorf("FailWithAny(0) = %d, %v", n, err)
	}
	n, err := FailWithAny(1)
	if n != 0 || !errors.Is(err, Error("SomethingElse")) || err.Error() != "SomethingElse" {
		t.Errorf("FailWithAny(1) = %d, %v", n, err)
	}
	var zigError Error
	if !errors.As(err, &zigError) || zigError != "SomethingElse" {
		t.Errorf("errors.As found %q", zigError)
	}
}

// After an error, the result is its type's zero value.
func TestResults(t *testing.T) {
	requireZig(t)
	Nothing()
	check := func(what string, got, want any, err, wantErr error) {
		t.Helper()
		if got != want || err != wantErr {
			t.Errorf("%s = %v, %v, want %v, %v", what, got, err, want, wantErr)
		}
	}
	check("Add", Add(1<<40, 2), uint64(1<<40+2), nil, nil)
	check("Plus", Plus(1, 2), uint64(3), nil, nil)
	total, err := Sum("1,-5,1000000000000")
	check("Sum", total, int64(999999999996), err, nil)
	total, err = Sum("1,two")
	check("Sum with a word", total, int64(0), err, ErrInvalidCharacter)
	total, err = Sum("9223372036854775807,1")
	check("Sum that is too large", total, int64(0), err, ErrOverflow)
	n, err := CheckedAdd(math.MaxUint64, 0)
	check("CheckedAdd", n, uint64(math.MaxUint64), err, nil)
	n, err = CheckedAdd(math.MaxUint64, 1)
	check("CheckedAdd", n, uint64(0), err, ErrOverflow)
	check("Check", nil, nil, Check(2), nil)
	check("Check", nil, nil, Check(0), ErrZero)
	check("Check", nil, nil, Check(1), ErrOdd)
	f, err := Half(5)
	check("Half", f, float32(2.5), err, nil)
	f, err = Half(-5)
	check("Half", f, float32(0), err, ErrNegative)
	for _, v := range []bool{true, false} {
		got, err := Not(v)
		check("Not", got, !v, err, nil)
	}
	rect, err := MakeRect(Point{1, 2}, Point{3, 6}, 9)
	check("MakeRect", rect, Rect{Point{1, 2}, Point{3, 6}, 9, [8]byte{'a', ' ', 'r', 'e', 'c', 't'}}, err, nil)
	check("Center", Center(rect), Point{2, 4}, nil, nil)
	rect, err = MakeRect(Point{1, 2}, Point{3, 2}, 9)
	check("MakeRect", rect, Rect{}, err, ErrEmpty)
	flags, err := Toggle(1 | 5<<1)
	check("Toggle", flags, uint16(6<<1), err, nil)
	flags, err = Toggle(5 << 1)
	check("Toggle", flags, uint16(0), err, ErrOff)
	level, err := OppositeLevel(-5)
	check("OppositeLevel", level, LevelHigh, err, nil)
	level, err = OppositeLevel(300)
	check("OppositeLevel", level, Level(0), err, ErrAlreadyHigh)
	for color, want := range []Color{ColorGreen, ColorBlue, ColorRed} {
		check("NextColor", NextColor(Color(color)), want, nil, nil)
	}
	check("Lower", Lower('Q'), uint32('q'), nil, nil)
	check("Lower", Lower('É'), uint32('É'), nil, nil)
	i, err := Small(15)
	check("Small", i, int8(15), err, nil)
	i, err = Small(-16)
	check("Small", i, int8(0), err, ErrNegative)
	total32, err := Names(1, 2, 3, 100, 4, 5)
	check("Names", total32, uint32(15), err, nil)
	total32, err = Names(0, 0, 0, 100, 0, 0)
	check("Names", total32, uint32(0), err, ErrZero)
}

func TestStringsSlicesPointers(t *testing.T) {
	requireZig(t)
	text := "a\x00b\xff\xfe\x00"
	if CountByte(text, 0) != 2 || CountByte(text, 0xff) != 1 || CountByte(text, 'b') != 1 || CountByte("", 0) != 0 {
		t.Error("CountByte is wrong for zero bytes or invalid UTF-8")
	}
	for _, text := range []string{"", text[:0], strings.Repeat("x", 0)} {
		for _, values := range [][]uint32{nil, {}, make([]uint32, 5)[5:]} {
			if !IsEmpty(text, values) {
				t.Errorf("IsEmpty(%q, %v) is false", text, values)
			}
		}
	}
	if IsEmpty("x", nil) || IsEmpty("", []uint32{1}) {
		t.Error("IsEmpty is true for something that is not empty")
	}
	values := []uint32{1, 2, 3}
	if total := Double(values, []float64{0.5, 1}); total != 1.5 || values[0] != 2 || values[2] != 6 {
		t.Errorf("Double returned %v, and changed values to %v", total, values)
	}
	var n uint32 = 41
	if Increment(&n); n != 42 {
		t.Errorf("Increment made it %d", n)
	}
	if p := Find(&values[0], 3, 4); p != uintptr(unsafe.Pointer(&values[1])) {
		t.Error("Find returned another pointer")
	}
	if p := Find(&values[0], 3, 5); p != 0 {
		t.Error("Find found something missing")
	}
	large := uint64(1 << 50)
	if n, err := ReadOptional(&large); n != large || err != nil {
		t.Errorf("ReadOptional = %d, %v", n, err)
	}
	if n, err := ReadOptional(nil); n != 0 || err != ErrMissing {
		t.Errorf("ReadOptional(nil) = %d, %v", n, err)
	}
	out := make([]byte, 8)
	if n, err := Join("a", "", "bc", "def", out); err != nil || string(out[:n]) != "abcdef" {
		t.Errorf("Join = %d, %v, %q", n, err, out)
	}
	if n, err := Join("a", "b", "c", "defghi", out); n != 0 || err != ErrNoSpaceLeft {
		t.Errorf("Join = %d, %v", n, err)
	}
}

// A panic is a Go panic, rather than an error. Its stack has the library's
// own functions, and none of zigo's.
func TestPanics(t *testing.T) {
	requireZig(t)
	if n, err := Crash(2); n != 3 || err != nil {
		t.Errorf("Crash(2) = %d, %v", n, err)
	}
	for _, c := range []struct {
		call           func()
		message, frame string
	}{
		{func() { Crash(3) }, "index out of bounds: index 3, len 3", "functions.crash"},
		{func() { NextColor(3) }, "the value is not in functions.Color", ""},
		{func() { OppositeLevel(0) }, "the value is not in functions.Level", ""},
		{func() { Lower(1 << 21) }, "the value does not fit in u21", ""},
		{func() { Small(16) }, "the value does not fit in i5", ""},
		{func() { Small(-17) }, "the value does not fit in i5", ""},
	} {
		func() {
			defer func() {
				p, ok := recover().(*Panic)
				if !ok || p.Message != c.message {
					t.Fatalf("recovered %v, want %q", p, c.message)
				}
				frames := []string{}
				for _, f := range p.Frames {
					frames = append(frames, f.Function)
				}
				if got := strings.Join(frames, " "); got != c.frame {
					t.Errorf("%s: the stack is %q, want %q", c.message, got, c.frame)
				}
				if c.frame != "" && (p.Frames[0].File != "functions.zig" || p.Frames[0].Line == 0) {
					t.Errorf("%s: it is at %s:%d", c.message, p.Frames[0].File, p.Frames[0].Line)
				}
			}()
			c.call()
			t.Errorf("no panic, want %q", c.message)
		}()
	}
}

// Calls from many goroutines, whose stacks grow, while the garbage collector
// runs.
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
	for g := range 32 {
		wg.Go(func() {
			for i := range 5000 {
				grow(i%50, func() {
					n := uint64(g*1000 + i)
					text := strings.Repeat("x", i%100) + fmt.Sprint(n)
					if got, err := Sum(fmt.Sprint(n, ",1")[:len(fmt.Sprint(n))]); err != nil || got != int64(n) {
						t.Errorf("Sum = %d, %v, want %d", got, err, n)
					}
					if got, err := Sum(text); i%100 > 0 && (got != 0 || err != ErrInvalidCharacter) {
						t.Errorf("Sum(%q) = %d, %v", text, got, err)
					}
					if got, err := CheckedAdd(n, 1); got != n+1 || err != nil {
						t.Errorf("CheckedAdd(%d, 1) = %d, %v", n, got, err)
					}
					if rect, err := MakeRect(Point{}, Point{1, float32(i + 1)}, n); err != nil || rect.ID() != n {
						t.Errorf("MakeRect = %v, %v", rect, err)
					}
					if err := Clone("/missing"+text, text); err != ErrFileNotFound {
						t.Errorf("Clone = %v", err)
					}
					out := make([]byte, 300)
					if n, err := Join(text, "-", text, "", out); err != nil || string(out[:n]) != text+"-"+text {
						t.Errorf("Join = %q, %v", out[:n], err)
					}
				})
			}
		})
	}
	wg.Wait()
	close(stop)
	collector.Wait()
}

// ID is the rectangle's ID.
func (r Rect) ID() uint64 { return r.Id }

func grow(depth int, f func()) {
	var space [256]byte
	if depth > 0 {
		grow(depth-1, f)
	} else {
		f()
	}
	runtime.KeepAlive(&space)
}

// On platforms zigo does not support, functions that can return an error
// return one, and others panic. Node runs this for wasm if it is installed.
func TestUnsupportedPlatform(t *testing.T) {
	if zigoLib.Available() {
		runInNode(t)
		return
	}
	if err := Clone("/project", "/copy"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Clone = %v", err)
	}
	if n, err := Sum("1"); n != 0 || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Sum = %d, %v", n, err)
	}
	if rect, err := MakeRect(Point{}, Point{1, 1}, 1); rect != (Rect{}) || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("MakeRect = %v, %v", rect, err)
	}
	if n, err := Join("a", "b", "c", "d", nil); n != 0 || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Join = %d, %v", n, err)
	}
	defer func() {
		if err, ok := recover().(error); !ok || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("Add panicked with %v", err)
		}
	}()
	Add(1, 2)
	t.Error("Add did not panic")
}

func runInNode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(strings.TrimSpace(string(root)), "lib", "wasm", "go_js_wasm_exec")
	cmd := exec.Command("go", "test", "-count=1", "-v", "-exec", program, "-run", "^TestUnsupportedPlatform$", ".")
	// Node passes its environment to the program, which must be small.
	cmd.Env = []string{"GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0", "GOWORK=off", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestUnsupportedPlatform") {
		t.Errorf("%v\n%s", err, out)
	}
}

func BenchmarkCalls(b *testing.B) {
	requireZig(b)
	text := "banana"
	data := unsafe.StringData(text)
	var n uint64
	var size uint
	var err error
	for _, c := range []struct {
		name string
		call func()
	}{
		{"add/export", func() { n = AddExported(n, 1) }},
		{"add/pub", func() { n = Add(n, 1) }},
		{"count/export", func() { size = CountByteExported(data, uint(len(text)), 'a') }},
		{"count/pub", func() { size = CountByte(text, 'a') }},
		{"error/nil", func() { err = Check(2) }},
		{"error/returned", func() { err = Check(1) }},
		{"value and error", func() { n, err = CheckedAdd(1, 2) }},
		{"regular/error nil", func() { err = Clone("/project", "/copy") }},
		{"regular/error returned", func() { err = Clone("/missing", "/copy") }},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.call()
			}
		})
	}
	_, _, _ = n, size, err
}
