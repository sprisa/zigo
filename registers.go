package main

import (
	"encoding/binary"
	"math"
	"slices"

	"golang.org/x/arch/x86/x86asm"
)

// Compilers turn many switches into jump tables: they check that a value is
// small enough, use it to read an entry of a table, and jump to where that
// says. To follow such a jump, the analysis must know every place it can go,
// so it must know how many entries the table has. One it missed could lead
// to a loop.
//
// So it tracks what each register can hold, from the function's start. It
// follows the jump only if that proves which read-only table the target is
// from, and that a check of the value used as its index limits it.
//
// This relies on functions with loops being unbounded. In the rest, each
// instruction runs at most once, and there is an order in which each comes
// after all those that can run before it. In that order, what is known at an
// instruction is what is true after all of those. That is right if they
// include everywhere that each jump really goes. They do, because the jump
// tables this finds must in the end be the same ones the order came from: if
// a call has only gone where they say so far, what is known at its next jump
// is right, so it goes where they say too.
//
// Whatever an instruction might write is unknown afterwards, unless its
// effect is listed here. That is everything for most instructions.

// value is what a register can hold.
type value struct {
	kind valueKind
	// max is the most the register can be, and low the most its low 32 bits
	// can be, as unsigned integers.
	max, low uint64
	// Registers with the same id hold the same 64 bits, and those with the
	// same lowID the same low 32 bits. So a check of one is a check of all.
	id, lowID uint32

	// addr is the address, for address, or what the entry is added to, for
	// destination. It is in the image, which can be loaded anywhere, so it says
	// nothing about max.
	addr  uint64
	table jumpTable // For tableEntry and destination.
	shift uint32    // For destination: how far the entry is shifted left first.
}

type valueKind uint8

const (
	number      valueKind = iota // Any number up to max.
	address                      // Exactly addr.
	tableEntry                   // One of table's entries.
	destination                  // addr plus one of table's entries.
)

// jumpTable is an array of offsets to jump to.
type jumpTable struct {
	start, count uint64
	size         uint64 // Of an entry: 1, 2 or 4 bytes.
	signed       bool
}

// maxTable is the most entries a table can have. Real ones have far fewer.
const maxTable = 4096

// comparison is what the flags are from: comparing a value with a constant,
// as unsigned integers.
type comparison struct {
	valid bool
	wide  bool // Whether it compared 64 bits, rather than 32.
	id    uint32
	with  uint64
}

// registers is what is known at an instruction.
type registers struct {
	r        [32]value // By number. amd64 has 16.
	compared comparison
}

// condition is what a comparison found, as unsigned integers.
type condition uint8

const (
	otherwise condition = iota // Anything.
	below
	belowOrEqual
)

// tracker tracks registers through one function.
type tracker struct {
	img    *image
	goarch string
	lastID uint32
	// pending has what is known so far at each instruction to come.
	pending map[uint64]*registers
}

func newTracker(img *image, goarch string, start uint64) *tracker {
	t := &tracker{img: img, goarch: goarch, pending: map[uint64]*registers{}}
	first := &registers{}
	t.forgetAll(first)
	t.add(start, first)
	return t
}

// add says that the instruction at addr can be next, after r.
func (t *tracker) add(addr uint64, r *registers) {
	if old := t.pending[addr]; old != nil {
		t.join(old, r)
		return
	}
	c := *r
	t.pending[addr] = &c
}

// take returns what is known at addr, after every instruction that can run
// before it has been added.
func (t *tracker) take(addr uint64) *registers {
	r := t.pending[addr]
	delete(t.pending, addr)
	return r
}

func (t *tracker) newID() uint32 {
	t.lastID++
	return t.lastID
}

// upTo is an unknown number that is at most max.
func (t *tracker) upTo(max uint64) value {
	return value{max: max, low: min(max, math.MaxUint32), id: t.newID(), lowID: t.newID()}
}

func (t *tracker) unknown() value { return t.upTo(math.MaxUint64) }

func (t *tracker) addressOf(addr uint64) value {
	v := t.unknown()
	v.kind, v.addr = address, addr
	return v
}

