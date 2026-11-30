#include "textflag.h"

TEXT dlsym<>(SB), NOSPLIT|NOFRAME, $0-0
	JMP	zigo_dlsym(SB)

GLOBL	·dlsymAddr(SB), NOPTR|RODATA, $8
DATA	·dlsymAddr(SB)/8, $dlsym<>(SB)

TEXT icacheInvalidate<>(SB), NOSPLIT|NOFRAME, $0-0
	JMP	zigo_sys_icache_invalidate(SB)

GLOBL	·icacheInvalidateAddr(SB), NOPTR|RODATA, $8
DATA	·icacheInvalidateAddr(SB)/8, $icacheInvalidate<>(SB)
