package advisory

import "testing"

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		eco, a, b string
		want      int
	}{
		{EcoGo, "v1.2.3", "1.2.4", -1},
		{EcoGo, "v0.0.0-20230101000000-abcdefabcdef", "v0.1.0", -1},
		{EcoGo, "v2.0.0+incompatible", "2.0.0", 0},
		{EcoCargo, "1.0.0-alpha.1", "1.0.0", -1},
		{EcoNPM, "4.17.21", "4.17.3", 1},
		{EcoPyPI, "1.0", "1.0.0", 0},
		{EcoPyPI, "1.0a1", "1.0", -1},
		{EcoPyPI, "1.0.dev1", "1.0a1", -1},
		{EcoPyPI, "1.0rc1", "1.0", -1},
		{EcoPyPI, "1.0.post1", "1.0", 1},
		{EcoPyPI, "2!0.1", "10.0", 1},
		{EcoPyPI, "1.0+local", "1.0", 1},
		{EcoMaven, "1.0", "1.0.0", 0},
		{EcoMaven, "1.0-alpha-1", "1.0", -1},
		{EcoMaven, "1.0-SNAPSHOT", "1.0", -1},
		{EcoMaven, "1.0-rc1", "1.0-SNAPSHOT", -1},
		{EcoMaven, "1.0.Final", "1.0", 0},
		{EcoMaven, "1.0-sp1", "1.0", 1},
		{EcoMaven, "2.14.1", "2.15.0", -1},
		{EcoMaven, "2.17.0", "2.3.1", 1},
		{EcoMaven, "33.2.1-jre", "33.2.1-android", 1},
		{EcoMaven, "1.0-a1", "1.0-alpha-1", 0},
		{EcoMaven, "1.0.1", "1.0-1", 1},
		{EcoNuGet, "13.0.3", "13.0.1", 1},
		{EcoNuGet, "1.0.0-beta", "1.0.0", -1},
		{EcoNuGet, "1.0.0.0", "1.0", 0},
		{EcoNuGet, "1.0.0-alpha.2", "1.0.0-alpha.10", -1},
	} {
		got, ok := Compare(c.eco, c.a, c.b)
		if !ok || got != c.want {
			t.Errorf("%s %s vs %s: %d %v, want %d", c.eco, c.a, c.b, got, ok, c.want)
		}
		if back, _ := Compare(c.eco, c.b, c.a); back != -c.want {
			t.Errorf("%s %s vs %s: not antisymmetric (%d)", c.eco, c.b, c.a, back)
		}
	}
	if _, ok := Compare(EcoPyPI, "not a version", "1.0"); ok {
		t.Error("an unparsable PyPI version compared")
	}
}
