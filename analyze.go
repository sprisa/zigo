package main

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/arch/x86/x86asm"
)

// Boundedness analysis decides which exported functions are safe to call on
// the fast path, which skips the scheduler handoff and so must return within
// microseconds and never block.
//
// A function is bounded if nothing it can reach loops, recurses, makes a
// system call, calls or jumps through a pointer, or waits. Such code runs a
// bounded number of instructions. The analysis must never call a function
// bounded that is not: when in doubt, it says unbounded.
//
// It follows control flow from each function's entry, decoding only
// instructions that can execute, so data between instructions cannot
// mislead it. Every cycle in a function's control flow includes a branch to
// an address at or below its own, so the analysis treats any such branch as
// a loop. Calls to panic entry points end the call, so they count as
// bounded: they are recognized by name, and must also be marked noreturn in
// the debug info.

// verdict is the analysis's conclusion about one function.
type verdict struct {
	bounded bool
	// reason explains an unbounded verdict, e.g. "calls memcpy, which loops".
	reason string
}

// function's analysis states.
const (
	unvisited = iota
	visiting
	done
)

type analyzer struct {
	img     *image
	goarch  string
	byStart map[uint64]int // Function start address to index in img.functions.
	state   []int
	result  []verdict
}

// analyze returns a verdict for each function in img, by start address.
func analyze(img *image, goarch string) map[uint64]verdict {
	a := &analyzer{
		img:     img,
		goarch:  goarch,
		byStart: map[uint64]int{},
		state:   make([]int, len(img.functions)),
		result:  make([]verdict, len(img.functions)),
	}
	for i, f := range img.functions {
		a.byStart[f.start] = i
	}
	out := map[uint64]verdict{}
	for i, f := range img.functions {
		out[f.start] = a.verdict(i)
	}
	return out
}

func unbounded(format string, args ...any) verdict {
	return verdict{reason: fmt.Sprintf(format, args...)}
}

func (a *analyzer) verdict(i int) verdict {
	switch a.state[i] {
	case visiting:
		return unbounded("recursion")
	case done:
		return a.result[i]
	}
	a.state[i] = visiting
	v := a.analyzeFunction(i)
	a.state[i] = done
	a.result[i] = v
	return v
}

// panicEntry reports whether f is a panic entry point, whose calls end the
// Zig call instead of returning.
func (a *analyzer) panicEntry(f function) bool {
	if !a.img.noreturn[f.start] {
		return false
	}
	for _, prefix := range []string{"debug.FullPanic(", "debug.panic__", "debug.panicExtra", "debug.defaultPanic", "zigo.onPanic", "zigo.raise"} {
		if strings.HasPrefix(f.name, prefix) {
			return true
		}
	}
	return f.name == "debug.panic"
}

// instruction is a decoded instruction's effect on control flow.
type instruction struct {
	size int
	kind instructionKind
	// target is a direct branch or call's destination.
	target uint64
	// what names the instruction, for reasons.
	what string
}

type instructionKind int

const (
	plain  instructionKind = iota // Continues to the next instruction.
	jump                          // Goes only to target.
	branch                        // Goes to target or the next instruction.
	call                          // Calls target, then continues.
	ret                           // Returns.
	trap                          // Ends the path by crashing, like brk or ud2.
	stop                          // Cannot be proven bounded: a system call, indirect jump, wait...
)

// analyzeFunction analyzes function i's own code and, through verdict, the
// functions it calls.
func (a *analyzer) analyzeFunction(i int) verdict {
	f := a.img.functions[i]
	if a.panicEntry(f) {
		return verdict{bounded: true}
	}
	code, ok := a.img.dataAt(f.start, f.end-f.start)
	if !ok || len(code) == 0 {
		return unbounded("its code is not in the image")
	}
	seen := map[uint64]bool{}
	work := []uint64{f.start}
	push := func(addr uint64) { work = append(work, addr) }
	var callees []uint64
	for len(work) > 0 {
		addr := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[addr] {
			continue
		}
		seen[addr] = true
		if addr < f.start || addr >= f.end {
			return unbounded("its control flow leaves the function at %#x", addr)
		}
		in, err := a.decode(code[addr-f.start:], addr)
		if err != nil {
			return unbounded("it has an instruction zigo cannot decode at %#x", addr)
		}
		next := addr + uint64(in.size)
		inside := func(t uint64) bool { return t >= f.start && t < f.end }
		switch in.kind {
		case plain:
			if next >= f.end {
				return unbounded("it runs past its end")
			}
			push(next)
		case jump, branch:
			if inside(in.target) {
				if in.target <= addr {
					return unbounded("it loops")
				}
				push(in.target)
			} else if _, ok := a.byStart[in.target]; ok {
				callees = append(callees, in.target) // A tail call.
			} else {
				return unbounded("it jumps outside any known function at %#x", addr)
			}
			if in.kind == branch {
				if next >= f.end {
					return unbounded("it runs past its end")
				}
				push(next)
			}
		case call:
			callee, ok := a.byStart[in.target]
			if !ok {
				return unbounded("it calls an address that is not a function start, at %#x", addr)
			}
			callees = append(callees, in.target)
			if a.img.noreturn[a.img.functions[callee].start] {
				continue // The callee never returns here.
			}
			if next >= f.end {
				return unbounded("it runs past its end")
			}
			push(next)
		case ret, trap:
		case stop:
			return unbounded("%s", in.what)
		}
	}
	slices.Sort(callees)
	for _, c := range slices.Compact(callees) {
		j := a.byStart[c]
		if v := a.verdict(j); !v.bounded {
			name := a.img.functions[j].name
			if v.reason == "recursion" {
				return unbounded("it recurses through %s", name)
			}
			return unbounded("it calls %s, which is unbounded: %s", name, v.reason)
		}
	}
	return verdict{bounded: true}
}

