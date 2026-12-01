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
// system call, calls or jumps through a pointer, or waits, and it can run at
// most maxInstructions, with what it calls. Without loops or recursion, the
// analysis can count them. It must never call a function bounded that is
// not: when in doubt, it says unbounded.
//
// It follows control flow from each function's entry, decoding only
// instructions that can execute, so data between instructions cannot
// mislead it. A function loops if following its control flow can reach an
// instruction again. A branch to an earlier address is not always a loop:
// compilers often share code, such as a return, that way. It follows a jump
// through a register only if it is proven to use a jump table, as many
// switches do: see registers.go.
//
// Calls to panic entry points end the call, so they count as bounded: they
// are recognized by name, and must also be marked noreturn in the debug
// info.

// verdict is the analysis's conclusion about one function.
type verdict struct {
	bounded bool
	// reason explains an unbounded verdict, e.g. "calls memcpy, which loops".
	reason string
	// most is the most instructions a bounded function can run, including
	// in what it calls.
	most int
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
	// indirect is whether it is a jump, not a call, through a register.
	indirect bool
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
	// Jump tables can lead to code that nothing else does, which can have
	// more, or change what is known at those found before. So look for them
	// until there is nothing new. What is known can only become less, so
	// that takes few passes.
	g := graph{a: a, f: f, code: code, decoded: map[uint64]instruction{}, tables: map[uint64][]uint64{}}
	for pass := 0; ; pass++ {
		order, v := g.sort()
		if !v.bounded {
			return v
		}
		changed := false
		if changed, v = g.findTables(order); !v.bounded {
			return v
		}
		if !changed {
			return a.callees(i, &g, order)
		}
		if pass == maxPasses {
			return unbounded("it has too many jump tables")
		}
	}
}

// callees is the verdict on function i, which does not loop, from what it
// calls. order must be from sort.
func (a *analyzer) callees(i int, g *graph, order []uint64) verdict {
	// The most instructions that can run from each one to the function's
	// end. What follows an instruction comes before it here.
	most := map[uint64]int{}
	for _, addr := range slices.Backward(order) {
		in := g.decoded[addr]
		n := 1
		if in.kind == call || (in.kind == jump || in.kind == branch) && !g.inside(in.target) {
			j := a.byStart[in.target]
			v := a.verdict(j)
			if !v.bounded {
				name := a.img.functions[j].name
				if v.reason == "recursion" {
					return unbounded("it recurses through %s", name)
				}
				return unbounded("it calls %s, which is unbounded: %s", name, v.reason)
			}
			n += v.most
		}
		after := 0
		next, _ := g.next(addr)
		for _, next := range next {
			after = max(after, most[next])
		}
		most[addr] = n + after
		if most[addr] > maxInstructions {
			return unbounded("it can run more than %d instructions", maxInstructions)
		}
	}
	return verdict{bounded: true, most: most[g.f.start]}
}

// maxInstructions is the most instructions a bounded function can run, so
// that fast calls take at most microseconds.
const maxInstructions = 2000

// maxPasses is how many times to look for more jump tables in a function.
const maxPasses = 50

// graph is the control flow between a function's instructions.
type graph struct {
	a       *analyzer
	f       function
	code    []byte
	decoded map[uint64]instruction
	// tables has where each jump that uses a jump table can go. Those that
	// are not in it have not been looked at yet, and go nowhere.
	tables map[uint64][]uint64
}

func (g *graph) inside(addr uint64) bool { return addr >= g.f.start && addr < g.f.end }

// next returns the instructions that can run straight after the one at
// addr. The verdict is bounded unless that cannot be known, or the
// instruction itself is not.
func (g *graph) next(addr uint64) ([]uint64, verdict) {
	in, ok := g.decoded[addr]
	if !ok {
		var err error
		if in, err = g.a.decode(g.code[addr-g.f.start:], addr); err != nil {
			return nil, unbounded("it has an instruction zigo cannot decode at %#x", addr)
		}
		g.decoded[addr] = in
	}
	fine := verdict{bounded: true}
	var next []uint64
	after := addr + uint64(in.size)
	continues := in.kind == plain || in.kind == branch || in.kind == call && !g.a.noreturn(in.target)
	if continues {
		if after >= g.f.end {
			return nil, unbounded("it runs past its end")
		}
		next = append(next, after)
	}
	_, known := g.a.byStart[in.target]
	switch in.kind {
	case jump, branch:
		if g.inside(in.target) {
			next = append(next, in.target)
		} else if !known {
			return nil, unbounded("it jumps outside any known function at %#x", addr)
		} // Otherwise, it is a tail call.
	case call:
		if !known {
			return nil, unbounded("it calls an address that is not a function start, at %#x", addr)
		}
	case stop:
		if !in.indirect {
			return nil, unbounded("%s", in.what)
		}
		next = g.tables[addr]
	}
	return next, fine
}

