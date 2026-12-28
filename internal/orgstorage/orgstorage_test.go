package orgstorage

import "testing"

func TestRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		used, quota, size int64
		want              bool
	}{
		{100, 0, 1 << 40, false}, // no limit
		{99, 100, 0, false},
		{100, 100, 0, true}, // at the limit
		{150, 100, 0, true},
		{90, 100, 10, false},
		{90, 100, 11, true}, // wouldn't fit
		{90, 100, -1, false},
	} {
		if got := Refuses(c.used, c.quota, c.size); got != c.want {
			t.Errorf("Refuses(%d, %d, %d) = %v, want %v", c.used, c.quota, c.size, got, c.want)
		}
	}
}

func TestMessage(t *testing.T) {
	t.Parallel()
	if got, want := Message(11<<30, 10<<30), "The organization's storage is full: it uses 11 GiB of its 10 GiB. "+
		"Reading and deleting still work; delete something, or ask an enterprise owner for more."; got != want {
		t.Errorf("Message = %q, want %q", got, want)
	}
	if got := Size(1536); got != "1.5 KiB" {
		t.Errorf("Size(1536) = %q", got)
	}
}
