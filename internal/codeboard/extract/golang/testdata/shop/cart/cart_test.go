package cart

import "testing"

func TestGet(t *testing.T) {
	if _, err := New().Get("x"); err == nil {
		t.Fatal("expected an error")
	}
}
