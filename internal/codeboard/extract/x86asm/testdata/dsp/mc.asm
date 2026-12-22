%include "x86inc.asm"
cextern pw_64

SECTION .text
INIT_XMM sse2
; Blends two blocks.
cglobal blend, 4, 5, 6
    mova m0, [pw_64]
    RET
