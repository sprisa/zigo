package io

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sprisa/zigo/examples/io/__zigo__"
)

const (
	ms = uint64(time.Millisecond)
	// long is for what must be canceled, or woken.
	long = uint64(1000 * time.Second)
)

func requireZig(t testing.TB) {
	t.Helper()
	if !zigoLib.Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

// canceledAfter returns a context that is canceled after a number of
// milliseconds.
func canceledAfter(t testing.TB, n time.Duration) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(n*time.Millisecond, cancel)
	return ctx
}

func ended() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// message returns what f panics with, or "".
func message(f func()) (message string) {
	defer func() {
		switch p := recover().(type) {
		case nil:
		case *Panic:
			message = p.Message
		default:
			panic(p)
		}
	}()
	f()
	return ""
}

func TestSleep(t *testing.T) {
	requireZig(t)
	start := time.Now()
	if err := Sleep(t.Context(), 20*ms); err != nil || time.Since(start) < 20*time.Millisecond {
		t.Errorf("Sleep returned %v after %v", err, time.Since(start))
	}
	// A context that cannot be canceled.
	if err := Sleep(context.Background(), ms); err != nil {
		t.Error(err)
	}
	if err := Sleep(canceledAfter(t, 5), long); err != context.Canceled {
		t.Errorf("a canceled Sleep returned %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	if err := Sleep(ctx, long); err != context.DeadlineExceeded {
		t.Errorf("a Sleep that took too long returned %v", err)
	}
	if !SleepInfallible(canceledAfter(t, 5), long) || SleepInfallible(t.Context(), 1) {
		t.Error("SleepInfallible is wrong")
	}
}

// If the context has already ended, what can say that it was canceled is not
// called. Others are, but are canceled as soon as they can be.
func TestEnded(t *testing.T) {
	requireZig(t)
	defer SetClosed(t.Context(), false)
	if err := Push(ended(), 1); err != context.Canceled {
		t.Errorf("Push returned %v", err)
	}
	SetClosed(ended(), true)
	if _, ok, err := Pop(t.Context()); ok || err != nil {
		t.Errorf("Pop returned %v, %v after SetClosed, or Push pushed", ok, err)
	}
	if !SleepInfallible(ended(), long) {
		t.Error("SleepInfallible was not canceled")
	}
	// Even if there is nothing to wait for.
	for range 100 {
		if !SleepInfallible(ended(), 0) {
			t.Fatal("SleepInfallible was not canceled")
		}
	}
	if n, err := CountPrimes(ended(), math.MaxUint32); n != 0 || err != context.Canceled {
		t.Errorf("CountPrimes = %d, %v", n, err)
	}
}

// error.Canceled becomes the context's error only if the context ended, and
// nothing else does.
func TestCanceledErrors(t *testing.T) {
	requireZig(t)
	if err := AnyError(t.Context(), true); err != Error("Canceled") || errors.Is(err, context.Canceled) {
		t.Errorf("AnyError returned %v", err)
	}
	if err := AnyError(t.Context(), false); err != Error("Other") {
		t.Errorf("AnyError returned %v", err)
	}
	SetClosed(t.Context(), true)
	defer SetClosed(t.Context(), false)
	if err := Push(t.Context(), 1); err != ErrClosed {
		t.Errorf("Push returned %v", err)
	}
	// It takes longer than the context lasts, but nothing in it is canceled.
	ctx := canceledAfter(t, 1)
	person := Person{Name: "A"}
	for ctx.Err() == nil {
		if n := CancelProtected(ctx, 5*ms); n != 0 {
			t.Errorf("check %d failed", n)
		}
	}
	if _, err := Rename(t.Context(), "B", &person, 0); err != ErrNoAge || person.Name != "B A" {
		t.Errorf("Rename returned %v, and made the name %q", err, person.Name)
	}
}

// checkCancel finds out about a context that ends later, without waiting.
func TestCheckCancel(t *testing.T) {
	requireZig(t)
	if n, err := CountPrimes(t.Context(), 1000); n != 168 || err != nil {
		t.Errorf("CountPrimes = %d, %v", n, err)
	}
	for range 10 {
		if n, err := CountPrimes(canceledAfter(t, 2), math.MaxUint32); n != 0 || err != context.Canceled {
			t.Errorf("CountPrimes = %d, %v", n, err)
		}
	}
	// The calls after ones that are canceled must not be.
	for range 1000 {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- CheckCancel(ctx, 100) }()
		cancel()
		if err := <-done; err != nil && err != context.Canceled {
			t.Fatal(err)
		}
		if err := CheckCancel(t.Context(), 3); err != nil {
			t.Fatalf("a call after a canceled one returned %v", err)
		}
	}
}

