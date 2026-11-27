package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestGitHubRemotePattern(t *testing.T) {
	for remote, want := range map[string][3]string{
		"https://github.com/acme/shop.git":      {"github.com", "acme", "shop"},
		"https://x-token@github.com/acme/shop/": {"github.com", "acme", "shop"},
		"git@github.com:acme/shop.git":          {"github.com", "acme", "shop"},
		"ssh://git@github.com/acme/shop":        {"github.com", "acme", "shop"},
		"https://ghe.example.com/acme/shop.git": {"ghe.example.com", "acme", "shop"},
	} {
		m := githubRemote.FindStringSubmatch(remote)
		if m == nil || [3]string{m[1], m[2], m[3]} != want {
			t.Errorf("%s: %q", remote, m)
		}
	}
	if githubRemote.MatchString("/srv/git/shop") {
		t.Error("a local path matched")
	}
}

func TestGitHubClient(t *testing.T) {
	var graphqlQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &req)
			graphqlQueries = append(graphqlQueries, req.Query)
			pr := `{"number": 7, "title": "Speed up", "headRefName": "fast", "baseRefName": "main", "isDraft": false,
				"reviewDecision": "APPROVED", "updatedAt": "2026-11-26T00:00:00Z", "additions": 3, "deletions": 1,
				"author": {"login": "dev"}, "commits": {"nodes": [{"commit": {"statusCheckRollup": {"contexts": {"nodes": [
				{"__typename": "CheckRun", "status": "COMPLETED", "conclusion": "SUCCESS"},
				{"__typename": "StatusContext", "state": "PENDING"}]}}}}]}}`
			switch {
			case strings.Contains(req.Query, "defaultBranchRef"):
				fmt.Fprint(w, `{"data": {"repository": {"defaultBranchRef": {"name": "trunk"}}}}`)
			case strings.Contains(req.Query, "pullRequests"):
				fmt.Fprintf(w, `{"data": {"repository": {"pullRequests": {"nodes": [%s]}}}}`, pr)
			case req.Variables["k"] == float64(7):
				fmt.Fprintf(w, `{"data": {"repository": {"pullRequest": %s}}}`, pr)
			default:
				fmt.Fprint(w, `{"data": {"repository": {"pullRequest": null}}, "errors": [{"message": "Could not resolve to a PullRequest"}]}`)
			}
		case "/repos/acme/shop/pulls/7/files":
			if r.URL.Query().Get("page") == "1" {
				var batch []string
				for i := range 100 {
					batch = append(batch, fmt.Sprintf(`{"filename": "f%d.go"}`, i))
				}
				fmt.Fprintf(w, "[%s]", strings.Join(batch, ","))
				return
			}
			fmt.Fprint(w, `[{"filename": "new.go", "previous_filename": "old.go"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	g := &GitHub{API: srv.URL, GraphQL: srv.URL + "/graphql", Token: "tok", Owner: "acme", Name: "shop", HTTP: srv.Client()}
	ctx := context.Background()

	if b, err := g.DefaultBranch(ctx, ""); err != nil || b != "trunk" {
		t.Fatalf("default branch: %q %v", b, err)
	}
	prs, err := g.OpenPRs(ctx, "", 500)
	if err != nil || len(prs) != 1 {
		t.Fatalf("open: %+v %v", prs, err)
	}
	p := prs[0]
	if p.Author.Login != "dev" || len(p.StatusCheckRollup) != 2 || ciState(p) != "PENDING" || p.ReviewDecision != "APPROVED" {
		t.Fatalf("decoded: %+v (ci %s)", p, ciState(p))
	}
	if !strings.Contains(graphqlQueries[1], "first: $k") {
		t.Fatalf("query: %s", graphqlQueries[1])
	}
	if one, err := g.PR(ctx, "acme/shop", 7); err != nil || one.HeadRefName != "fast" {
		t.Fatalf("one: %+v %v", one, err)
	}
	if _, err := g.PR(ctx, "", 8); err == nil || !strings.Contains(err.Error(), "Could not resolve") {
		t.Fatalf("missing pull request: %v", err)
	}
	files, err := g.PRFiles(ctx, "", 7)
	if err != nil || len(files) != 102 || !slices.Contains(files, "old.go") {
		t.Fatalf("files: %d %v", len(files), err)
	}
	if _, err := g.PR(ctx, "not-a-repo", 7); err == nil {
		t.Fatal("accepted a repo without owner")
	}
	g.Token = "wrong"
	if _, err := g.DefaultBranch(ctx, ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("bad token: %v", err)
	}
}
