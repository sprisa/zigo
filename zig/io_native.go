//go:build (linux || darwin) && (amd64 || arm64) && !zigo_no_io

package zig

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// Functions that have a std.Io can wait. To do that, Zig code pauses: it
// returns to Go with a request, and continues when Go has a reply. Meanwhile,
// it keeps its stack, but not a thread, so other goroutines can use that. It
// can continue on another one.
//
// Zig's half of this is in zigo/io.zig, which has comments for the structs
// and constants here. They must match it.

type ioTask struct {
	sp                           uintptr
	cancel                       uint32
	active, protection, watching uint32
}

const (
	cancelNone      = 0
	cancelRequested = 1
)

type ioRequest struct {
	op, cancelable uint32
	address        uintptr
	nanoseconds    int64
	value          uint32
}

const (
	ioWatch = 0
	ioSleep = 1
	ioWait  = 2
	ioWake  = 3
)

const (
	ioDone     = 0
	ioCanceled = 1
	ioTimeout  = 2
)

// ccallIO is ccall for functions that can pause. status is 1 if it panicked,
// or ioPaused if it paused. In that case, r is the address of its request.
func ccallIO(fn, a0, a1, a2, a3, a4, a5, stack uintptr) (r, status uintptr)

// cresume continues what paused on the given stack, and returns what ccallIO
// does. Its frame must be the same as ccallIO's, so that zigResume can return
// from either.
func cresume(reply, _, _, _, _, _, _, stack uintptr) (r, status uintptr)

// startInSyscall and resumeInSyscall are like callInSyscall.
//
//go:nosplit
func startInSyscall(fn, a0, a1, a2, a3, a4, a5, top uintptr) (r, status uintptr) {
	entersyscall()
	r, status = ccallIO(fn, a0, a1, a2, a3, a4, a5, top)
	exitsyscall()
	return r, status
}

//go:nosplit
func resumeInSyscall(reply, top uintptr) (r, status uintptr) {
	entersyscall()
	r, status = cresume(reply, 0, 0, 0, 0, 0, 0, top)
	exitsyscall()
	return r, status
}

// CallIO calls a function that has a std.Io, with up to 6 arguments. When ctx
// ends, what Zig waits for is canceled.
func (l *Library) CallIO(ctx context.Context, fn uintptr, args ...uintptr) uintptr {
	base := l.load()
	var a [6]uintptr
	copy(a[:], args)
	s := l.stacks.get()
	c := ioCall{ctx: ctx, task: (*ioTask)(unsafe.Pointer(&s.panicInfo()[ioTaskAt]))}
	*c.task = ioTask{active: 1}
	thread := l.ioThread(s)
	r, status := thread.start(base+fn, &a, s.top)
	for status == ioPaused {
		// It is on Zig's stack, which is not in Go's memory.
		r, status = thread.resume(c.serve(*(**ioRequest)(unsafe.Pointer(&r))), s.top)
	}
	c.end()
	if status != 0 {
		p := l.image.decodePanic(s.panicInfo(), base)
		l.stacks.put(s)
		panic(p)
	}
	l.stacks.put(s)
	return r
}

type ioCall struct {
	ctx  context.Context
	task *ioTask
	// stop stops watching ctx, if it is not nil. If that has already started
	// to change the task, it closes watched after that.
	stop    func() bool
	watched chan struct{}
}

// end makes the task's memory safe for another call to use.
func (c *ioCall) end() {
	if c.stop != nil && !c.stop() {
		<-c.watched
	}
	c.task.active = 0
}

// serve does what Zig asked for, and returns the reply.
func (c *ioCall) serve(r *ioRequest) uintptr {
	var canceled <-chan struct{}
	if r.cancelable != 0 {
		canceled = c.ctx.Done()
		select {
		case <-canceled:
			return ioCanceled
		default:
		}
	}
	switch r.op {
	case ioWatch:
		if canceled != nil {
			watched := make(chan struct{})
			c.watched = watched
			task := c.task
			c.stop = context.AfterFunc(c.ctx, func() {
				atomic.CompareAndSwapUint32(&task.cancel, cancelNone, cancelRequested)
				close(watched)
			})
		}
	case ioSleep:
		return wait(nil, canceled, r.nanoseconds)
	case ioWait:
		return futexWait(r, canceled)
	case ioWake:
		futexWake(r.address, r.value)
	}
	return ioDone
}

// wait waits for woken, canceled, or a number of nanoseconds that is not
// negative.
func wait(woken, canceled <-chan struct{}, nanoseconds int64) uintptr {
	var timeout <-chan time.Time
	if nanoseconds >= 0 {
		timer := time.NewTimer(time.Duration(nanoseconds))
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-woken:
		return ioDone
	case <-canceled:
		return ioCanceled
	case <-timeout:
		return ioTimeout
	}
}

// Those that wait for an address are in the list of its bucket. Each library
// has its own copy of this, so it only wakes its own.
var futexes [256]futexBucket

type futexBucket struct {
	mu          sync.Mutex
	first, last *waiter
	_           [32]byte // For separate cache lines.
}

type waiter struct {
	address        uintptr
	previous, next *waiter
	waiting        bool // Whether it is in a list. The bucket's mu protects it.
	woken          chan struct{}
}

var waiters = sync.Pool{New: func() any { return &waiter{woken: make(chan struct{}, 1)} }}

func bucketFor(address uintptr) *futexBucket {
	return &futexes[uint64(address)*0x9e3779b97f4a7c15>>56]
}

func futexWait(r *ioRequest, canceled <-chan struct{}) uintptr {
	address := r.address
	b := bucketFor(address)
	b.mu.Lock()
	// Zig changes it before it wakes it, so this cannot miss that.
	if atomic.LoadUint32(*(**uint32)(unsafe.Pointer(&address))) != r.value {
		b.mu.Unlock()
		return ioDone
	}
	w := waiters.Get().(*waiter)
	w.address = address
	b.add(w)
	b.mu.Unlock()
	reply := wait(w.woken, canceled, r.nanoseconds)
	if reply != ioDone {
		b.mu.Lock()
		waiting := w.waiting
		if waiting {
			b.remove(w)
		}
		b.mu.Unlock()
		if !waiting {
			// Something woke it first, instead of something else that could
			// have needed it.
			<-w.woken
			reply = ioDone
		}
	}
	waiters.Put(w)
	return reply
}

// futexWake wakes up to n of those that wait for address, in order.
func futexWake(address uintptr, n uint32) {
	b := bucketFor(address)
	b.mu.Lock()
	b.wake(address, n)
	b.mu.Unlock()
}

func (b *futexBucket) wake(address uintptr, n uint32) {
	for w := b.first; w != nil && n > 0; {
		next := w.next
		if w.address == address {
			b.remove(w)
			w.woken <- struct{}{} // It has room for one.
			n--
		}
		w = next
	}
}

func (b *futexBucket) add(w *waiter) {
	w.waiting, w.previous = true, b.last
	if b.last != nil {
		b.last.next = w
	} else {
		b.first = w
	}
	b.last = w
}

func (b *futexBucket) remove(w *waiter) {
	if w.previous != nil {
		w.previous.next = w.next
	} else {
		b.first = w.next
	}
	if w.next != nil {
		w.next.previous = w.previous
	} else {
		b.last = w.previous
	}
	w.waiting, w.previous, w.next = false, nil, nil
}
