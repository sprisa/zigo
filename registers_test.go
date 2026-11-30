package main

import (
	"encoding/binary"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/arch/arm64/arm64asm"
	"golang.org/x/arch/x86/x86asm"
)

// Each of these tests starts from a jump table that the analysis can prove,
// and changes something that the proof needs. If it still called the
// function bounded, it could miss a place that the jump goes.

// tableTest is a function at testBase, and a table.
type tableTest struct {
	code  []byte
	table []byte
	// writable puts the table in a writable segment, and relocated makes
	// loading the image change it.
	writable, relocated bool
}

// tableAt is where the table is.
const tableAt = testBase + 0x1000

func (c tableTest) verdict(goarch string) verdict {
	img := testImage(fn{name: "f", code: c.code})
	img.segments = append(img.segments, segment{
		start: tableAt, end: tableAt + uint64(len(c.table)),
		data: uint32(len(img.data)), size: uint32(len(c.table)), writable: c.writable,
	})
	img.data = append(img.data, c.table...)
	if c.relocated {
		img.relocs = []uint32{tableAt - 4} // It is 8 bytes.
	}
	return analyze(img, goarch)[testBase]
}

// check checks the verdict. reason is "" for bounded.
func (c tableTest) check(t *testing.T, goarch, name, reason string) {
	t.Helper()
	v := c.verdict(goarch)
	if v.bounded != (reason == "") || !strings.Contains(v.reason, reason) {
		t.Errorf("%s: %s: bounded is %v (%s), want %q", goarch, name, v.bounded, v.reason, reason)
	}
}

func entries32(offsets ...int32) []byte {
	var b []byte
	for _, o := range offsets {
		b = binary.LittleEndian.AppendUint32(b, uint32(o))
	}
	return b
}

// What these tests use. The numbers are registers: w0 and x0 are 0.
const (
	a64CMP3    = 0x71000c1f // cmp w0, #3
	a64CMP3X   = 0xf1000c1f // cmp x0, #3
	a64CMP3W5  = 0x71000cbf // cmp w5, #3
	a64MOVW1W0 = 0x2a0003e1 // mov w1, w0
	a64MOVX1X0 = 0xaa0003e1 // mov x1, x0
	a64ADRX3   = 0x10000003 // adr x3, .
	a64LDRB    = 0x38616844 // ldrb w4, [x2, x1]
	a64LDRBW   = 0x38614844 // ldrb w4, [x2, w1, uxtw]
	a64LDRH    = 0x78617844 // ldrh w4, [x2, x1, lsl #1]
	a64LDRSW   = 0xb8a17844 // ldrsw x4, [x2, x1, lsl #2]
	a64LDRSWS0 = 0xb8a16844 // ldrsw x4, [x2, x1], not scaled
	a64ADD2    = 0x8b040863 // add x3, x3, x4, lsl #2
	a64ADDT    = 0x8b040043 // add x3, x2, x4
	a64BRX3    = 0xd61f0060 // br x3
)

func a64BHI(off int64) uint32 { return 0x54000000 | imm(off, 19)<<5 | 8 }
func a64BLS(off int64) uint32 { return 0x54000000 | imm(off, 19)<<5 | 9 }
func a64BHS(off int64) uint32 { return 0x54000000 | imm(off, 19)<<5 | 2 }
func a64BGT(off int64) uint32 { return 0x54000000 | imm(off, 19)<<5 | 12 }

// a64Table is adrp x2, tableAt, from anywhere in the first page.
var a64Table = uint32(0x90000002 | 1<<29)

// a64Switch is a switch on w0 of 4 cases, each of which is a return, after
// the instructions in head. Its entries are bytes.
func a64Switch(head []uint32, load uint32) []byte {
	code := slices.Clone(head)
	// The base that entries are added to is this instruction.
	code = append(code, a64Table, a64ADRX3, load, a64ADD2, a64BRX3)
	return a64(append(code, a64RET, a64RET, a64RET, a64RET, a64RET)...)
}

