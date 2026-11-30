package fastmode

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

// These tests call every function on the path zigo's analysis chose,
// mostly the fast path for bounded_* functions, and check the results.

func requireZig(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

func recoverPanic(t *testing.T, f func()) (p *Panic) {
	t.Helper()
	defer func() {
		err, ok := recover().(error)
		if !ok || !errors.As(err, &p) {
			t.Fatalf("recovered %v, want a *Panic", err)
		}
	}()
	f()
	t.Fatal("no panic")
	return nil
}

type pair struct{ a, b uint64 }

func TestBounded(t *testing.T) {
	requireZig(t)
	if got := BoundedAdd(math.MaxUint64, 3); got != 2 {
		t.Errorf("BoundedAdd = %d", got)
	}
	if BoundedSelect(true, 1, 2) != 1 || BoundedSelect(false, 1, 2) != 3 {
		t.Error("BoundedSelect is wrong")
	}
	p := &pair{1, 2}
	if got := BoundedGetter(unsafe.Pointer(p)); got != 2 {
		t.Errorf("BoundedGetter = %d", got)
	}
	BoundedSetter(unsafe.Pointer(p), 10)
	if *p != (pair{10, 12}) {
		t.Errorf("BoundedSetter left %+v", *p)
	}
	for x, want := range map[uint64]uint64{5: 15, 50: 50 ^ 0x55, 500: 125, 5000: 5007} {
		if got := BoundedBranches(x); got != want {
			t.Errorf("BoundedBranches(%d) = %d, want %d", x, got, want)
		}
	}
	if got := BoundedCallChain(4); got != 9*3+9 {
		t.Errorf("BoundedCallChain(4) = %d", got)
	}
	if got := BoundedTailCall(4); got != 21 {
		t.Errorf("BoundedTailCall(4) = %d", got)
	}
	if got := BoundedUnrolled(2); got != 2*(3+5+7+11) {
		t.Errorf("BoundedUnrolled(2) = %d", got)
	}
	if got := BoundedVector(1, 2); got != 2*(1+2+3+4) {
		t.Errorf("BoundedVector(1, 2) = %d", got)
	}
	if got := BoundedFoldedRecursion(10); got != 56 {
		t.Errorf("BoundedFoldedRecursion(10) = %d", got)
	}
	var v uint64
	BoundedAtomicStore(&v, 77)
	if got := BoundedAtomicLoad(&v); got != 77 {
		t.Errorf("BoundedAtomicLoad = %d", got)
	}
	if got := BoundedUnwrap(&v); got != 86 {
		t.Errorf("BoundedUnwrap = %d", got)
	}
	if got := BoundedSwitchValues(3); got != 47 {
		t.Errorf("BoundedSwitchValues(3) = %d", got)
	}
	if got := MaybeAtomicAdd(&v, 3); got != 77 || v != 80 {
		t.Errorf("MaybeAtomicAdd returned %d, left %d", got, v)
	}
}

// Panics on the fast path become Go panics, and leave the processor's stack
// usable.
func TestBoundedPanics(t *testing.T) {
	requireZig(t)
	for range 3 {
		if p := recoverPanic(t, func() { BoundedIndexChecked(4) }); !strings.Contains(p.Message, "index out of bounds") {
			t.Errorf("message %q", p.Message)
		}
		if p := recoverPanic(t, func() { BoundedOverflowChecked(math.MaxUint64, 1) }); p.Message != "integer overflow" {
			t.Errorf("message %q", p.Message)
		}
		if p := recoverPanic(t, func() { BoundedUnwrap(nil) }); p.Message != "attempt to use null value" {
			t.Errorf("message %q", p.Message)
		}
	}
	if got := BoundedIndexChecked(3); got != 8 {
		t.Errorf("BoundedIndexChecked(3) = %d after panics", got)
	}
}

// The fast path from many goroutines at once: each processor has its own
// stack.
func TestFastPathConcurrently(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	var bad atomic.Int64
	for g := range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range 5000 {
				if BoundedCallChain(uint64(g+i)) != 8*uint64(g+i)+4 {
					bad.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := bad.Load(); n > 0 {
		t.Fatalf("%d wrong results", n)
	}
}

func TestUnbounded(t *testing.T) {
	requireZig(t)
	if got := UnboundedCountLoop(0); got != 1 {
		t.Errorf("UnboundedCountLoop(0) = %d", got)
	}
	if got := UnboundedSumSlice([]uint32{1, 2, 3}); got != 6 {
		t.Errorf("UnboundedSumSlice = %d", got)
	}
	n2 := struct {
		value uint64
		next  unsafe.Pointer
	}{value: 2}
	n1 := struct {
		value uint64
		next  unsafe.Pointer
	}{value: 1, next: unsafe.Pointer(&n2)}
	if got := UnboundedRecursion(unsafe.Pointer(&n1)); got != 3 {
		t.Errorf("UnboundedRecursion = %d", got)
	}
	if !UnboundedMutualRecursion(10) || UnboundedMutualRecursion(7) {
		t.Error("UnboundedMutualRecursion is wrong")
	}
	dst, src := make([]byte, 4), []byte("abcdef")
	UnboundedMemcpy(dst, src)
	if string(dst) != "abcd" {
		t.Errorf("UnboundedMemcpy wrote %q", dst)
	}
	UnboundedMemset(dst, 'z')
	if string(dst) != "zzzz" {
		t.Errorf("UnboundedMemset wrote %q", dst)
	}
	if UnboundedSyscall() == 0 {
		t.Error("UnboundedSyscall returned 0")
	}
	UnboundedSleep(1000)
	if got := UnboundedPageAllocator(10); got != 10 {
		t.Errorf("UnboundedPageAllocator = %d", got)
	}
	var v uint64
	UnboundedCasSpin(&v, 5)
	if got := UnboundedSpinUntil(&v); got != 5 {
		t.Errorf("UnboundedSpinUntil = %d", got)
	}
	if a, b := UnboundedFutexLock(), UnboundedFutexLock(); b != a+1 {
		t.Errorf("UnboundedFutexLock returned %d then %d", a, b)
	}
	if got := UnboundedCallsLoop(27); got != 2 {
		t.Errorf("UnboundedCallsLoop(27) = %d", got)
	}
	if got := UnboundedTailCallsLoop(26); got != 3 {
		t.Errorf("UnboundedTailCallsLoop(26) = %d", got)
	}
	if got := UnboundedNoreturnLoop(false); got != 1 {
		t.Errorf("UnboundedNoreturnLoop(false) = %d", got)
	}
	s := []byte("hello\x00")
	if got := UnboundedStrlen(&s[0]); got != 5 {
		t.Errorf("UnboundedStrlen = %d", got)
	}
	src4k, dst4k := make([]byte, 4096), make([]byte, 4096)
	src4k[4095] = 9
	MaybeFixedCopy(unsafe.Pointer(&dst4k[0]), unsafe.Pointer(&src4k[0]))
	if dst4k[4095] != 9 {
		t.Error("MaybeFixedCopy did not copy")
	}
}

// Each case of a jump table runs on the path that zigo chose.
func TestSwitches(t *testing.T) {
	requireZig(t)
	triple := func(a uint64) uint64 { return (a*2 + 1) * 3 }
	const a = 1000
	want := []uint64{a + 3, a * 5, a ^ 0x55, a >> 3, ^uint64(a), triple(a), a | 77, 6, 0, 0}
	for x, want := range want {
		if got := BoundedSwitch(uint32(x), a); got != want {
			t.Errorf("BoundedSwitch(%d, %d) = %d, want %d", x, a, got, want)
		}
		if x == 5 {
			want = a - 9
		} else if x == 7 {
			continue // It loops.
		}
		if got := UnboundedSwitchCase(uint32(x), a); got != want {
			t.Errorf("UnboundedSwitchCase(%d, %d) = %d, want %d", x, a, got, want)
		}
	}
	if got := BoundedSwitch(1<<31+1, a); got != 0 {
		t.Errorf("BoundedSwitch of a large value = %d", got)
	}
	p := uint64(a)
	if got := BoundedNestedSwitch(2, 11, &p); got != a*7 || p != a*7 {
		t.Errorf("BoundedNestedSwitch returned %d, and left %d", got, p)
	}
	if got := BoundedNestedSwitch(2, 16, &p); got != 1 {
		t.Errorf("BoundedNestedSwitch's inner default returned %d", got)
	}
	if got := BoundedNestedSwitch(6, 0, &p); got != 2 {
		t.Errorf("BoundedNestedSwitch's default returned %d", got)
	}
	if got := UnboundedInterpreter([]byte{0, 1, 9, 6, 0}); got != 20 {
		t.Errorf("UnboundedInterpreter returned %d", got)
	}
	program := []byte{0, 1, 99, 4, 5}
	if got := UnboundedStateMachine(&program[0]); got != 11 {
		t.Errorf("UnboundedStateMachine returned %d", got)
	}
}
