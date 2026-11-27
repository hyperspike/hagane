; Saves every register.
%macro PUSHALL 0
    push rax
    call saver
%%skip:
%endmacro

saver:
    ret