// The first case is 4 instructions after the ADR.
var a64Bytes = []byte{4, 5, 6, 7}

func TestJumpTablesARM64(t *testing.T) {
	checked := []uint32{a64CMP3, a64BHI(32), a64MOVW1W0}
	for _, c := range []struct {
		name, reason string
		tableTest
	}{
		{"bytes", "", tableTest{code: a64Switch(checked, a64LDRB), table: a64Bytes}},
		{"a copy made before the check", "", tableTest{code: a64Switch([]uint32{a64MOVW1W0, a64CMP3, a64BHI(28)}, a64LDRB), table: a64Bytes}},
		{"a 32-bit index", "", tableTest{code: a64Switch([]uint32{a64CMP3, a64BHI(32), a64MOVX1X0}, a64LDRBW), table: a64Bytes}},
		{"a 64-bit check", "", tableTest{code: a64Switch([]uint32{a64CMP3X, a64BHI(32), a64MOVX1X0}, a64LDRB), table: a64Bytes}},
		{"a branch to the table", "", tableTest{code: a64Switch([]uint32{a64MOVW1W0, a64CMP3, a64BLS(8), a64RET}, a64LDRB), table: a64Bytes}},
		{"halfwords", "", tableTest{code: a64Switch(checked, a64LDRH), table: []byte{4, 0, 5, 0, 6, 0, 7, 0}}},
		{"words", "", tableTest{
			code:  a64(a64CMP3, a64BHI(24), a64MOVW1W0, a64Table, a64LDRSW, a64ADDT, a64BRX3, a64RET, a64RET),
			table: entries32(28-0x1000, 32-0x1000, 28-0x1000, 32-0x1000),
		}},

		{"no check", "jumps", tableTest{code: a64Switch([]uint32{a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"a check of another register", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3W5, a64BHI(32), a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"a signed check", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, a64BGT(32), a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"the wrong side of the check", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, a64BLS(32), a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"a check that is not used", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, a64MOVW1W0, a64NOP}, a64LDRB), table: a64Bytes}},
		{"a 32-bit check of a 64-bit index", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, a64BHI(32), a64MOVX1X0}, a64LDRB), table: a64Bytes}},
		{"the index changes after the check", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, a64BHI(32), a64ADD, a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"the flags change after the check", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, 0x7100041f | 5<<5, a64BHI(32), a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"a way around the check", "jumps", tableTest{code: a64Switch([]uint32{a64CBZ(12), a64CMP3, a64BHI(32), a64MOVW1W0}, a64LDRB), table: a64Bytes}},
		{"an atomic operation after the check", "jumps", tableTest{code: a64Switch([]uint32{a64CMP3, a64BHI(36), a64MOVW1W0, 0xf8210062}, a64LDRB), table: a64Bytes}}, // ldadd x1, x2, [x3]
		{"the index is not scaled", "jumps", tableTest{
			code:  a64(a64CMP3, a64BHI(24), a64MOVW1W0, a64Table, a64LDRSWS0, a64ADDT, a64BRX3, a64RET, a64RET),
			table: entries32(28-0x1000, 32-0x1000, 28-0x1000, 32-0x1000),
		}},
		{"a writable table", "jumps", tableTest{code: a64Switch(checked, a64LDRB), table: a64Bytes, writable: true}},
		{"a relocated table", "jumps", tableTest{code: a64Switch(checked, a64LDRB), table: a64Bytes, relocated: true}},
		{"a table that is cut off", "jumps", tableTest{code: a64Switch(checked, a64LDRB), table: a64Bytes[:3]}},
		// Only the last case is bad, so this needs all of the entries.
		{"the last case leaves the function", "may leave", tableTest{code: a64Switch(checked, a64LDRB), table: []byte{4, 5, 6, 200}}},
		{"the last case loops", "loops", tableTest{
			code:  a64(a64CMP3, a64BHI(28), a64MOVW1W0, a64Table, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, a64RET, a64B(-36)),
			table: []byte{4, 4, 4, 5},
		}},
		{"one more than the limit loops, with >=", "loops", tableTest{
			code:  a64(a64CMP3, a64BHI(28), a64MOVW1W0, a64Table, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, a64RET, a64B(0)),
			table: []byte{4, 4, 4, 5},
		}},
		{"a case that is not possible loops, with <", "", tableTest{
			code:  a64(a64CMP3, a64BHS(28), a64MOVW1W0, a64Table, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, a64RET, a64B(0)),
			table: []byte{4, 4, 4, 5},
		}},
		// The table's only new place is code before it, which is not a loop
		// unless that leads back to it.
		{"a case before the jump", "", tableTest{
			code:  a64(a64B(8), a64RET, a64CMP3, a64BHI(28), a64MOVW1W0, a64Table, a64ADRX3, a64LDRB, 0x8b040063, a64BRX3, a64RET),
			table: []byte{16, 16, 16, 16},
		}},
	} {
		c.check(t, "arm64", c.name, c.reason)
	}
}

