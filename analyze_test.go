package main

import (
	"encoding/binary"
	"strings"
	"testing"
)

// The boundedness analysis must never call a function bounded that is not:
// such a function would run on the fast path and could hold up the Go
// runtime. These tests lay out hand-assembled functions in an image and
// check the analysis's verdicts, for every rule it applies.

// fn is a function in a test image.
type fn struct {
	name     string
	code     []byte
	noreturn bool
}

const testBase = 0x1000

// testImage lays out functions one after another from testBase, each
// followed by a gap, as a linker would.
func testImage(fns ...fn) *image {
	img := &image{noreturn: map[uint64]bool{}}
	addr := uint64(testBase)
	var data []byte
	for _, f := range fns {
		img.functions = append(img.functions, function{start: addr, end: addr + uint64(len(f.code)), name: f.name})
		if f.noreturn {
			img.noreturn[addr] = true
		}
		data = append(data, f.code...)
		// A gap of trap instructions between functions.
		for range 16 {
			data = append(data, 0)
		}
		addr = testBase + uint64(len(data))
	}
	img.data = data
	img.segments = []segment{{start: testBase, end: testBase + uint64(len(data)), size: uint32(len(data)), executable: true}}
	return img
}

// verdicts analyzes fns and returns the verdict for each by name.
func verdicts(t *testing.T, goarch string, fns ...fn) map[string]verdict {
	t.Helper()
	img := testImage(fns...)
	v := analyze(img, goarch)
	out := map[string]verdict{}
	for _, f := range img.functions {
		out[f.name] = v[f.start]
	}
	return out
}

// start returns the address testImage gives function i of fns.
func start(fns []fn, i int) uint64 {
	addr := uint64(testBase)
	for _, f := range fns[:i] {
		addr += uint64(len(f.code)) + 16
	}
	return addr
}

// arm64 instruction encoders. Offsets are in bytes from the instruction.
func a64(words ...uint32) []byte {
	b := make([]byte, 4*len(words))
	for i, w := range words {
		binary.LittleEndian.PutUint32(b[4*i:], w)
	}
	return b
}

func imm(off int64, bits int) uint32 { return uint32(off/4) & (1<<bits - 1) }

const (
	a64RET   = 0xd65f03c0
	a64NOP   = 0xd503201f
	a64ADD   = 0x91000400 // add x0, x0, #1
	a64SVC   = 0xd4000001
	a64HVC   = 0xd4000002
	a64BRK   = 0xd4200000
	a64BR    = 0xd61f0000 // br x0
	a64BLR   = 0xd63f0000 // blr x0
	a64BRAA  = 0xd71f0801 // braa x0, x1
	a64RETAA = 0xd65f0bff
	a64ERET  = 0xd69f03e0
	a64WFE   = 0xd503205f
	a64WFI   = 0xd503207f
	a64YIELD = 0xd503203f
	a64SEV   = 0xd503209f
	a64DMB   = 0xd5033bbf // dmb ish
	a64MRS   = 0xd53bd040 // mrs x0, tpidr_el0
	a64WFET  = 0xd5031000 // wfet x0
	a64LDXR  = 0xc85f7c01 // ldxr x1, [x0]
	a64STXR  = 0xc8027c01 // stxr w2, x1, [x0]
)

func a64B(off int64) uint32    { return 0x14000000 | imm(off, 26) }
func a64BL(off int64) uint32   { return 0x94000000 | imm(off, 26) }
func a64CBZ(off int64) uint32  { return 0xb4000000 | imm(off, 19)<<5 }
func a64CBNZ(off int64) uint32 { return 0x35000000 | imm(off, 19)<<5 | 2 } // cbnz w2
func a64TBZ(off int64) uint32  { return 0x36000000 | imm(off, 14)<<5 }
func a64TBNZ(off int64) uint32 { return 0x37000000 | imm(off, 14)<<5 }
func a64BEQ(off int64) uint32  { return 0x54000000 | imm(off, 19)<<5 }
func a64BAL(off int64) uint32  { return 0x54000000 | imm(off, 19)<<5 | 0xe }

