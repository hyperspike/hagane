package server_test

import (
	"net/http/httptest"
	"testing"

	"github.com/hyperspike/hagane/internal/server"
)

// TestIsGitPath: the git proxy takes git's requests, with or without
// .git, and leaves the SPA its pages.
func TestIsGitPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		method, target string
		git            bool
	}{
		{"GET", "/acme/widgets.git/info/refs?service=git-upload-pack", true},
		{"GET", "/acme/widgets/info/refs?service=git-receive-pack", true},
		{"POST", "/acme/widgets/git-upload-pack", true},
		{"POST", "/acme/widgets.git/git-receive-pack", true},
		{"GET", "/acme/widgets/info/refs", false}, // a page, maybe
		{"GET", "/acme/widgets/git-upload-pack", false},
		{"GET", "/acme/widgets", false},
		{"GET", "/acme/widgets/tree/main", false},
		{"POST", "/acme/widgets/sub/git-upload-pack", false},
		{"GET", "/api/v1/acme/widgets.git/info/refs?service=git-upload-pack", false},
	} {
		if got := server.IsGitPath(httptest.NewRequest(c.method, c.target, nil)); got != c.git {
			t.Errorf("%s %s: %v, want %v", c.method, c.target, got, c.git)
		}
	}
}
