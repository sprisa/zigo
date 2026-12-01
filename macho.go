package main

import (
	"bytes"
	"cmp"
	"debug/dwarf"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// For macOS, Zig's linker makes a dynamic library, and zigo turns it into an
// image. Unlike the ELF files zigo makes for Linux, it can use functions and
// data from macOS's libSystem, such as malloc, and its debug info is in the
// object files it was linked from.

// machoImport is a pointer that the loader sets to what libSystem has for a
// name, plus addend.
type machoImport struct {
	slot   uint32
	addend int64
	name   string // As dlsym takes it.
	// weak is whether it is 0 if libSystem does not have it, such as because
	// macOS is too old, rather than an error.
	weak bool
}

// Load commands, sections' types and segments' flags that debug/macho does
// not name.
const (
	loadDyldInfo         = 0x22
	loadDyldInfoOnly     = 0x80000022
	loadDyldChained      = 0x80000034
	loadDataInCode       = 0x29
	sectionInitializers  = 0x09
	sectionInitOffsets   = 0x16
	sectionThreadData    = 0x11
	sectionThreadBSS     = 0x12
	sectionThreadVars    = 0x13
	segmentReadOnly      = 0x10 // After relocation.
	protWrite, protExec  = 2, 4
	threadVarSize        = 24 // A function, a key and an offset.
	stabFunction         = 0x24
	stabObject           = 0x66
	tlvBootstrap         = "__tlv_bootstrap"
	stubBinder           = "dyld_stub_binder"
	libSystemInstallName = "/usr/lib/libSystem.B.dylib"
)

// readMachoImage reads the library Zig linked from objects. The parameters
// are as for readImage.
func readMachoImage(path, srcDir, zigLibDir string, exports []string, signatures bool) (*image, error) {
	f, err := macho.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img := &image{auxvOffset: -1, sources: map[string]uint64{}}
	var ranges []machoRange
	for _, load := range f.Loads {
		seg, ok := load.(*macho.Segment)
		if !ok {
			continue
		}
		ranges = append(ranges, machoRange{seg.Addr, seg.Memsz})
		if seg.Name == "__LINKEDIT" || seg.Memsz == 0 {
			continue
		}
		if err := img.addMachoSegment(f, seg); err != nil {
			return nil, err
		}
	}
	if img.memSize > 1<<31 {
		return nil, errors.New("the library is larger than 2 GiB")
	}
	if libs, err := f.ImportedLibraries(); err != nil {
		return nil, err
	} else if i := slices.IndexFunc(libs, func(lib string) bool { return lib != libSystemInstallName }); i >= 0 {
		return nil, fmt.Errorf("the library uses %s; zigo only supports %s on macOS", libs[i], libSystemInstallName)
	}
	if err := img.readFixups(f, ranges); err != nil {
		return nil, err
	}
	if err := img.readMachoSections(f); err != nil {
		return nil, err
	}
	if err := img.dropSignalStack(f); err != nil {
		return nil, err
	}
	objects := img.readMachoSymbols(f, exports)

	// Each object has its own debug info.
	exported := slices.Clone(img.exports)
	found := map[uint64]bool{}
	img.noreturn = map[uint64]bool{}
	var lines lineReader
	for _, o := range objects {
		d, err := o.debugInfo()
		if err != nil {
			return nil, fmt.Errorf("%s: reading debug info: %w", o.path, err)
		}
		if d == nil {
			continue
		}
		if err := lines.read(img, d, o.address, srcDir, zigLibDir); err != nil {
			return nil, err
		}
		if err := readNoreturn(d, o.address, img.noreturn); err != nil {
			return nil, err
		}
		if err := readSignatures(d, o.address, exported, found); err != nil {
			return nil, err
		}
		if err := img.readSourceFunctions(d, o.address); err != nil {
			return nil, err
		}
	}
	lines.finish(img)
	img.useSignatures(exported, found, signatures)
	return img, nil
}

type machoRange struct{ start, size uint64 }

// addMachoSegment adds a segment to the image.
func (img *image) addMachoSegment(f *macho.File, seg *macho.Segment) error {
	if seg.Prot&protWrite != 0 && seg.Prot&protExec != 0 {
		return errors.New("the library has a writable and executable segment")
	}
	if seg.Filesz > seg.Memsz+1<<14 {
		return errors.New("malformed segment")
	}
	// The segment can start with headers, which depend on where it was
	// built, and end with tables for unwinding, which nothing uses.
	first, last := seg.Addr+seg.Memsz, seg.Addr
	var unused []*macho.Section
	for _, s := range f.Sections {
		if s.Seg != seg.Name || s.Size == 0 {
			continue
		}
		if s.Name == "__eh_frame" || s.Name == "__unwind_info" {
			unused = append(unused, s)
			continue
		}
		first, last = min(first, s.Addr), max(last, s.Addr+s.Size)
	}
	data := make([]byte, min(seg.Filesz, seg.Memsz))
	if _, err := seg.ReadAt(data, 0); err != nil && len(data) > 0 {
		return err
	}
	clear(data[:min(first-seg.Addr, uint64(len(data)))])
	for _, s := range unused {
		start := min(s.Addr-seg.Addr, uint64(len(data)))
		clear(data[start:min(start+s.Size, uint64(len(data)))])
	}
	data = data[:min(last-seg.Addr, uint64(len(data)))]
	img.segments = append(img.segments, segment{
		start: seg.Addr, end: seg.Addr + seg.Memsz,
		data: uint32(len(img.data)), size: uint32(len(data)),
		writable:   seg.Prot&protWrite != 0 && seg.Flag&segmentReadOnly == 0,
		executable: seg.Prot&protExec != 0,
	})
	img.data = append(img.data, data...)
	img.memSize = max(img.memSize, seg.Addr+seg.Memsz)
	return nil
}

// readFixups reads the pointers for the loader to set. Those into the
// library already hold an offset from the image start, as with ELF.
func (img *image) readFixups(f *macho.File, segments []machoRange) error {
	link := f.Segment("__LINKEDIT")
	if link == nil {
		return errors.New("the library has no __LINKEDIT segment")
	}
	// read returns size bytes at an offset in the file.
	read := func(off, size uint32) ([]byte, error) {
		if size == 0 {
			return nil, nil
		}
		if uint64(off) < link.Offset || uint64(off)+uint64(size) > link.Offset+link.Filesz {
			return nil, errors.New("malformed load command")
		}
		data := make([]byte, size)
		_, err := link.ReadAt(data, int64(uint64(off)-link.Offset))
		return data, err
	}
	var info []byte
	for _, load := range f.Loads {
		raw := load.Raw()
		if len(raw) < 8 {
			continue
		}
		switch f.ByteOrder.Uint32(raw) {
		case loadDyldInfo, loadDyldInfoOnly:
			info = raw
		case loadDyldChained:
			return errors.New("the library has chained fixups, which zigo does not support")
		case loadDataInCode:
			if len(raw) < 16 {
				return errors.New("malformed load command")
			}
			data, err := read(f.ByteOrder.Uint32(raw[8:]), f.ByteOrder.Uint32(raw[12:]))
			if err != nil {
				return err
			}
			// Each is an offset in the file, which starts with __TEXT, a
			// 16-bit size, and a kind.
			for ; len(data) >= 8; data = data[8:] {
				img.dataInCode = append(img.dataInCode, machoRange{
					uint64(binary.LittleEndian.Uint32(data)), uint64(binary.LittleEndian.Uint16(data[4:])),
				})
			}
		}
	}
	if info == nil {
		return nil
	}
	if len(info) < 48 {
		return errors.New("malformed dyld info")
	}
	// Each table is an offset in the file and a size: the pointers into the
	// library, then those to other libraries: normal, weak, and lazy ones.
	table := func(i int) ([]byte, error) {
		return read(f.ByteOrder.Uint32(info[8+8*i:]), f.ByteOrder.Uint32(info[12+8*i:]))
	}
	imports := map[uint32]machoImport{}
	for _, i := range []int{1, 3} {
		data, err := table(i)
		if err != nil {
			return err
		}
		if err := decodeBinds(data, i == 3, segments, func(im machoImport) { imports[im.slot] = im }); err != nil {
			return err
		}
	}
	data, err := table(0)
	if err != nil {
		return err
	}
	if err := decodeRebases(data, segments, func(slot uint32) {
		// Lazy imports' pointers first lead to code that finds them when they
		// are used. zigo finds them all when it loads the library.
		if _, ok := imports[slot]; !ok {
			img.relocs = append(img.relocs, slot)
		}
	}); err != nil {
		return err
	}
	slices.Sort(img.relocs)
	img.relocs = slices.Compact(img.relocs)
	for _, slot := range img.relocs {
		if _, ok := img.dataAt(uint64(slot), 8); !ok {
			return fmt.Errorf("the pointer at %#x is outside the image's data", slot)
		}
	}
	for _, im := range imports {
		// The loader sets threadlocal variables' functions, and nothing uses
		// the function that finds lazy imports.
		if im.name != tlvBootstrap && im.name != stubBinder {
			im.name = strings.TrimPrefix(im.name, "_")
			if err := checkImport(im); err != nil {
				return err
			}
			img.imports = append(img.imports, im)
		}
		slot, ok := img.dataAt(uint64(im.slot), 8)
		if !ok {
			return fmt.Errorf("the pointer to %s at %#x is outside the image's data", im.name, im.slot)
		}
		clear(slot)
	}
	slices.SortFunc(img.imports, func(a, b machoImport) int { return cmp.Compare(a.slot, b.slot) })
	names := map[string]bool{}
	for _, im := range img.imports {
		if !names[im.name] {
			names[im.name] = true
			img.libcFunctions = append(img.libcFunctions, im.name)
		}
	}
	slices.Sort(img.libcFunctions)
	return nil
}

// checkImport returns an error if an import does not fit in an image.
func checkImport(im machoImport) error {
	if im.addend != int64(int32(im.addend)) {
		return fmt.Errorf("the pointer to %s at %#x has too large an offset, %d", im.name, im.slot, im.addend)
	}
	return nil
}

// fixupReader reads dyld's compressed tables of pointers.
type fixupReader struct {
	rest     []byte
	segments []machoRange
	// segment and offset are where the next pointer is.
	segment int
	offset  uint64
	err     error
}

func (r *fixupReader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("malformed dyld info: "+format, args...)
	}
	r.rest = nil
}