var (
	x86CMP3     = []byte{0x83, 0xff, 0x03}                                                                   // cmp edi, 3
	x86CMP3Q    = []byte{0x48, 0x83, 0xff, 0x03}                                                             // cmp rdi, 3
	x86CMP3B    = []byte{0x40, 0x80, 0xff, 0x03}                                                             // cmp dil, 3
	x86CMP3ESI  = []byte{0x83, 0xfe, 0x03}                                                                   // cmp esi, 3
	x86MOVECX   = []byte{0x89, 0xf9}                                                                         // mov ecx, edi
	x86MOVRCX   = []byte{0x48, 0x89, 0xf9}                                                                   // mov rcx, rdi
	x86MOVSXD   = []byte{0x48, 0x63, 0x0c, 0x88}                                                             // movsxd rcx, [rax + rcx*4]
	x86MOVSXD2  = []byte{0x48, 0x63, 0x0c, 0x48}                                                             // movsxd rcx, [rax + rcx*2]
	x86ADDRCX   = []byte{0x48, 0x01, 0xc1}                                                                   // add rcx, rax
	x86JMPRCX   = []byte{0xff, 0xe1}                                                                         // jmp rcx
	x86INCEDI   = []byte{0xff, 0xc7}                                                                         // inc edi
	x86MOVCL    = []byte{0xb1, 0xff}                                                                         // mov cl, 255
	x86MOVCH    = []byte{0xb5, 0xff}                                                                         // mov ch, 255
	x86XCHG     = []byte{0x48, 0x87, 0xf1}                                                                   // xchg rcx, rsi
	x86MUL      = []byte{0x48, 0xf7, 0xe6}                                                                   // mul rsi, which changes rax
	x86CPUID    = []byte{0x0f, 0xa2}                                                                         // Changes rcx.
	x86TESTESI  = []byte{0x85, 0xf6}                                                                         // test esi, esi
	x86ANDECX3  = []byte{0x83, 0xe1, 0x03}                                                                   // and ecx, 3
	x86ANDECXm1 = []byte{0x83, 0xe1, 0xff}                                                                   // and ecx, -1
	x86MOVAPS   = []byte{0x0f, 0x28, 0xc1}                                                                   // movaps xmm0, xmm1
	x86MOVQRCX  = []byte{0x66, 0x48, 0x0f, 0x7e, 0xc1}                                                       // movq rcx, xmm0
	x86MOVMEM   = []byte{0x89, 0x3c, 0x24}                                                                   // mov [rsp], edi
	x86MOVLOAD  = []byte{0x8b, 0x0c, 0x24}                                                                   // mov ecx, [rsp]
	x86MOVZXB   = []byte{0x0f, 0xb6, 0xcf}                                                                   // movzx ecx, bh
	x86JRCXZ    = func(off int64) []byte { return rel8(0xe3, off) }                                          // Does not change rcx.
	x86LOOP     = func(off int64) []byte { return rel8(0xe2, off) }                                          // Changes rcx.
	x86JA       = func(off int64) []byte { return rel8(0x77, off) }                                          // Unsigned >.
	x86JBE      = func(off int64) []byte { return rel8(0x76, off) }                                          // Unsigned <=.
	x86JAE      = func(off int64) []byte { return rel8(0x73, off) }                                          // Unsigned >=.
	x86JG       = func(off int64) []byte { return rel8(0x7f, off) }                                          // Signed >.
	x86LEA      = func(at int) []byte { return rel32([]byte{0x48, 0x8d, 0x05}, tableAt-testBase-int64(at)) } // lea rax, [rip + table]
)

