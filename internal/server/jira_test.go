package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/jira"
)

// TestJira: an org's admin connects a Jira site; the pushes and pull
// requests after that which name Jira issues are sent to its development
// information API, and nothing that names none.
func TestJira(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	var mu sync.Mutex
	var sent []map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/_edge/tenant_info":
			_, _ = io.WriteString(w, `{"cloudId":"cloud-1"}`)
		case r.URL.Path == "/oauth/token":
			var m map[string]string
			_ = json.Unmarshal(b, &m)
			if m["client_secret"] != "s3cret" || m["grant_type"] != "client_credentials" {
				http.Error(w, `{"error":"access_denied"}`, http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"tok-1","expires_in":3600}`)
		case r.URL.Path == "/jira/devinfo/0.1/cloud/cloud-1/bulk" && r.Header.Get("Authorization") == "Bearer tok-1":
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			sent = append(sent, m)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(fake.Close)
	h.srv.SetJira(jira.Client{API: fake.URL})

	before := h.srv.Git.PushAs(fixture.RepoWidgets, "main", "PROJ-1 before the connection", map[string]string{"z.txt": "z"}, 0)
	_ = before
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := dave.SetOrgJiraWithResponse(ctx, "acme", client.SetOrgJira{SiteUrl: fake.URL, ClientId: "c", ClientSecret: ptr("s3cret")})
	want(t, "dave", d, err, 403)
	bad, err := alice.SetOrgJiraWithResponse(ctx, "acme", client.SetOrgJira{SiteUrl: fake.URL, ClientId: "c", ClientSecret: ptr("wrong")})
	want(t, "a wrong secret", bad, err, 400)
	j, err := alice.SetOrgJiraWithResponse(ctx, "acme", client.SetOrgJira{SiteUrl: fake.URL + "/", ClientId: "c", ClientSecret: ptr("s3cret")})
	want(t, "connect", j, err, 200)
	if !j.JSON200.Connected || deref(j.JSON200.CloudId) != "cloud-1" || strings.Contains(string(j.Body), "s3cret") {
		t.Fatalf("connection %s", j.Body)
	}

	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "PROJ-7-fix", From: "main"})
	want(t, "branch", br, err, 201)
	sha := h.srv.Git.PushAs(fixture.RepoWidgets, "PROJ-7-fix", "PROJ-7 fix the thing\n\nMore", map[string]string{"y.txt": "y"}, 0)
	h.srv.Git.PushAs(fixture.RepoWidgets, "main", "nothing to see", map[string]string{"x.txt": "x"}, 0)
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "PROJ-7: fix", Head: "PROJ-7-fix", Base: "main"})
	want(t, "pull", pr, err, 201)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Jira(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := sent
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("sent %v", got)
	}
	raw, _ := json.Marshal(got[0])
	body := string(raw)
	for _, w := range []string{`"name":"acme/widgets"`, `"hash":"` + sha + `"`, `"issueKeys":["PROJ-7"]`, `"name":"PROJ-7-fix"`,
		`"title":"PROJ-7: fix"`, `"status":"OPEN"`, `"sourceBranch":"PROJ-7-fix"`} {
		if !strings.Contains(body, w) {
			t.Errorf("no %s in %s", w, body)
		}
	}
	for _, w := range []string{"PROJ-1", "nothing to see"} {
		if strings.Contains(body, w) {
			t.Errorf("%s was sent: %s", w, body)
		}
	}
	g, err := alice.GetOrgJiraWithResponse(ctx, "acme")
	want(t, "status", g, err, 200)
	if deref(g.JSON200.LastStatus) != client.JiraOk {
		t.Errorf("status %+v", g.JSON200)
	}
	dc, err := alice.DisconnectOrgJiraWithResponse(ctx, "acme")
	want(t, "disconnect", dc, err, 204)
}