func TestARM64Verdicts(t *testing.T) {
	bounded := []struct {
		name string
		code []byte
	}{
		{"return", a64(a64RET)},
		{"straight line", a64(a64ADD, a64ADD, a64NOP, a64RET)},
		{"return with pointer authentication", a64(a64RETAA)},
		{"system instructions that do not wait", a64(a64YIELD, a64SEV, a64DMB, a64MRS, a64RET)},
		{"forward branch", a64(a64CBZ(8), a64ADD, a64RET)},
		{"forward branches of every kind", a64(a64CBZ(8), a64NOP, a64TBZ(8), a64NOP, a64TBNZ(8), a64NOP, a64BEQ(8), a64NOP, a64BAL(8), a64NOP, a64B(8), a64NOP, a64RET)},
		{"unreachable code is not analyzed", a64(a64B(8), a64SVC, a64RET)},
		{"trap ends the path", a64(a64CBZ(8), a64BRK, a64RET)},
	}
	for _, c := range bounded {
		v := verdicts(t, "arm64", fn{name: "f", code: c.code})["f"]
		if !v.bounded {
			t.Errorf("%s: unbounded (%s), want bounded", c.name, v.reason)
		}
	}

	unbounded := []struct {
		name, reason string
		code         []byte
	}{
		{"branch to itself", "loops", a64(a64B(0))},
		{"backward B", "loops", a64(a64ADD, a64B(-4))},
		{"backward CBZ", "loops", a64(a64ADD, a64CBZ(-4), a64RET)},
		{"backward CBNZ", "loops", a64(a64ADD, a64CBNZ(-4), a64RET)},
		{"backward TBZ", "loops", a64(a64ADD, a64TBZ(-4), a64RET)},
		{"backward TBNZ", "loops", a64(a64ADD, a64TBNZ(-4), a64RET)},
		{"backward B.cond", "loops", a64(a64ADD, a64BEQ(-4), a64RET)},
		{"backward B.al", "loops", a64(a64ADD, a64BAL(-4), a64RET)},
		{"loop reached through a forward branch", "loops", a64(a64CBZ(8), a64RET, a64ADD, a64B(-4))},
		{"exclusive load and store retry loop", "loops", a64(a64LDXR, a64ADD, a64STXR, a64CBNZ(-12), a64RET)},
		{"SVC", "system call", a64(a64SVC, a64RET)},
		{"HVC", "system call", a64(a64HVC, a64RET)},
		{"system call on a branch", "system call", a64(a64CBZ(8), a64RET, a64SVC, a64RET)},
		{"BR", "register", a64(a64BR)},
		{"BLR", "register", a64(a64BLR, a64RET)},
		{"BRAA", "register", a64(a64BRAA)},
		{"ERET", "register", a64(a64ERET)},
		{"WFE", "waits", a64(a64WFE, a64RET)},
		{"WFI", "waits", a64(a64WFI, a64RET)},
		{"WFET", "waits", a64(a64WFET, a64RET)},
		{"falls off its end", "past its end", a64(a64ADD)},
		{"branch falls off its end", "outside", a64(a64CBZ(8), a64RET)},
		{"branch out of the image", "outside any known function", a64(a64B(1 << 20))},
		{"DRPS", "register", a64(0xd6bf03e0, a64RET)},
		{"unallocated branch-group encoding", "does not know", a64(0x74000000, a64RET)},
	}
	for _, c := range unbounded {
		v := verdicts(t, "arm64", fn{name: "f", code: c.code})["f"]
		if v.bounded {
			t.Errorf("%s: bounded, want unbounded", c.name)
		} else if !strings.Contains(v.reason, c.reason) {
			t.Errorf("%s: reason %q, want one mentioning %q", c.name, v.reason, c.reason)
		}
	}
}

// Regression test: the decoder once zero-extended branch offsets instead of
// sign-extending them, so every backward branch or call got a wrong target.
func TestARM64BranchTargets(t *testing.T) {
	const addr = 0x10000
	for _, c := range []struct {
		name string
		enc  func(int64) uint32
		kind instructionKind
		max  int64
	}{
		{"B", a64B, jump, 1 << 27},
		{"BL", a64BL, call, 1 << 27},
		{"CBZ", a64CBZ, branch, 1 << 20},
		{"CBNZ", a64CBNZ, branch, 1 << 20},
		{"TBZ", a64TBZ, branch, 1 << 15},
		{"TBNZ", a64TBNZ, branch, 1 << 15},
		{"B.cond", a64BEQ, branch, 1 << 20},
	} {
		for _, off := range []int64{0, 4, -4, 8, -8, 4096, -4096, c.max - 4, -c.max} {
			in, err := decodeARM64(a64(c.enc(off)), addr)
			if err != nil {
				t.Fatalf("%s %d: %v", c.name, off, err)
			}
			if want := uint64(addr + off); in.kind != c.kind || in.target != want {
				t.Errorf("%s with offset %d: kind %d, target %#x; want kind %d, target %#x", c.name, off, in.kind, in.target, c.kind, want)
			}
		}
	}
}

