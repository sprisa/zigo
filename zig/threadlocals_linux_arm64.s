//go:build !zigo_no_threadlocals

#include "go_asm.h"
#include "textflag.h"

// func ccallThreadLocals(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr)
//
// Like ccall, for libraries with threadlocal variables: it sets the thread
// pointer, TPIDR_EL0, to tp for the duration of the call. Go programs that
// use cgo keep the goroutine there, so all signals are blocked while it is
// swapped. The old thread pointer and signal mask are kept in the
// panic record.
TEXT ·ccallThreadLocals(SB), NOSPLIT|NOFRAME, $0-88
	MOVD	stack+56(FP), R21
	SUB	$const_panicInfoSize, R21, R22
	// rt_sigprocmask(SIG_SETMASK, &all, &old, 8)
	MOVD	$-1, R0
	MOVD	R0, const_callAllSignals(R22)
	MOVD	$2, R0
	ADD	$const_callAllSignals, R22, R1
	ADD	$const_callSignalMask, R22, R2
	MOVD	$8, R3
	MOVD	$135, R8
	SVC
	WORD	$0xd53bd040 // mrs x0, tpidr_el0
	MOVD	R0, const_callThreadPointer(R22)
	MOVD	tp+64(FP), R0
	WORD	$0xd51bd040 // msr tpidr_el0, x0

	MOVD	ZR, 0(R22)
	MOVD	ZR, 8(R22)
	MOVD	$const_panicMagic, R10
	MOVD	R10, const_panicMagicAt(R22)
	MOVD	RSP, R10
	MOVD	R10, const_panicGoSP(R22)
	MOVD	$·zigResumeThreadLocals(SB), R10
	MOVD	R10, const_panicResumePC(R22)
	MOVD	R30, const_panicGoLR(R22)
	MOVD	R29, const_panicGoFP(R22)
	MOVD	g, const_panicGoG(R22)
	MOVD	fn+0(FP), R9
	MOVD	a0+8(FP), R0
	MOVD	a1+16(FP), R1
	MOVD	a2+24(FP), R2
	MOVD	a3+32(FP), R3
	MOVD	a4+40(FP), R4
	MOVD	a5+48(FP), R5
	MOVD	RSP, R19
	MOVD	R30, R20
	MOVD	R22, R29
	MOVD	R22, RSP
	BL	(R9)
	MOVD	R19, RSP
	MOVD	R20, R30
	MOVD	const_panicGoFP(R22), R29
	MOVD	R0, r+72(FP)
	MOVD	ZR, panicked+80(FP)

	MOVD	const_callThreadPointer(R22), R0
	WORD	$0xd51bd040 // msr tpidr_el0, x0
	MOVD	$2, R0
	ADD	$const_callSignalMask, R22, R1
	MOVD	$0, R2
	MOVD	$8, R3
	MOVD	$135, R8
	SVC
	RET

// zigResumeThreadLocals is zigResume for ccallThreadLocals: it also restores
// the thread pointer and signal mask.
TEXT ·zigResumeThreadLocals(SB), NOSPLIT|NOFRAME, $0-88
	MOVD	R0, r+72(FP)
	MOVD	R1, panicked+80(FP)
	MOVD	stack+56(FP), R21
	SUB	$const_panicInfoSize, R21, R22
	MOVD	const_callThreadPointer(R22), R0
	WORD	$0xd51bd040 // msr tpidr_el0, x0
	MOVD	$2, R0
	ADD	$const_callSignalMask, R22, R1
	MOVD	$0, R2
	MOVD	$8, R3
	MOVD	$135, R8
	SVC
	RET

// func ccallThreadLocalsUnblocked(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr)
//
// ccallThreadLocals without blocking signals, for programs without cgo: their
// signal handler never reads TPIDR_EL0. The old thread pointer is kept in
// the panic record.
TEXT ·ccallThreadLocalsUnblocked(SB), NOSPLIT|NOFRAME, $0-88
	MOVD	stack+56(FP), R21
	SUB	$const_panicInfoSize, R21, R22
	WORD	$0xd53bd040 // mrs x0, tpidr_el0
	MOVD	R0, const_callThreadPointer(R22)
	MOVD	tp+64(FP), R0
	WORD	$0xd51bd040 // msr tpidr_el0, x0

	MOVD	ZR, 0(R22)
	MOVD	ZR, 8(R22)
	MOVD	$const_panicMagic, R10
	MOVD	R10, const_panicMagicAt(R22)
	MOVD	RSP, R10
	MOVD	R10, const_panicGoSP(R22)
	MOVD	$·zigResumeThreadLocalsUnblocked(SB), R10
	MOVD	R10, const_panicResumePC(R22)
	MOVD	R30, const_panicGoLR(R22)
	MOVD	R29, const_panicGoFP(R22)
	MOVD	g, const_panicGoG(R22)
	MOVD	fn+0(FP), R9
	MOVD	a0+8(FP), R0
	MOVD	a1+16(FP), R1
	MOVD	a2+24(FP), R2
	MOVD	a3+32(FP), R3
	MOVD	a4+40(FP), R4
	MOVD	a5+48(FP), R5
	MOVD	RSP, R19
	MOVD	R30, R20
	MOVD	R22, R29
	MOVD	R22, RSP
	BL	(R9)
	MOVD	R19, RSP
	MOVD	R20, R30
	MOVD	const_panicGoFP(R22), R29
	MOVD	R0, r+72(FP)
	MOVD	ZR, panicked+80(FP)
	MOVD	const_callThreadPointer(R22), R0
	WORD	$0xd51bd040 // msr tpidr_el0, x0
	RET

// zigResumeThreadLocalsUnblocked is zigResume for
// ccallThreadLocalsUnblocked: it also restores the thread pointer.
TEXT ·zigResumeThreadLocalsUnblocked(SB), NOSPLIT|NOFRAME, $0-88
	MOVD	R0, r+72(FP)
	MOVD	R1, panicked+80(FP)
	MOVD	stack+56(FP), R21
	SUB	$const_panicInfoSize, R21, R22
	MOVD	const_callThreadPointer(R22), R0
	WORD	$0xd51bd040 // msr tpidr_el0, x0
	RET
