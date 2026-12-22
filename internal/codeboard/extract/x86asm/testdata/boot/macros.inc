; Saves every register.
%macro PUSHALL 0
    push rax
    call saver
%%skip:
%endmacro

saver:
    ret

; Declares an exported function.
%macro FUNC 1
global %1
%1:
%endmacro