// x86Switch is the rest of a switch after head, which must put its index in
// rcx. Each case is a return, as is the default, 5 bytes after the jump.
// cases are how far after the jump's end each of them is.
func x86Switch(head []byte, between []byte, cases ...int32) tableTest {
	code := slices.Concat(head, x86LEA(len(head)), between, x86MOVSXD, x86ADDRCX, x86JMPRCX)
	after := int32(len(code))
	var offsets []int32
	for _, c := range cases {
		offsets = append(offsets, testBase+after+c-tableAt)
	}
	return tableTest{code: append(code, 0xc3, 0xc3, 0xc3, 0xc3, 0xc3), table: entries32(offsets...)}
}

func TestJumpTablesAMD64(t *testing.T) {
	checked := x86(x86CMP3, x86JA(24), x86MOVECX)
	valid := x86Switch(checked, nil, 0, 1, 2, 3)
	// after is valid with more instructions after the check. Its default is
	// as much further away.
	after := func(code []byte) tableTest {
		return x86Switch(x86(x86CMP3, x86JA(24+int64(len(code))), x86MOVECX), code, 0, 1, 2, 3)
	}
	for _, c := range []struct {
		name, reason string
		tableTest
	}{
		{"a 32-bit check", "", valid},
		{"a copy made before the check", "", x86Switch(x86(x86MOVECX, x86CMP3, x86JA(22)), nil, 0, 1, 2, 3)},
		{"a 64-bit check", "", x86Switch(x86(x86CMP3Q, x86JA(25), x86MOVRCX), nil, 0, 1, 2, 3)},
		{"a branch to the table", "", x86Switch(x86(x86MOVECX, x86CMP3, x86JBE(3), x86RET), nil, 0, 1, 2, 3)},
		{"a mask", "", x86Switch(x86(x86MOVECX, x86ANDECX3), nil, 0, 1, 2, 3)},
		{"moves that change nothing it uses", "", after(x86(x86MOVAPS, x86MOVMEM, x86NOP))},
		{"a conditional jump that changes nothing", "", after(x86JRCXZ(2))},

		{"no check", "jumps", x86Switch(x86MOVECX, nil, 0, 1, 2, 3)},
		{"a check of another register", "jumps", x86Switch(x86(x86CMP3ESI, x86JA(24), x86MOVECX), nil, 0, 1, 2, 3)},
		{"a signed check", "jumps", x86Switch(x86(x86CMP3, x86JG(24), x86MOVECX), nil, 0, 1, 2, 3)},
		{"the wrong side of the check", "jumps", x86Switch(x86(x86CMP3, x86JBE(24), x86MOVECX), nil, 0, 1, 2, 3)},
		{"a check of 8 bits", "jumps", x86Switch(x86(x86CMP3B, x86JA(24), x86MOVECX), nil, 0, 1, 2, 3)},
		{"a 32-bit check of a 64-bit index", "jumps", x86Switch(x86(x86CMP3, x86JA(25), x86MOVRCX), nil, 0, 1, 2, 3)},
		{"the index changes after the check", "jumps", x86Switch(x86(x86CMP3, x86JA(26), x86INCEDI, x86MOVECX), nil, 0, 1, 2, 3)},
		{"the flags change after the check", "jumps", x86Switch(x86(x86CMP3, x86TESTESI, x86JA(24), x86MOVECX), nil, 0, 1, 2, 3)},
		{"a way around the check", "jumps", x86Switch(x86(rel8(0x74, 7), x86CMP3, x86JA(24), x86MOVECX), nil, 0, 1, 2, 3)},
		{"a mask of every bit", "jumps", x86Switch(x86(x86MOVECX, x86ANDECXm1), nil, 0, 1, 2, 3)},
		{"a load after the check", "jumps", after(x86MOVLOAD)},
		{"a large enough load", "jumps", after(x86MOVZXB)},
		{"CL changes", "jumps", after(x86MOVCL)},
		{"CH changes", "jumps", after(x86MOVCH)},
		{"XCHG changes its second register", "jumps", after(x86XCHG)},
		{"MUL changes RAX", "jumps", after(x86MUL)},
		{"CPUID changes RCX", "jumps", after(x86CPUID)},
		{"LOOP changes RCX", "jumps", after(x86LOOP(2))},
		{"MOVQ from an SSE register", "jumps", after(x86MOVQRCX)},
		{"a writable table", "jumps", tableTest{code: valid.code, table: valid.table, writable: true}},
		{"a relocated table", "jumps", tableTest{code: valid.code, table: valid.table, relocated: true}},
		{"a table that is cut off", "jumps", tableTest{code: valid.code, table: valid.table[:15]}},
		{"another scale", "jumps", tableTest{
			code: []byte(strings.Replace(string(valid.code), string(x86MOVSXD), string(x86MOVSXD2), 1)), table: valid.table,
		}},
		{"the last case leaves the function", "may leave", x86Switch(checked, nil, 0, 1, 2, 5)},
		{"the last case loops", "loops", x86Switch(checked, nil, 0, 1, 2, -23)},
		{"a case that is not possible loops", "", x86Switch(x86(x86CMP3, x86JAE(24), x86MOVECX), nil, 0, 1, 2, -23)},
	} {
		c.check(t, "amd64", c.name, c.reason)
	}

	// What those tests add is why they fail: the same with as many bytes of
	// instructions that do nothing is proven.
	for size := range 8 {
		after(slices.Repeat(x86NOP, size)).check(t, "amd64", "instructions that do nothing", "")
	}

	// After a call, every register is unknown. Without it, with as many
	// bytes of other instructions, the table is proven.
	for _, calls := range []bool{false, true} {
		head := x86(x86CMP3, x86JA(29), x86MOVECX)
		between := x86(x86NOP, x86NOP, x86NOP, x86NOP, x86NOP)
		size := len(x86Switch(head, between, 0, 1, 2, 3).code)
		if calls {
			helper := size + 16 // After the function and a gap.
			between = rel32([]byte{0xe8}, int64(helper-len(head)-len(x86LEA(0))))
		}
		c := x86Switch(head, between, 0, 1, 2, 3)
		img := testImage(fn{name: "f", code: c.code}, fn{name: "helper", code: x86RET})
		img.segments = append(img.segments, segment{start: tableAt, end: tableAt + 16, data: uint32(len(img.data)), size: 16})
		img.data = append(img.data, c.table...)
		v := analyze(img, "amd64")[testBase]
		if v.bounded == calls || calls && !strings.Contains(v.reason, "jumps") {
			t.Errorf("with a call after the check being %v: %+v", calls, v)
		}
	}
}

