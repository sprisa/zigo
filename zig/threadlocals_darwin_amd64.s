//go:build !zigo_no_threadlocals

#include "go_asm.h"
#include "textflag.h"

// threadLocalAddress takes the description's address in DI, and returns the
// variable's in AX. The description's offset is from the start of the stack's
// slot, which is aligned. Callers expect all registers but AX and DI to stay
// the same.
TEXT ·threadLocalAddress(SB), NOSPLIT|NOFRAME, $0-0
	MOVQ	16(DI), AX
	MOVQ	SP, DI
	ANDQ	$~(const_slotSize-1), DI
	ADDQ	DI, AX
	RET

// func threadLocalAddressPC() uintptr
TEXT ·threadLocalAddressPC(SB), NOSPLIT|NOFRAME, $0-8
	LEAQ	·threadLocalAddress(SB), AX
	MOVQ	AX, ret+0(FP)
	RET
