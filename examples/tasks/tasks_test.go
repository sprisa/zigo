package tasks

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const forgotten = "a function with a std.Io did not await or cancel all of its tasks"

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

// withProcessors runs f with each number of processors. With one, async runs
// every function before it returns.
func withProcessors(t *testing.T, f func(t *testing.T)) {
	requireZig(t)
	for _, n := range []int{1, 2, 4, runtime.NumCPU()} {
		t.Run(fmt.Sprintf("processors=%d", n), func(t *testing.T) {
			defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(n))
			f(t)
		})
	}
}

func TestTasks(t *testing.T) {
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
	for i := range 16 {
		wg.Go(func() {
			for j := range 10 {
				if ok, err := Parallel(t.Context(), 8, 1000); !ok || err != nil {
					t.Errorf("Parallel = %v, %v", ok, err)
				}
				if n, err := Fibonacci(t.Context(), 8); n != 21 || err != nil {
					t.Errorf("Fibonacci = %d, %v", n, err)
				}
				if ok, err := Big(t.Context(), uint64(i*100+j)); !ok || err != nil {
					t.Errorf("Big = %v, %v", ok, err)
				}
				if n := CancelGroup(canceledAfter(t, 1), 8); n != 0 {
					t.Errorf("CancelGroup: check %d failed", n)
				}
				if n := CancelFuture(canceledAfter(t, 1)); n != 0 {
					t.Errorf("CancelFuture: check %d failed", n)
				}
				if got := message(func() { TaskPanics(t.Context(), 4) }); got != "in a task" {
					t.Errorf("TaskPanics panicked with %q", got)
				}
				if got := message(func() { RootPanics(t.Context(), 4) }); got != "in the call" {
					t.Errorf("RootPanics panicked with %q", got)
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	collector.Wait()
	if n, err := ShareLock(t.Context(), 8, 10000); n != 80000 || err != nil {
		t.Errorf("ShareLock = %d, %v", n, err)
	}
}

// A panic has the stack of the task that it is from.
func TestPanicFrames(t *testing.T) {
	requireZig(t)
	defer func() {
		p, _ := recover().(*Panic)
		if p == nil || len(p.Frames) == 0 || !strings.HasSuffix(p.Frames[0].Function, ".panics") {
			t.Errorf("recovered %v", p)
		}
	}()
	TaskPanics(t.Context(), 1)
}

// If a task does not use up a cancelation, what awaits it still has it.
func TestCancelUnused(t *testing.T) {
	requireZig(t)
	for range 200 {
		ResetEvents()
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan uint32)
		go func() { result <- CancelUnused(ctx) }()
		WaitStarted(t.Context())
		cancel() // Whether or not it is awaiting the task yet.
		ReleaseTask(t.Context())
		if n := <-result; n != 0 {
			t.Fatalf("CancelUnused: check %d failed", n)
		}
	}
}

// lateContext is a context that takes a while to call functions after it
// ends, but can be seen to have ended.
type lateContext struct {
	context.Context
	done chan struct{}
}

func (c lateContext) Done() <-chan struct{} { return c.done }

func (c lateContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c lateContext) AfterFunc(f func()) (stop func() bool) {
	stopped := make(chan struct{})
	go func() {
		select {
		case <-c.done:
		case <-stopped:
			return
		}
		select {
		case <-time.After(10 * time.Second):
			f()
		case <-stopped:
		}
	}()
	return sync.OnceValue(func() bool {
		close(stopped)
		return true
	})
}

// The same, if the context's end is not known in any other way.
func TestCancelGivenBack(t *testing.T) {
	requireZig(t)
	for range 20 {
		ResetEvents()
		ctx := lateContext{context.Background(), make(chan struct{})}
		result := make(chan uint32)
		go func() {
			n, err := CancelGivenBack(ctx)
			if err != nil {
				t.Error(err)
			}
			result <- n
		}()
		WaitStarted(t.Context()) // It must not end before its first check.
		close(ctx.done)
		if n := <-result; n != 0 {
			t.Fatalf("CancelGivenBack: check %d failed", n)
		}
	}
}

// A call must not return, or panic, before all of its tasks have ended.
func TestWaitsForTasks(t *testing.T) {
	requireZig(t)
	for _, panics := range []bool{false, true} {
		got := message(func() { LeaveBusy(t.Context(), panics) })
		if !BusyEnded() {
			t.Errorf("if it panics is %v, it did not wait for its task", panics)
		}
		if want := map[bool]string{false: forgotten, true: "while it is busy"}[panics]; got != want {
			t.Errorf("if it panics is %v, it panicked with %q", panics, got)
		}
	}
}

// Tasks that are left must end before the call does, and it must say so.
func TestForgotten(t *testing.T) {
	requireZig(t)
	for name, f := range map[string]func(){
		"a group":                 func() { ForgetGroup(t.Context(), 4) },
		"a future":                func() { ForgetFuture(t.Context(), false) },
		"a future that has ended": func() { ForgetFuture(t.Context(), true) },
		"one that starts another": func() { ForgetOneThatStartsAnother(t.Context()) },
		"a group's memory":        func() { ReuseForgottenGroup(t.Context()) },
	} {
		for range 20 {
			done := make(chan string, 1)
			go func() { done <- message(f) }()
			select {
			case got := <-done:
				if got != forgotten {
					t.Errorf("forgetting %s panicked with %q", name, got)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("forgetting %s does not return", name)
			}
			if name == "a group's memory" && !ReusedGroupWaited() {
				t.Fatal("awaiting another group there did not wait for its task")
			}
		}
	}
}

func TestShareEmptyGroup(t *testing.T) {
	requireZig(t)
	for range 300 {
		if n, err := ShareEmptyGroup(t.Context(), 4); n != 4 || err != nil {
			t.Fatalf("ShareEmptyGroup = %d, %v", n, err)
		}
	}
}

// What is added to a group that was canceled is canceled too.
func TestAddToCanceledGroup(t *testing.T) {
	requireZig(t)
	for range 100 {
		done := make(chan uint32, 1)
		go func() {
			n, err := AddToCanceledGroup(t.Context(), 4)
			if err != nil {
				t.Error(err)
			}
			done <- n
		}()
		select {
		case n := <-done:
			if n != 4 {
				t.Fatalf("%d of 4 tasks that were added were canceled", n)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("canceling the group does not return")
		}
	}
}

// Futures and groups only work in their own call.
func TestKept(t *testing.T) {
	requireZig(t)
	const want = "a std.Io future or group was used outside the call that it was for"
	if got := message(func() { Keep(t.Context()) }); got != forgotten {
		t.Errorf("Keep panicked with %q", got)
	}
	for _, hasTasks := range []bool{false, true} {
		if got := message(func() { AwaitKeptFuture(t.Context(), hasTasks) }); got != want {
			t.Errorf("AwaitKeptFuture(%v) panicked with %q", hasTasks, got)
		}
		if got := message(func() { AwaitKeptGroup(t.Context(), hasTasks) }); got != want {
			t.Errorf("AwaitKeptGroup(%v) panicked with %q", hasTasks, got)
		}
		if got := message(func() { AddToKeptGroup(t.Context()) }); got != want {
			t.Errorf("AddToKeptGroup panicked with %q", got)
		}
	}
}

// The call and its tasks can all panic, but there must only be one panic in
// Go. TestFirstPanic, in the runtime, is for which one that is.
func TestAllPanic(t *testing.T) {
	requireZig(t)
	for range 10 {
		if got := message(func() { AllPanic(t.Context(), 4) }); got != "in the call, too" && got != "in a task, too" {
			t.Fatalf("AllPanic panicked with %q", got)
		}
	}
}

// A task that unlocks something after another panics must still wake what
// waits for it, which can be in another call.
func TestUnlockAfterPanic(t *testing.T) {
	requireZig(t)
	for range 5 {
		panicked, locked := make(chan string), make(chan struct{})
		go func() { panicked <- message(func() { PanicThenUnlock(t.Context()) }) }()
		for !LockIsHeld() {
			time.Sleep(time.Millisecond)
		}
		go func() {
			LockAndUnlock(t.Context())
			close(locked)
		}()
		time.Sleep(20 * time.Millisecond) // For it to wait for the lock.
		PanicNow()
		if got := <-panicked; got != "when told" {
			t.Errorf("PanicThenUnlock panicked with %q", got)
		}
		select {
		case <-locked:
		case <-time.After(10 * time.Second):
			t.Fatal("another call still waits for a lock that was unlocked")
		}
	}
}

// during calls f, and cancels its context once cleaning up has begun, and
// before it goes on.
func during(t *testing.T, f func(context.Context) error) error {
	ResetCleanup()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error)
	go func() { result <- f(ctx) }()
	WaitBegan(t.Context())
	cancel()
	GoOn(t.Context())
	return <-result
}

// A context that ends must not cancel the tasks of one that is protected,
// but it must be canceled afterwards.
func TestProtected(t *testing.T) {
	withProcessors(t, func(t *testing.T) {
		for range 5 {
			for _, n := range []uint32{1, 4, 20} {
				if err := CleanAfterCancel(canceledAfter(t, 1), n); err != context.Canceled {
					t.Fatalf("after it was canceled, with %d: %v", n, err)
				}
				if err := during(t, func(ctx context.Context) error { return CleanAfterError(ctx, n, false) }); err != ErrBroken {
					t.Fatalf("after an error, with %d: %v", n, err)
				}
				if err := during(t, func(ctx context.Context) error { return CleanAfterError(ctx, n, true) }); err != context.Canceled {
					t.Fatalf("after an error, and then a check, with %d: %v", n, err)
				}
				if err := during(t, func(ctx context.Context) error {
					if check, err := CleanInTask(ctx, n); check != 0 || err != nil {
						return fmt.Errorf("check %d failed, %v", check, err)
					}
					return nil
				}); err != nil {
					t.Fatalf("in a task, with %d: %v", n, err)
				}
			}
		}
	})
}

// Cancelation reaches tasks that wait and tasks that work, whether their
// caller awaits them, or is canceled and then cancels them.
func TestReachAll(t *testing.T) {
	withProcessors(t, func(t *testing.T) {
		for _, callerWorks := range []bool{false, true} {
			for i := range 20 {
				if n, err := ReachAll(canceledAfter(t, time.Duration(i%3)), 8, callerWorks); n != 0 || err != nil {
					t.Fatalf("if the caller works is %v, %d did not stop, %v", callerWorks, n, err)
				}
			}
		}
	})
}

// With the caller, as many async functions run as there are processors.
func TestAsyncLimit(t *testing.T) {
	withProcessors(t, func(t *testing.T) {
		for _, n := range []uint32{1, 4, 6} {
			want := min(n, uint32(runtime.GOMAXPROCS(0)))
			if got := PeakWorkers(t.Context(), n, want); got != want {
				t.Errorf("%d of %d async functions ran at once, want %d", got, n, want)
			}
		}
	})
}

// Tasks in system calls do not hold up others, or the garbage collector.
func TestBlocking(t *testing.T) {
	requireZig(t)
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	const blocked = 2000 // Milliseconds.
	took := make(chan uint64)
	go func() {
		n, err := BlockTasks(t.Context(), 12, blocked)
		if err != nil {
			t.Error(err)
		}
		took <- n
	}()
	time.Sleep(50 * time.Millisecond)
	var slowest time.Duration
	for range 10 {
		start := time.Now()
		runtime.GC()
		slowest = max(slowest, time.Since(start))
	}
	if n := time.Duration(<-took) * time.Microsecond; n > blocked*time.Millisecond/2 || slowest > blocked*time.Millisecond/2 {
		t.Errorf("other tasks took %v, and the slowest collection took %v", n, slowest)
	}
}

// A task's stack is the same size as a call's.
func TestDeep(t *testing.T) {
	requireZig(t)
	if _, err := DeepTask(t.Context(), 900<<10); err != nil {
		t.Error(err)
	}
}

func TestAllocator(t *testing.T) {
	requireZig(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 10 {
				if problem, err := AllocInTasks(t.Context(), 16, 2000); problem != 0 || err != nil {
					t.Errorf("AllocInTasks = %d, %v", problem, err)
				}
			}
		})
	}
	wg.Wait()
	// What tasks allocate lasts until Go has copied it.
	for range 50 {
		texts, err := TextFromTasks(t.Context(), 100)
		if err != nil || len(texts) != 100 {
			t.Fatalf("TextFromTasks = %q, %v", texts, err)
		}
		for i, text := range texts {
			if want := fmt.Sprintf("task %d %s", i, strings.Repeat("x", 50)); text != want {
				t.Fatalf("task %d's text is %q, want %q", i, text, want)
			}
		}
	}
	for range 20 {
		if got := message(func() { PanicWithMemory(t.Context(), 8) }); got != "with memory" {
			t.Fatalf("PanicWithMemory panicked with %q", got)
		}
	}
}

// Nothing is left running after any of the above, so this must be last.
func TestNoneLeft(t *testing.T) {
	requireZig(t)
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		buf := make([]byte, 1<<20)
		stacks := string(buf[:runtime.Stack(buf, true)])
		if !strings.Contains(stacks, "ioTasks") {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("tasks are still running:\n%s", stacks)
		}
	}
}

func Benchmark(b *testing.B) {
	requireZig(b)
	background := context.Background()
	cancelable, cancel := context.WithCancel(background)
	defer cancel()
	b.Run("Spawn", func(b *testing.B) { SpawnMany(background, uint64(b.N)) })
	b.Run("SpawnInGroup", func(b *testing.B) { GroupMany(background, uint64(b.N)) })
	b.Run("Goroutine", func(b *testing.B) {
		for b.Loop() {
			done := make(chan struct{})
			go close(done)
			<-done
		}
	})
	const work = 2_000_000
	b.Run("Work/OneAfterAnother", func(b *testing.B) {
		for b.Loop() {
			Sequential(8, work)
		}
	})
	b.Run("Work/Tasks", func(b *testing.B) {
		for b.Loop() {
			Parallel(background, 8, work)
		}
	})
	b.Run("Allocate/NoTasks", func(b *testing.B) { AllocAlone(uint64(b.N)) })
	for _, tasks := range []uint32{1, 4, 8} {
		b.Run(fmt.Sprintf("Allocate/Tasks=%d", tasks), func(b *testing.B) { AllocShared(background, tasks, uint64(b.N)) })
		b.Run(fmt.Sprintf("CheckCancel/Tasks=%d", tasks), func(b *testing.B) { CheckInTasks(cancelable, tasks, uint64(b.N)) })
	}
}
