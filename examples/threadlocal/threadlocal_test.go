package threadlocal

import (
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

func requireZig(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

// Threadlocal values start fresh on every call.
func TestFreshPerCall(t *testing.T) {
	requireZig(t)
	for range 3 {
		if got := Bump(); got != 1 {
			t.Fatalf("Bump() = %d, want 1", got)
		}
		if got := ReadAndChange(); got != 7 {
			t.Fatalf("ReadAndChange() = %d, want the initial 7", got)
		}
	}
}

func TestAllocatorFromManyGoroutines(t *testing.T) {
	requireZig(t)
	want := Allocate(500)
	var wg sync.WaitGroup
	errs := make(chan uint64, 16)
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if got := Allocate(500); got != want {
					errs <- got
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for got := range errs {
		t.Fatalf("Allocate(500) = %d on another goroutine, want %d", got, want)
	}
}

// A panic must restore the thread pointer and signal mask: afterwards the
// goroutine keeps working, and signals such as the scheduler's preemption
// still arrive.
func TestPanicRestoresThread(t *testing.T) {
	requireZig(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for i := range 3 {
		func() {
			defer func() {
				var p *Panic
				err, ok := recover().(error)
				if !ok || !errors.As(err, &p) || p.Message != "threadlocal panic 42" {
					t.Fatalf("recovered %v, want the Zig panic", err)
				}
			}()
			PanicWithThreadlocal(42)
		}()
		if got := Bump(); got != 1 {
			t.Fatalf("after panic %d: Bump() = %d", i, got)
		}
	}
	// A spinning goroutine on this thread can only be preempted by a signal.
	done := make(chan struct{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-done:
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("signals stayed blocked after a Zig panic")
		}
	}
}
