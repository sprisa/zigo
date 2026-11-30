#include "go_asm.h"
#include "textflag.h"

// func ccall(fn, a0, a1, a2, a3, a4, a5, stack uintptr) (r, panicked uintptr)
//
// Calls the C-ABI function fn on the given stack, whose top is 16-byte
// aligned. Before the call it writes zigo's panic record just below the
// top: a frame record that ends the frame-pointer chain, a magic value, and
// Go's SP, resume address, LR and FP. A Zig panic walks the frame pointers up
// to that record and jumps to zigResume with Go's registers restored.
//
// Signals stay unblocked: Zig is built never to use x28, which holds the
// current goroutine for Go's signal handler. NOSPLIT and frameless, so it may
// run between entersyscall and exitsyscall.
TEXT ·ccall(SB), NOSPLIT|NOFRAME, $0-80
	MOVD	stack+56(FP), R21
	SUB	$const_panicInfoSize, R21, R22
	MOVD	ZR, 0(R22)
	MOVD	ZR, 8(R22)
	MOVD	$const_panicMagic, R10
	MOVD	R10, const_panicMagicAt(R22)
	MOVD	RSP, R10
	MOVD	R10, const_panicGoSP(R22)
	MOVD	$·zigResume(SB), R10
	MOVD	R10, const_panicResumePC(R22)
	MOVD	R30, const_panicGoLR(R22)
	MOVD	R29, const_panicGoFP(R22)
	MOVD	fn+0(FP), R9
	MOVD	a0+8(FP), R0
	MOVD	a1+16(FP), R1
	MOVD	a2+24(FP), R2
	MOVD	a3+32(FP), R3
	MOVD	a4+40(FP), R4
	MOVD	a5+48(FP), R5
	// Zig preserves R19-R22 and R29.
	MOVD	RSP, R19
	MOVD	R30, R20
	MOVD	R22, R29
	MOVD	R22, RSP
	BL	(R9)
	MOVD	R19, RSP
	MOVD	R20, R30
	MOVD	const_panicGoFP(R22), R29
	MOVD	R0, r+64(FP)
	MOVD	ZR, panicked+72(FP)
	RET

// zigResume is where a Zig panic jumps, with Go's SP, FP and LR restored,
// R0 = 0 and R1 = 1. It returns to ccall's caller as if ccall had returned.
TEXT ·zigResume(SB), NOSPLIT|NOFRAME, $0-80
	MOVD	R0, r+64(FP)
	MOVD	R1, panicked+72(FP)
	RET

// func flushICache(start, end uintptr)
//
// Cleans the data cache and invalidates the instruction cache for the range,
// line by line, so newly written code is what the CPU fetches.
TEXT ·flushICache(SB), NOSPLIT|NOFRAME, $0-16
	MOVD	start+0(FP), R0
	MOVD	end+8(FP), R1
	WORD	$0xd53b0022 // mrs x2, ctr_el0
	UBFX	$16, R2, $4, R3
	MOVD	$4, R4
	LSL	R3, R4, R3 // Data cache line size.
	AND	$15, R2, R5
	LSL	R5, R4, R5 // Instruction cache line size.
	SUB	$1, R3, R6
	BIC	R6, R0, R7
dloop:
	WORD	$0xd50b7b27 // dc cvau, x7
	ADD	R3, R7, R7
	CMP	R1, R7
	BLO	dloop
	WORD	$0xd5033b9f // dsb ish
	SUB	$1, R5, R6
	BIC	R6, R0, R7
iloop:
	WORD	$0xd50b7527 // ic ivau, x7
	ADD	R5, R7, R7
	CMP	R1, R7
	BLO	iloop
	WORD	$0xd5033b9f // dsb ish
	WORD	$0xd5033fdf // isb
	RET

// func escape(p unsafe.Pointer) uintptr
//
// Returns p as an integer. Declared without go:noescape, so the compiler
// assumes p escapes and keeps what it points to on the heap.
TEXT ·escape(SB), NOSPLIT|NOFRAME, $0-16
	MOVD	p+0(FP), R0
	MOVD	R0, ret+8(FP)
	RET
