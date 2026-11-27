.386
.model flat, stdcall
option casemap:none
include win\defs.inc
EXTERN _render:PROC
PUBLIC Tick

; A point on the map.
POINT STRUCT
    x DWORD ?
    y DWORD ?
POINT ENDS

.data
origin POINT <>
counter DWORD 0
COMMENT !
  call Ignored
!
.code
; Advance the simulation one tick.
Tick PROC C uses ebx, delta:DWORD
    mov eax, counter
    mov ecx, origin.x
@@:
    dec ecx
    jnz @B
    INVOKE helperProc, eax
    call _render
    CLEARREG eax
    ret
Tick ENDP

HelperProc PROC PRIVATE val:DWORD
local1:
    jmp local1
    ret
HelperProc ENDP
END
    call AfterEnd