// A context that ends after its call must not cancel another call, which can
// have the same stack.
func TestCanceledAfterCall(t *testing.T) {
	requireZig(t)
	for range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		if err := CheckCancel(ctx, 1); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(time.Millisecond, cancel)
		if n, err := CountPrimes(t.Context(), 200_000); n != 17984 || err != nil {
			t.Fatalf("CountPrimes = %d, %v, after another call's context ended", n, err)
		}
		if ctx.Err() == nil {
			t.Log("the other context did not end in time")
		}
		cancel()
	}
}

func TestCancelation(t *testing.T) {
	requireZig(t)
	// With one processor, async runs functions before it returns. Otherwise,
	// it can start tasks.
	for _, processors := range []int{1, runtime.NumCPU()} {
		old := runtime.GOMAXPROCS(processors)
		for name, f := range map[string]func(context.Context) uint32{
			"CancelOnce":      CancelOnce,
			"CancelProtected": func(ctx context.Context) uint32 { return CancelProtected(ctx, 20*ms) },
			"CancelGroup":     CancelGroup,
			"CancelAsync":     CancelAsync,
		} {
			for _, ctx := range []context.Context{canceledAfter(t, 2), ended()} {
				if n := f(ctx); n != 0 {
					t.Errorf("%s, with %d processors: check %d failed", name, processors, n)
				}
			}
		}
		if n := TaskProtection(t.Context()); n != 0 {
			t.Errorf("TaskProtection, with %d processors: check %d failed", processors, n)
		}
		runtime.GOMAXPROCS(old)
	}
	for range 20 {
		SwapCleanUpStep(CleanUpStepNone)
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error)
		go func() { result <- CleanUp(ctx, ms) }()
		// If it ended before this, the call would not be made.
		for CleanUpStepNow() == CleanUpStepNone {
			runtime.Gosched()
		}
		cancel()
		if err, step := <-result, CleanUpStepNow(); err != context.Canceled || step != CleanUpStepDone {
			t.Errorf("CleanUp returned %v, after step %d", err, step)
		}
	}
	if got := message(func() { RecancelAnyway(t.Context()) }); got != "recancel was called without error.Canceled" {
		t.Errorf("RecancelAnyway panicked with %q", got)
	}
}

func TestAsync(t *testing.T) {
	requireZig(t)
	if n, err := SumOfSquares(t.Context(), 10); n != 385 || err != nil {
		t.Errorf("SumOfSquares = %d, %v", n, err)
	}
	if n, err := Concurrent(t.Context()); n != 9 || err != nil {
		t.Errorf("Concurrent = %d, %v", n, err)
	}
	if err := GroupConcurrent(t.Context()); err != nil {
		t.Errorf("GroupConcurrent returned %v", err)
	}
}

func TestQueue(t *testing.T) {
	requireZig(t)
	defer SetClosed(t.Context(), false)
	const poppers, pushers, each = 16, 8, 100
	for round := range 20 {
		SetClosed(t.Context(), false)
		ctx, cancel := context.WithCancel(t.Context())
		var sum, canceled atomic.Uint64
		var popping, pushing sync.WaitGroup
		for i := range poppers {
			popping.Go(func() {
				c := t.Context()
				if i%2 == 0 {
					c = ctx
				}
				for {
					item, ok, err := Pop(c)
					if err == context.Canceled && c == ctx {
						canceled.Add(1)
						return
					} else if err != nil {
						t.Error(err)
						return
					} else if !ok {
						return
					}
					sum.Add(item)
				}
			})
		}
		for range pushers {
			pushing.Go(func() {
				for i := range uint64(each) {
					for {
						err := Push(t.Context(), i+1)
						if err == nil {
							break
						} else if err != ErrFull {
							t.Error(err)
							return
						}
						runtime.Gosched()
					}
				}
			})
		}
		// While there are items, so some are woken and canceled at once.
		if round%2 == 0 {
			runtime.Gosched()
		}
		cancel()
		pushing.Wait()
		for canceled.Load() != poppers/2 {
			time.Sleep(time.Millisecond)
		}
		SetClosed(t.Context(), true)
		popping.Wait()
		if want := uint64(pushers * each * (each + 1) / 2); sum.Load() != want {
			t.Fatalf("round %d: the items' sum is %d, want %d", round, sum.Load(), want)
		}
	}
}

