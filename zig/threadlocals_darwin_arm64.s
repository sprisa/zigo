//go:build !zigo_no_threadlocals

#include "go_asm.h"
#include "textflag.h"

// threadLocalAddress takes the description's address in R0. Its offset is
// from the start of the stack's slot, which is aligned. Callers expect all
// registers but R0, R16 and R17 to stay the same.
TEXT ·threadLocalAddress(SB), NOSPLIT|NOFRAME, $0-0
	MOVD	16(R0), R0
	MOVD	RSP, R16
	AND	$~(const_slotSize-1), R16
	ADD	R16, R0
	RET

// func threadLocalAddressPC() uintptr
TEXT ·threadLocalAddressPC(SB), NOSPLIT|NOFRAME, $0-8
	MOVD	$·threadLocalAddress(SB), R0
	MOVD	R0, ret+0(FP)
	RET
