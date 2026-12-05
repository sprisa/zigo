package io

import (
	"context"
	"runtime"
	"sync"
	"testing"
)

//go:noinline
func atDepth(n int, f func()) {
	if n == 0 {
		f()
		return
	}
	atDepth(n-1, f)
}

// Text in a []byte on a goroutine's stack moves to the heap, as a call with a
// std.Io can wait while the garbage collector shrinks the stack.
func TestStackBytesWhileWaiting(t *testing.T) {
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
			for j := range 20 {
				atDepth((i*31+j*17)%600, func() {}) // So that it can shrink.
				atDepth(j*7%200, func() {
					var buf [48]byte
					for k := range buf {
						buf[k] = byte(i + j + k)
					}
					var want uint64
					for _, c := range buf {
						want += uint64(c)
					}
					if got, err := SumLater(context.Background(), buf[:]); got != want || err != nil {
						t.Errorf("SumLater = %d, %v, want %d", got, err, want)
					}
				})
			}
		})
	}
	wg.Wait()
	close(stop)
	collector.Wait()
}