func TestMutex(t *testing.T) {
	requireZig(t)
	start, err := AddMany(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var added atomic.Uint64
	for i := range 64 {
		wg.Go(func() {
			ctx := t.Context()
			if i%4 == 0 {
				// Those that stop waiting for the lock must not keep others
				// from getting it.
				ctx = canceledAfter(t, time.Duration(i%3))
				for ctx.Err() == nil {
					if _, err := AddMany(ctx, 1, 50); err == nil {
						added.Add(1)
					}
				}
				return
			}
			if _, err := AddMany(ctx, 1000, 50); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	end, err := AddMany(t.Context(), 0, 0)
	if want := start + 48*1000 + added.Load(); err != nil || end != want {
		t.Errorf("the counter is %d, %v, want %d", end, err, want)
	}
}

func TestEvent(t *testing.T) {
	requireZig(t)
	for _, clock := range []Clock{ClockReal, ClockAwake, ClockBoot} {
		for _, deadline := range []bool{false, true} {
			ResetEvent()
			start := time.Now()
			if err := WaitForEvent(t.Context(), 10*ms, clock, deadline); err != ErrTimeout || time.Since(start) < 9*time.Millisecond {
				t.Errorf("clock %v: WaitForEvent returned %v after %v", clock, err, time.Since(start))
			}
			if err := WaitForEvent(canceledAfter(t, 2), long, clock, deadline); err != context.Canceled {
				t.Errorf("clock %v: a canceled WaitForEvent returned %v", clock, err)
			}
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() {
					if err := WaitForEvent(t.Context(), long, clock, deadline); err != nil {
						t.Errorf("clock %v: WaitForEvent returned %v", clock, err)
					}
				})
			}
			time.Sleep(2 * time.Millisecond)
			SetEvent(t.Context())
			wg.Wait()
		}
	}
	ResetEvent()
}

func TestClocks(t *testing.T) {
	requireZig(t)
	if now := Now(t.Context()); time.Since(time.Unix(0, now)).Abs() > 10*time.Second {
		t.Errorf("Now is %v", time.Unix(0, now))
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, clock := range []Clock{ClockReal, ClockAwake, ClockBoot} {
		for _, deadline := range []bool{false, true} {
			for _, n := range []uint64{0, 5 * ms, 1100 * ms} { // Longer than a wait without looking at other clocks.
				wg.Go(func() {
					took, err := SleepOn(t.Context(), n, clock, deadline)
					// The time can be set, or clocks can run at different speeds.
					if err != nil || took < n-n/50 || took > n+uint64(5*time.Second) {
						t.Errorf("clock %v: sleeping for %v took %v, %v", clock, time.Duration(n), time.Duration(took), err)
					}
				})
			}
		}
		start := time.Now()
		if err := SleepUntilPast(t.Context(), clock); err != nil || time.Since(start) > 5*time.Second {
			t.Errorf("clock %v: waiting until the past returned %v after %v", clock, err, time.Since(start))
		}
	}
	// It waits for the process to use that much time, and nothing else does.
	if _, err := SleepOn(canceledAfter(t, 5), long, ClockCpuProcess, true); err != context.Canceled {
		t.Errorf("sleeping for the process's time returned %v", err)
	}
	if !ThreadTimeIsUnavailable(t.Context()) {
		t.Error("the thread's time is available")
	}
}

// Nothing that zigo does not support looks like something else, such as a
// file that does not exist.
func TestUnsupported(t *testing.T) {
	requireZig(t)
	if got := message(func() {
		found, err := OpenFile(t.Context(), "io.zig")
		t.Errorf("OpenFile = %v, %v", found, err)
		if errors.Is(err, fs.ErrNotExist) {
			t.Error("it looks like there is no such file")
		}
	}); got != "zigo does not support std.Io's dirOpenFile" {
		t.Errorf("OpenFile panicked with %q", got)
	}
	if err := HardLink(t.Context()); err != ErrOperationUnsupported || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("HardLink returned %v", err)
	}
	if got := message(func() { RandomNumber(t.Context()) }); got != "zigo does not support std.Io's random" {
		t.Errorf("RandomNumber panicked with %q", got)
	}
}

// Pausing returns to Go's side of a call, which there is none of if the call
// has ended, or is another.
func TestKeptIo(t *testing.T) {
	requireZig(t)
	const want = "a std.Io was used outside the call that it was for"
	for range 10 {
		KeepIo(t.Context())
		for range 10 {
			if got := message(UseKeptIo); got != want {
				t.Fatalf("using an Io after its call panicked with %q", got)
			}
		}
		// After a panic, too.
		message(func() { PanicAfterSleep(t.Context(), 1) })
		if got := message(UseKeptIo); got != want {
			t.Fatalf("using an Io after its call panicked with %q", got)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- KeepIoAndSleep(ctx, long) }()
	time.Sleep(20 * time.Millisecond)
	for range 10 {
		if got := message(func() { UseKeptIoInstead(t.Context()) }); got != want {
			t.Errorf("using another call's Io panicked with %q", got)
		}
		if got := message(UseKeptIo); got != want {
			t.Errorf("using another call's Io without one panicked with %q", got)
		}
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Errorf("the other call returned %v", err)
	}
}

func TestPanics(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			for range 20 {
				func() {
					defer func() {
						p, _ := recover().(*Panic)
						if p == nil || p.Message != "after a sleep" || len(p.Frames) == 0 || !strings.HasSuffix(p.Frames[0].Function, "panicAfterSleep") {
							t.Errorf("recovered %v", p)
						}
					}()
					// Its context can end at the same time.
					ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i)*10*time.Microsecond)
					defer cancel()
					grow(i, func() { PanicAfterSleep(ctx, uint64(i)*10_000) })
				}()
			}
		})
	}
	wg.Wait()
}

