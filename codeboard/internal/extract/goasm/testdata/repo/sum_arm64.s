//go:build arm64

TEXT ·Sum(SB), NOSPLIT, $0-32
	BL ·tail(SB)
	RET

TEXT ·tail(SB), NOSPLIT, $0
	RET
