#include "textflag.h"

// func flushICache(start, end uintptr)
//
// x86 keeps instruction fetch coherent with data writes.
TEXT ·flushICache(SB), NOSPLIT|NOFRAME, $0-16
	RET
