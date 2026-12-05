package main

import (
	"bytes"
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
	data     []byte // Each segment's file-backed part, in order.
	memSize  uint64
	segments []segment
	relocs   []uint32
	// imports and initializers are for macOS: the pointers to libSystem, and
	// the functions to call first, by address.
	imports      []machoImport
	initializers []uint64
	auxvOffset   int64
	functions    []function // Sorted by start.
	files        []string
	lines        []line // Sorted by address.
	exports      []export
	skipped      []skipped
	// signatures are what the debug info has of exported functions'
	// signatures, by name, if zigo reads them only to check them.
	signatures map[string]export
	// rowFuncs are its streams and bulk input functions, by symbol, and
	// functionsBySymbol are its pub functions.
	rowFuncs          map[string]*rowFunc
	functionsBySymbol map[string]*zigFunction
	// sources are the addresses of a Debug build's pointers to the pub
	// functions, by symbol. sourceFunctions are the functions, by name.
	sources         map[string]uint64
	sourceFunctions map[string]sourceFunction
	typePositions   map[string]sourcePosition // By the name in debug info.

	threadLocals *threadLocalSegment
	// libcInit and threadInit are the addresses of libc's setup functions,
	// or 0 without libc.
	libcInit, threadInit uint64
	// libcFunctions lists what the library uses libc for, or on macOS,
	// libSystem.
	libcFunctions []string
	// dataInCode is data between instructions, on macOS.
	dataInCode []machoRange
	// noreturn holds the start addresses of functions the debug info marks
	// noreturn.
	noreturn map[uint64]bool
	// verdicts holds the boundedness analysis's verdict for each function,
	// by start address.
	verdicts map[uint64]verdict
}