// A jump table can lead to another, and to code that changes what is known
// at the first.
func TestJumpTablePasses(t *testing.T) {
	// Case 0 of the first switch goes to the second, whose last case loops.
	code := a64(
		a64CMP3, a64BHI(52), a64MOVW1W0, a64Table, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, // 0 to 28
		a64MOVW1W0, 0x91001042, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, // 32 to 52: add x2, x2, #4
		a64RET, a64B(-60), // 56, 60
	)
	table := []byte{4, 10, 10, 10, 4, 4, 4, 4}
	tableTest{code: code, table: table}.check(t, "arm64", "two tables", "")
	table[7] = 5
	tableTest{code: code, table: table}.check(t, "arm64", "the second table's last case loops", "loops")

	// The only way around the second check is a case of the first table, so
	// the first pass does not see it. It can prove the second table then,
	// but not after that.
	code = a64(
		a64CMP3, a64BHI(68), a64MOVW1W0, a64Table, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, // 0 to 28
		0x2a0503e1, a64CMP3W5, a64BHI(32), a64B(8), // 32 to 44: mov w1, w5
		0xb94000c1,                                              // 48: ldr w1, [x6], which nothing checks
		0x91001042, a64ADRX3, a64LDRB, a64ADD2, a64BRX3, a64RET, // 52 to 72: add x2, x2, #4
	)
	second := []byte{4, 4, 4, 4}
	direct := append([]byte{4, 4, 4, 4}, second...)
	tableTest{code: code, table: direct}.check(t, "arm64", "one way to the second table", "")
	around := append([]byte{4, 4, 4, 8}, second...)
	tableTest{code: code, table: around}.check(t, "arm64", "a case of one table goes around the other's check", "jumps")
}

