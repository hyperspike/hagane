package authz_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/webhook"
)

// giteaStack is a stack whose users push with their API tokens.
func giteaStack(t *testing.T) *stack {
	t.Helper()
	st := newStack(t)
	st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience, "--user-tokens")
	if _, err := st.git.SyncPrincipals(context.Background(), st.db.Super, st.ts.URL); err != nil {
		t.Fatal(err)
	}
	return st
}

// giteaHost is st's other address, whose root is Gitea's API.
func giteaHost(st *stack) string { return strings.Replace(st.ts.URL, "127.0.0.1", "localhost", 1) }

// tool calls the compatible API as Gitea's clients do.
type tool struct {
	t     *testing.T
	base  string
	token string
}

func (g tool) raw(method, path, ctype string, body io.Reader) (*http.Response, []byte) {
	g.t.Helper()
	r, err := http.NewRequest(method, g.base+path, body)
	if err != nil {
		g.t.Fatal(err)
	}
	if g.token != "" {
		r.Header.Set("Authorization", "token "+g.token)
	}
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatal(err)
	}
	return resp, b
}

// call wants status and gives the answer: an object, a list or nil.
func (g tool) call(status int, method, path string, in any) any {
	g.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	resp, b := g.raw(method, "/compat/gitea/api/v1"+path, "application/json", body)
	// The answers, to check against Gitea's own spec.
	if d := os.Getenv("HAGANE_TEST_DUMP_GITEA"); d != "" {
		if w, err := os.OpenFile(d, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintf(w, "%s %s %d %s\n", method, path, resp.StatusCode, bytes.TrimSpace(b))
			_ = w.Close()
		}
	}
	if resp.StatusCode != status {
		g.t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, status, b)
	}
	var out any
	if len(b) > 0 {
		if err := json.Unmarshal(b, &out); err != nil {
			g.t.Fatalf("%s %s: %v: %s", method, path, err, b)
		}
	}
	return out
}

