package integration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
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

// TestSyncAnalyzes: in a repository whose .codeboard/config says
// "analyze = on", each sync that ingests a commit analyses its Go code and
// its other source files and graph, and uploads the findings as
// codeboard-go, codeboard-source and codeboard-graph; the next commit's fix shows as
// fixed. CODEBOARD_CLIENT_ANALYZE=off (NoAnalyze) and repositories that do
// not opt in are left alone.
func TestSyncAnalyzes(t *testing.T) {
	e := newGraphEnv(t, 0)
	g := newGitRepo(t)
	web := "package web\n\nimport (\n\t\"net/http\"\n\t\"os/exec\"\n)\n\n" +
		"func Register(mux *http.ServeMux) { mux.HandleFunc(\"GET /run\", run) }\n\n" +
		"func run(w http.ResponseWriter, r *http.Request) {\n\t_ = exec.Command(\"sh\", \"-c\", \"echo \"+r.URL.Query().Get(\"x\")).Run()\n}\n"
	insecure := "package net\n\nimport \"crypto/tls\"\n\nfunc Config() *tls.Config {\n\treturn &tls.Config{InsecureSkipVerify: true}\n}\n"
	g.write("net/tls.go", insecure)
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	if out := mustSync(t, s, "ingested"); out.Analysis != nil {
		t.Fatalf("analysed without opting in: %+v", out.Analysis)
	}

	g.write(".codeboard/config", "analyze = on\n")
	g.write("net/other.go", "package net\n\nfunc Other() {}\n")
	g.commit("opt in")
	off := e.syncer(t, g, t.TempDir())
	off.NoAnalyze = true
	if out := mustSync(t, off, "ingested"); out.Analysis != nil {
		t.Fatalf("analysed despite the developer's veto: %+v", out.Analysis)
	}

	g.write("net/more.go", "package net\n\nfunc More() {}\n")
	g.write("tools/run.py", "import subprocess\n\n\ndef run(name):\n    subprocess.run(\"echo \" + name, shell=True)\n")
	g.write("web/web.go", web)
	g.commit("more")
	out := mustSync(t, s, "ingested")
	// TLS, the shell script in web.go, again as reached from its route,
	// and the Python one.
	if a := out.Analysis; a == nil || a.Error != "" || a.Findings != 4 {
		t.Fatalf("analysis: %+v", a)
	}
	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.writer, "")
	if err != nil {
		t.Fatal(err)
	}
	res, isErr := call(t, cs, "graph_findings", map[string]any{"tool": "codeboard-go"})
	if r, ok := res["result"].(map[string]any); ok {
		res = r
	}
	fs, _ := res["findings"].([]any)
	if isErr || len(fs) != 2 {
		t.Fatalf("graph_findings: %v", res)
	}
	if f := fs[0].(map[string]any); f["rule_id"] != "tls-insecure-skip-verify" || f["node"] != "net::Config" || f["category"] != "security" {
		t.Errorf("finding: %v", f)
	}

	res, isErr = call(t, cs, "graph_findings", map[string]any{"tool": "codeboard-source"})
	if r, ok := res["result"].(map[string]any); ok {
		res = r
	}
	if fs, _ := res["findings"].([]any); isErr || len(fs) != 1 || fs[0].(map[string]any)["rule_id"] != "shell-command-built" ||
		fs[0].(map[string]any)["path"] != "tools/run.py" {
		t.Fatalf("graph_findings codeboard-source: %v", res)
	}

	res, isErr = call(t, cs, "graph_findings", map[string]any{"tool": "codeboard-graph"})
	if r, ok := res["result"].(map[string]any); ok {
		res = r
	}
	if fs, _ := res["findings"].([]any); isErr || len(fs) != 1 || fs[0].(map[string]any)["rule_id"] != "entry-reaches-shell-command-built" ||
		!strings.Contains(fmt.Sprint(fs[0].(map[string]any)["message"]), "route GET /run: run") {
		t.Fatalf("graph_findings codeboard-graph: %v", res)
	}

	g.write("net/tls.go", strings.Replace(insecure, "true", "false", 1))
	g.write("tools/run.py", "import subprocess\n\n\ndef run(name):\n    subprocess.run([\"echo\", name])\n")
	g.write("web/web.go", strings.Replace(web, `"sh", "-c", "echo "+`, `"echo", `, 1))
	g.commit("fix")
	if a := mustSync(t, s, "ingested").Analysis; a == nil || a.Findings != 0 || a.Fixed != 4 {
		t.Fatalf("after the fix: %+v", a)
	}
}