// Only a branch back that can lead to itself again is a loop.
func TestBackwardBranches(t *testing.T) {
	for _, c := range []struct {
		name, goarch, reason string
		code                 []byte
	}{
		{"a shared return", "arm64", "", a64(a64B(12), a64ADD, a64RET, a64CBZ(-8), a64ADD, a64B(-16))},
		{"code in any order", "arm64", "", a64(a64B(16), a64RET, a64ADD, a64B(-8), a64ADD, a64B(-12))},
		{"a loop through a forward branch", "arm64", "loops", a64(a64B(12), a64ADD, a64B(8), a64CBZ(-8), a64B(-8), a64RET)},
		{"a loop on one path", "arm64", "loops", a64(a64B(8), a64RET, a64CBZ(-4), a64ADD, a64B(-8))},
		{"a shared return", "amd64", "", x86(rel8(0xeb, 4), x86NOP, x86RET, rel8(0x74, -2), x86NOP, rel8(0xeb, -5))},
		{"a loop through a forward jump", "amd64", "loops", x86(rel8(0xeb, 5), x86NOP, rel8(0xeb, 2), rel8(0x75, -3), x86RET)},
	} {
		v := verdicts(t, c.goarch, fn{name: "f", code: c.code})["f"]
		if v.bounded != (c.reason == "") || !strings.Contains(v.reason, c.reason) {
			t.Errorf("%s: %s: bounded is %v (%s), want %q", c.goarch, c.name, v.bounded, v.reason, c.reason)
		}
	}
}

// Regression test: without loops, functions could still take very long,
// through calls that call others many times.
func TestMaxInstructions(t *testing.T) {
	// Each function calls the one before 4 times.
	fns := []fn{{name: "f0", code: a64(a64ADD, a64RET)}}
	for i := range 12 {
		var code []uint32
		at := start(append(slices.Clone(fns), fn{}), len(fns))
		for j := range 4 {
			code = append(code, a64BL(int64(start(fns, i))-int64(at)-int64(4*j)))
		}
		fns = append(fns, fn{name: "f" + string(rune('1'+i)), code: a64(append(code, a64RET)...)})
	}
	v := verdicts(t, "arm64", fns...)
	// Each runs 4 calls and what they do, and returns: 2, 13, 57...
	if got := v["f2"]; !got.bounded || got.most != 57 {
		t.Errorf("f2: %+v, want at most 57 instructions", got)
	}
	if got := v["f5"]; got.bounded || !strings.Contains(got.reason, "it can run more than 2000 instructions") {
		t.Errorf("f5: %+v", got)
	}
	if got := v["f9"]; got.bounded {
		t.Errorf("f9: %+v", got)
	}
	// Only the longest way through counts, rather than all of them.
	branches := a64(a64CBZ(12), a64ADD, a64RET, a64ADD, a64ADD, a64ADD, a64RET)
	if got := verdicts(t, "arm64", fn{name: "f", code: branches})["f"]; got.most != 5 {
		t.Errorf("a branch: %+v, want at most 5 instructions", got)
	}
	long := make([]uint32, maxInstructions)
	for i := range long {
		long[i] = a64ADD
	}
	if got := verdicts(t, "arm64", fn{name: "f", code: a64(append(long[1:], a64RET)...)})["f"]; !got.bounded {
		t.Errorf("exactly as many as allowed: %+v", got)
	}
	if got := verdicts(t, "arm64", fn{name: "f", code: a64(append(long, a64RET)...)})["f"]; got.bounded {
		t.Error("one more than allowed is bounded")
	}
}

