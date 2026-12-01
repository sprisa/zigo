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
			reply <- futexWait(&ioRequest{address: address, nanoseconds: nanoseconds}, canceled, nil)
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

// Awaiting what has ended does not use up a cancelation, or cancel it.
func TestAwaitEnded(t *testing.T) {
	done, canceled := make(chan struct{}), make(chan struct{})
	close(done)
	close(canceled)
	tasks := &ioTasks{dropped: make(chan struct{})}
	for _, how := range []uint32{ioJoin, ioJoinCancel, ioJoinCanceled} {
		for range 20 {
			wasCanceled, dropped := tasks.await(&ioRequest{value: how}, done, canceled, func() {
				t.Errorf("value %d: it was canceled after it ended", how)
			})
			if wasCanceled || dropped {
				t.Errorf("value %d: await returned %v, %v", how, wasCanceled, dropped)
			}
		}
	}
}

// Where Zig's values are must have the alignment that they need, and fit.
func TestChildMemory(t *testing.T) {
	var from [100]byte
	for i := range from {
		from[i] = byte(i)
	}
	for _, contextAlign := range []uintptr{1, 8, 16, 64, 4096} {
		for _, resultAlign := range []uintptr{1, 8, 16, 64, 4096} {
			for _, n := range []uintptr{0, 1, 7, 24, 100} {
				r := &ioRequest{
					context: ioBytes{uintptr(unsafe.Pointer(&from)), n, contextAlign},
					result:  ioBytes{0, 9, resultAlign},
				}
				child := newIOChild(r, nil)
				start, size := uintptr(unsafe.Pointer(&child.memory[0])), uintptr(8*len(child.memory))
				context, result := uintptr(child.context), uintptr(child.result)
				if context%contextAlign != 0 || result%resultAlign != 0 {
					t.Fatalf("%+v: the context is at %#x, and the result at %#x", r, context, result)
				}
				if context < start || result < context+n || result+9 > start+size {
					t.Fatalf("%+v: the context is at %#x, and the result at %#x, in %d bytes at %#x", r, context, result, size, start)
				}
				if got := unsafe.Slice((*byte)(child.context), n); string(got) != string(from[:n]) {
					t.Fatalf("%+v: the context is %v", r, got)
				}
			}
		}
	}
	runtime.KeepAlive(&from)
}

// A task can be canceled before it starts, and after it ends, when something
// else can have its memory.
func TestCancelChild(t *testing.T) {
	newChild := func() *ioChild { return &ioChild{canceled: make(chan struct{})} }
	var task ioTask
	child := newChild()
	child.cancel()
	child.cancel()
	child.started(&task)
	if task.cancel != cancelRequested {
		t.Error("a task that was canceled before it started is not canceled")
	}
	task = ioTask{}
	child = newChild()
	child.started(&task)
	child.ended()
	child.cancel()
	if task.cancel != cancelNone {
		t.Error("canceling a task that has ended changes its memory")
	}
}

// Only the first panic counts, whether it is the root's or another task's.
func TestFirstPanic(t *testing.T) {
	first, second := &Panic{Message: "first"}, &Panic{Message: "second"}
	tasks := &ioTasks{dropped: make(chan struct{})}
	tasks.drop(first)
	tasks.drop(second)
	if p := tasks.end(second); p != first {
		t.Errorf("after a task panicked, the panic is %v", p)
	}
	tasks = &ioTasks{dropped: make(chan struct{})}
	if p := tasks.end(first); p != first {
		t.Errorf("after the root panicked, the panic is %v", p)
	}
	tasks = &ioTasks{dropped: make(chan struct{})}
	release := make(chan struct{})
	tasks.running.Go(func() {
		<-tasks.dropped // So the root has panicked.
		tasks.mu.Lock()
		tasks.drop(second)
		tasks.mu.Unlock()
		close(release)
	})
	if p := tasks.end(first); p != first {
		t.Errorf("after the root and then a task panicked, the panic is %v", p)
	}
	<-release
}
