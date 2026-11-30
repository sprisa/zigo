package main

import (
	"encoding/binary"
	"fmt"
	"slices"
)

// An image's file ends with three tables, which would take up several times
// more as Go source. They are packed as variable-length integers, mostly
// differences from the entry before. zig/tables.go reads them.

// packRelocs packs the pointers to relocate.
func (img *image) packRelocs() ([]byte, error) {
	if !slices.IsSorted(img.relocs) {
		return nil, fmt.Errorf("the pointers to relocate are not sorted")
	}
	b := binary.AppendUvarint(nil, uint64(len(img.relocs)))
	var last uint32
	for _, r := range img.relocs {
		b = binary.AppendUvarint(b, uint64(r-last))
		last = r
	}
	return b, nil
}

// packImports packs the pointers to libSystem.
func (img *image) packImports() []byte {
	b := binary.AppendUvarint(nil, uint64(len(img.imports)))
	var last uint32
	for _, im := range img.imports {
		b = binary.AppendUvarint(b, uint64(im.slot-last))
		weak := uint64(0)
		if im.weak {
			weak = 1
		}
		b = binary.AppendUvarint(b, weak)
		b = binary.AppendVarint(b, im.addend)
		b = appendText(b, im.name)
		last = im.slot
	}
	return b
}

// tableOffsets is where each table starts in an image's file.
type tableOffsets struct{ relocs, imports, symbols int }

// packSymbols packs the functions, files and lines.
func (img *image) packSymbols() ([]byte, error) {
	b := binary.AppendUvarint(nil, uint64(len(img.functions)))
	var start uint64
	for _, f := range img.functions {
		if f.start < start || f.end < f.start {
			return nil, fmt.Errorf("the functions are not sorted at %s", f.name)
		}
		b = binary.AppendUvarint(b, f.start-start)
		b = binary.AppendUvarint(b, f.end-f.start)
		b = appendText(b, f.name)
		start = f.start
	}
	b = binary.AppendUvarint(b, uint64(len(img.files)))
	for _, f := range img.files {
		b = appendText(b, f)
	}
	b = binary.AppendUvarint(b, uint64(len(img.lines)))
	var last line
	for _, l := range img.lines {
		if l.addr < last.addr {
			return nil, fmt.Errorf("the lines are not sorted at %#x", l.addr)
		}
		b = binary.AppendUvarint(b, l.addr-last.addr)
		b = binary.AppendUvarint(b, uint64(l.file))
		// AppendVarint puts the sign in the low bit.
		b = binary.AppendVarint(b, int64(int32(l.line-last.line)))
		last = l
	}
	return b, nil
}

func appendText(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}