func TestARM64Calls(t *testing.T) {
	// helper is bounded; looper loops.
	helper := fn{name: "helper", code: a64(a64ADD, a64RET)}
	looper := fn{name: "looper", code: a64(a64B(0))}
	fns := []fn{helper, looper, {name: "placeholder"}}
	call := func(target int, self int, after ...uint32) []byte {
		off := int64(start(fns, target)) - int64(start(fns, self))
		return a64(append([]uint32{a64BL(off)}, after...)...)
	}
	tail := func(target int, self int) []byte {
		return a64(a64B(int64(start(fns, target)) - int64(start(fns, self))))
	}

	cases := []struct {
		name    string
		fns     []fn
		bounded bool
		reason  string
	}{
		{"calls a bounded function", []fn{helper, looper, {name: "f", code: call(0, 2, a64RET)}}, true, ""},
		{"tail-calls a bounded function", []fn{helper, looper, {name: "f", code: tail(0, 2)}}, true, ""},
		{"calls a loop", []fn{helper, looper, {name: "f", code: call(1, 2, a64RET)}}, false, "calls looper"},
		{"tail-calls a loop", []fn{helper, looper, {name: "f", code: tail(1, 2)}}, false, "calls looper"},
		{"calls itself", []fn{helper, looper, {name: "f", code: a64(a64BL(0), a64RET)}}, false, "recurs"},
		{"calls into another function's middle", []fn{helper, looper, {name: "f", code: a64(a64BL(int64(start(fns, 0))+4-int64(start(fns, 2))), a64RET)}}, false, "not a function start"},
	}
	for _, c := range cases {
		v := verdicts(t, "arm64", c.fns...)["f"]
		if v.bounded != c.bounded || !strings.Contains(v.reason, c.reason) {
			t.Errorf("%s: %+v, want bounded=%v with a reason mentioning %q", c.name, v, c.bounded, c.reason)
		}
	}

	// Mutual recursion: a calls b, b calls a.
	ab := []fn{{name: "a"}, {name: "b"}}
	ab[0].code = a64(0, a64RET)
	ab[1].code = a64(0, a64RET)
	ab[0].code = a64(a64BL(int64(start(ab, 1))-int64(start(ab, 0))), a64RET)
	ab[1].code = a64(a64BL(int64(start(ab, 0))-int64(start(ab, 1))), a64RET)
	for name, v := range verdicts(t, "arm64", ab...) {
		if v.bounded {
			t.Errorf("mutual recursion: %s is bounded", name)
		}
	}
}

func TestPanicEntries(t *testing.T) {
	// A panic entry point ends the call, even though it loops internally,
	// but only if the debug info marks it noreturn and its name is one of
	// std's or zigo's.
	panicLoop := a64(a64ADD, a64B(-4))
	cases := []struct {
		name     string
		noreturn bool
		bounded  bool
	}{
		{"debug.FullPanic((function 'onPanic')).outOfBounds", true, true},
		{"zigo.onPanic", true, true},
		{"debug.panicExtra__func_21", true, true},
		{"debug.FullPanic((function 'onPanic')).outOfBounds", false, false}, // Not noreturn.
		{"mylib.fatal", true, false},                                        // noreturn, but not a panic entry point.
		{"mylib.debug.FullPanic(", true, false},
	}
	for _, c := range cases {
		fns := []fn{{name: c.name, code: panicLoop, noreturn: c.noreturn}, {name: "f"}}
		fns[1].code = a64(a64CBZ(8), a64RET, a64BL(int64(start(fns, 0))-int64(start(fns, 1))-8))
		v := verdicts(t, "arm64", fns...)["f"]
		if v.bounded != c.bounded {
			t.Errorf("calling %q (noreturn %v): bounded=%v (%s), want %v", c.name, c.noreturn, v.bounded, v.reason, c.bounded)
		}
	}
}