func TestGPR(t *testing.T) {
	names := []string{"AX", "CX", "DX", "BX", "SP", "BP", "SI", "DI"}
	for reg := x86asm.Reg(1); reg < x86asm.TR7; reg++ {
		name := reg.String()
		want, wantBits := 0, 0
		switch m := regexp.MustCompile(`^R(\d+)([BWL]?)$`).FindStringSubmatch(name); {
		case m != nil:
			want = int(m[1][0] - '0')
			if len(m[1]) == 2 {
				want = 10 + int(m[1][1]-'0')
			}
			wantBits = map[string]int{"B": 8, "W": 16, "L": 32, "": 64}[m[2]]
		case len(name) == 2 && (name[1] == 'L' || name[1] == 'H') && strings.Contains("ACDB", name[:1]):
			want, wantBits = slices.Index(names, name[:1]+"X"), 8
		case len(name) == 3 && name[2] == 'B' && slices.Contains(names, name[:2]):
			want, wantBits = slices.Index(names, name[:2]), 8
		case slices.Contains(names, name):
			want, wantBits = slices.Index(names, name), 16
		case len(name) == 3 && name[0] == 'E' && slices.Contains(names, name[1:]):
			want, wantBits = slices.Index(names, name[1:]), 32
		case len(name) == 3 && name[0] == 'R' && slices.Contains(names, name[1:]):
			want, wantBits = slices.Index(names, name[1:]), 64
		}
		if got, bits := gpr(reg); got != want || bits != wantBits {
			t.Errorf("gpr(%s) = %d, %d, want %d, %d", name, got, bits, want, wantBits)
		}
	}
}

// kept returns the registers that an instruction leaves as they were,
// according to the tracker.
func kept(goarch string, code []byte, n int) []bool {
	tr := newTracker(&image{}, goarch, testBase)
	r := tr.take(testBase)
	before := *r
	tr.plain(code, testBase, r)
	out := make([]bool, n)
	for i := range out {
		out[i] = r.r[i] == before.r[i]
	}
	return out
}