func (a *analyzer) decode(code []byte, addr uint64) (instruction, error) {
	switch a.goarch {
	case "arm64":
		return decodeARM64(code, addr)
	case "amd64":
		return decodeAMD64(code, addr)
	}
	return instruction{}, fmt.Errorf("unsupported architecture %s", a.goarch)
}

// decodeARM64 classifies one A64 instruction. Only the "branches, exception
// generating and system instructions" encoding group, bits 28:26 = 101, can
// change control flow, so every instruction outside it is plain. Within it,
// anything not recognized below stops the analysis.
func decodeARM64(code []byte, addr uint64) (instruction, error) {
	if len(code) < 4 || addr%4 != 0 {
		return instruction{}, fmt.Errorf("truncated or misaligned instruction")
	}
	w := binary.LittleEndian.Uint32(code)
	in := instruction{size: 4}
	if (w>>26)&0b111 != 0b101 {
		return in, nil
	}
	rel := func(imm uint32, bits int) uint64 {
		v := int64(int32(imm<<(32-bits)) >> (32 - bits)) // Sign-extend.
		return uint64(int64(addr) + v*4)
	}
	switch {
	case w&0x7c000000 == 0x14000000: // B, BL
		in.target = rel(w&0x3ffffff, 26)
		if w>>31 == 1 {
			in.kind = call
		} else {
			in.kind = jump
		}
	case w&0x7e000000 == 0x34000000: // CBZ, CBNZ
		in.kind, in.target = branch, rel((w>>5)&0x7ffff, 19)
	case w&0x7e000000 == 0x36000000: // TBZ, TBNZ
		in.kind, in.target = branch, rel((w>>5)&0x3fff, 14)
	case w&0xff000000 == 0x54000000: // B.cond, BC.cond
		in.kind, in.target = branch, rel((w>>5)&0x7ffff, 19)
	case w&0xffe0001f == 0xd4200000: // BRK
		in.kind = trap
	case w&0xff000000 == 0xd4000000: // SVC, HVC, SMC, HLT, DCPS
		in.kind, in.what = stop, "it makes a system call"
	case w&0xfe000000 == 0xd6000000: // Branch to register
		if (w>>21)&0xf == 0b0010 { // RET, RETAA, RETAB
			in.kind = ret
		} else {
			in.kind, in.what = stop, "it jumps or calls through a register"
		}
	case w&0xfffff01f == 0xd503201f: // HINT: NOP, YIELD, WFE, WFI, SEV, pointer authentication...
		if op := (w >> 5) & 0x7f; op == 2 || op == 3 { // WFE, WFI
			in.kind, in.what = stop, "it waits for an event or interrupt"
		}
	case w&0xffffffc0 == 0xd5031000: // WFET, WFIT
		in.kind, in.what = stop, "it waits for an event or interrupt"
	case w&0xffffffe0 == 0xd5233060: // TSTART
		in.kind, in.what = stop, "it starts a hardware transaction"
	case w&0xffc00000 == 0xd5000000: // Barriers, MSR, MRS, SYS, SYSL
	default:
		in.kind, in.what = stop, fmt.Sprintf("it has a branch or system instruction zigo does not know, %#08x", w)
	}
	return in, nil
}

