package basic

import (
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sprisa/zigo/examples/basic/__zigo__/zig"
)

func requireZig(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func TestUnsupportedPlatformPanics(t *testing.T) {
	if Available() {
		t.Skip("platform is supported")
	}
	defer func() {
		if r := recover(); r != zig.ErrUnsupported {
			t.Fatalf("recovered %v, want zig.ErrUnsupported", r)
		}
	}()
	Add(1, 2)
}

func TestScalars(t *testing.T) {
	requireZig(t)
	if got := Add(40, 2); got != 42 {
		t.Errorf("Add(40, 2) = %d", got)
	}
	if got := Add(math.MaxUint64, 2); got != 1 {
		t.Errorf("Add wraps: got %d", got)
	}
	for _, x := range []int32{0, 7, -7, math.MinInt32 + 1} {
		if got := Negate(x); got != -x {
			t.Errorf("Negate(%d) = %d", x, got)
		}
	}
	if got := Second(1, 2); got != 2 {
		t.Errorf("Second(1, 2) = %d, want 2", got)
	}
	if !IsEven(10) || IsEven(7) {
		t.Error("IsEven is wrong")
	}
	if Pick(true, 1, 2) != 1 || Pick(false, 1, 2) != 2 {
		t.Error("Pick is wrong")
	}
}

func TestStringsSlicesPointers(t *testing.T) {
	requireZig(t)
	if got := CountByte("banana", 'a'); got != 3 {
		t.Errorf("CountByte = %d", got)
	}
	if got := CountByte("", 'a'); got != 0 {
		t.Errorf("CountByte of empty string = %d", got)
	}
	if got := SumU32([]uint32{1, 2, 3, math.MaxUint32}); got != 6+math.MaxUint32 {
		t.Errorf("SumU32 = %d", got)
	}
	if got := SumU32(nil); got != 0 {
		t.Errorf("SumU32(nil) = %d", got)
	}
	buf := make([]byte, 5)
	Fill(buf, 'a')
	if string(buf) != "abcde" {
		t.Errorf("Fill wrote %q", buf)
	}
	var q, r uint64
	DivMod(17, 5, &q, &r)
	if q != 3 || r != 2 {
		t.Errorf("DivMod(17, 5) = %d, %d", q, r)
	}
	if got := TotalLen("a", "bb", "ccc"); got != 6 {
		t.Errorf("TotalLen = %d", got)
	}
}

// A buffer on the goroutine stack must not move while Zig writes to it, even
// if the stack grows meanwhile on another call.
func TestStackBuffers(t *testing.T) {
	requireZig(t)
	var grow func(int) int
	grow = func(n int) int {
		var pad [256]byte
		if n == 0 {
			var buf [64]byte
			Fill(buf[:], 0)
			return int(buf[63]) + int(pad[0])
		}
		return grow(n-1) + int(pad[n%len(pad)])
	}
	for depth := range 200 {
		if got := grow(depth); got != 63 {
			t.Fatalf("depth %d: got %d", depth, got)
		}
	}
}

func TestGlobals(t *testing.T) {
	requireZig(t)
	if got := Scaled(7); got != 21 {
		t.Errorf("Scaled(7) = %d, want 21 from the initialized global", got)
	}
	SetMultiplier(10)
	defer SetMultiplier(3)
	if got := Scaled(7); got != 70 {
		t.Errorf("after SetMultiplier(10), Scaled(7) = %d", got)
	}
	start := NextCall()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 1000 {
				NextCall()
			}
		})
	}
	wg.Wait()
	if got := NextCall(); got != start+8001 {
		t.Errorf("NextCall after 8000 concurrent calls = %d, want %d", got, start+8001)
	}
}

func TestVtables(t *testing.T) {
	requireZig(t)
	out := make([]byte, 64)
	n := FormatSquares(out, 10)
	if got := string(out[:n]); got != "sum of squares 1..10 = 385" {
		t.Errorf("FormatSquares = %q", got)
	}
}

func recoverZigPanic(t *testing.T, f func()) (p *Panic) {
	t.Helper()
	defer func() {
		r := recover()
		err, ok := r.(error)
		if !ok || !errors.As(err, &p) {
			t.Fatalf("recovered %v (%T), want a *Panic", r, r)
		}
	}()
	f()
	t.Fatal("no panic")
	return nil
}

