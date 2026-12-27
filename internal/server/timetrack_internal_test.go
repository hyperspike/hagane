package server

import "testing"

func TestParseDuration(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int{"30m": 30, "1h 30m": 90, "2": 120, "1d": 480, "1w": 2400, "1mo": 9600, "-1h": -60, "1.5h": 90} {
		if got, ok := parseDuration(in); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "x", "1y", "0m", "1h x"} {
		if _, ok := parseDuration(in); ok {
			t.Errorf("%q parsed", in)
		}
	}
	cs := timeCommands("Did it.\n/spend 1h 2026-12-01\n```\n/spend 9h\n```\n/estimate 2d\n  /spend 1h\n/estimate -1h\n")
	if len(cs) != 2 || cs[0].estimate || cs[0].minutes != 60 || cs[0].on.Day() != 1 || !cs[1].estimate || cs[1].minutes != 960 {
		t.Errorf("commands %+v", cs)
	}
}
