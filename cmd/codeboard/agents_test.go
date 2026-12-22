package main

import (
	"testing"
	"time"
)

func TestRetireAfter(t *testing.T) {
	day := 24 * time.Hour
	for v, want := range map[string]time.Duration{"": 90 * day, "90d": 90 * day, "7d": 7 * day, "2160h": 90 * day, "180d": 180 * day} {
		t.Setenv("CODEBOARD_AGENT_RETIRE_AFTER", v)
		got, err := retireAfter()
		if err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", v, got, err, want)
		}
	}
	for _, v := range []string{"6d", "1h", "0d", "-90d", "ninety", "90 days"} {
		t.Setenv("CODEBOARD_AGENT_RETIRE_AFTER", v)
		if _, err := retireAfter(); err == nil {
			t.Errorf("%q was accepted", v)
		}
	}
}
