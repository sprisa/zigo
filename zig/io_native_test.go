//go:build (linux || darwin) && (amd64 || arm64) && !zigo_no_io

package zig

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// What is woken just after it is canceled, or after its time is up, must
// say that it was woken. Otherwise, nothing else gets that wakeup.
func TestWokenWhileCanceled(t *testing.T) {
	for name, nanoseconds := range map[string]int64{"canceled": -1, "timeout": int64(time.Millisecond)} {
		value := new(uint32)
		address := uintptr(unsafe.Pointer(value))
		b := bucketFor(address)
		canceled := make(chan struct{})
		reply := make(chan uintptr)
		go func() {
			reply <- futexWait(&ioRequest{address: address, nanoseconds: nanoseconds}, canceled)
		}()
		for start := time.Now(); ; runtime.Gosched() {
			b.mu.Lock()
			if b.first != nil {
				break
			}
			b.mu.Unlock()
			if time.Since(start) > 10*time.Second {
				t.Fatalf("%s: it does not wait", name)
			}
		}
		// It stops waiting, but cannot leave the list until this unlocks it.
		if nanoseconds < 0 {
			close(canceled)
		}
		time.Sleep(50 * time.Millisecond)
		b.wake(address, 1)
		b.mu.Unlock()
		if r := <-reply; r != ioDone {
			t.Errorf("%s: the reply is %d, but it was woken", name, r)
		}
		runtime.KeepAlive(value)
	}
}

// When a call ends, another can use its task's memory. So what watches its
// context must have finished with it.
func TestEndWaitsForWatching(t *testing.T) {
	// With one, the goroutine that changes the task only starts when this one
	// waits.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for range 20 {
		ctx, cancel := context.WithCancel(context.Background())
		c := ioCall{ctx: ctx, task: &ioTask{active: 1}}
		if r := c.serve(&ioRequest{op: ioWatch, cancelable: 1}); r != ioDone {
			t.Fatalf("the reply is %d", r)
		}
		cancel()
		c.end()
		if atomic.LoadUint32(&c.task.cancel) != cancelRequested {
			t.Fatal("it can still change the task after the call ends")
		}
	}
}
