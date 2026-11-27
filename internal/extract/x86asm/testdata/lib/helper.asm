section .text
global helper
[extern kputs]
; Helps.
helper:
    call kputs
    ret