func (r *fixupReader) byte() byte {
	if len(r.rest) == 0 {
		r.fail("it ends early")
		return 0
	}
	b := r.rest[0]
	r.rest = r.rest[1:]
	return b
}

func (r *fixupReader) uleb() uint64 {
	v, n := binary.Uvarint(r.rest)
	if n <= 0 {
		r.fail("a bad number")
		return 0
	}
	r.rest = r.rest[n:]
	return v
}

func (r *fixupReader) sleb() int64 {
	var v int64
	for shift := 0; shift < 64; shift += 7 {
		b := r.byte()
		v |= int64(b&0x7f) << shift
		if b&0x80 == 0 {
			if b&0x40 != 0 && shift+7 < 64 {
				v |= -1 << (shift + 7)
			}
			return v
		}
	}
	r.fail("a bad number")
	return 0
}

func (r *fixupReader) text() string {
	i := bytes.IndexByte(r.rest, 0)
	if i < 0 {
		r.fail("a name does not end")
		return ""
	}
	s := string(r.rest[:i])
	r.rest = r.rest[i+1:]
	return s
}

// slot returns where the next pointer is, and moves past it and skip more
// bytes.
func (r *fixupReader) slot(skip uint64) uint32 {
	if r.segment < 0 || r.segment >= len(r.segments) || r.offset > r.segments[r.segment].size ||
		r.segments[r.segment].size-r.offset < 8 {
		r.fail("a pointer is outside its segment")
		return 0
	}
	at := r.segments[r.segment].start + r.offset
	if at >= 1<<31 {
		r.fail("a pointer is too far")
	}
	r.offset += 8 + skip // Offsets can be negative, as very large numbers.
	return uint32(at)
}