// x86-64 instruction encoders.
func x86(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func rel32(op []byte, off int64) []byte {
	b := append([]byte{}, op...)
	return binary.LittleEndian.AppendUint32(b, uint32(int32(off-int64(len(op)+4))))
}

func rel8(op byte, off int64) []byte { return []byte{op, byte(int8(off - 2))} }

var (
	x86RET      = []byte{0xc3}
	x86NOP      = []byte{0x90}
	x86ADD      = []byte{0x48, 0x83, 0xc0, 0x01} // add rax, 1
	x86SYSCALL  = []byte{0x0f, 0x05}
	x86SYSENTER = []byte{0x0f, 0x34}
	x86INT80    = []byte{0xcd, 0x80}
	x86INT3     = []byte{0xcc}
	x86UD2      = []byte{0x0f, 0x0b}
	x86HLT      = []byte{0xf4}
	x86PAUSE    = []byte{0xf3, 0x90}
	x86MWAIT    = []byte{0x0f, 0x01, 0xc9}
	x86CALLRAX  = []byte{0xff, 0xd0}
	x86JMPRAX   = []byte{0xff, 0xe0}
	x86JMPMEM   = []byte{0xff, 0x24, 0xc5, 0, 0, 0, 0} // jmp [rax*8+0], a jump table
	x86CALLMEM  = []byte{0xff, 0x15, 0, 0, 0, 0}       // call [rip+0]
	x86REPMOVSB = []byte{0xf3, 0xa4}
	x86REPSTOSQ = []byte{0xf3, 0x48, 0xab}
	x86REPNSCAS = []byte{0xf2, 0xae}
	x86MOVSB    = []byte{0xa4}
	x86MOVSDXMM = []byte{0xf2, 0x0f, 0x10, 0xc1} // movsd xmm0, xmm1: an SSE move, not a string instruction
	x86LCALL    = []byte{0xff, 0x18}             // call far [rax]
	x86INVALID  = []byte{0x06}                   // push es, invalid in 64-bit mode
	x86XBEGIN   = []byte{0xc7, 0xf8, 0, 0, 0, 0}
)

func TestAMD64Verdicts(t *testing.T) {
	bounded := []struct {
		name string
		code []byte
	}{
		{"return", x86(x86RET)},
		{"straight line", x86(x86ADD, x86NOP, x86PAUSE, x86RET)},
		{"forward short jump", x86(rel8(0xeb, 3), x86NOP, x86RET)},
		{"forward conditional jumps", x86(rel8(0x74, 3), x86NOP, rel32([]byte{0x0f, 0x85}, 7), x86NOP, x86RET)},
		{"forward near jump", x86(rel32([]byte{0xe9}, 6), x86NOP, x86RET)},
		{"string instruction without REP", x86(x86MOVSB, x86RET)},
		{"SSE move with an F2 prefix", x86(x86MOVSDXMM, x86RET)},
		{"SSE compare with an F2 prefix", x86([]byte{0xf2, 0x0f, 0xc2, 0xc1, 0x00}, x86RET)}, // cmpeqsd xmm0, xmm1
		{"traps end the path", x86(rel8(0x74, 3), x86UD2, x86RET, x86INT3)},
		{"unreachable code is not analyzed", x86(rel8(0xeb, 4), x86SYSCALL, x86RET)},
	}
	for _, c := range bounded {
		v := verdicts(t, "amd64", fn{name: "f", code: c.code})["f"]
		if !v.bounded {
			t.Errorf("%s: unbounded (%s), want bounded", c.name, v.reason)
		}
	}

	unbounded := []struct {
		name, reason string
		code         []byte
	}{
		{"short jump to itself", "loops", x86(rel8(0xeb, 0))},
		{"backward short jump", "loops", x86(x86ADD, rel8(0xeb, -4))},
		{"backward near jump", "loops", x86(x86ADD, rel32([]byte{0xe9}, -4))},
		{"backward conditional jump", "loops", x86(x86ADD, rel8(0x75, -4), x86RET)},
		{"backward near conditional jump", "loops", x86(x86ADD, rel32([]byte{0x0f, 0x85}, -4), x86RET)},
		{"LOOP", "loops", x86(x86ADD, rel8(0xe2, -4), x86RET)},
		{"JRCXZ backward", "loops", x86(x86ADD, rel8(0xe3, -4), x86RET)},
		{"SYSCALL", "system call", x86(x86SYSCALL, x86RET)},
		{"SYSENTER", "system call", x86(x86SYSENTER, x86RET)},
		{"INT 0x80", "system call", x86(x86INT80, x86RET)},
		{"call through a register", "calls through", x86(x86CALLRAX, x86RET)},
		{"call through memory", "calls through", x86(x86CALLMEM, x86RET)},
		{"jump through a register", "jumps through", x86(x86JMPRAX)},
		{"jump table", "jumps through", x86(x86JMPMEM)},
		{"far call", "far", x86(x86LCALL, x86RET)},
		// Regression tests: repeated string instructions were once judged
		// bounded, because the check for their SSE look-alikes, MOVSD and
		// CMPSD, assumed string instructions have no arguments.
		{"REP MOVSB", "repeats", x86(x86REPMOVSB, x86RET)},
		{"REP STOSQ", "repeats", x86(x86REPSTOSQ, x86RET)},
		{"REPNE SCASB", "repeats", x86(x86REPNSCAS, x86RET)},
		{"REP MOVSQ", "repeats", x86([]byte{0xf3, 0x48, 0xa5}, x86RET)},
		{"REPE CMPSB", "repeats", x86([]byte{0xf3, 0xa6}, x86RET)},
		{"REP LODSB", "repeats", x86([]byte{0xf3, 0xac}, x86RET)},
		{"REP MOVSD, the string form", "repeats", x86([]byte{0xf3, 0xa5}, x86RET)},
		{"HLT", "hlt", x86(x86HLT, x86RET)},
		{"MWAIT", "mwait", x86(x86MWAIT, x86RET)},
		{"XBEGIN", "xbegin", x86(x86XBEGIN, x86RET)},
		{"undecodable instruction", "cannot decode", x86(x86INVALID, x86RET)},
		{"falls off its end", "past its end", x86(x86ADD)},
	}
	for _, c := range unbounded {
		v := verdicts(t, "amd64", fn{name: "f", code: c.code})["f"]
		if v.bounded {
			t.Errorf("%s: bounded, want unbounded", c.name)
		} else if !strings.Contains(v.reason, c.reason) {
			t.Errorf("%s: reason %q, want one mentioning %q", c.name, v.reason, c.reason)
		}
	}
}

func TestAMD64Calls(t *testing.T) {
	helper := fn{name: "helper", code: x86(x86ADD, x86RET)}
	looper := fn{name: "looper", code: x86(rel8(0xeb, 0))}
	fns := []fn{helper, looper, {name: "placeholder"}}
	off := func(target int) int64 { return int64(start(fns, target)) - int64(start(fns, 2)) }
	cases := []struct {
		name    string
		code    []byte
		bounded bool
		reason  string
	}{
		{"calls a bounded function", x86(rel32([]byte{0xe8}, off(0)), x86RET), true, ""},
		{"tail-calls a bounded function", x86(rel32([]byte{0xe9}, off(0))), true, ""},
		{"calls a loop", x86(rel32([]byte{0xe8}, off(1)), x86RET), false, "calls looper"},
		{"tail-calls a loop", x86(rel32([]byte{0xe9}, off(1))), false, "calls looper"},
		{"conditionally tail-calls a loop", x86(rel32([]byte{0x0f, 0x84}, off(1)), x86RET), false, "calls looper"},
		{"calls itself", x86(rel32([]byte{0xe8}, 0), x86RET), false, "recurs"},
		{"calls into a function's middle", x86(rel32([]byte{0xe8}, off(0)+1), x86RET), false, "not a function start"},
	}
	for _, c := range cases {
		v := verdicts(t, "amd64", helper, looper, fn{name: "f", code: c.code})["f"]
		if v.bounded != c.bounded || !strings.Contains(v.reason, c.reason) {
			t.Errorf("%s: %+v, want bounded=%v with a reason mentioning %q", c.name, v, c.bounded, c.reason)
		}
	}
}
