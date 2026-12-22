; Entry point of the kernel loader.
bits 64
default rel
%include "macros.inc"
extern kmain
extern helper
global _start:function
global table

section .text
; Program entry.
; Sets up the stack.
_start:
    mov rsp, stack_top
    PUSHALL
    call init
    lea rax, [table]
    call kmain
    jmp finish

init:
    mov ecx, 10
    mov eax, [rbx + point.x]
.loop:
    dec ecx
    jnz .loop
    call helper
    ret

finish:
    hlt
    jmp finish

section .data
table: dd init, finish
msg db "secret value", 0
SIZE equ 42

struc point
    .x: resd 1
    .y resd 1
endstruc

section .bss
stack_top: resb 4096

section .text
FUNC exported_fn
    call init
    ret
