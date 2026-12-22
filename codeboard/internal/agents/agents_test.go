package agents

import "testing"

func TestNormalizeName(t *testing.T) {
	for in, want := range map[string]string{
		"codeboard":       "codeboard",
		"Payments Writer": "payments-writer",
		"  my_repo.git ":  "my-repo-git",
		"--a--b--":        "a-b",
		"Dаn":             "d-n", // Cyrillic а is not ASCII
		"日本語":             "",
		"":                "",
		"a-very-long-repository-name-that-goes-on": "a-very-long-repository-name-that",
		"abcdefghijklmnopqrstuvwxyz-12345-x":       "abcdefghijklmnopqrstuvwxyz-12345",
	} {
		if got := NormalizeName(in); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", in, got, want)
		}
		if got := NormalizeName(in); len(got) > 32 {
			t.Errorf("NormalizeName(%q) is %d characters", in, len(got))
		}
	}
}

func TestHandle(t *testing.T) {
	a := Agent{PrincipalHandle: "dan", Name: "codeboard", Serial: "9f3a1c2e"}
	if got := a.Handle(); got != "@dan/codeboard-9f3a1c2e" {
		t.Fatalf("Handle() = %q", got)
	}
}