// repeat calls f n times, until there is an error.
func (r *fixupReader) repeat(n uint64, f func()) {
	for ; n > 0 && r.err == nil; n-- {
		f()
	}
}

const pointerFixup = 1 // The only type that 64-bit platforms use.

// decodeRebases calls add with each pointer into the library.
func decodeRebases(table []byte, segments []machoRange, add func(slot uint32)) error {
	r := &fixupReader{rest: table, segments: segments, segment: -1}
	next := func(skip uint64) func() {
		return func() {
			if slot := r.slot(skip); r.err == nil {
				add(slot)
			}
		}
	}
	for len(r.rest) > 0 {
		op := r.byte()
		imm := uint64(op & 0x0f)
		switch op & 0xf0 {
		case 0x00: // DONE
			return r.err
		case 0x10: // SET_TYPE_IMM
			if imm != pointerFixup {
				r.fail("pointers of type %d", imm)
			}
		case 0x20: // SET_SEGMENT_AND_OFFSET_ULEB
			r.segment, r.offset = int(imm), r.uleb()
		case 0x30: // ADD_ADDR_ULEB
			r.offset += r.uleb()
		case 0x40: // ADD_ADDR_IMM_SCALED
			r.offset += imm * 8
		case 0x50: // DO_REBASE_IMM_TIMES
			r.repeat(imm, next(0))
		case 0x60: // DO_REBASE_ULEB_TIMES
			r.repeat(r.uleb(), next(0))
		case 0x70: // DO_REBASE_ADD_ADDR_ULEB
			next(r.uleb())()
		case 0x80: // DO_REBASE_ULEB_TIMES_SKIPPING_ULEB
			n := r.uleb()
			r.repeat(n, next(r.uleb()))
		default:
			r.fail("unknown operation %#x", op)
		}
	}
	return r.err
}