// sort returns every instruction that can run, so far as tables say, with
// each after all those that can run before it. If there is no such order,
// the function loops.
func (g *graph) sort() ([]uint64, verdict) {
	// This is a depth-first search, which leaves each instruction after
	// everything that can follow it.
	type step struct {
		addr uint64
		next []uint64 // Those still to look at.
	}
	state := map[uint64]int{}
	var order []uint64
	var path []step
	enter := func(addr uint64) verdict {
		next, v := g.next(addr)
		if v.bounded {
			state[addr] = visiting
			path = append(path, step{addr, next})
		}
		return v
	}
	if v := enter(g.f.start); !v.bounded {
		return nil, v
	}
	for len(path) > 0 {
		last := &path[len(path)-1]
		if len(last.next) == 0 {
			state[last.addr] = done
			order = append(order, last.addr)
			path = path[:len(path)-1]
			continue
		}
		addr := last.next[0]
		last.next = last.next[1:]
		switch state[addr] {
		case visiting:
			return nil, unbounded("it loops")
		case unvisited:
			if v := enter(addr); !v.bounded {
				return nil, v
			}
		}
	}
	slices.Reverse(order)
	return order, verdict{bounded: true}
}

// findTables works out where each jump through a register can go, and
// reports whether that is different from what tables has, which it updates.
// order must be from sort.
func (g *graph) findTables(order []uint64) (changed bool, v verdict) {
	v = verdict{bounded: true}
	if !slices.ContainsFunc(order, func(addr uint64) bool { return g.decoded[addr].indirect }) {
		return false, v
	}
	t := newTracker(g.a.img, g.a.goarch, g.f.start)
	for _, addr := range order {
		in, code, regs := g.decoded[addr], g.code[addr-g.f.start:], t.take(addr)
		after := addr + uint64(in.size)
		switch in.kind {
		case plain:
			t.plain(code, addr, regs)
			t.add(after, regs)
		case jump:
			if g.inside(in.target) {
				t.add(in.target, regs)
			}
		case branch:
			taken, not := t.branch(code, regs)
			t.add(after, not)
			if g.inside(in.target) {
				t.add(in.target, taken)
			}
		case call:
			if !g.a.noreturn(in.target) {
				t.forgetAll(regs)
				t.add(after, regs)
			}
		case stop:
			targets, ok := t.jumpTargets(code, regs)
			if !ok {
				return false, unbounded("%s", in.what)
			}
			if !slices.ContainsFunc(targets, func(addr uint64) bool { return !g.inside(addr) }) {
				// Those that are new are not in order, so they wait for
				// another pass.
				for _, target := range g.tables[addr] {
					t.add(target, regs)
				}
			} else {
				return false, unbounded("its jump table at %#x may leave the function", addr)
			}
			if !slices.Equal(targets, g.tables[addr]) {
				g.tables[addr] = targets
				changed = true
			}
		}
	}
	return changed, v
}

// noreturn reports whether addr is the start of a function that never
// returns.
func (a *analyzer) noreturn(addr uint64) bool {
	_, ok := a.byStart[addr]
	return ok && a.img.noreturn[addr]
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
			in.indirect = w&0xfffffc1f == 0xd61f0000 // BR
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
			_, bits := gpr(inst.Args[0])
			in.indirect = bits == 64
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
		e.bounded, e.unboundedReason, e.fastOn = true, "", map[string]bool{}
		if e.rows != nil || e.internal {
			// A batch is too long for a fast call, and has few calls to save.
			e.bounded = false
			continue
		}
		if e.usesIO() {
			e.bounded, e.unboundedReason = false, "it has a std.Io, so it can wait"
			if slices.ContainsFunc(patterns, func(p string) bool { return matchName(p, e.zigName()) }) {
				warnings = append(warnings, fmt.Sprintf("%s uses the regular path, as it has a std.Io, so it can wait", e.zigName()))
			}
			continue
		}
		forced := mode == "fast" || slices.ContainsFunc(patterns, func(p string) bool { return matchName(p, e.zigName()) })
		for _, t := range builtTargets(images) {
			img := images[t.String()]
			v := img.verdicts[exportAddr(img, e.name)]
			if !v.bounded && e.bounded {
				e.bounded = false
				e.unboundedReason = fmt.Sprintf("on %s, %s", t, v.reason)
			}
			e.fastOn[t.String()] = forced || mode == "auto" && v.bounded
		}
		if forced && !e.bounded {
			warnings = append(warnings, fmt.Sprintf("%s uses the fast path but is not proven bounded: %s", e.zigName(), e.unboundedReason))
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