// low32 is v's low 32 bits, with zeros above them.
func (t *tracker) low32(v value) value {
	return value{max: v.low, low: v.low, id: t.newID(), lowID: v.lowID}
}

func (t *tracker) forgetAll(r *registers) {
	for i := range r.r {
		r.r[i] = t.unknown()
	}
	r.compared = comparison{}
}

// join changes r to only what both r and other know.
func (t *tracker) join(r, other *registers) {
	for i := range r.r {
		a, b := &r.r[i], other.r[i]
		if *a == b {
			continue
		}
		if a.kind != b.kind || a.addr != b.addr || a.table != b.table || a.shift != b.shift {
			a.kind, a.addr, a.table, a.shift = number, 0, jumpTable{}, 0
		}
		a.max, a.low = max(a.max, b.max), max(a.low, b.low)
		if a.id != b.id {
			a.id = t.newID()
		}
		if a.lowID != b.lowID {
			a.lowID = t.newID()
		}
	}
	if r.compared != other.compared {
		r.compared = comparison{}
	}
}

// after returns r if cond is true of its comparison.
func (r registers) after(cond condition) *registers {
	c := r.compared
	if !c.valid || cond == otherwise || cond == below && c.with == 0 {
		return &r
	}
	most := c.with
	if cond == below {
		most--
	}
	for i := range r.r {
		v := &r.r[i]
		if c.wide {
			if v.id == c.id {
				v.max = min(v.max, most)
				v.low = min(v.low, v.max)
			}
		} else if v.lowID == c.id {
			v.low = min(v.low, most)
			if v.max <= math.MaxUint32 {
				v.max = min(v.max, v.low)
			}
		}
	}
	return &r
}

// load returns the result of reading size bytes at base plus size times
// index, which is at most most.
func (t *tracker) load(base value, most, size uint64, signed bool) value {
	v := t.unknown()
	if !signed {
		v = t.upTo(1<<(8*size) - 1)
	}
	if base.kind == address && most < maxTable {
		v.kind, v.table = tableEntry, jumpTable{start: base.addr, count: most + 1, size: size, signed: signed}
	}
	return v
}

// sum returns a plus b shifted left.
func (t *tracker) sum(a, b value, shift uint32) value {
	v := t.unknown()
	if shift == 0 && a.kind == tableEntry {
		a, b = b, a
	}
	if a.kind == address && b.kind == tableEntry && shift < 32 {
		v.kind, v.addr, v.table, v.shift = destination, a.addr, b.table, shift
	}
	return v
}

