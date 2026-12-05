package values

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// A goroutine's stack moves when it grows. During a call, Zig can have the
// address of something on it, and after one, so can what Zig returned. Where
// it grows depends on how much is already used, so these use a different
// amount each time, to find every place that it can grow in.

// atDepths calls f on new goroutines, each with a little more of its stack in
// use than the one before.
func atDepths(f func()) {
	const most = 900 // Enough to have several sizes of stack.
	for n := range most {
		done := make(chan struct{})
		go func() {
			defer close(done)
			atDepth(n, f)
		}()
		<-done
	}
}

//go:noinline
func atDepth(n int, f func()) {
	if n == 0 {
		f()
		return
	}
	atDepth(n-1, f)
}

func TestStackResults(t *testing.T) {
	requireZig(t)
	want := ValuesSums{Sum: 47, Product: 5 * 42, Text: [16]byte([]byte(strings.Repeat("\x05", 16)))}
	atDepths(func() {
		if got := Sums(5, 42); got != want {
			t.Errorf("Sums = %+v", got)
		}
	})
	atDepths(func() {
		if got, err := SlowSums(5, 42); got != want || err != nil {
			t.Errorf("SlowSums = %+v, %v", got, err)
		}
	})
	atDepths(func() {
		if got := ManySums(1, 1, 1, 2, 40, 1, 1); got != want {
			t.Errorf("ManySums = %+v", got)
		}
	})
	if got, err := SlowSums(5, 5); got != (ValuesSums{}) || err != ErrSame {
		t.Errorf("SlowSums = %+v, %v", got, err)
	}
}

// Go stops the program if it finds an invalid pointer on a stack that it
// moves, so even empty results must have valid ones.
func TestStackPointers(t *testing.T) {
	requireZig(t)
	atDepths(func() {
		got := Mixed("some text", 3)
		if got.Text != "some text" || got.Empty != "" || !slices.Equal(got.Numbers, []uint32{2, 3, 5}) || len(got.None) != 0 ||
			got.Missing != nil || got.Maybe == nil || *got.Maybe != 3 || got.N != 3 {
			t.Errorf("Mixed = %+v", got)
		}
	})
	atDepths(func() {
		if got := Mixed("", 0); got.Text != "" || got.Empty != "" || len(got.Numbers) != 0 || got.Maybe == nil || *got.Maybe != 0 {
			t.Errorf("Mixed = %+v", got)
		}
	})
}

// What Go code passes must be on the heap, so that it never moves: results
// can point into it, from Zig's memory, where Go cannot change them. Whether
// that goes wrong depends on when the stack moves, and what the memory has
// after that, so this checks that a buffer that could be on the stack is not.
func TestPassedMemory(t *testing.T) {
	requireZig(t)
	const constant = "one  three four"
	for name, calls := range map[string][2]func(){
		"text": {
			func() { Pieces(constant) },
			func() {
				var buf [32]byte
				Pieces(unsafe.String(&buf[0], copy(buf[:], constant)))
			},
		},
		"text in a block": {
			func() { ManyPieces(1, 2, 3, constant, 6) },
			func() {
				var buf [32]byte
				ManyPieces(1, 2, 3, unsafe.String(&buf[0], copy(buf[:], constant)), 6)
			},
		},
		"bytes": {
			func() { Pieces(constant) },
			func() {
				var buf [32]byte
				Pieces(buf[:copy(buf[:], constant)])
			},
		},
		"bytes in a block": {
			func() { ManyPieces(1, 2, 3, constant, 6) },
			func() {
				var buf [32]byte
				ManyPieces(1, 2, 3, buf[:copy(buf[:], constant)], 6)
			},
		},
	} {
		without, with := testing.AllocsPerRun(100, calls[0]), testing.AllocsPerRun(100, calls[1])
		if with != without+1 {
			t.Errorf("%s: a call allocates %v times with a buffer, and %v without, want one more", name, with, without)
		}
	}
}

