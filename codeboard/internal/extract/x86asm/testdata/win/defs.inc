; Zeroes a register.
CLEARREG MACRO reg
    REPT 1
    xor reg, reg
    ENDM
ENDM
