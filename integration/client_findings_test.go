package integration

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/findings"
)

// TestClientUploadsFindings: `codeboard client findings upload` reads
// SARIF in the client, sends it over UploadFindings, and the server maps
// each finding to its declaration; readers and other scopes are refused,
// and a branch never synced is NOT_FOUND.
func TestClientUploadsFindings(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	g.write("cart/cart.go", "package cart\n\nfunc New() int {\n\treturn helper()\n}\n\nfunc helper() int { return 1 }\n")
	c1 := g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	mustSync(t, s, "ingested")
	ctx := context.Background()

	sarif := `{"version": "2.1.0", "runs": [{"tool": {"driver": {"name": "gosec", "rules": [
	  {"id": "G104", "properties": {"tags": ["security"]}}]}},
	  "results": [{"ruleId": "G104", "level": "warning", "message": {"text": "Errors unhandled"},
	    "locations": [{"physicalLocation": {"artifactLocation": {"uri": "file://` + filepath.ToSlash(g.dir) + `/cart/cart.go"},
	      "region": {"startLine": 4}}}]}]}]}`
	runs, err := findings.ParseSARIF(strings.NewReader(sarif), s.Repo.Root)
	if err != nil || len(runs) != 1 || len(runs[0].Findings) != 1 || runs[0].Findings[0].Path != "cart/cart.go" {
		t.Fatalf("parse: %+v, %v", runs, err)
	}
	res, err := s.UploadFindings(ctx, "master", c1, runs)
	if err != nil || res.GraphCommit != c1 || len(res.Tools) != 1 || res.Tools[0].GetStored() != 1 {
		t.Fatalf("upload: %+v, %v", res, err)
	}
	var ae *client.APIError
	for name, tc := range map[string]struct {
		token, ref string
		code       connect.Code
	}{
		"a reader":            {e.reader, "master", connect.CodePermissionDenied},
		"another scope":       {e.other, "master", connect.CodeNotFound},
		"a branch not synced": {e.writer, "nope", connect.CodeNotFound},
	} {
		other := &client.Syncer{Repo: s.Repo, Store: s.Store, Scope: s.Scope, RepoName: s.RepoName, API: e.api(tc.token)}
		if _, err := other.UploadFindings(ctx, tc.ref, c1, runs); !errors.As(err, &ae) || ae.Code != tc.code {
			t.Errorf("%s: %v, want %v", name, err, tc.code)
		}
	}
	if _, err := s.UploadFindings(ctx, "master", "not-a-commit", runs); !errors.As(err, &ae) || ae.Code != connect.CodeInvalidArgument {
		t.Errorf("a bad commit: %v", err)
	}
}
