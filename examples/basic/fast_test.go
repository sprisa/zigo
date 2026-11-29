package basic

import (
	"runtime"
	"sync"
	"testing"
)

func TestFastCall(t *testing.T) {
	requireZig(t)
	if got := AddFast(40, 2); got != 42 {
		t.Fatalf("AddFast(40, 2) = %d", got)
	}
	// Every P gets its own stack; call from more goroutines than Ps.
	var wg sync.WaitGroup
	for g := range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range 10000 {
				if got := AddFast(uint64(g), uint64(i)); got != uint64(g+i) {
					t.Errorf("AddFast(%d, %d) = %d", g, i, got)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestFastCallPanics(t *testing.T) {
	requireZig(t)
	for range 3 {
		p := recoverZigPanic(t, func() { LookupFast(5) })
		if p.Message != "index out of bounds: index 5, len 3" {
			t.Errorf("message %q", p.Message)
		}
		if len(p.Frames) == 0 || p.Frames[0].Function != "basic.lookup_fast" {
			t.Errorf("frames %+v", p.Frames)
		}
	}
	if got := LookupFast(2); got != 32 {
		t.Errorf("LookupFast(2) after panics = %d", got)
	}
}

func BenchmarkFastCall(b *testing.B) {
	if !Available() {
		b.Skip("unsupported platform")
	}
	for i := range b.N {
		AddFast(uint64(i), 1)
	}
}
