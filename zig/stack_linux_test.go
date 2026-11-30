//go:build linux && (amd64 || arm64)

package zig

import (
	"runtime"
	"sync"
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

func BenchmarkStackPoolParallel(b *testing.B) {
	var p stackPool
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			p.put(p.get())
		}
	})
}
