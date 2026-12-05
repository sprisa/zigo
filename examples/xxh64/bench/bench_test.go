// Package bench compares the example with github.com/cespare/xxhash/v2. It is
// a module of its own so that zigo does not need that package.
package bench

import (
	"bytes"
	"fmt"
	"hash"
	"runtime"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/sprisa/zigo/examples/xxh64"
)

// testData returns n bytes that all depend on where they are.
func testData(n int) []byte {
	data := make([]byte, n)
	x := uint32(1)
	for i := range data {
		x = x*1664525 + 1013904223
		data[i] = byte(x >> 24)
	}
	return data
}

func TestSame(t *testing.T) {
	data := testData(1<<20 + 3)
	for start := range 8 {
		for n := range 1100 {
			b := data[start : start+n]
			if got, want := xxh64.Sum64(b), xxhash.Sum64(b); got != want {
				t.Fatalf("Sum64 of %d bytes is %#x, want %#x", n, got, want)
			}
		}
	}
	for _, n := range []int{32<<10 - 1, 32 << 10, 32<<10 + 1, 100_000, len(data)} {
		if got, want := xxh64.Sum64(data[:n]), xxhash.Sum64(data[:n]); got != want {
			t.Errorf("Sum64 of %d bytes is %#x, want %#x", n, got, want)
		}
	}
}

// The states that each saves must be the same, and each must be able to use
// what the other saves.
func TestDigest(t *testing.T) {
	type digest interface {
		hash.Hash64
		MarshalBinary() ([]byte, error)
		UnmarshalBinary([]byte) error
	}
	data := testData(150)
	for _, seed := range []uint64{0, 1, 1 << 63} {
		for first := range len(data) {
			for n := first; n <= len(data); n++ {
				digests := []digest{xxh64.NewWithSeed(seed), xxhash.NewWithSeed(seed)}
				var saved [2][]byte
				for i, d := range digests {
					d.Write(data[:first])
					saved[i], _ = d.MarshalBinary()
				}
				// The other package can leave old bytes after the ones that it uses.
				if used := 4 + 5*8 + first%32; !bytes.Equal(saved[0][:used], saved[1][:used]) || len(saved[0]) != len(saved[1]) {
					t.Fatalf("after %d bytes, the states are %x and %x", first, saved[0], saved[1])
				}
				for i, d := range digests {
					if err := d.UnmarshalBinary(saved[1-i]); err != nil {
						t.Fatal(err)
					}
					d.Write(data[first:n])
				}
				if got, want := digests[0].Sum64(), digests[1].Sum64(); got != want {
					t.Fatalf("with seed %d, %d bytes and then %d gives %#x, want %#x", seed, first, n-first, got, want)
				}
			}
		}
	}
}

// TestHashes checks the number that the example's own tests use.
func TestHashes(t *testing.T) {
	data := testData(308)
	all := xxhash.New()
	for _, seed := range []uint64{0, 1, 1 << 63, 0x9e3779b185ebca87} {
		for start := range 8 {
			for n := range 301 {
				d := xxhash.NewWithSeed(seed)
				d.Write(data[start : start+n])
				all.Write(d.Sum(nil))
			}
		}
	}
	if got, want := all.Sum64(), uint64(0x7eb404ae4952bf1); got != want {
		t.Errorf("the hash of every hash is %#x, want %#x", got, want)
	}
}

// BenchmarkGC measures a garbage collection while another goroutine hashes
// 256 MiB at a time.
func BenchmarkGC(b *testing.B) {
	data := make([]byte, 256<<20)
	for _, p := range []struct {
		name string
		sum  func([]byte) uint64
	}{{"xxhash", xxhash.Sum64}, {"zigo", xxh64.Sum64}} {
		b.Run(p.name, func(b *testing.B) {
			stop, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				for {
					select {
					case <-stop:
						return
					default:
						p.sum(data)
					}
				}
			}()
			for b.Loop() {
				runtime.GC()
			}
			close(stop)
			<-stopped
		})
	}
}

var sink uint64

var sizes = []int{4, 16, 32, 64, 100, 256, 1 << 10, 4 << 10, 16 << 10, 64 << 10, 1 << 20, 10 << 20}

func BenchmarkSum64(b *testing.B) {
	for _, n := range sizes {
		data := testData(n)
		for _, p := range []struct {
			name string
			sum  func([]byte) uint64
		}{{"xxhash", xxhash.Sum64}, {"zigo", xxh64.Sum64}} {
			b.Run(fmt.Sprintf("%d/%s", n, p.name), func(b *testing.B) {
				b.SetBytes(int64(n))
				for b.Loop() {
					sink = p.sum(data)
				}
			})
		}
	}
}

func BenchmarkDigest(b *testing.B) {
	type digest interface {
		hash.Hash64
		Reset()
	}
	for _, n := range sizes {
		data := testData(n)
		for _, p := range []struct {
			name string
			d    digest
		}{{"xxhash", xxhash.New()}, {"zigo", xxh64.New()}} {
			b.Run(fmt.Sprintf("%d/%s", n, p.name), func(b *testing.B) {
				b.SetBytes(int64(n))
				for b.Loop() {
					p.d.Reset()
					p.d.Write(data)
					sink = p.d.Sum64()
				}
			})
		}
	}
}
