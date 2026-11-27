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
		if got := strings.Join(boundClasses(expr, nil), " "); got != want {
			t.Errorf("boundClasses(%q) = %q, want %q", expr, got, want)
		}
	}
}

func TestBoundModuleClasses(t *testing.T) {
	for expr, want := range map[string]string{
		`[$style.pill, theme.dark]`:   "pill dark",
		`{ [$style['big-one']]: on }`: "big-one",
		`obj.$style.no, x$style.no`:   "",
		`$style.a + ' ' + theme['b']`: "a b",
	} {
		if got := strings.Join(boundClasses(expr, []string{"$style", "theme"}), " "); got != want {
			t.Errorf("boundClasses(%q) = %q, want %q", expr, got, want)
		}
	}
}
