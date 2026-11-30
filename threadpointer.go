package main

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/arch/x86/x86asm"
)

// checkThreadPointer returns an error if the library uses the thread pointer
// but has no threadlocal variables. zigo only swaps the thread pointer for
// libraries that have them, so any other use would read Go's data. With
// libc, it also shows that zigo's patch to musl reached everything.
func checkThreadPointer(img *image, goarch string) error {
	if img.threadLocals != nil {
		return nil
	}
	if users := threadPointerUsers(img, goarch); len(users) > 0 {
		return fmt.Errorf("the library uses the thread pointer, which belongs to Go's runtime, in %s.\n"+
			"If that is for stack protectors, turn them off: set stack_protector to false in build.zig, or pass -fno-stack-protector",
			summarize(users))
	}
	return nil
}

// threadPointerUsers returns the functions with an instruction that uses the
// thread pointer. It decodes all executable code, including what comes
// between functions, such as assembly without symbol sizes.
func threadPointerUsers(img *image, goarch string) []string {
	return img.users(func(code []byte, nextStart func(int) int) []int {
		return threadPointerUses(code, goarch, nextStart)
	})
}

// checkSystemCalls returns an error if a library for macOS makes system calls
// itself. They can change in any version of macOS, so only libSystem should
// make them. Zig compiles code that makes Linux's for macOS without an error,
// but there, they would be other system calls.
func checkSystemCalls(img *image, goarch string) error {
	users := img.users(func(code []byte, nextStart func(int) int) []int {
		return systemCalls(code, goarch, nextStart)
	})
	if len(users) > 0 {
		return fmt.Errorf("the library makes system calls itself, rather than through libSystem, in %s.\n"+
			"On macOS, use std.c or C functions, not std.os.linux", summarize(users))
	}
	return nil
}

// systemCalls returns the offsets of system call instructions in code. Its
// parameters are as for threadPointerUses.
func systemCalls(code []byte, goarch string, nextStart func(int) int) []int {
	var calls []int
	switch goarch {
	case "arm64":
		for off := 0; off+4 <= len(code); off += 4 {
			if binary.LittleEndian.Uint32(code[off:])&^0x1fffe0 == 0xd4000001 { // svc
				calls = append(calls, off)
			}
		}
	case "amd64":
		for off := 0; off < len(code); {
			for end := nextStart(off); off < end; {
				in, err := x86asm.Decode(code[off:end], 64)
				if err != nil {
					off++
					continue
				}
				if in.Op == x86asm.SYSCALL || in.Op == x86asm.SYSENTER || in.Op == x86asm.INT && in.Args[0] == x86asm.Imm(0x80) {
					calls = append(calls, off)
				}
				off += in.Len
			}
		}
	}
	return calls
}

// users returns the functions with the instructions that find returns. Its
// arguments and result are as for threadPointerUses.
func (img *image) users(find func(code []byte, nextStart func(int) int) []int) []string {
	var users []string
	for _, s := range img.segments {
		if !s.executable {
			continue
		}
		code, ok := img.dataAt(s.start, uint64(s.size))
		if !ok {
			continue
		}
		code = slices.Clone(code)
		for _, r := range img.dataInCode {
			if r.start >= s.start && r.start+r.size <= s.start+uint64(len(code)) {
				clear(code[r.start-s.start:][:r.size])
			}
		}
		for _, off := range find(code, func(off int) int {
			// Decoding starts again at each function, in case data between
			// them hid where instructions start.
			i, _ := slices.BinarySearchFunc(img.functions, s.start+uint64(off)+1,
				func(f function, addr uint64) int { return int(int64(f.start) - int64(addr)) })
			if i < len(img.functions) && img.functions[i].start < s.start+uint64(len(code)) {
				return int(img.functions[i].start - s.start)
			}
			return len(code)
		}) {
			users = append(users, img.nameAt(s.start+uint64(off)))
		}
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// nameAt names the function at addr.
func (img *image) nameAt(addr uint64) string {
	for _, f := range img.functions {
		if addr >= f.start && addr < f.end {
			return f.name
		}
	}
	return fmt.Sprintf("code at %#x", addr)
}

// threadPointerUses returns the offsets of the instructions in code that use
// the thread pointer. nextStart returns the first offset after its argument
// that is known to start an instruction.
func threadPointerUses(code []byte, goarch string, nextStart func(int) int) []int {
	var uses []int
	switch goarch {
	case "arm64":
		for off := 0; off+4 <= len(code); off += 4 {
			// mrs xN, tpidr_el0 and msr tpidr_el0, xN.
			switch binary.LittleEndian.Uint32(code[off:]) &^ 0x1f {
			case 0xd53bd040, 0xd51bd040:
				uses = append(uses, off)
			}
		}
	case "amd64":
		for off := 0; off < len(code); {
			end := nextStart(off)
			for off < end {
				size, fs := decodeFS(code[off:end])
				if fs {
					uses = append(uses, off)
				}
				off += size
			}
		}
	}
	return uses
}

// decodeFS decodes the amd64 instruction at the start of code, and returns
// its size and whether it uses the FS register.
func decodeFS(code []byte) (size int, fs bool) {
	in, err := x86asm.Decode(code, 64)
	if err != nil {
		// Data, or an instruction x86asm does not know, such as AVX, which
		// baseline code does not use. Find the next instruction.
		return 1, false
	}
	if strings.HasSuffix(in.Op.String(), "FSBASE") {
		return in.Len, true
	}
	for _, p := range in.Prefix {
		if p == 0 {
			break
		}
		if p&0xff == x86asm.PrefixFS {
			return in.Len, true
		}
	}
	return in.Len, false
}
