package main

import (
	"encoding/binary"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/arch/arm64/arm64asm"
)

// errHiddenResult is why zigo cannot call a function that usesHiddenResult
// finds.
const errHiddenResult = "result: it is in memory, and Zig's debug info does not have its type; return it through a pointer parameter"

// usesHiddenResult reports whether the function at addr, in an arm64 image,
// writes its result where its caller says, in x8. Zig's debug info says such
// functions return nothing. Calling one as if it did would write its result
// to whatever address x8 had, and on amd64, the hidden address also moves
// every parameter to another register.
//
// Functions that return nothing have no use for x8's value from their
// caller. So this looks for code that reads it before anything else is
// written to it, in the function, and in those it calls or jumps to first:
// they can be given the same address. It does not follow calls through
// registers, so it could miss an optimized function that only passes x8 on
// to one. Signatures come from Debug builds, which save x8 at the start.
func (img *image) usesHiddenResult(addr uint64) bool {
	seen := map[uint64]bool{}
	todo := []uint64{addr}
	for len(todo) > 0 {
		pc := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for !seen[pc] {
			seen[pc] = true
			code, ok := img.dataAt(pc, 4)
			if !ok {
				break
			}
			reads, writes := usesX8(code)
			if reads {
				return true
			}
			if writes {
				break
			}
			in, err := decodeARM64(code, pc)
			if err != nil {
				break
			}
			if in.kind == jump || in.kind == call || in.kind == branch {
				todo = append(todo, in.target)
			}
			if in.kind != plain && in.kind != branch {
				break // Calls do not preserve x8.
			}
			pc += 4
		}
	}
	return false
}

var x8 = regexp.MustCompile(`\b[xw]8\b`)

// usesX8 reports whether an arm64 instruction reads and writes x8. If it
// cannot tell, it says that it reads it.
func usesX8(code []byte) (reads, writes bool) {
	inst, err := arm64asm.Decode(code)
	if err != nil {
		// Where instructions have registers, if they do.
		w := binary.LittleEndian.Uint32(code)
		for _, shift := range []int{0, 5, 10, 16} {
			reads = reads || (w>>shift)&0x1f == 8
		}
		return reads, false
	}
	op, operands, _ := strings.Cut(strings.ToLower(arm64asm.GNUSyntax(inst)), " ")
	args := strings.Split(operands, ",")
	results := 1
	switch {
	case strings.HasPrefix(op, "stxr") || strings.HasPrefix(op, "stlxr") || strings.HasPrefix(op, "stxp") || strings.HasPrefix(op, "stlxp"):
		// The result is whether it stored anything.
	case strings.HasPrefix(op, "st") || slices.Contains([]string{"cmp", "cmn", "tst", "ccmp", "ccmn", "cbz", "cbnz",
		"tbz", "tbnz", "br", "blr", "ret", "msr", "prfm", "prfum", "fcmp", "fcmpe"}, op):
		results = 0
	case strings.HasPrefix(op, "ldp") || strings.HasPrefix(op, "ldxp") || strings.HasPrefix(op, "ldaxp") || op == "ldnp":
		results = 2
	}
	for i, arg := range args {
		if !x8.MatchString(arg) {
			continue
		}
		if i < results {
			writes = true
			// These keep some of the register's bits.
			reads = reads || slices.Contains([]string{"movk", "bfi", "bfxil", "bfm", "bfc"}, op)
		} else {
			reads = true
		}
	}
	return reads, writes
}
