package sourcepolicy

import "testing"

func TestDeploymentSettings(t *testing.T) {
	if d, err := ParseDeployment("", ""); err != nil || d.Default != Full || d.Max != Full {
		t.Fatalf("unset: %+v, %v", d, err)
	}
	if d, err := ParseDeployment("off", "index"); err != nil || d.Default != Off || d.Max != Index {
		t.Fatalf("set: %+v, %v", d, err)
	}
	if _, err := ParseDeployment("Off", ""); err == nil {
		t.Error("accepted Off")
	}
	// In code, unset means full and a mistake means off, never more.
	if s := New(nil, Deployment{Max: "everything"}); s.dep.Default != Full || s.dep.Max != Off {
		t.Fatalf("normalised: %+v", s.dep)
	}
	if lower(Full, Index) != Index || lower(Off, Full) != Off {
		t.Error("lower")
	}
}