// decodeBinds calls add with each pointer to another library.
func decodeBinds(table []byte, lazy bool, segments []machoRange, add func(machoImport)) error {
	r := &fixupReader{rest: table, segments: segments, segment: -1}
	var im machoImport
	next := func(skip uint64) func() {
		return func() {
			im.slot = r.slot(skip)
			if im.name == "" {
				r.fail("a pointer has no name")
			}
			if r.err == nil {
				add(im)
			}
		}
	}
	for len(r.rest) > 0 {
		op := r.byte()
		imm := uint64(op & 0x0f)
		switch op & 0xf0 {
		case 0x00: // DONE, or in the lazy table, the end of one pointer.
			if !lazy {
				return r.err
			}
		case 0x10, 0x30: // SET_DYLIB_ORDINAL_IMM, SET_DYLIB_SPECIAL_IMM
			// It can only be libSystem.
		case 0x20: // SET_DYLIB_ORDINAL_ULEB
			r.uleb()
		case 0x40: // SET_SYMBOL_TRAILING_FLAGS_IMM
			im.weak = imm&1 != 0
			im.name = r.text()
		case 0x50: // SET_TYPE_IMM
			if imm != pointerFixup {
				r.fail("pointers of type %d", imm)
			}
		case 0x60: // SET_ADDEND_SLEB
			im.addend = r.sleb()
		case 0x70: // SET_SEGMENT_AND_OFFSET_ULEB
			r.segment, r.offset = int(imm), r.uleb()
		case 0x80: // ADD_ADDR_ULEB
			r.offset += r.uleb()
		case 0x90: // DO_BIND
			next(0)()
		case 0xa0: // DO_BIND_ADD_ADDR_ULEB
			next(r.uleb())()
		case 0xb0: // DO_BIND_ADD_ADDR_IMM_SCALED
			next(imm * 8)()
		case 0xc0: // DO_BIND_ULEB_TIMES_SKIPPING_ULEB
			n := r.uleb()
			r.repeat(n, next(r.uleb()))
		default:
			r.fail("unknown operation %#x", op)
		}
	}
	return r.err
}