// targets returns every place that a jump to v can go, if it knows.
func (t *tracker) targets(v value) ([]uint64, bool) {
	if v.kind != destination {
		return nil, false
	}
	start, length := v.table.start, v.table.count*v.table.size
	end := start + length
	if end < start || !slices.ContainsFunc(t.img.segments, func(s segment) bool {
		return !s.writable && start >= s.start && end <= s.start+uint64(s.size)
	}) {
		return nil, false
	}
	// Loading the image changes these, which are 8 bytes.
	if slices.ContainsFunc(t.img.relocs, func(r uint32) bool { return uint64(r) < end && uint64(r)+8 > start }) {
		return nil, false
	}
	data, ok := t.img.dataAt(start, length)
	if !ok {
		return nil, false
	}
	var out []uint64
	for ; len(data) > 0; data = data[v.table.size:] {
		var offset int64
		switch {
		case v.table.size == 1 && !v.table.signed:
			offset = int64(data[0])
		case v.table.size == 2 && !v.table.signed:
			offset = int64(binary.LittleEndian.Uint16(data))
		case v.table.size == 4 && v.table.signed:
			offset = int64(int32(binary.LittleEndian.Uint32(data)))
		case v.table.size == 4:
			offset = int64(binary.LittleEndian.Uint32(data))
		default:
			return nil, false
		}
		out = append(out, v.addr+uint64(offset<<v.shift))
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// jumpTargets returns every place that an indirect jump can go, if it knows.
func (t *tracker) jumpTargets(code []byte, r *registers) ([]uint64, bool) {
	if t.goarch == "arm64" {
		w := binary.LittleEndian.Uint32(code)
		if w&0xfffffc1f != 0xd61f0000 { // BR
			return nil, false
		}
		return t.targets(r.r[w>>5&0x1f])
	}
	inst, err := x86asm.Decode(code, 64)
	if err != nil || inst.Op != x86asm.JMP {
		return nil, false
	}
	if i, bits := gpr(inst.Args[0]); bits == 64 {
		return t.targets(r.r[i])
	}
	return nil, false
}

// branch returns what is known after the conditional branch in code, if it
// is taken and if it is not.
func (t *tracker) branch(code []byte, r *registers) (taken, not *registers) {
	if t.goarch == "arm64" {
		if w := binary.LittleEndian.Uint32(code); w&0xff000000 == 0x54000000 { // B.cond
			switch w & 0xf {
			case 2:
				return r.after(otherwise), r.after(below)
			case 3:
				return r.after(below), r.after(otherwise)
			case 8:
				return r.after(otherwise), r.after(belowOrEqual)
			case 9:
				return r.after(belowOrEqual), r.after(otherwise)
			}
		}
		return r, r
	}
	inst, err := x86asm.Decode(code, 64)
	if err != nil {
		t.forgetAll(r)
		return r, r
	}
	switch inst.Op {
	case x86asm.JA:
		return r.after(otherwise), r.after(belowOrEqual)
	case x86asm.JAE:
		return r.after(otherwise), r.after(below)
	case x86asm.JB:
		return r.after(below), r.after(otherwise)
	case x86asm.JBE:
		return r.after(belowOrEqual), r.after(otherwise)
	case x86asm.LOOP, x86asm.LOOPE, x86asm.LOOPNE: // These also change RCX.
		t.forgetAll(r)
	}
	return r, r
}

// plain changes r to what is known after the instruction in code, at addr,
// which continues to the next one.
func (t *tracker) plain(code []byte, addr uint64, r *registers) {
	if t.goarch == "arm64" {
		t.plainARM64(binary.LittleEndian.Uint32(code), addr, r)
		return
	}
	inst, err := x86asm.Decode(code, 64)
	if err != nil {
		t.forgetAll(r)
		return
	}
	t.plainAMD64(inst, addr, r)
}

func (t *tracker) plainARM64(w uint32, addr uint64, r *registers) {
	rd, rn, rm := w&0x1f, w>>5&0x1f, w>>16&0x1f
	wide := w>>31 == 1
	set := func(i uint32, v value) {
		if i != 31 { // The stack pointer or zero.
			r.r[i] = v
		}
	}
	get := func(i uint32) value {
		if i == 31 {
			return t.unknown()
		}
		return r.r[i]
	}
	// These do not change the flags.
	switch {
	case w&0x1f000000 == 0x10000000: // ADR, ADRP
		offset := int64(int32((w>>5&0x7ffff<<2|w>>29&3)<<11) >> 11)
		if wide {
			set(rd, t.addressOf(addr&^0xfff+uint64(offset<<12)))
		} else {
			set(rd, t.addressOf(addr+uint64(offset)))
		}
		return
	case w&0x7fe0ffe0 == 0x2a0003e0: // MOV of a register
		switch {
		case rm == 31:
			set(rd, t.upTo(0))
		case wide:
			set(rd, get(rm))
		default:
			set(rd, t.low32(get(rm)))
		}
		return
	case w&0x1f800000 == 0x12800000: // MOVN, MOVZ, MOVK
		set(rd, t.unknown())
		return
	case w&0x3b000000 == 0x39000000: // Load or store, with an unsigned offset
		if w>>26&1 == 0 && w>>22&3 != 0 { // Loads a general register.
			v := t.unknown()
			if size := w >> 30; size < 3 && w>>22&3 == 1 {
				v = t.upTo(1<<(8<<size) - 1)
			}
			set(rd, v)
		}
		return
	case w&0x3b200c00 == 0x38200800: // Load or store, with an offset in a register
		if w>>26&1 == 1 || w>>22&3 == 0 {
			return
		}
		v := t.unknown()
		size, opc := w>>30, w>>22&3
		// The index must be scaled by the size, and either 64 bits, or 32
		// with zeros above them.
		most, known := uint64(math.MaxUint64), size == 0 || w>>12&1 == 1
		switch w >> 13 & 7 {
		case 2:
			most = get(rm).low
		case 3:
			most = get(rm).max
		}
		if known && (size < 3 && opc == 1 || size == 2 && opc == 2) {
			v = t.load(get(rn), most, 1<<size, opc == 2)
		}
		set(rd, v)
		return
	case w&0x3b200000 == 0x38000000: // Load or store, which can change its base
		set(rn, t.unknown())
		if w>>26&1 == 0 {
			set(rd, t.unknown())
		}
		return
	case w&0x3a000000 == 0x28000000: // Load or store of a pair, the same
		set(rn, t.unknown())
		if w>>26&1 == 0 {
			set(rd, t.unknown())
			set(w>>10&0x1f, t.unknown())
		}
		return
	}

	r.compared = comparison{}
	switch {
	case w&0x7f80001f == 0x7100001f: // CMP with a constant
		if rn == 31 {
			return
		}
		with := uint64(w >> 10 & 0xfff << (w >> 22 & 1 * 12))
		r.compared = comparison{valid: true, wide: wide, id: r.r[rn].lowID, with: with}
		if wide {
			r.compared.id = r.r[rn].id
		}
	case w&0xff800000 == 0x91000000: // ADD of a constant
		v := t.unknown()
		if a := get(rn); a.kind == address {
			v = t.addressOf(a.addr + uint64(w>>10&0xfff<<(w>>22&1*12)))
		}
		set(rd, v)
	case w&0xffe00000 == 0x8b000000: // ADD of a register, shifted left
		set(rd, t.sum(get(rn), get(rm), w>>10&0x3f))
	case w&0x1c000000 == 0x10000000, // Data processing with a constant
		w&0x0e000000 == 0x0a000000, // with registers
		w&0x0e000000 == 0x0e000000: // and with floats and vectors
		set(rd, t.unknown())
	default:
		t.forgetAll(r)
	}
}

// gpr returns the number and size in bits of a general-purpose register, or
// 0 bits if a is not one. AH, BH, CH and DH have 8 bits.
func gpr(a x86asm.Arg) (number, bits int) {
	reg, ok := a.(x86asm.Reg)
	switch {
	case !ok:
	case reg >= x86asm.AL && reg <= x86asm.BL:
		return int(reg - x86asm.AL), 8
	case reg >= x86asm.AH && reg <= x86asm.BH:
		return int(reg - x86asm.AH), 8
	case reg >= x86asm.SPB && reg <= x86asm.R15B:
		return int(reg-x86asm.SPB) + 4, 8
	case reg >= x86asm.AX && reg <= x86asm.R15W:
		return int(reg - x86asm.AX), 16
	case reg >= x86asm.EAX && reg <= x86asm.R15L:
		return int(reg - x86asm.EAX), 32
	case reg >= x86asm.RAX && reg <= x86asm.R15:
		return int(reg - x86asm.RAX), 64
	}
	return 0, 0
}

// vector reports whether a is an SSE register.
func vector(a x86asm.Arg) bool {
	reg, ok := a.(x86asm.Reg)
	return ok && reg >= x86asm.X0 && reg <= x86asm.X15
}

func (t *tracker) plainAMD64(inst x86asm.Inst, addr uint64, r *registers) {
	dst, src := inst.Args[0], inst.Args[1]
	to, toBits := gpr(dst)
	from, fromBits := gpr(src)
	mem, fromMem := src.(x86asm.Mem)
	constant, isConstant := src.(x86asm.Imm)
	_, toMem := dst.(x86asm.Mem)
	if toBits == 0 && !toMem && !vector(dst) && inst.Op != x86asm.NOP && inst.Op != x86asm.PAUSE {
		t.forgetAll(r)
		return
	}
	// Writing less than 32 bits of a register keeps the rest, and writing 32
	// makes the rest zero.
	set := func(v value) {
		switch {
		case toBits == 64:
			r.r[to] = v
		case toBits == 32:
			r.r[to] = t.low32(v)
		case toBits != 0:
			r.r[to] = t.unknown()
		}
	}

	// These do not change the flags.
	switch inst.Op {
	case x86asm.NOP, x86asm.PAUSE:
		return
	case x86asm.MOV:
		switch {
		case fromBits == toBits && toBits >= 32:
			set(r.r[from])
		case isConstant:
			set(t.upTo(uint64(constant)))
		default:
			set(t.unknown())
		}
		return
	case x86asm.MOVZX:
		v := t.unknown()
		if fromBits == 8 || fromMem && inst.MemBytes == 1 {
			v = t.upTo(math.MaxUint8)
		} else if fromBits == 16 || fromMem && inst.MemBytes == 2 {
			v = t.upTo(math.MaxUint16)
		}
		set(v)
		return
	case x86asm.MOVSXD:
		v := t.unknown()
		base, baseBits := gpr(mem.Base)
		index, indexBits := gpr(mem.Index)
		if fromMem && toBits == 64 && inst.MemBytes == 4 && mem.Segment == 0 && mem.Disp == 0 && mem.Scale == 4 &&
			baseBits == 64 && indexBits == 64 {
			v = t.load(r.r[base], r.r[index].max, 4, true)
		}
		set(v)
		return
	case x86asm.LEA:
		v := t.unknown()
		if toBits == 64 && mem.Base == x86asm.RIP && mem.Index == 0 && mem.Segment == 0 {
			v = t.addressOf(addr + uint64(inst.Len) + uint64(mem.Disp))
		}
		set(v)
		return
	case x86asm.MOVSX, x86asm.MOVAPS, x86asm.MOVUPS, x86asm.MOVAPD, x86asm.MOVUPD, x86asm.MOVDQA, x86asm.MOVDQU,
		x86asm.MOVSS, x86asm.MOVD, x86asm.MOVQ, x86asm.XORPS, x86asm.XORPD, x86asm.PXOR:
		set(t.unknown())
		return
	case x86asm.PUSH:
		r.r[4] = t.unknown()
		return
	case x86asm.POP:
		r.r[4] = t.unknown()
		set(t.unknown())
		return
	}

	r.compared = comparison{}
	switch inst.Op {
	case x86asm.CMP:
		if isConstant && toBits == 32 {
			r.compared = comparison{valid: true, id: r.r[to].lowID, with: uint64(uint32(constant))}
		} else if isConstant && toBits == 64 {
			r.compared = comparison{valid: true, wide: true, id: r.r[to].id, with: uint64(constant)}
		}
	case x86asm.TEST, x86asm.BT:
	case x86asm.ADD:
		v := t.unknown()
		if toBits == 64 && fromBits == 64 {
			v = t.sum(r.r[to], r.r[from], 0)
		}
		set(v)
	case x86asm.AND:
		v := t.unknown()
		if isConstant && toBits == 32 {
			v = t.upTo(uint64(uint32(constant)))
		} else if isConstant && toBits == 64 {
			v = t.upTo(uint64(constant))
		}
		set(v)
	case x86asm.SUB, x86asm.OR, x86asm.XOR, x86asm.SHL, x86asm.SHR, x86asm.SAR, x86asm.INC, x86asm.DEC, x86asm.NEG, x86asm.NOT,
		x86asm.SETA, x86asm.SETAE, x86asm.SETB, x86asm.SETBE, x86asm.SETE, x86asm.SETNE,
		x86asm.SETG, x86asm.SETGE, x86asm.SETL, x86asm.SETLE, x86asm.SETS, x86asm.SETNS,
		x86asm.CMOVA, x86asm.CMOVAE, x86asm.CMOVB, x86asm.CMOVBE, x86asm.CMOVE, x86asm.CMOVNE,
		x86asm.CMOVG, x86asm.CMOVGE, x86asm.CMOVL, x86asm.CMOVLE, x86asm.CMOVS, x86asm.CMOVNS:
		set(t.unknown())
	default:
		t.forgetAll(r)
	}
}
