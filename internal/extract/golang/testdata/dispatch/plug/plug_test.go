package plug

import "testing"

func TestA(t *testing.T) {
	if Exec(A{}) != 1 {
		t.Fatal()
	}
}

func TestBoth(t *testing.T) {
	_ = All(A{}, B{})
	_ = C{}.Run()
}
