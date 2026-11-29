package main

import (
	"cmp"
	"debug/dwarf"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

// image is a linked library, ready to generate Go code from.
type image struct {
	data           []byte // Each segment's file-backed part, in order.
	memSize        uint64
	segments       []segment
	relocs         []uint32
	pageSizeOffset int64
	functions      []function // Sorted by start.
	files          []string
	lines          []line // Sorted by address.
	exports        []export
}

type segment struct {
	start, end uint64
	data, size uint32
	writable   bool
	executable bool
}

type function struct {
	start, end uint64
	name       string
}

type line struct {
	addr uint64
	file uint32
	line uint32
}

// readImage reads the library lld linked. srcDir is the library's source
// directory, for shortening file names in Zig stack traces.
func readImage(path, srcDir string) (*image, error) {
	f, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img := &image{pageSizeOffset: -1}

	for _, p := range f.Progs {
		switch p.Type {
		case elf.PT_LOAD:
			if p.Flags&elf.PF_W != 0 && p.Flags&elf.PF_X != 0 {
				return nil, errors.New("the library has a writable and executable segment")
			}
			if p.Filesz > p.Memsz {
				return nil, errors.New("malformed segment")
			}
			s := segment{
				start: p.Vaddr, end: p.Vaddr + p.Memsz,
				data: uint32(len(img.data)), size: uint32(p.Filesz),
				writable: p.Flags&elf.PF_W != 0, executable: p.Flags&elf.PF_X != 0,
			}
			buf := make([]byte, p.Filesz)
			if _, err := p.ReadAt(buf, 0); err != nil {
				return nil, err
			}
			img.data = append(img.data, buf...)
			img.segments = append(img.segments, s)
			img.memSize = max(img.memSize, s.end)
		case elf.PT_TLS:
			return nil, errors.New("the library uses threadlocal variables, which zigo cannot support: " +
				"the Go runtime owns each thread's thread pointer")
		case elf.PT_INTERP:
			return nil, errors.New("the library needs a dynamic loader")
		}
	}
	if err := img.clearHeaders(f); err != nil {
		return nil, err
	}
	if img.memSize > 1<<31 {
		return nil, errors.New("the library is larger than 2 GiB")
	}
	for _, name := range []string{".init_array", ".preinit_array", ".fini_array"} {
		if s := f.Section(name); s != nil && s.Size > 0 {
			return nil, fmt.Errorf("the library has %s, which zigo does not run", name)
		}
	}
	if err := img.readRelocations(f); err != nil {
		return nil, err
	}
	if err := img.readSymbols(f); err != nil {
		return nil, err
	}
	d, err := f.DWARF()
	if err != nil {
		return nil, fmt.Errorf("reading debug info: %w", err)
	}
	if err := img.readLines(d, srcDir); err != nil {
		return nil, err
	}
	if err := img.readSignatures(d); err != nil {
		return nil, err
	}
	return img, nil
}

// clearHeaders zeroes the ELF and program headers lld places at the start
// of the first segment. Nothing reads them at run time, and they record
// section offsets that depend on the build directory's path, which would
// make the image differ from machine to machine.
func (img *image) clearHeaders(f *elf.File) error {
	const ehdrSize, phdrSize = 64, 56
	end := uint64(ehdrSize + phdrSize*len(f.Progs))
	for _, s := range f.Sections {
		if s.Flags&elf.SHF_ALLOC != 0 && s.Size > 0 && s.Addr < end {
			return fmt.Errorf("section %s overlaps the ELF headers", s.Name)
		}
	}
	if data, ok := img.dataAt(0, end); ok {
		clear(data)
	}
	return nil
}

// dataAt returns the file-backed bytes of the image at addr, size n.
func (img *image) dataAt(addr, n uint64) ([]byte, bool) {
	for _, s := range img.segments {
		if addr >= s.start && addr+n <= s.start+uint64(s.size) {
			off := uint64(s.data) + addr - s.start
			return img.data[off : off+n], true
		}
	}
	return nil, false
}

// readRelocations applies each RELATIVE relocation's addend, so the slot
// holds an offset from the image start, and records the slot for the loader
// to add the load address to.
func (img *image) readRelocations(f *elf.File) error {
	var relative uint32
	switch f.Machine {
	case elf.EM_AARCH64:
		relative = uint32(elf.R_AARCH64_RELATIVE)
	case elf.EM_X86_64:
		relative = uint32(elf.R_X86_64_RELATIVE)
	default:
		return fmt.Errorf("unsupported machine %v", f.Machine)
	}
	for _, s := range f.Sections {
		if s.Flags&elf.SHF_ALLOC == 0 {
			continue
		}
		if s.Type == elf.SHT_REL {
			return fmt.Errorf("unsupported relocation section %s", s.Name)
		}
		if s.Type != elf.SHT_RELA {
			continue
		}
		data, err := s.Data()
		if err != nil {
			return err
		}
		for ; len(data) >= 24; data = data[24:] {
			off := binary.LittleEndian.Uint64(data)
			info := binary.LittleEndian.Uint64(data[8:])
			addend := binary.LittleEndian.Uint64(data[16:])
			if uint32(info) != relative {
				return fmt.Errorf("unsupported relocation type %d at %#x; the library may reference a symbol nothing defines", uint32(info), off)
			}
			slot, ok := img.dataAt(off, 8)
			if !ok {
				return fmt.Errorf("relocation at %#x is outside the image's data", off)
			}
			binary.LittleEndian.PutUint64(slot, addend)
			img.relocs = append(img.relocs, uint32(off))
		}
	}
	slices.Sort(img.relocs)
	return nil
}

func (img *image) readSymbols(f *elf.File) error {
	symbols, err := f.Symbols()
	if err != nil {
		return err
	}
	for _, s := range symbols {
		if s.Section == elf.SHN_UNDEF || s.Value >= img.memSize {
			continue
		}
		switch elf.ST_TYPE(s.Info) {
		case elf.STT_FUNC:
			if s.Size == 0 {
				continue
			}
			img.functions = append(img.functions, function{s.Value, s.Value + s.Size, s.Name})
			if elf.ST_BIND(s.Info) == elf.STB_GLOBAL && elf.ST_VISIBILITY(s.Other) == elf.STV_DEFAULT {
				img.exports = append(img.exports, export{name: s.Name, addr: s.Value})
			}
		case elf.STT_OBJECT:
			if s.Name == "zigo_page_size" && s.Size == 8 {
				img.pageSizeOffset = int64(s.Value)
			}
		}
	}
	slices.SortFunc(img.functions, func(a, b function) int { return cmp.Compare(a.start, b.start) })
	img.functions = slices.CompactFunc(img.functions, func(a, b function) bool { return a.start == b.start })
	slices.SortFunc(img.exports, func(a, b export) int { return cmp.Compare(a.name, b.name) })
	return nil
}

// readLines keeps the debug line table rows inside the image's functions,
// one row per change of line.
func (img *image) readLines(d *dwarf.Data, srcDir string) error {
	inFunction := func(addr uint64) bool {
		i, found := slices.BinarySearchFunc(img.functions, addr, func(f function, a uint64) int { return cmp.Compare(f.start, a) })
		return found || (i > 0 && addr < img.functions[i-1].end)
	}
	fileIndex := map[string]uint32{}
	var lines []line
	r := d.Reader()
	for {
		entry, err := r.Next()
		if err != nil {
			return err
		}
		if entry == nil {
			break
		}
		if entry.Tag != dwarf.TagCompileUnit {
			r.SkipChildren()
			continue
		}
		lr, err := d.LineReader(entry)
		if err != nil || lr == nil {
			continue
		}
		var row dwarf.LineEntry
		for {
			if err := lr.Next(&row); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return err
			}
			if row.EndSequence || row.File == nil || row.Line <= 0 || !inFunction(row.Address) {
				continue
			}
			name := displayPath(row.File.Name, srcDir)
			fi, ok := fileIndex[name]
			if !ok {
				fi = uint32(len(img.files))
				fileIndex[name] = fi
				img.files = append(img.files, name)
			}
			lines = append(lines, line{row.Address, fi, uint32(row.Line)})
		}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return cmp.Compare(a.addr, b.addr) })
	img.lines = slices.CompactFunc(lines, func(a, b line) bool { return a.file == b.file && a.line == b.line })
	return nil
}

// displayPath shortens a source path for stack traces: relative to the
// library's directory, std/ and compiler_rt/ for Zig's own, else the file name.
func displayPath(p, srcDir string) string {
	if rel, err := filepath.Rel(srcDir, p); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	if _, rest, ok := strings.Cut(filepath.ToSlash(p), "/lib/zig/"); ok {
		return rest
	}
	return filepath.Base(p)
}
