package web

import (
	"strings"
	"testing"
)

func TestBoundClasses(t *testing.T) {
	for expr, want := range map[string]string{
		`{ active: on, 'text-red': err, "b": x }`: "text-red b active",
		`['a b', cond ? 'c' : '']`:                "a b c",
		"`d`":                                     "d",
		`isActive ? cls1 : cls2`:                  "",
		`classes`:                                 "",
	} {
		if got := strings.Join(boundClasses(expr), " "); got != want {
			t.Errorf("boundClasses(%q) = %q, want %q", expr, got, want)
		}
	}
}
