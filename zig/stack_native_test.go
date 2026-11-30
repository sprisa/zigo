//go:build (linux || darwin) && (amd64 || arm64)

package zig

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

// Zig and libc code finds the end of its stack's slot by rounding the stack
// pointer up, so slots must be aligned and the accessible part must fit.
func TestStackLayout(t *testing.T) {
	ids := map[uint32]bool{}
	for range 8 {
		s := newStack()
		start := uintptr(unsafe.Pointer(&s.mem[0]))
		if start%slotSize != 0 || len(s.mem) != slotSize {
			t.Fatalf("slot at %#x of %d bytes is not an aligned %d byte slot", start, len(s.mem), slotSize)
		}
		if s.top%16 != 0 || s.end != start+slotSize-libcReserve || s.top != s.end-threadLocalsReserve {
			t.Fatalf("top %#x and end %#x do not match the layout of the slot at %#x", s.top, s.end, start)
		}
		// Regression test: IDs once started at 1, so C's raise would have
		// signaled another process's thread. Linux assigns IDs up to 1<<22,
		// and musl's mutexes keep them in 30 bits.
		if s.id <= 1<<22 || s.id >= 1<<30 || ids[s.id] {
			t.Fatalf("bad stack ID %d", s.id)
		}
		ids[s.id] = true
		s.mem[slotSize-1] = 1
		s.mem[slotSize-usedSize] = 1
	}
}

// Regression test: every call once took its stack from one locked list, so
// calls on different cores contended and passed cold stacks around. A call
// took 18 ns on one core, but 116 ns with calls on eight.
func TestStackPoolIsLocal(t *testing.T) {
	var p stackPool
	s := p.get()
	procPin() // Stay on one P.
	p.put(s)
	again := p.get()
	p.put(again)
	shared := len(p.free)
	procUnpin()
	if again != s || shared != 0 {
		t.Errorf("got stack %p back for %p, with %d on the shared list; want the P's own", again, s, shared)
	}
}

// No stack may be in use twice at once.
func TestStackPoolConcurrent(t *testing.T) {
	var p stackPool
	var mu sync.Mutex
	inUse := map[*stack]bool{}
	var wg sync.WaitGroup
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range 500 {
				s := p.get()
				mu.Lock()
				if inUse[s] {
					t.Error("a stack is in use twice")
				}
				inUse[s] = true
				mu.Unlock()
				if i%16 == 0 {
					runtime.Gosched()
				}
				mu.Lock()
				delete(inUse, s)
				mu.Unlock()
				p.put(s)
			}
		})
	}
	wg.Wait()
}

// Pools share the Ps' spare stacks, but must not use each other's: each can
// have set them up for a different libc.
func TestStackPoolsAreSeparate(t *testing.T) {
	var pools [3]stackPool
	var made [3]atomic.Int32
	for i := range pools {
		pools[i].setup = func(*stack) { made[i].Add(1) }
	}
	var wg sync.WaitGroup
	for range 2 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range 5000 {
				p := &pools[i%3]
				s := p.get()
				if s.pool != p {
					t.Errorf("a pool got another's stack")
					return
				}
				if i%10 == 0 {
					runtime.Gosched()
				}
				p.put(s)
			}
		})
	}
	wg.Wait()
	// None are lost: each is spare, or on its pool's list.
	for i := range pools {
		n := len(pools[i].free)
		for pid := range spares {
			procPin()
			if s := spares[pid].take(&pools[i]); s != nil {
				n++
			}
			procUnpin()
		}
		if int(made[i].Load()) != n {
			t.Errorf("pool %d made %d stacks, and has %d", i, made[i].Load(), n)
		}
	}
}

// The same without a lock, which could hide mistakes in how stacks pass
// between threads. Each user writes to its stack, as a call does, and checks
// that nobody else has.
func TestStackPoolStress(t *testing.T) {
	var p stackPool
	stop := make(chan struct{})
	var load, work sync.WaitGroup
	load.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC() // It also stops and moves goroutines.
			}
		}
	})
	for g := range uint64(4 * runtime.GOMAXPROCS(0)) {
		work.Go(func() {
			for i := range 20_000 {
				s := p.get()
				owner := (*atomic.Uint64)(unsafe.Pointer(&s.bytes(s.top-1024, 8)[0]))
				data := unsafe.Slice((*uint64)(unsafe.Pointer(&s.bytes(s.top-512, 256)[0])), 32)
				if !owner.CompareAndSwap(0, g+1) {
					t.Error("a stack is in use twice")
					return
				}
				for j := range data {
					data[j] = g
				}
				if i%64 == 0 {
					runtime.Gosched()
				}
				for _, d := range data {
					if d != g {
						t.Errorf("goroutine %d's stack has goroutine %d's data", g, d)
						return
					}
				}
				owner.Store(0)
				p.put(s)
			}
		})
	}
	work.Wait()
	close(stop)
	load.Wait()
}

func BenchmarkStackPoolParallel(b *testing.B) {
	var p stackPool
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			p.put(p.get())
		}
	})
}

// Regression test: the guard was not whole pages when they were larger than
// 4 KiB, as on Apple silicon and some Linux kernels, so the first call failed.
func TestGuardSize(t *testing.T) {
	for _, page := range []int{4 << 10, 16 << 10, 64 << 10} {
		guard := guardSize(page)
		if guard%page != 0 || guard < page || guard > slotSize-usedSize {
			t.Errorf("with %d-byte pages, the guard is %d bytes of %d", page, guard, slotSize-usedSize)
		}
	}
}