// grow calls f with more of the goroutine's stack in use, which can move it.
func grow(depth int, f func()) {
	var space [512]byte
	if depth > 0 {
		grow(depth-1, f)
	} else {
		f()
	}
	runtime.KeepAlive(&space)
}

// Zig's registers and stack must be the same after it waits, whatever
// happened to the goroutine's stack and thread.
func TestPausing(t *testing.T) {
	requireZig(t)
	stop := make(chan struct{})
	var collector, wg sync.WaitGroup
	collector.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC() // It shrinks stacks too.
			}
		}
	})
	for i := range 32 {
		wg.Go(func() {
			for j := range 30 {
				grow(j*4%60, func() {
					if !KeepRegisters(t.Context(), 100, uint64(i*1000+j)) {
						t.Error("something changed")
					}
				})
				age := uint8(j)
				name := strings.Repeat("n", j)
				person := &Person{name, &age}
				names, err := Rename(t.Context(), "new", person, uint64(j)*1000)
				if want := "new " + name; err != nil || !slices.Equal(names, []string{name, want}) || person.Name != want || *person.Age != age {
					t.Errorf("Rename = %q, %v, and changed it to %v", names, err, person)
				}
				if sum, err := Many(t.Context(), 1, 2, 3, 4, 5, 6, 0.5); sum != 21.5 || err != nil {
					t.Errorf("Many = %v, %v", sum, err)
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	collector.Wait()
}

// Calls that wait do not each need a thread.
func TestThreads(t *testing.T) {
	requireZig(t)
	const calls = 1000
	before := pprof.Lookup("threadcreate").Count()
	ctx, cancel := context.WithCancel(t.Context())
	var started atomic.Int64
	var wg sync.WaitGroup
	for range calls {
		wg.Go(func() {
			started.Add(1)
			if err := Sleep(ctx, long); err != context.Canceled {
				t.Errorf("Sleep returned %v", err)
			}
		})
	}
	for started.Load() != calls {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	created := pprof.Lookup("threadcreate").Count() - before
	cancel()
	wg.Wait()
	if created > calls/4 {
		t.Errorf("%d calls that wait needed %d more threads", calls, created)
	}
}

func Benchmark(b *testing.B) {
	requireZig(b)
	background := context.Background()
	cancelable, cancel := context.WithCancel(background)
	defer cancel()
	b.Run("RegularCall", func(b *testing.B) {
		for b.Loop() {
			zigoLib.Call0(__zigo__.Fn_nothing)
		}
	})
	b.Run("CallWithIo", func(b *testing.B) {
		for b.Loop() {
			NothingWithIo(background)
		}
	})
	b.Run("CallWithIoThatChecksOnce", func(b *testing.B) {
		for b.Loop() {
			CheckCancel(cancelable, 1)
		}
	})
	b.Run("Pause", func(b *testing.B) { Wake(background, uint64(b.N)) })
	b.Run("CheckCancel", func(b *testing.B) { CheckCancel(cancelable, uint64(b.N)) })
	b.Run("Lock", func(b *testing.B) { AddMany(background, uint64(b.N), 0) })
	b.Run("LockContended", func(b *testing.B) {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { AddMany(background, uint64(b.N/8+1), 50) })
		}
		wg.Wait()
	})
}