// decodeAMD64 classifies one x86-64 instruction.
func decodeAMD64(code []byte, addr uint64) (instruction, error) {
	inst, err := x86asm.Decode(code, 64)
	if err != nil {
		return instruction{}, err
	}
	in := instruction{size: inst.Len}
	target := func() (uint64, bool) {
		if r, ok := inst.Args[0].(x86asm.Rel); ok {
			return uint64(int64(addr) + int64(inst.Len) + int64(r)), true
		}
		return 0, false
	}
	stopWith := func(what string) (instruction, error) {
		in.kind, in.what = stop, what
		return in, nil
	}
	switch inst.Op {
	case x86asm.JMP:
		t, ok := target()
		if !ok {
			return stopWith("it jumps through a register or memory")
		}
		in.kind, in.target = jump, t
	case x86asm.JA, x86asm.JAE, x86asm.JB, x86asm.JBE, x86asm.JCXZ, x86asm.JE, x86asm.JECXZ,
		x86asm.JG, x86asm.JGE, x86asm.JL, x86asm.JLE, x86asm.JNE, x86asm.JNO, x86asm.JNP,
		x86asm.JNS, x86asm.JO, x86asm.JP, x86asm.JRCXZ, x86asm.JS,
		x86asm.LOOP, x86asm.LOOPE, x86asm.LOOPNE:
		t, ok := target()
		if !ok {
			return stopWith("it has a conditional jump zigo cannot follow")
		}
		in.kind, in.target = branch, t
	case x86asm.CALL:
		t, ok := target()
		if !ok {
			return stopWith("it calls through a register or memory")
		}
		in.kind, in.target = call, t
	case x86asm.RET:
		in.kind = ret
	case x86asm.UD0, x86asm.UD1, x86asm.UD2:
		in.kind = trap
	case x86asm.INT:
		if inst.Args[0] == x86asm.Imm(3) { // int3, a breakpoint
			in.kind = trap
			break
		}
		return stopWith("it makes a system call")
	case x86asm.SYSCALL, x86asm.SYSENTER, x86asm.SYSEXIT, x86asm.SYSRET, x86asm.INTO:
		return stopWith("it makes a system call")
	case x86asm.LCALL, x86asm.LJMP, x86asm.LRET, x86asm.IRET, x86asm.IRETD, x86asm.IRETQ:
		return stopWith("it makes a far call, jump or return")
	case x86asm.HLT, x86asm.MWAIT, x86asm.MONITOR, x86asm.XBEGIN, x86asm.XABORT, x86asm.XEND:
		return stopWith(fmt.Sprintf("it executes %s", strings.ToLower(inst.Op.String())))
	case x86asm.MOVSB, x86asm.MOVSW, x86asm.MOVSD, x86asm.MOVSQ, x86asm.STOSB, x86asm.STOSW,
		x86asm.STOSD, x86asm.STOSQ, x86asm.LODSB, x86asm.LODSW, x86asm.LODSD, x86asm.LODSQ,
		x86asm.SCASB, x86asm.SCASW, x86asm.SCASD, x86asm.SCASQ, x86asm.CMPSB, x86asm.CMPSW,
		x86asm.CMPSD, x86asm.CMPSQ, x86asm.INSB, x86asm.INSW, x86asm.INSD, x86asm.OUTSB,
		x86asm.OUTSW, x86asm.OUTSD:
		// MOVSD and CMPSD are also SSE instructions, whose F2 or F3 prefix
		// is part of the opcode; those take an XMM register.
		if repeated(inst) && !hasXMM(inst) {
			return stopWith("it repeats a string instruction, a loop")
		}
	}
	return in, nil
}

// hasXMM reports whether any of inst's arguments is an XMM register.
func hasXMM(inst x86asm.Inst) bool {
	for _, a := range inst.Args {
		if r, ok := a.(x86asm.Reg); ok && r >= x86asm.X0 && r <= x86asm.X15 {
			return true
		}
	}
	return false
}

// repeated reports whether inst has a REP, REPE or REPNE prefix.
func repeated(inst x86asm.Inst) bool {
	for _, p := range inst.Prefix {
		if p == 0 {
			break
		}
		if p&0xff == x86asm.PrefixREP&0xff || p&0xff == x86asm.PrefixREPN&0xff {
			return true
		}
	}
	return false
}

// fastPath decides, from each platform's verdicts, which exports the
// wrappers call on the fast path, and records why the rest are regular.
func fastPath(exports []export, images map[string]*image, mode string, patterns []string) ([]export, []string) {
	var warnings []string
	for i := range exports {
		e := &exports[i]
		e.bounded, e.unboundedReason = true, ""
		for _, t := range targets {
			img := images[t.goarch]
			addr := exportAddr(img, e.name)
			if v := img.verdicts[addr]; !v.bounded {
				e.bounded = false
				e.unboundedReason = fmt.Sprintf("on %s, %s", t.goarch, v.reason)
				break
			}
		}
		forced := slices.ContainsFunc(patterns, func(p string) bool { return matchName(p, e.name) })
		switch mode {
		case "fast":
			e.fast = true
		case "auto":
			e.fast = e.bounded || forced
		default:
			e.fast = forced
		}
		if e.fast && !e.bounded {
			warnings = append(warnings, fmt.Sprintf("%s uses the fast path but is not proven bounded: %s", e.name, e.unboundedReason))
		}
	}
	return exports, warnings
}

func exportAddr(img *image, name string) uint64 {
	for _, e := range img.exports {
		if e.name == name {
			return e.addr
		}
	}
	return ^uint64(0)
}

// sortedVerdicts lists an image's exports with their verdicts, for tests and
// reports.
func sortedVerdicts(img *image) []namedVerdict {
	var out []namedVerdict
	for _, e := range img.exports {
		out = append(out, namedVerdict{e.name, img.verdicts[e.addr]})
	}
	slices.SortFunc(out, func(a, b namedVerdict) int { return cmp.Compare(a.name, b.name) })
	return out
}

type namedVerdict struct {
	name string
	verdict
}
