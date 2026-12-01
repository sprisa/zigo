package xxh64

import (
	"encoding"
	"encoding/binary"
	"hash"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	_ hash.Hash64                = (*Digest)(nil)
	_ encoding.BinaryMarshaler   = (*Digest)(nil)
	_ encoding.BinaryUnmarshaler = (*Digest)(nil)
)

func requireZig(t testing.TB) {
	t.Helper()
	if !zigoLib.Available() {
		t.Skipf("zigo does not support %s/%s yet", runtime.GOOS, runtime.GOARCH)
	}
}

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

func TestKnown(t *testing.T) {
	requireZig(t)
	for _, c := range []struct {
		text string
		want uint64
	}{
		{"", 0xef46db3751d8e999},
		{"a", 0xd24ec4f1a98c6e5b},
		{"as", 0x1c330fb2d66be179},
		{"asd", 0x631c37ce72a97393},
		{"asdf", 0x415872f599cea71e},
		{"Call me Ishmael. Some years ago--never mind how long precisely-", 0x02a2e85470d6fd96},
	} {
		d := New()
		d.WriteString(c.text)
		for name, got := range map[string]uint64{
			"Sum64":         Sum64([]byte(c.text)),
			"Sum64String":   Sum64String(c.text),
			"Hash":          Hash(c.text),
			"Digest.Sum64":  d.Sum64(),
			"Digest.Sum":    binary.BigEndian.Uint64(d.Sum(nil)),
			"Digest.Sum(b)": binary.BigEndian.Uint64(d.Sum([]byte("ab"))[2:]),
		} {
			if got != c.want {
				t.Errorf("%s of %q is %#x, want %#x", name, c.text, got, c.want)
			}
		}
	}
}

// The bench module compares every one of these hashes with another package.
// This checks them all against a hash of them, which that checks too.
func TestLengths(t *testing.T) {
	requireZig(t)
	if got := hashes(); got != hashesWant {
		t.Errorf("the hash of every hash is %#x, want %#x", got, uint64(hashesWant))
	}
}

// Each way of writing the same data must give the same hash.
func TestWrites(t *testing.T) {
	requireZig(t)
	data := testData(3*maxFast + 77)
	for _, n := range []int{0, 1, 31, 32, 33, 63, 64, 100, 1000, maxFast - 1, maxFast, maxFast + 1, 2 * maxFast, 2*maxFast + 1, len(data)} {
		want := Hash(string(data[:n]))
		if got := Sum64(data[:n]); got != want {
			t.Errorf("Sum64 of %d bytes is %#x, want %#x", n, got, want)
		}
		for _, size := range []int{1, 5, 31, 32, 33, 64, 1001, maxFast + 3} {
			d := New()
			for rest := data[:n]; len(rest) > 0; {
				k, err := d.Write(rest[:min(size, len(rest))])
				if k != min(size, len(rest)) || err != nil {
					t.Fatalf("Write = %d, %v", k, err)
				}
				rest = rest[k:]
				if size > 1000 {
					d.Sum64() // It must not change what comes next.
				}
			}
			if got := d.Sum64(); got != want {
				t.Errorf("writing %d bytes, %d at a time, gives %#x, want %#x", n, size, got, want)
			}
			d.Reset()
			if d.Sum64() != 0xef46db3751d8e999 {
				t.Error("Reset does not reset everything")
			}
		}
	}
}

func TestMarshal(t *testing.T) {
	requireZig(t)
	data := testData(200)
	for n := range len(data) + 1 {
		a := NewWithSeed(5)
		a.Write(data[:n])
		saved, err := a.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		var b Digest
		if err := b.UnmarshalBinary(saved); err != nil {
			t.Fatal(err)
		}
		a.Write(data[n:])
		b.Write(data[n:])
		if a.Sum64() != b.Sum64() {
			t.Fatalf("the hash is different when saved after %d bytes", n)
		}
	}
	saved, _ := New().MarshalBinary()
	for _, bad := range []string{"", "xxh", "xxh\x05" + string(saved[4:]), string(saved[:len(saved)-1]), string(saved) + "a"} {
		if err := new(Digest).UnmarshalBinary([]byte(bad)); err == nil {
			t.Errorf("UnmarshalBinary(%q) has no error", bad)
		}
	}
}

func TestAllocations(t *testing.T) {
	requireZig(t)
	data, text := testData(100_000), strings.Repeat("text", 100)
	d := New()
	if n := testing.AllocsPerRun(100, func() {
		Sum64(data)
		Sum64(data[:100])
		Sum64String(text)
		d.Reset()
		d.Write(data)
		d.WriteString(text[:7])
		d.Sum64()
	}); n != 0 {
		t.Errorf("hashing allocates %v times", n)
	}
}

// Hashing a lot at once must not hold up the garbage collector. If it does,
// a collection takes longer than a hash.
func TestGC(t *testing.T) {
	requireZig(t)
	data := make([]byte, 256<<20)
	for name, f := range map[string]func(){
		"Sum64":        func() { Sum64(data) },
		"Digest.Write": func() { New().Write(data) },
	} {
		f() // The first use of the memory is slower.
		start := time.Now()
		f()
		hashTook := time.Since(start)
		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		})
		// The fastest of several, as other things can slow some down.
		took := time.Hour
		for range 20 {
			runtime.Gosched()
			start := time.Now()
			for range 5 {
				runtime.GC()
			}
			took = min(took, time.Since(start)/5)
		}
		close(stop)
		wg.Wait()
		if took > hashTook/2 {
			t.Errorf("a collection takes %v during %s, which takes %v", took, name, hashTook)
		}
	}
}