type threadLocalSegment struct {
	start, fileSize, memSize, align uint64
	// vars is the address of macOS's descriptions of the variables, and
	// varsCount is how many there are.
	vars, varsCount uint64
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

// readImage reads the library lld linked. srcDir and zigLibDir are the
// library's and Zig's source directories, for shortening file names in Zig
// stack traces. exports names the library's exported functions: the image
// can have others, from libc. With signatures, zigo reads their signatures
// from the debug info.
func readImage(path, srcDir, zigLibDir string, exports []string, signatures bool) (*image, error) {
	f, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img := &image{auxvOffset: -1, sources: map[string]uint64{}}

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
			img.threadLocals = &threadLocalSegment{start: p.Vaddr, fileSize: p.Filesz, memSize: p.Memsz, align: max(p.Align, 1)}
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
	if err := img.readRelocations(f); err != nil {
		return nil, err
	}
	img.clearTables(f)
	if err := img.readSymbols(f, exports); err != nil {
		return nil, err
	}
	for _, name := range []string{".init_array", ".preinit_array", ".fini_array"} {
		if name == ".init_array" && img.libcInit != 0 {
			continue // init.c runs them.
		}
		if s := f.Section(name); s != nil && s.Size > 0 {
			return nil, fmt.Errorf("the library has %s, which zigo does not run", name)
		}
	}
	d, err := f.DWARF()
	if err != nil {
		return nil, fmt.Errorf("reading debug info: %w", err)
	}
	var lines lineReader
	if err := lines.read(img, d, sameAddress, srcDir, zigLibDir); err != nil {
		return nil, err
	}
	lines.finish(img)
	img.noreturn = map[uint64]bool{}
	if err := readNoreturn(d, sameAddress, img.noreturn); err != nil {
		return nil, err
	}
	exported, found := slices.Clone(img.exports), map[uint64]bool{}
	if err := readSignatures(d, sameAddress, exported, found); err != nil {
		return nil, err
	}
	img.useSignatures(exported, found, signatures)
	return img, img.readSourceFunctions(d, sameAddress)
}

// addressFunc returns where in the image the code at an address in debug info
// is. It returns false if it is not there.
type addressFunc func(addr uint64) (uint64, bool)

func sameAddress(addr uint64) (uint64, bool) { return addr, true }

// useSignatures keeps the signatures in exported, which readSignatures found
// for the addresses in found. They are either for exports, or only to check
// those from another platform.
func (img *image) useSignatures(exported []export, found map[uint64]bool, forExports bool) {
	if forExports {
		img.exports = exported
		for i := range img.exports {
			e := &img.exports[i]
			if e.zig && e.result == nil && e.unsupported == "" && img.usesHiddenResult(e.addr) {
				e.unsupported = errHiddenResult
			}
		}
		img.skipUnsupported(found)
		return
	}
	img.signatures = map[string]export{}
	for _, e := range exported {
		if found[e.addr] {
			img.signatures[e.name] = e
		}
	}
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

// clearTables zeroes the tables that only a dynamic loader or an unwinder
// reads, so that the image's file leaves them out: relocations, which zigo
// has its own table of, symbols and notes, and the tables for unwinding, as
// Zig panics walk frame pointers. macOS's are left out in addMachoSegment.
func (img *image) clearTables(f *elf.File) {
	for _, s := range f.Sections {
		if s.Flags&elf.SHF_ALLOC == 0 || !unusedTable(s) {
			continue
		}
		if data, ok := img.dataAt(s.Addr, s.Size); ok {
			clear(data)
		}
	}
}

func unusedTable(s *elf.Section) bool {
	switch s.Type {
	case elf.SHT_RELA, elf.SHT_DYNSYM, elf.SHT_STRTAB, elf.SHT_HASH, elf.SHT_GNU_HASH, elf.SHT_NOTE,
		elf.SHT_GNU_VERSYM, elf.SHT_GNU_VERDEF, elf.SHT_GNU_VERNEED:
		return true
	}
	return s.Name == ".eh_frame" || s.Name == ".eh_frame_hdr"
}

// minZeroRun is the shortest run of zeros that an image's file leaves out.
// Each one adds a segment to the generated Go file.
const minZeroRun = 256

// fileData returns the image's file, without its tables, and the segments
// for it. It leaves out runs of zeros, as the loader starts with zeroed
// memory: a segment with one is in parts, which have its permissions.
func (img *image) fileData() ([]byte, []segment) {
	var data []byte
	var segments []segment
	for _, s := range img.segments {
		b := bytes.TrimRight(img.data[s.data:][:s.size], "\x00")
		start := 0 // Of the part, in b.
		add := func(size int, end uint64) {
			segments = append(segments, segment{
				start: s.start + uint64(start), end: end,
				data: uint32(len(data)), size: uint32(size),
				writable: s.writable, executable: s.executable,
			})
			data = append(data, b[start:][:size]...)
		}
		for i := 0; i < len(b); i++ {
			if b[i] != 0 {
				continue
			}
			j := i
			for b[j] == 0 {
				j++
			}
			if j-i >= minZeroRun {
				add(i-start, s.start+uint64(j))
				start = j
			}
			i = j
		}
		add(len(b)-start, s.end)
	}
	return data, segments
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

func (img *image) readSymbols(f *elf.File, exports []string) error {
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
			switch s.Name {
			case libcInitName:
				img.libcInit = s.Value
			case threadInitName:
				img.threadInit = s.Value
			}
			if elf.ST_BIND(s.Info) == elf.STB_GLOBAL && elf.ST_VISIBILITY(s.Other) == elf.STV_DEFAULT &&
				slices.Contains(exports, s.Name) {
				img.exports = append(img.exports, export{name: s.Name, addr: s.Value})
			}
		case elf.STT_OBJECT:
			if s.Name == "zigo_auxv" && s.Size == auxvSlots*8 {
				img.auxvOffset = int64(s.Value)
			}
			if strings.HasPrefix(s.Name, sourcePrefix) {
				img.sources[s.Name] = s.Value
			}
		}
	}
	img.sortFunctions()
	return nil
}

// sortFunctions sorts the functions and exports, and leaves one function at
// each address. Exported functions have two names there: the export's, and
// Zig's qualified one, such as basic.lookup. It keeps the qualified one.
func (img *image) sortFunctions() {
	qualified := func(f function) int {
		if strings.Contains(f.name, ".") {
			return 0
		}
		return 1
	}
	slices.SortFunc(img.functions, func(a, b function) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(qualified(a), qualified(b)), cmp.Compare(a.name, b.name))
	})
	img.functions = slices.CompactFunc(img.functions, func(a, b function) bool { return a.start == b.start })
	slices.SortFunc(img.exports, func(a, b export) int { return cmp.Compare(a.name, b.name) })
}