// dig walks v by keys and indexes.
func dig(v any, keys ...any) any {
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestGiteaCompat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := giteaStack(t)
	native := st.client(t, fixture.TokenAlice)
	c, _ := native.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	alice := tool{t, st.ts.URL, fixture.TokenAlice}
	bob := tool{t, st.ts.URL, fixture.TokenBob}
	const R = "/repos/acme/gadgets"
	num := func(v any) string { t.Helper(); return fmt.Sprintf("%.0f", v) }
	commit := func(branch, from, path, text string) {
		t.Helper()
		b := map[string]any{"branch": branch, "message": "add " + path, "changes": []any{map[string]any{"action": "create", "path": path, "content": text}}}
		if from != "" {
			b["from"] = from
		}
		j, _ := json.Marshal(b)
		r, err := native.CommitFilesWithBodyWithResponse(ctx, "acme", "gadgets", "application/json", bytes.NewReader(j))
		if err != nil || r.StatusCode() != 201 {
			t.Fatalf("commit: %v %s", err, r.Body)
		}
	}

	// Who and where.
	eq(t, "version", dig(alice.call(200, "GET", "/version", nil), "version"), "1.25.0")
	eq(t, "me", dig(alice.call(200, "GET", "/user", nil), "login"), "alice")
	tool{t, st.ts.URL, "hguser_wrong"}.call(401, "GET", "/user", nil)
	bob.call(404, "GET", R, nil)
	repo := alice.call(200, "GET", R, nil)
	eq(t, "push", dig(repo, "permissions", "push"), true)
	eq(t, "empty", dig(repo, "empty"), false)
	eq(t, "squash", dig(repo, "allow_squash_merge"), true)
	eq(t, "org repos", len(alice.call(200, "GET", "/orgs/acme/repos?limit=50", nil).([]any)) > 0, true)
	alice.call(200, "GET", "/repos/search?limit=5&archived=false", nil)
	if m := dig(alice.call(404, "GET", R+"/wiki/pages", nil), "message"); !strings.Contains(fmt.Sprint(m), "GET /repos/acme/gadgets/wiki/pages") {
		t.Errorf("an operation not served: %v", m)
	}

	// Code.
	commit("main", "", "dir/a.txt", "hello\n")
	f := alice.call(200, "GET", R+"/contents/dir/a.txt?ref=main", nil)
	text, _ := base64.StdEncoding.DecodeString(fmt.Sprint(dig(f, "content")))
	eq(t, "file", string(text), "hello\n")
	eq(t, "directory", dig(alice.call(200, "GET", R+"/contents/dir", nil), 0, "path"), "dir/a.txt")
	alice.call(404, "GET", R+"/contents/nope", nil)
	if resp, b := alice.raw("GET", "/compat/gitea/api/v1"+R+"/raw/dir/a.txt", "", nil); resp.StatusCode != 200 || string(b) != "hello\n" {
		t.Errorf("raw: %d %q", resp.StatusCode, b)
	}
	commit("renovate/x", "main", "b.txt", "b\n")
	commit("deep/base", "main", "c.txt", "c\n")
	sha := fmt.Sprint(dig(alice.call(200, "GET", R+"/branches/renovate/x", nil), "commit", "id"))
	eq(t, "branches", len(alice.call(200, "GET", R+"/branches", nil).([]any)), 3)

	// Statuses, read by a branch with a slash.
	alice.call(201, "POST", R+"/statuses/"+sha, map[string]any{"state": "skipped", "context": "renovate/stability", "description": "later"})
	s := alice.call(200, "GET", R+"/commits/renovate/x/statuses", nil)
	eq(t, "status", dig(s, 0, "status"), "success")
	eq(t, "status description", dig(s, 0, "description"), "skipped: later")
	eq(t, "combined", dig(alice.call(200, "GET", R+"/commits/renovate/x/status", nil), "state"), "success")

	eq(t, "combined's page 2", len(dig(alice.call(200, "GET", R+"/commits/renovate/x/status?page=2", nil), "statuses").([]any)), 0)

	// At the root of a host of its own.
	own := tool{t, giteaHost(st), fixture.TokenAlice}
	if resp, b := own.raw("GET", "/api/v1"+R+"/branches/renovate%2Fx", "", nil); resp.StatusCode != 200 || !strings.Contains(string(b), sha) {
		t.Errorf("own host: %d %s", resp.StatusCode, b)
	}
	if resp, _ := own.raw("GET", "/acme/gadgets.git/info/refs?service=git-upload-pack", "", nil); resp.Request.URL.Host != strings.TrimPrefix(own.base, "http://") {
		t.Errorf("git on its own host went to %s", resp.Request.URL)
	}
	if resp, _ := own.raw("GET", "/acme/gadgets", "", nil); "http://"+resp.Request.URL.Host != st.ts.URL {
		t.Errorf("a page on its own host stayed at %s", resp.Request.URL)
	}

	// Issues, labels and comments, by number.
	l, err := native.CreateLabelWithResponse(ctx, "acme", "gadgets", client.CreateLabel{Name: "deps", Color: "ff0000"})
	if err != nil || l.StatusCode() != 201 {
		t.Fatalf("label: %v %s", err, l.Body)
	}
	label := dig(alice.call(200, "GET", R+"/labels", nil), 0, "id")
	is := alice.call(201, "POST", R+"/issues", map[string]any{"title": "Dashboard", "body": strings.Repeat("é", 70000), "labels": []any{label}})
	eq(t, "issue label", dig(is, "labels", 0, "name"), "deps")
	if b := fmt.Sprint(dig(is, "body")); !strings.HasSuffix(b, "longer than Hagane keeps.*\n") {
		t.Errorf("a long body isn't cut: …%q", b[max(0, len(b)-60):])
	}
	n := num(dig(is, "number"))
	alice.call(422, "POST", R+"/issues", map[string]any{"title": "x", "labels": []any{12345}})
	eq(t, "closed", dig(alice.call(201, "PATCH", R+"/issues/"+n, map[string]any{"state": "closed", "body": "short"}), "state"), "closed")
	cm := alice.call(201, "POST", R+"/issues/"+n+"/comments", map[string]any{"body": "one"})
	id := num(dig(cm, "id"))
	eq(t, "comment edited", dig(alice.call(200, "PATCH", R+"/issues/comments/"+id, map[string]any{"body": "two"}), "body"), "two")
	bob.call(404, "PATCH", R+"/issues/comments/"+id, map[string]any{"body": "mine"})
	eq(t, "comments", dig(alice.call(200, "GET", R+"/issues/"+n+"/comments", nil), 0, "body"), "two")
	alice.call(204, "DELETE", R+"/issues/comments/"+id, nil)
	alice.call(404, "DELETE", R+"/issues/comments/"+id, nil)

	// Dependencies are what blocks what.
	other := num(dig(alice.call(201, "POST", R+"/issues", map[string]any{"title": "Schema"}), "number"))
	meta := map[string]any{"owner": "acme", "repo": "gadgets", "index": json.Number(other)}
	alice.call(201, "POST", R+"/issues/"+n+"/dependencies", meta)
	eq(t, "dependencies", num(dig(alice.call(200, "GET", R+"/issues/"+n+"/dependencies", nil), 0, "number")), other)
	eq(t, "blocks", num(dig(alice.call(200, "GET", R+"/issues/"+other+"/blocks", nil), 0, "number")), n)
	alice.call(201, "DELETE", R+"/issues/"+other+"/blocks", map[string]any{"owner": "acme", "repo": "gadgets", "index": json.Number(n)})
	eq(t, "no dependencies", fmt.Sprint(alice.call(200, "GET", R+"/issues/"+n+"/dependencies", nil)), "[]")

	// Pull requests.
	pr := alice.call(201, "POST", R+"/pulls", map[string]any{"title": "WIP: Update x", "body": "b", "head": "renovate/x", "base": "deep/base",
		"labels": []any{label}, "assignees": []string{"alice"}})
	p := num(dig(pr, "number"))
	eq(t, "draft title", dig(pr, "title"), "WIP: Update x")
	eq(t, "draft", dig(pr, "draft"), true)
	eq(t, "head", dig(pr, "head", "label"), "renovate/x")
	eq(t, "head sha", dig(pr, "head", "sha"), sha)
	eq(t, "head repo", dig(pr, "head", "repo", "full_name"), "acme/gadgets")
	eq(t, "assignee", dig(pr, "assignees", 0, "login"), "alice")
	eq(t, "by branches", num(dig(alice.call(200, "GET", R+"/pulls/deep/base/renovate/x", nil), "number")), p)
	alice.call(404, "GET", R+"/pulls/main/renovate/x", nil)
	ed := alice.call(201, "PATCH", R+"/pulls/"+p, map[string]any{"title": "Update x", "body": "b", "base": "main", "state": "open"})
	eq(t, "ready", dig(ed, "draft"), false)
	eq(t, "new base", dig(ed, "base", "ref"), "main")
	commit("two", "main", "d.txt", "d\n")
	alice.call(201, "POST", R+"/pulls", map[string]any{"title": "Two", "head": "two", "base": "main"})
	alice.call(201, "PATCH", R+"/pulls/"+p, map[string]any{"body": "newer"})
	resp, b := alice.raw("GET", "/compat/gitea/api/v1"+R+"/pulls?state=all&sort=recentupdate&limit=1", "", nil)
	var ps []any
	if err := json.Unmarshal(b, &ps); err != nil {
		t.Fatal(err)
	}
	eq(t, "updated first", num(dig(ps, 0, "number")), p)
	eq(t, "listed mergeable", dig(ps, 0, "mergeable"), true)
	eq(t, "total", resp.Header.Get("X-Total-Count"), "2")
	if !strings.Contains(resp.Header.Get("Link"), `page=2&sort=recentupdate&state=all>; rel="next"`) {
		t.Errorf("link: %s", resp.Header.Get("Link"))
	}
	eq(t, "page 2", len(alice.call(200, "GET", R+"/pulls?state=all&limit=1&page=2", nil).([]any)), 1)
	eq(t, "past the end", len(alice.call(200, "GET", R+"/pulls?state=all&limit=1&page=3", nil).([]any)), 0)
	eq(t, "issue lists", len(alice.call(200, "GET", R+"/issues?state=all&type=issues", nil).([]any)), 2) // with the dependency
	alice.call(422, "POST", R+"/pulls/"+p+"/merge", map[string]any{"Do": "rebase-merge"})
	alice.call(200, "POST", R+"/pulls/"+p+"/merge", map[string]any{"Do": "squash", "delete_branch_after_merge": true})
	m := alice.call(200, "GET", R+"/pulls/"+p, nil)
	eq(t, "merged", dig(m, "merged"), true)
	alice.call(404, "GET", R+"/branches/renovate/x", nil)

	// Releases, as the release action makes them.
	rel := alice.call(201, "POST", R+"/releases", map[string]any{"tag_name": "v1/a", "target_commitish": "main", "name": "One", "draft": true})
	rid := num(dig(rel, "id"))
	form := &bytes.Buffer{}
	mw := multipart.NewWriter(form)
	w, _ := mw.CreateFormFile("attachment", "a b.txt")
	_, _ = w.Write([]byte("bits"))
	_ = mw.Close()
	if resp, b := alice.raw("POST", "/compat/gitea/api/v1"+R+"/releases/"+rid+"/assets?name=a%20b.txt", mw.FormDataContentType(), form); resp.StatusCode != 201 {
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	eq(t, "a draft by tag", dig(alice.call(200, "GET", R+"/releases/tags/v1%2Fa", nil), "draft"), true)
	eq(t, "published", dig(alice.call(200, "PATCH", R+"/releases/"+rid, map[string]any{"draft": false, "hide_archive_links": true}), "draft"), false)
	latest := alice.call(200, "GET", R+"/releases/latest", nil)
	u := strings.TrimPrefix(fmt.Sprint(dig(latest, "assets", 0, "browser_download_url")), st.ts.URL)
	if resp, b := alice.raw("GET", u, "", nil); resp.StatusCode != 200 || string(b) != "bits" {
		t.Errorf("download %s: %d %q", u, resp.StatusCode, b)
	}
	if resp, _ := bob.raw("GET", u, "", nil); resp.StatusCode != 404 {
		t.Errorf("bob downloads: %d", resp.StatusCode)
	}
	eq(t, "tag", dig(alice.call(200, "GET", R+"/tags/v1%2Fa", nil), "name"), "v1/a")
	alice.call(204, "DELETE", R+"/releases/tags/v1%2Fa", nil)
	alice.call(404, "GET", R+"/releases/"+rid, nil)
}

// TestNumID: the number SQL gives an id is the one in webhooks and the API.
func TestNumID(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	for range 50 {
		id := uuid.New()
		var n int64
		if err := st.db.Super.QueryRow(context.Background(), `SELECT hagane_num_id($1)`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != webhook.NumID(id.String()) {
			t.Fatalf("%s: %d in SQL, %d in Go", id, n, webhook.NumID(id.String()))
		}
	}
}

// TestGiteaCompatConfidential: Gitea has no confidential issues, so its API
// here shows a confidential issue or comment only to whoever may read them,
// as Hagane's does.
func TestGiteaCompatConfidential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := giteaStack(t)
	native := st.client(t, fixture.TokenAlice)
	const word = "walrus-in-the-attic"
	secret, err := native.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: word, Confidential: ptr(true)})
	if err != nil || secret.StatusCode() != 201 {
		t.Fatalf("confidential issue: %v %s", err, secret.Body)
	}
	pub, err := native.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Ordinary"})
	if err != nil || pub.StatusCode() != 201 {
		t.Fatalf("issue: %v %s", err, pub.Body)
	}
	for _, c := range []client.IssueCommentBody{{Body: "Internally: " + word, Confidential: ptr(true)}, {Body: "Out loud"}} {
		if r, err := native.CreateIssueCommentWithResponse(ctx, "acme", "site", pub.JSON201.Number, c); err != nil || r.StatusCode() != 201 {
			t.Fatalf("comment: %v %s", err, r.Body)
		}
	}
	alice, dave := tool{t, st.ts.URL, fixture.TokenAlice}, tool{t, st.ts.URL, fixture.TokenDave}
	const R = "/repos/acme/site"
	s, p := fmt.Sprint(secret.JSON201.Number), fmt.Sprint(pub.JSON201.Number)
	has := func(v any) bool { b, _ := json.Marshal(v); return strings.Contains(string(b), word) }
	if !has(alice.call(200, "GET", R+"/issues?state=all&limit=50", nil)) || !has(alice.call(200, "GET", R+"/issues/"+p+"/comments", nil)) {
		t.Error("alice, who may, doesn't see them")
	}
	alice.call(200, "GET", R+"/issues/"+s, nil)
	if has(dave.call(200, "GET", R+"/issues?state=all&limit=50", nil)) {
		t.Error("dave lists the confidential issue")
	}
	dave.call(404, "GET", R+"/issues/"+s, nil)
	dave.call(404, "GET", R+"/issues/"+s+"/comments", nil)
	cs := dave.call(200, "GET", R+"/issues/"+p+"/comments", nil)
	if has(cs) || len(cs.([]any)) != 1 {
		t.Errorf("dave's comments: %v", cs)
	}
}
