package main

import (
	"fmt"
	"go/ast"
	"slices"
	"strconv"
	"strings"
)

// A layout is everything a library's image and its Go runtime must agree on:
// how a Zig stack's slot is laid out, and the record in it that the call
// routine writes and Zig's panic handler reads.
//
// This is its only definition. zigo writes it as Go constants for the
// library's copy of the runtime, whose assembly uses them too, and as Zig
// and C constants for the code it builds into the image. zig/layout.go is
// the default layout: TestLayoutFile keeps it up to date.
type layout struct {
	stackSize uint64
}

const defaultStackSize = 1 << 20

// auxvSlots is the size of zigo.zig's zigo_auxv, in words.
const auxvSlots = 32

const (
	threadLocalsReserve = 16 << 10
	libcReserve         = 8 << 10
	// minGuard covers pages of 4, 16 and 64 KiB.
	minGuard = 64 << 10
)

// slotSize is the smallest power of two that holds the stack, its areas and
// a guard. A power of two lets code find the slot by masking an address.
func (l layout) slotSize() uint64 {
	size := uint64(1)
	for size < l.stackSize+threadLocalsReserve+libcReserve+minGuard {
		size *= 2
	}
	return size
}

// panicInfoSize is the size of the panic record.
const panicInfoSize = 2048

// ioConstants are those that only libraries with functions that have a
// std.Io need.
func (l layout) ioConstants() []layoutConst {
	return []layoutConst{
		{"ioTaskAt", 1624, "Where the panic record has the state of a call that has a std.Io, which starts with Zig's stack pointer while it is paused."},
		{"ioPaused", 2, "What a paused call has instead of whether it panicked, which is 0 or 1."},
	}
}

// layoutConst is a constant in the layout. Its name is in Go's style.
type layoutConst struct {
	name  string
	value uint64
	doc   string
}

func (l layout) constants() []layoutConst {
	slot := l.slotSize()
	return []layoutConst{
		{"slotSize", slot, "The size of a stack's slot, and its alignment."},
		{"stackSize", l.stackSize, "The size of the stack, with the panic record at its top."},
		{"threadLocalsReserve", threadLocalsReserve, "The size of the thread-locals area, after the stack."},
		{"libcReserve", libcReserve, "The size of libc's area, which ends the slot."},

		{"panicInfoAt", slot - libcReserve - threadLocalsReserve - panicInfoSize, "Where the panic record is in the slot."},
		{"panicInfoSize", panicInfoSize, "The size of the panic record. Offsets in it follow. It starts with a frame record of two zeros, which ends the frame pointers' chain."},
		{"panicMagicAt", 16, "Holds panicMagic."},
		{"panicGoSP", 24, "Go's registers, for returning to Go after a panic."},
		{"panicResumePC", 32, ""},
		{"panicGoLR", 40, ""},
		{"panicGoFP", 48, ""},
		{"panicGoG", 56, ""},
		{"panicMessageLen", 64, "What zigo.zig reports."},
		{"panicTraceLen", 72, ""},
		{"panicTrace", 80, ""},
		{"panicMessage", 336, ""},
		{"callThreadPointer", 1600, "What the call routine saves during calls that change the thread pointer."},
		{"callSignalMask", 1608, ""},
		{"callAllSignals", 1616, ""},

		{"panicMagic", 0x7a69676f70616e63, "Marks a panic record: \"zigopanc\"."},
		{"panicMaxTrace", 32, "The most return addresses in a panic record."},
		{"panicMaxMessage", 1024, "The most bytes of a message in a panic record."},

		{"libcSpecificAt", slot - 8192, "Where pthread_setspecific's values are in the slot."},
		{"libcThreadPointerAt", slot - 4096, "Where musl's thread pointer points in the slot."},
		{"libcArenaHintAt", slot - 2048, "Where malloc.zig's arena hint is in the slot."},

		{"auxvSlots", auxvSlots, "The size of zigo.zig's zigo_auxv, in words."},

		{"rowsBatchSize", 96, "The size of what a call for a batch of rows reads and writes, which starts with 8 words."},
		{"rowsStatusAt", 64, "Where it has one of these statuses."},
		{"rowsMore", 0, "There can be more rows."},
		{"rowsHeld", 1, "The next row's text does not fit."},
		{"rowsEnd", 2, "There are no more rows."},
		{"rowsFailed", 3, "Zig returned an error."},
	}
}

// value returns the constant named name.
func (l layout) value(name string) uint64 {
	for _, c := range slices.Concat(l.constants(), l.ioConstants()) {
		if c.name == name {
			return c.value
		}
	}
	panic("no layout constant " + name)
}

// goSource is the layout as Go, starting with the comment header. io is
// whether it has ioConstants.
func (l layout) goSource(header string, io bool) ([]byte, error) {
	constants := l.constants()
	if io {
		constants = append(constants, l.ioConstants()...)
	}
	s := newSource()
	s.comment(header)
	s.blank()
	return s.print("zig", func() []ast.Decl {
		doc := s.comment(wrapComment("The layout of a Zig stack's slot, which the library's image depends on: " +
			"see stack_native.go. The assembly uses these through go_asm.h.")...)
		var names, docs []string
		var values []ast.Expr
		for _, c := range constants {
			names, docs = append(names, c.name), append(docs, c.doc)
			v := intLit(c.value)
			if c.name == "panicMagic" {
				v.Value = fmt.Sprintf("%#x", c.value)
			}
			values = append(values, v)
		}
		return []ast.Decl{s.constBlock(doc, names, values, docs)}
	})
}

// zigSource is the layout as a Zig file, with names in Zig's style.
func (l layout) zigSource() string {
	var b strings.Builder
	b.WriteString("//! Generated by zigo: see layout.go at the root of its repository.\n\n")
	for _, c := range slices.Concat(l.constants(), l.ioConstants()) {
		fmt.Fprintf(&b, "pub const %s = %d;\n", snakeCase(c.name), c.value)
	}
	return b.String()
}

// cSource is the layout as a C header, with names like ZIGO_SLOT_SIZE.
func (l layout) cSource() string {
	var b strings.Builder
	b.WriteString("// Generated by zigo: see layout.go at the root of its repository.\n\n")
	for _, c := range l.constants() {
		fmt.Fprintf(&b, "#define ZIGO_%s %dUL\n", strings.ToUpper(snakeCase(c.name)), c.value)
	}
	return b.String()
}

// snakeCase turns panicGoSP into panic_go_sp.
func snakeCase(name string) string {
	var b strings.Builder
	for i, r := range name {
		upper := r >= 'A' && r <= 'Z'
		if upper && (name[i-1] < 'A' || name[i-1] > 'Z') {
			b.WriteByte('_')
		}
		b.WriteString(strings.ToLower(string(r)))
	}
	return b.String()
}

// parseStackSize parses a stack size such as 256K or 8M.
func parseStackSize(s string) (uint64, error) {
	digits, unit := s, uint64(1)
	switch {
	case strings.HasSuffix(s, "K"):
		digits, unit = s[:len(s)-1], 1<<10
	case strings.HasSuffix(s, "M"):
		digits, unit = s[:len(s)-1], 1<<20
	}
	n, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("bad stack size %q; want one such as 256K or 8M", s)
	}
	size := n * unit
	if size < 64<<10 || size > 1<<30 || size%(64<<10) != 0 {
		return 0, fmt.Errorf("bad stack size %q; want a multiple of 64K, from 64K to 1024M", s)
	}
	return size, nil
}
