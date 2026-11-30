package zig

import "errors"

// An image's file ends with two tables, packed as variable-length integers:
// the pointers to relocate, and the symbols that name a panic's frames. The
// zigo command writes them in tables.go at the root of its repository.

var errMalformed = errors.New("zigo: malformed Zig library image")

// Symbols names the code in an image.
type Symbols struct {
	Functions []Function // Sorted by Start.
	Files     []string
	Lines     []Line // Sorted by Offset.
}

// Function is a function's range of offsets from the image start.
type Function struct {
	Start, End uint32
	Name       string
}

// Line is where the code from Offset up to the next Line's came from. File
// is an index into Symbols.Files.
type Line struct {
	Offset, File, Line uint32
}

// DecodeRelocs unpacks a table of pointers to relocate.
func DecodeRelocs(table string) ([]uint32, error) {
	r := tableReader{rest: table}
	relocs := make([]uint32, r.count(1))
	var offset uint32
	for i := range relocs {
		offset += r.uint32()
		relocs[i] = offset
	}
	return relocs, r.end()
}

// DecodeSymbols unpacks a table of symbols.
func DecodeSymbols(table string) (Symbols, error) {
	r := tableReader{rest: table}
	var s Symbols
	s.Functions = make([]Function, r.count(3))
	var start uint32
	for i := range s.Functions {
		start += r.uint32()
		s.Functions[i] = Function{Start: start, End: start + r.uint32(), Name: r.text()}
	}
	s.Files = make([]string, r.count(1))
	for i := range s.Files {
		s.Files[i] = r.text()
	}
	s.Lines = make([]Line, r.count(3))
	var l Line
	for i := range s.Lines {
		l.Offset += r.uint32()
		l.File = r.uint32()
		// Lines go both ways, so the sign is in the low bit.
		d := r.uint32()
		l.Line += d>>1 ^ -(d & 1)
		s.Lines[i] = l
	}
	return s, r.end()
}

// tableReader reads a packed table. After reading something malformed, it
// only returns zeros.
type tableReader struct {
	rest string
	bad  bool
}

func (r *tableReader) uint32() uint32 {
	var v uint64
	for i := 0; i < len(r.rest) && i < 5; i++ {
		b := r.rest[i]
		v |= uint64(b&0x7f) << (7 * i)
		if b < 0x80 {
			if v > 1<<32-1 {
				break
			}
			r.rest = r.rest[i+1:]
			return uint32(v)
		}
	}
	r.rest, r.bad = "", true
	return 0
}

// count reads the number of entries that follow, each of at least size
// bytes.
func (r *tableReader) count(size int) int {
	n := int(r.uint32())
	if n > len(r.rest)/size {
		r.rest, r.bad = "", true
		return 0
	}
	return n
}

func (r *tableReader) text() string {
	n := r.count(1)
	s := r.rest[:n]
	r.rest = r.rest[n:]
	return s
}

func (r *tableReader) end() error {
	if r.bad || r.rest != "" {
		return errMalformed
	}
	return nil
}
