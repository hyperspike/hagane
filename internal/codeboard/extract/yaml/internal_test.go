package yaml

import "testing"

func TestPointer(t *testing.T) {
	for in, want := range map[string]string{"/users/{id}": "~1users~1{id}", "a~b": "a~0b", "~/": "~0~1"} {
		if got := pointer(in); got != want {
			t.Errorf("pointer(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPaths(t *testing.T) {
	for _, c := range []struct {
		from, p, want string
		ok            bool
	}{
		{"deploy/compose.yaml", "./web", "deploy/web", true},
		{"deploy/compose.yaml", "../Dockerfile", "Dockerfile", true},
		{"compose.yaml", "../outside", "", false},
		{"compose.yaml", "/var/run/docker.sock", "", false},
		{"compose.yaml", "~/.ssh", "", false},
		{"compose.yaml", "${HOME}/x", "", false},
		{"compose.yaml", "https://github.com/a/b.git", "", false},
		{"compose.yaml", "git@github.com:a/b.git", "", false},
	} {
		got, ok := fsPath(c.from, c.p)
		if got != c.want || ok != c.ok {
			t.Errorf("fsPath(%q, %q) = %q, %v", c.from, c.p, got, ok)
		}
	}
	if p, ok := rootPath("./.github/actions/x"); !ok || p != ".github/actions/x" {
		t.Errorf("rootPath: %q %v", p, ok)
	}
	if _, ok := rootPath("actions/checkout@v4"); ok {
		t.Error("an external action resolved")
	}
}

func TestFirstParagraph(t *testing.T) {
	if got := firstParagraph("  One\n  line.\n\nTwo."); got != "One line." {
		t.Errorf("got %q", got)
	}
}