// readMachoSections finds the threadlocal variables and initializers.
func (img *image) readMachoSections(f *macho.File) error {
	var start, fileEnd, end uint64
	align := uint64(1)
	var vars []*macho.Section
	for _, s := range f.Sections {
		if s.Size == 0 {
			continue
		}
		switch s.Flags & machoSectionType {
		case sectionThreadData, sectionThreadBSS:
			if end == 0 {
				start, fileEnd = s.Addr, s.Addr
			}
			if s.Addr < end {
				return errors.New("the threadlocal sections are out of order")
			}
			if s.Flags&machoSectionType == sectionThreadData {
				fileEnd = s.Addr + s.Size
			}
			end = s.Addr + s.Size
			align = max(align, 1<<s.Align)
		case sectionThreadVars:
			if s.Size%threadVarSize != 0 {
				return errors.New("malformed threadlocal variables")
			}
			vars = append(vars, s)
		case sectionInitializers:
			data, ok := img.dataAt(s.Addr, s.Size)
			if !ok || s.Size%8 != 0 {
				return errors.New("malformed initializers")
			}
			for ; len(data) > 0; data = data[8:] {
				img.initializers = append(img.initializers, binary.LittleEndian.Uint64(data))
			}
		case sectionInitOffsets:
			return errors.New("the library has __init_offsets, which zigo does not support")
		}
		if s.Name == "__mod_term_func" {
			return errors.New("the library has __mod_term_func, which zigo does not run")
		}
	}
	if len(vars) == 0 {
		return nil
	}
	if len(vars) > 1 || end == 0 {
		return errors.New("malformed threadlocal variables")
	}
	img.threadLocals = &threadLocalSegment{
		start: start, fileSize: fileEnd - start, memSize: end - start, align: align,
		vars: vars[0].Addr, varsCount: vars[0].Size / threadVarSize,
	}
	return nil
}

// signalStack is the signal stack that Zig gives each thread it starts. It is
// 256 KiB by default, which would be too much to clear for each call. On
// macOS, code for starting threads is often in the library, but
// pthread_create never starts any: see zig/libc/darwin.zig.
const signalStack = "Thread.maybeAttachSignalStack.global.signal_stack"

// droppedVar is the offset of a threadlocal variable that has no memory. The
// loader gives it no function either, so code that uses it crashes.
const droppedVar = ^uint64(0)

// dropSignalStack leaves signalStack out of the threadlocal variables, and
// moves those after it to where it was.
func (img *image) dropSignalStack(f *macho.File) error {
	tl := img.threadLocals
	if tl == nil || f.Symtab == nil {
		return nil
	}
	i := slices.IndexFunc(f.Symtab.Syms, func(s macho.Symbol) bool {
		return machoName(s.Name) == signalStack && s.Type&machoStab == 0 && s.Value >= tl.vars && s.Value < tl.vars+tl.varsCount*threadVarSize
	})
	if i < 0 {
		return nil
	}
	dropped := (f.Symtab.Syms[i].Value - tl.vars) / threadVarSize
	vars, ok := img.dataAt(tl.vars, tl.varsCount*threadVarSize)
	if !ok {
		return errors.New("malformed threadlocal variables")
	}
	offsetOf := func(i uint64) []byte { return vars[i*threadVarSize+16:][:8] }
	start, end := binary.LittleEndian.Uint64(offsetOf(dropped)), tl.memSize
	for i := range tl.varsCount {
		if offset := binary.LittleEndian.Uint64(offsetOf(i)); offset > start {
			end = min(end, offset)
		}
	}
	if start < tl.fileSize || end < start {
		return nil // It has an initial value, so it is not what this expects.
	}
	// Moving the others by a multiple of their alignment keeps it.
	size := (end - start) &^ (tl.align - 1)
	for i := range tl.varsCount {
		if offset := binary.LittleEndian.Uint64(offsetOf(i)); offset > start {
			binary.LittleEndian.PutUint64(offsetOf(i), offset-size)
		}
	}
	binary.LittleEndian.PutUint64(offsetOf(dropped), droppedVar)
	tl.memSize -= size
	return nil
}

// machoObject is an object file that the library was linked from.
type machoObject struct {
	path string
	// functions are where the linker put its functions, by name.
	functions map[string]uint64
	// moved has the same, by address in the object, sorted, once debugInfo
	// has read it.
	moved []movedFunction
}

type movedFunction struct{ from, to, size uint64 }