// lineReader reads an image's files and lines.
type lineReader struct {
	lines     []line
	fileIndex map[string]uint32
}

// read keeps the debug line table rows inside the image's functions. Code the
// compiler inlined into a function is attributed to its call site in that
// function, so a Zig stack trace shows the line in the function itself rather
// than one inside, say, std.fmt.
func (lr *lineReader) read(img *image, d *dwarf.Data, address addressFunc, srcDir, zigLibDir string) error {
	// functionAt returns the start of the function containing addr.
	functionAt := func(addr uint64) (uint64, bool) {
		i, found := slices.BinarySearchFunc(img.functions, addr, func(f function, a uint64) int { return cmp.Compare(f.start, a) })
		if found {
			return addr, true
		}
		if i > 0 && addr < img.functions[i-1].end {
			return img.functions[i-1].start, true
		}
		return 0, false
	}
	if lr.fileIndex == nil {
		lr.fileIndex = map[string]uint32{}
	}
	file := func(path string) uint32 {
		name := displayPath(path, srcDir, zigLibDir)
		fi, ok := lr.fileIndex[name]
		if !ok {
			fi = uint32(len(img.files))
			lr.fileIndex[name] = fi
			img.files = append(img.files, name)
		}
		return fi
	}
	r := d.Reader()
	for {
		entry, err := r.Next()
		if err != nil {
			return err
		}
		if entry == nil {
			return nil
		}
		if entry.Tag != dwarf.TagCompileUnit {
			r.SkipChildren()
			continue
		}
		rows, err := d.LineReader(entry)
		if err != nil || rows == nil {
			r.SkipChildren()
			continue
		}
		var sites []inlineSite
		var defines map[uint64]bool
		if entry.Children {
			if sites, defines, err = readUnit(d, r, rows.Files(), address); err != nil {
				return err
			}
		}
		var row dwarf.LineEntry
		for {
			if err := rows.Next(&row); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return err
			}
			if row.EndSequence || row.File == nil || row.Line <= 0 {
				continue
			}
			addr, ok := address(row.Address)
			if !ok {
				continue
			}
			// Only the unit defining a function describes its lines: other
			// units' rows can overlap it, left over from code the linker
			// discarded.
			if fn, ok := functionAt(addr); !ok || !defines[fn] {
				continue
			}
			l := line{addr: addr, file: file(row.File.Name), line: uint32(row.Line)}
			if site, ok := siteAt(sites, row.Address); ok {
				l.file, l.line = file(site.file), site.line
			}
			lr.lines = append(lr.lines, l)
		}
	}
}

// finish sorts the rows, and keeps one for each change of line.
func (lr *lineReader) finish(img *image) {
	slices.SortStableFunc(lr.lines, func(a, b line) int { return cmp.Compare(a.addr, b.addr) })
	img.lines = slices.CompactFunc(lr.lines, func(a, b line) bool { return a.file == b.file && a.line == b.line })
}

// inlineSite is code inlined into a function, and where the function
// called it.
type inlineSite struct {
	low, high uint64
	file      string
	line      uint32
}