// The tracker forgets every register that an instruction writes, according
// to another description of it: Go's disassembler's.
func TestForgetsWhatIsWritten(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	t.Run("arm64", func(t *testing.T) {
		register := regexp.MustCompile(`^[xw](\d+)$`)
		writeback := regexp.MustCompile(`\[x(\d+)(?:,#-?\d+)?\](?:!|,#)`)
		checked := 0
		for range 3_000_000 {
			w := rng.Uint32()
			code := binary.LittleEndian.AppendUint32(nil, w)
			in, err := decodeARM64(code, testBase)
			if err != nil || in.kind != plain {
				continue
			}
			inst, err := arm64asm.Decode(code)
			if err != nil {
				continue
			}
			op, rest, _ := strings.Cut(strings.ToLower(arm64asm.GNUSyntax(inst)), " ")
			rest = strings.ReplaceAll(rest, " ", "")
			args := strings.Split(rest, ",")
			written := 1
			switch {
			case strings.HasPrefix(op, "stxr"), strings.HasPrefix(op, "stlxr"), strings.HasPrefix(op, "stxp"), strings.HasPrefix(op, "stlxp"):
			case strings.HasPrefix(op, "st"), strings.HasPrefix(op, "prf"), slices.Contains([]string{"cmp", "cmn", "tst", "ccmp", "ccmn",
				"msr", "dc", "ic", "at", "tlbi", "sys", "hint"}, op):
				written = 0
			case strings.HasPrefix(op, "ldp"), strings.HasPrefix(op, "ldnp"), strings.HasPrefix(op, "ldxp"), strings.HasPrefix(op, "ldaxp"):
				written = 2
			}
			var writes []string
			for _, a := range args[:min(written, len(args))] {
				if m := register.FindStringSubmatch(a); m != nil {
					writes = append(writes, m[1])
				}
			}
			if m := writeback.FindStringSubmatch(rest); m != nil {
				writes = append(writes, m[1])
			}
			k := kept("arm64", code, 31)
			for _, reg := range writes {
				n := 0
				for _, d := range reg {
					n = 10*n + int(d-'0')
				}
				if n < 31 {
					checked++
					if k[n] {
						t.Fatalf("%#08x, %s %s, writes register %d, which is still known", w, op, rest, n)
					}
				}
			}
		}
		if checked < 100_000 {
			t.Errorf("checked only %d writes", checked)
		}
	})
	t.Run("amd64", func(t *testing.T) {
		// These do not write their first argument.
		reads := map[x86asm.Op]bool{x86asm.CMP: true, x86asm.TEST: true, x86asm.BT: true, x86asm.PUSH: true, x86asm.NOP: true}
		// These write registers that are not arguments, or more than one
		// argument that is.
		hidden := map[x86asm.Op]bool{}
		for op := x86asm.Op(1); op < 1000; op++ {
			switch name := op.String(); {
			case slices.Contains([]string{"MUL", "IMUL", "DIV", "IDIV", "CBW", "CWDE", "CDQE", "CWD", "CDQ", "CQO", "XCHG", "XADD",
				"CMPXCHG", "CMPXCHG8B", "CMPXCHG16B", "CPUID", "RDTSC", "RDTSCP", "RDMSR", "RDPMC", "XGETBV", "LEAVE", "ENTER", "LAHF", "XLATB",
				"SYSCALL", "PCMPESTRI", "PCMPISTRI"}, name),
				regexp.MustCompile(`^(MOVS|STOS|LODS|SCAS|CMPS|INS|OUTS)[BWDQ]$`).MatchString(name):
				hidden[op] = true
			}
		}
		checked, checkedHidden := 0, 0
		for range 3_000_000 {
			var code [15]byte
			for i := range code {
				code[i] = byte(rng.Uint32())
			}
			switch rng.IntN(4) { // Make more of them common instructions.
			case 0:
				code[0] = 0x48 | code[0]&7
			case 1:
				code[0] = 0x0f
			case 2:
				code[0], code[1] = 0x48, 0x0f
			}
			inst, err := x86asm.Decode(code[:], 64)
			if err != nil {
				continue
			}
			if in, err := decodeAMD64(code[:], testBase); err != nil || in.kind != plain {
				continue
			}
			k := kept("amd64", code[:], 16)
			// Moving a register to itself does not change it.
			if n, bits := gpr(inst.Args[0]); bits != 0 && !reads[inst.Op] && inst.Args[0] != inst.Args[1] {
				checked++
				if k[n] {
					t.Fatalf("% x, %v, writes register %d, which is still known", code[:inst.Len], inst, n)
				}
			}
			if hidden[inst.Op] && !(inst.Op == x86asm.IMUL && inst.Args[1] != nil) && !vector(inst.Args[0]) {
				checkedHidden++
				if slices.Contains(k, true) {
					t.Fatalf("% x, %v, can write other registers, which are still known", code[:inst.Len], inst)
				}
			}
		}
		if checked < 100_000 || checkedHidden < 1000 {
			t.Errorf("checked only %d writes, and %d hidden ones", checked, checkedHidden)
		}
	})
}
