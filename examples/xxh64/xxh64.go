// Package xxh64 is a zigo example: XXH64, the 64-bit version of xxHash, with
// the API of github.com/cespare/xxhash/v2. Instead of that package's Go
// assembly, the hashing is in Zig, in xxh64.zig; zigo.go and __zigo__ are
// generated. Use Sum64, Sum64String and Digest; the other functions, and
// State, are the Zig code that those use.
package xxh64

import (
	"encoding/binary"
	"errors"
	"sync"
	"unsafe"
)

//go:generate go run ../.. -fast hash,update xxh64.zig

// maxFast is the most data that one call hashes: 1.2 µs of it on an Apple M4
// Max. They are fast calls, which the garbage collector has to wait for. Longer
// data takes several, rather than a regular call, as Go can give a goroutine's
// processor to another during those, and getting one back takes microseconds.
const maxFast = 32 << 10

// digests has Digests for Sum64String to use for longer data.
var digests = sync.Pool{New: func() any { return new(Digest) }}

// Sum64 returns the hash of b, with a seed of zero.
func Sum64(b []byte) uint64 {
	if len(b) <= maxFast {
		return Hash(b)
	}
	return sumLong(b)
}

// Sum64String returns the hash of s, with a seed of zero.
func Sum64String(s string) uint64 {
	if len(s) <= maxFast {
		return Hash(s)
	}
	return sumLong(s)
}

// sumLong is Sum64 and Sum64String for data longer than maxFast. Hash and
// Update take either a string or a []byte, without copying it.
func sumLong[T ~string | ~[]byte](data T) uint64 {
	d := digests.Get().(*Digest)
	defer digests.Put(d)
	d.Reset()
	write(d, data)
	return d.Sum64()
}

// Digest is a hash.Hash64. New and NewWithSeed return one that is ready to
// use; otherwise, call Reset or ResetWithSeed first.
type Digest struct {
	state State
}

// New returns a Digest with a seed of zero.
func New() *Digest {
	return NewWithSeed(0)
}

// NewWithSeed returns a Digest with the given seed.
func NewWithSeed(seed uint64) *Digest {
	d := new(Digest)
	d.ResetWithSeed(seed)
	return d
}

// Reset makes d ready to hash something else, with a seed of zero.
func (d *Digest) Reset() {
	d.ResetWithSeed(0)
}

// ResetWithSeed makes d ready to hash something else, with the given seed.
func (d *Digest) ResetWithSeed(seed uint64) {
	Reset(&d.state, seed)
}

// Size returns 8, the size of a hash in bytes.
func (d *Digest) Size() int { return 8 }

// BlockSize returns 32, the size of a block in bytes.
func (d *Digest) BlockSize() int { return len(d.state.Buffer) }

// Write adds b to what d hashes. It always returns len(b) and nil.
func (d *Digest) Write(b []byte) (int, error) {
	return write(d, b), nil
}

// WriteString adds s to what d hashes. It always returns len(s) and nil.
func (d *Digest) WriteString(s string) (int, error) {
	return write(d, s), nil
}

// write is Write and WriteString. It returns len(s).
func write[T ~string | ~[]byte](d *Digest, s T) int {
	n := len(s)
	if used := d.state.Total % 32; int(used)+n < 32 {
		// There is nothing to hash until there is a whole block.
		copy(d.state.Buffer[used:], s)
		d.state.Total += uint64(n)
		return n
	}
	for len(s) > maxFast {
		Update(&d.state, s[:maxFast])
		s = s[maxFast:]
	}
	Update(&d.state, s)
	return n
}

// Sum64 returns the hash of what was written so far.
func (d *Digest) Sum64() uint64 {
	return Finish(&d.state)
}

// Sum adds the hash of what was written so far to the end of b.
func (d *Digest) Sum(b []byte) []byte {
	return binary.BigEndian.AppendUint64(b, d.Sum64())
}

// MarshalBinary and UnmarshalBinary use the same format as
// github.com/cespare/xxhash/v2, so each can read what the other saves.
const (
	magic         = "xxh\x06"
	marshaledSize = len(magic) + int(unsafe.Sizeof(State{}))
)

// MarshalBinary returns d's state, for UnmarshalBinary.
func (d *Digest) MarshalBinary() ([]byte, error) {
	b := append(make([]byte, 0, marshaledSize), magic...)
	for _, lane := range d.state.Lanes {
		b = binary.LittleEndian.AppendUint64(b, lane)
	}
	b = binary.LittleEndian.AppendUint64(b, d.state.Total)
	b = append(b, d.state.Buffer[:d.state.Total%32]...)
	return b[:marshaledSize], nil
}

// UnmarshalBinary replaces d's state with one from MarshalBinary.
func (d *Digest) UnmarshalBinary(b []byte) error {
	if len(b) < len(magic) || string(b[:len(magic)]) != magic {
		return errors.New("xxh64: this is not a saved hash")
	}
	if len(b) != marshaledSize {
		return errors.New("xxh64: the saved hash has the wrong size")
	}
	b = b[len(magic):]
	for i := range d.state.Lanes {
		d.state.Lanes[i] = binary.LittleEndian.Uint64(b)
		b = b[8:]
	}
	d.state.Total = binary.LittleEndian.Uint64(b)
	copy(d.state.Buffer[:], b[8:])
	return nil
}
