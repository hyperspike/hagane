include dosmac.inc
.code
; Allocates memory.
        procedure   Alloc,NEAR
        call    Free
        EndProc Alloc

        procedure   Free,NEAR
        ret
Free    ENDP
END
