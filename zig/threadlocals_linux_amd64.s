//go:build !zigo_no_threadlocals

#include "go_asm.h"
#include "textflag.h"

// func ccallThreadLocals(fn, a0, a1, a2, a3, a4, a5, stack, tp uintptr) (r, panicked uintptr)
//
// Like ccall, for libraries with threadlocal variables: it sets the thread
// pointer, the FS base, to tp for the duration of the call. Go keeps the
// goroutine there, so all signals are blocked while it is swapped. The old FS
// base and signal mask are kept in the panic record.
TEXT ·ccallThreadLocals(SB), NOSPLIT|NOFRAME, $0-88
	MOVQ	stack+56(FP), R13
	LEAQ	-const_panicInfoSize(R13), BX
	// rt_sigprocmask(SIG_SETMASK, &all, &old, 8)
	MOVQ	$-1, const_callAllSignals(BX)
	MOVQ	$2, DI
	LEAQ	const_callAllSignals(BX), SI
	LEAQ	const_callSignalMask(BX), DX
	MOVQ	$8, R10
	MOVQ	$14, AX
	SYSCALL
	// arch_prctl(ARCH_GET_FS, &old), then arch_prctl(ARCH_SET_FS, tp)
	MOVQ	$0x1003, DI
	LEAQ	const_callThreadPointer(BX), SI
	MOVQ	$158, AX
	SYSCALL
	MOVQ	$0x1002, DI
	MOVQ	tp+64(FP), SI
	MOVQ	$158, AX
	SYSCALL

	MOVQ	$0, 0(BX)
	MOVQ	$0, 8(BX)
	MOVQ	$const_panicMagic, R10
	MOVQ	R10, const_panicMagicAt(BX)
	MOVQ	SP, const_panicGoSP(BX)
	LEAQ	·zigResumeThreadLocals(SB), R10
	MOVQ	R10, const_panicResumePC(BX)
	MOVQ	BP, const_panicGoFP(BX)
	MOVQ	fn+0(FP), AX
	MOVQ	a0+8(FP), DI
	MOVQ	a1+16(FP), SI
	MOVQ	a2+24(FP), DX
	MOVQ	a3+32(FP), CX
	MOVQ	a4+40(FP), R8
	MOVQ	a5+48(FP), R9
	MOVQ	SP, R12
	MOVQ	BX, BP
	MOVQ	BX, SP
	CALL	AX
	MOVQ	R12, SP
	MOVQ	const_panicGoFP(BX), BP
	MOVQ	AX, r+72(FP)
	MOVQ	$0, panicked+80(FP)

	MOVQ	$0x1002, DI
	MOVQ	const_callThreadPointer(BX), SI
	MOVQ	$158, AX
	SYSCALL
	MOVQ	$2, DI
	LEAQ	const_callSignalMask(BX), SI
	MOVQ	$0, DX
	MOVQ	$8, R10
	MOVQ	$14, AX
	SYSCALL
	RET

// zigResumeThreadLocals is zigResume for ccallThreadLocals: it also restores
// the FS base and signal mask.
TEXT ·zigResumeThreadLocals(SB), NOSPLIT|NOFRAME, $0-88
	MOVQ	AX, r+72(FP)
	MOVQ	DX, panicked+80(FP)
	MOVQ	stack+56(FP), R13
	LEAQ	-const_panicInfoSize(R13), BX
	MOVQ	$0x1002, DI
	MOVQ	const_callThreadPointer(BX), SI
	MOVQ	$158, AX
	SYSCALL
	MOVQ	$2, DI
	LEAQ	const_callSignalMask(BX), SI
	MOVQ	$0, DX
	MOVQ	$8, R10
	MOVQ	$14, AX
	SYSCALL
	RET