// readMachoSymbols finds the functions and exports. It returns the objects
// the library was linked from that have debug info.
func (img *image) readMachoSymbols(f *macho.File, exports []string) []*machoObject {
	if f.Symtab == nil {
		return nil
	}
	isCode := func(sect uint8) bool {
		return sect > 0 && int(sect) <= len(f.Sections) && f.Sections[sect-1].Name == "__text"
	}
	var objects []*machoObject
	sizes := map[uint64]uint64{}
	names := map[uint64][]string{}
	current := ""
	var start uint64
	for _, s := range f.Symtab.Syms {
		name := machoName(s.Name)
		switch {
		case s.Type == stabObject:
			objects = append(objects, &machoObject{path: s.Name, functions: map[string]uint64{}})
		case s.Type == stabFunction && s.Name != "":
			current, start = s.Name, s.Value
		case s.Type == stabFunction && current != "" && len(objects) > 0:
			// The second of a pair has the function's size.
			sizes[start] = s.Value
			objects[len(objects)-1].functions[current] = start
			current = ""
		case s.Type&machoStab == 0 && s.Type&machoTypeMask == machoSection && strings.HasPrefix(name, sourcePrefix):
			img.sources[name] = s.Value
		case s.Type&machoStab != 0 || s.Type&machoTypeMask != machoSection || !isCode(s.Sect):
		case strings.HasPrefix(name, "ltmp"):
			// Where a section starts in an object, rather than a function.
		default:
			names[s.Value] = append(names[s.Value], name)
			if s.Type&machoExternal != 0 && s.Type&machoPrivate == 0 && slices.Contains(exports, name) {
				img.exports = append(img.exports, export{name: name, addr: s.Value})
			}
		}
	}
	// Mach-O does not have sizes for symbols, so without debug info, a
	// function ends where the next starts.
	var starts []uint64
	var codeEnd uint64
	for _, s := range f.Sections {
		if s.Name == "__text" {
			codeEnd = s.Addr + s.Size
		}
	}
	for addr := range names {
		starts = append(starts, addr)
	}
	slices.Sort(starts)
	for i, addr := range starts {
		end := codeEnd
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		if size := sizes[addr]; size > 0 {
			end = min(end, addr+size)
		}
		for _, name := range names[addr] {
			img.functions = append(img.functions, function{addr, end, name})
		}
	}
	img.sortFunctions()
	return objects
}

// debugInfo returns the object's debug info, or nil if it has none.
func (o *machoObject) debugInfo() (*dwarf.Data, error) {
	f, err := macho.Open(o.path)
	if err != nil {
		// Such as one in a library that Zig added, for compiler-rt.
		return nil, nil
	}
	defer f.Close()
	if f.Symtab == nil || f.Section("__debug_info") == nil {
		return nil, nil
	}
	var starts []uint64
	for _, s := range f.Symtab.Syms {
		if s.Type&machoStab != 0 || s.Type&machoTypeMask != machoSection || s.Sect == 0 || int(s.Sect) > len(f.Sections) {
			continue
		}
		section := f.Sections[s.Sect-1]
		if section.Flags&machoInstructions == 0 {
			continue
		}
		starts = append(starts, s.Value, section.Addr+section.Size)
		if to, ok := o.functions[s.Name]; ok {
			o.moved = append(o.moved, movedFunction{from: s.Value, to: to})
		}
	}
	slices.Sort(starts)
	slices.SortFunc(o.moved, func(a, b movedFunction) int { return cmp.Compare(a.from, b.from) })
	for i := range o.moved {
		m := &o.moved[i]
		if next, _ := slices.BinarySearch(starts, m.from+1); next < len(starts) {
			m.size = starts[next] - m.from
		}
	}
	return f.DWARF()
}

// address returns where the linker put the code at addr in the object. It
// returns false if it left it out.
func (o *machoObject) address(addr uint64) (uint64, bool) {
	i, found := slices.BinarySearchFunc(o.moved, addr, func(m movedFunction, a uint64) int { return cmp.Compare(m.from, a) })
	if !found {
		i--
	}
	if i < 0 || addr-o.moved[i].from >= o.moved[i].size {
		return 0, false
	}
	return addr - o.moved[i].from + o.moved[i].to, true
}
