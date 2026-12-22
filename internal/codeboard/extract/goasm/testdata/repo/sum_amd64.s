#include "textflag.h"
#include "consts.h"

// Sum adds xs with SIMD.
TEXT ·Sum(SB), NOSPLIT, $0-32
	MOVQ xs+0(FP), SI
	MOVQ ·table(SB), AX
	CALL ·helper<>(SB)
	CALL ·scale(SB)
	CALL example.com∕simd∕internal∕bits·Count(SB)
	CALL runtime·memmove(SB)
	JMP  ·tail(SB)
	RET

TEXT ·helper<>(SB), NOSPLIT, $0
	RET

TEXT ·tail(SB), NOSPLIT, $0
	RET

GLOBL ·mask(SB), RODATA, $16
DATA ·mask+0(SB)/8, $0xffff
