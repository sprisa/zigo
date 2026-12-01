//go:build !zigo_no_io && !zigo_no_threadlocals

#include "textflag.h"

// func swapThreadPointer(tp uintptr) uintptr
TEXT ·swapThreadPointer(SB), NOSPLIT|NOFRAME, $0-16
	MOVD	tp+0(FP), R1
	WORD	$0xd53bd040 // mrs x0, tpidr_el0
	WORD	$0xd51bd041 // msr tpidr_el0, x1
	MOVD	R0, ret+8(FP)
	RET