// readUnit reads a compile unit's children, whose entry r just returned. It
// returns the outermost inlined calls in its functions, sorted by address in
// the debug info, and the start addresses in the image of the functions it
// defines.
func readUnit(d *dwarf.Data, r *dwarf.Reader, files []*dwarf.LineFile, address addressFunc) ([]inlineSite, map[uint64]bool, error) {
	var sites []inlineSite
	defines := map[uint64]bool{}
	var walk func(inInline bool) error
	walk = func(inInline bool) error {
		for {
			e, err := r.Next()
			if err != nil {
				return err
			}
			if e == nil || e.Tag == 0 {
				return nil
			}
			if e.Tag == dwarf.TagSubprogram {
				if low, ok := e.Val(dwarf.AttrLowpc).(uint64); ok {
					if low, ok = address(low); ok {
						defines[low] = true
					}
				}
			}
			childInline := inInline
			if e.Tag == dwarf.TagInlinedSubroutine && !inInline {
				childInline = true
				fileNum, _ := e.Val(dwarf.AttrCallFile).(int64)
				callLine, _ := e.Val(dwarf.AttrCallLine).(int64)
				if fileNum >= 0 && int(fileNum) < len(files) && files[fileNum] != nil && callLine > 0 {
					ranges, err := d.Ranges(e)
					if err != nil {
						return err
					}
					for _, rg := range ranges {
						sites = append(sites, inlineSite{rg[0], rg[1], files[fileNum].Name, uint32(callLine)})
					}
				}
			}
			if e.Children {
				if err := walk(childInline); err != nil {
					return err
				}
			}
		}
	}
	if err := walk(false); err != nil {
		return nil, nil, err
	}
	slices.SortFunc(sites, func(a, b inlineSite) int { return cmp.Compare(a.low, b.low) })
	return sites, defines, nil
}

// siteAt returns the inlined call containing addr. An inlined call that
// compiled to no instructions, such as std.mem.doNotOptimizeAway, has an
// empty range but still owns the line rows at its address.
func siteAt(sites []inlineSite, addr uint64) (inlineSite, bool) {
	i, _ := slices.BinarySearchFunc(sites, addr+1, func(s inlineSite, a uint64) int { return cmp.Compare(s.low, a) })
	for j := i - 1; j >= 0 && j >= i-8; j-- {
		if s := sites[j]; addr < s.high || (s.low == s.high && addr == s.low) {
			return s, true
		}
	}
	return inlineSite{}, false
}

// readNoreturn adds to out the start addresses of the functions the debug
// info marks noreturn, directly or through the declaration they implement.
func readNoreturn(d *dwarf.Data, address addressFunc, out map[uint64]bool) error {
	declared := map[dwarf.Offset]bool{}
	type instance struct {
		low    uint64
		origin dwarf.Offset
	}
	var instances []instance
	r := d.Reader()
	for {
		e, err := r.Next()
		if err != nil {
			return err
		}
		if e == nil {
			break
		}
		if e.Tag != dwarf.TagSubprogram {
			continue
		}
		noreturn, _ := e.Val(dwarf.AttrNoreturn).(bool)
		if noreturn {
			declared[e.Offset] = true
		}
		low, hasLow := e.Val(dwarf.AttrLowpc).(uint64)
		if hasLow {
			low, hasLow = address(low)
		}
		if !hasLow {
			continue
		}
		if noreturn {
			out[low] = true
		}
		for _, attr := range []dwarf.Attr{dwarf.AttrAbstractOrigin, dwarf.AttrSpecification} {
			if o, ok := e.Val(attr).(dwarf.Offset); ok {
				instances = append(instances, instance{low, o})
			}
		}
	}
	for _, in := range instances {
		if declared[in.origin] {
			out[in.low] = true
		}
	}
	return nil
}

// displayPath shortens a source path for stack traces, so generated files
// are the same on every machine: relative to the library's directory, or to
// Zig's library directory (std/fmt.zig, compiler_rt/memcpy.zig), else the
// file name.
func displayPath(p, srcDir, zigLibDir string) string {
	for _, dir := range []string{srcDir, zigLibDir} {
		if dir == "" {
			continue
		}
		if rel, err := filepath.Rel(dir, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.Base(p)
}