func TestPanics(t *testing.T) {
	requireZig(t)
	p := recoverZigPanic(t, func() { Lookup(5) })
	if p.Message != "index out of bounds: index 5, len 3" {
		t.Errorf("message %q", p.Message)
	}
	if len(p.Frames) == 0 || p.Frames[0].Function != "basic.lookup" || p.Frames[0].File != "basic.zig" {
		t.Errorf("frames %+v, want basic.lookup in basic.zig first", p.Frames)
	}

	p = recoverZigPanic(t, func() {
		var q, r uint64
		DivMod(1, 0, &q, &r)
	})
	if p.Message != "division by zero" {
		t.Errorf("message %q", p.Message)
	}

	p = recoverZigPanic(t, func() { ExplicitPanic(42) })
	if p.Message != "explicit panic with code 42" {
		t.Errorf("message %q", p.Message)
	}
	if !strings.Contains(p.Error(), "zig stack:") {
		t.Errorf("Error() = %q", p.Error())
	}

	p = recoverZigPanic(t, func() { CheckedSqrt(-2.5) })
	if p.Message != "square root of -2.5" {
		t.Errorf("message %q", p.Message)
	}
	if len(p.Frames) == 0 || p.Frames[0].Function != "basic.checked_sqrt" || p.Frames[0].File != "basic.zig" {
		t.Errorf("frames %+v, want basic.checked_sqrt in basic.zig first", p.Frames)
	}

	// The library keeps working after a panic.
	if got := Lookup(2); got != 31 {
		t.Errorf("Lookup(2) after panics = %d", got)
	}
	if got := CheckedSqrt(6.25); got != 2.5 {
		t.Errorf("CheckedSqrt(6.25) after panics = %v", got)
	}
}

// A long Zig call must not hold up garbage collection or other goroutines.
func TestLongCallDoesNotBlockRuntime(t *testing.T) {
	requireZig(t)
	if testing.Short() {
		t.Skip("slow")
	}
	var longestGC atomic.Int64
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-done:
				return
			default:
			}
			start := time.Now()
			runtime.GC()
			longestGC.Store(max(longestGC.Load(), int64(time.Since(start))))
		}
	}()
	time.Sleep(10 * time.Millisecond)
	start := time.Now()
	Spin(1 << 30)
	call := time.Since(start)
	close(done)
	<-finished
	gc := time.Duration(longestGC.Load())
	t.Logf("Zig call %v, longest runtime.GC() %v", call, gc)
	if call > 200*time.Millisecond && gc > call/2 {
		t.Errorf("garbage collection waited for the Zig call: longest GC %v during a %v call", gc, call)
	}
}

func TestSyscalls(t *testing.T) {
	requireZig(t)
	dir := t.TempDir()
	for _, p := range []string{"a/b/c", "a/d", "e"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := CountEntries(dir); got != 6 {
		t.Errorf("CountEntries = %d, want 6", got)
	}
	if got := CountEntries(filepath.Join(dir, "missing")); got != -2 {
		t.Errorf("CountEntries of a missing directory = %d, want -ENOENT", got)
	}
}

// Overflowing the Zig stack must fault at the guard page with Go's crash
// report, not corrupt memory. It kills the process, so run it in a child.
func TestStackOverflowFaults(t *testing.T) {
	requireZig(t)
	if os.Getenv("ZIGO_TEST_OVERFLOW") == "1" {
		Deep(1000)
		os.Exit(0)
	}
	if got := Deep(100); got == 0 {
		t.Errorf("Deep(100) = 0")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestStackOverflowFaults$")
	cmd.Env = append(os.Environ(), "ZIGO_TEST_OVERFLOW=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("overflowing the stack exited cleanly:\n%s", out)
	}
	// On macOS, it is SIGBUS.
	if !strings.Contains(string(out), "SIGSEGV") && !strings.Contains(string(out), "SIGBUS") {
		t.Errorf("want a SIGSEGV or SIGBUS crash report, got:\n%s", out)
	}
}

func BenchmarkCall(b *testing.B) {
	if !Available() {
		b.Skip("unsupported platform")
	}
	for i := range b.N {
		Add(uint64(i), 1)
	}
}

func BenchmarkCallString(b *testing.B) {
	if !Available() {
		b.Skip("unsupported platform")
	}
	s := strings.Repeat("a", 64)
	for range b.N {
		CountByte(s, 'a')
	}
}