func TestStackText(t *testing.T) {
	requireZig(t)
	want := []string{"one", "", "three", "four"}
	// These call each function directly. Otherwise, Go cannot tell whether
	// it keeps the text, so that would be on the heap anyway.
	atDepths(func() {
		var buf [32]byte
		text := unsafe.String(&buf[0], copy(buf[:], "one  three four"))
		if got, err := Pieces(text); err != nil || !slices.Equal(got, want) {
			t.Errorf("Pieces = %q, %v", got, err)
		}
		runtime.KeepAlive(&buf)
	})
	atDepths(func() {
		var buf [32]byte
		text := unsafe.String(&buf[0], copy(buf[:], "one  three four"))
		if got, err := ManyPieces(1, 2, 3, text, 6); err != nil || !slices.Equal(got, want) {
			t.Errorf("ManyPieces = %q, %v", got, err)
		}
		runtime.KeepAlive(&buf)
	})
	// The same, as []byte.
	atDepths(func() {
		var buf [32]byte
		text := buf[:copy(buf[:], "one  three four")]
		if got, err := Pieces(text); err != nil || !slices.Equal(got, want) {
			t.Errorf("Pieces of bytes = %q, %v", got, err)
		}
		if got, err := ManyPieces(1, 2, 3, text, 6); err != nil || !slices.Equal(got, want) {
			t.Errorf("ManyPieces of bytes = %q, %v", got, err)
		}
	})
}

// The same, while the garbage collector shrinks stacks, and looks at them
// during calls.
func TestStackCollected(t *testing.T) {
	requireZig(t)
	stop := make(chan struct{})
	var collector, wg sync.WaitGroup
	for range 2 {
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
	}
	for i := range 32 {
		wg.Go(func() {
			for j := range 40 {
				atDepth(j*23%800, func() {}) // So that it can shrink.
				atDepth(j*7%300, func() {
					n := uint32(i*100 + j + 10)
					if got, err := SlowSums(n, 7); got.Sum != uint64(n)+7 || got.Product != uint64(n)*7 || err != nil {
						t.Errorf("SlowSums = %+v, %v", got, err)
					}
					if got := Sums(n, 9); got.Sum != uint64(n)+9 {
						t.Errorf("Sums = %+v", got)
					}
					text := fmt.Sprintf("a%d  b%d", i, j)
					if got, err := ManyPieces(1, 2, 3, text, 6); err != nil || strings.Join(got, " ") != text {
						t.Errorf("ManyPieces = %q, %v", got, err)
					}
					var buf [32]byte
					bytes := buf[:copy(buf[:], text)]
					if got, err := Pieces(bytes); err != nil || strings.Join(got, " ") != text {
						t.Errorf("Pieces of bytes = %q, %v", got, err)
					}
					if got := Mixed(text, 2); got.Text != text || got.Empty != "" || len(got.Numbers) != 2 || *got.Maybe != 2 {
						t.Errorf("Mixed = %+v", got)
					}
				})
			}
		})
	}
	wg.Wait()
	close(stop)
	collector.Wait()
}

// What zigo needs for a call must not be on the heap.
func TestStackAllocations(t *testing.T) {
	requireZig(t)
	for name, f := range map[string]func(){
		"a result":                        func() { Sums(1, 2) },
		"a result or an error":            func() { SlowSums(1, 2) },
		"many parameters":                 func() { ManySums(1, 2, 3, 4, 5, 6, 7) },
		"many parameters and no pointers": func() { ManyFloat(1, 2, 3, 4, 5, 6, 7) },
	} {
		if n := testing.AllocsPerRun(100, f); n != 0 {
			t.Errorf("a call with %s allocates %v times", name, n)
		}
	}
}

func BenchmarkResult(b *testing.B) {
	requireZig(b)
	b.Run("Fast", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Sums(1, 2)
		}
	})
	b.Run("Regular", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			SlowSums(1, 2)
		}
	})
	b.Run("ManyParameters", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ManySums(1, 2, 3, 4, 5, 6, 7)
		}
	})
	b.Run("Strings", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Pieces("one two three")
		}
	})
	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				Sums(1, 2)
			}
		})
	})
}
