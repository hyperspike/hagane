package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// harness runs the server and hands out generated clients per caller.
type harness struct {
	t   *testing.T
	srv *servertest.Fixture
	ts  *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	s := servertest.New(t)
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

// checkPerms checks the set form of the permission function against the
// per-repo one after every write, so each state a test passes through is
// a case (pgtest.DB.CheckRepoPermsSet), unless the write left everything
// the check reads as it was (pgtest.DB.CheckPermsSetsIfChanged).
func checkPerms(t *testing.T, db *pgtest.DB, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			db.CheckPermsSetsIfChanged(t)
		}
	})
}

func (h *harness) as(token string) *client.ClientWithResponses {
	h.t.Helper()
	c, err := client.NewClientWithResponses(h.ts.URL+"/api/v1", client.WithRequestEditorFn(
		func(_ context.Context, r *http.Request) error {
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
			return nil
		}))
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func code(t *testing.T, body []byte) string {
	t.Helper()
	var p struct{ Code string }
	_ = json.Unmarshal(body, &p)
	return p.Code
}

var ctx = context.Background()

func TestEveryOperationHasMetadata(t *testing.T) {
	t.Parallel()
	// specgen fails the build without it; this guards the generated table.
	if got := len(specmeta.Operations); got != 674 {
		t.Fatalf("specmeta has %d operations, want 674", got)
	}
	for id, op := range specmeta.Operations {
		if op.Permission == "" || op.Surface == "" || op.Agent == "" {
			t.Errorf("%s: incomplete metadata %+v", id, op)
		}
		if op.Method != http.MethodGet && op.AuditEvent == "" {
			t.Errorf("%s: write without an audit event", id)
		}
	}
}

func TestVisibilityAndPermissions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cases := []struct {
		name, token, repo string
		want              int
	}{
		{"owner reads private", fixture.TokenAlice, "widgets", 200},
		{"writer reads private", fixture.TokenBob, "widgets", 200},
		{"member without role: private is invisible", fixture.TokenDave, "widgets", 404},
		{"other enterprise: private is invisible", fixture.TokenCarol, "widgets", 404},
		{"anonymous reads public", "", "site", 200},
		{"member reads internal", fixture.TokenDave, "handbook", 200},
		{"other enterprise: internal is invisible", fixture.TokenCarol, "handbook", 404},
		{"anonymous: internal is invisible", "", "handbook", 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := h.as(tc.token).GetRepositoryWithResponse(ctx, "acme", tc.repo)
			if err != nil {
				t.Fatal(err)
			}
			if r.StatusCode() != tc.want {
				t.Fatalf("status %d, want %d: %s", r.StatusCode(), tc.want, r.Body)
			}
		})
	}

	// Visible but not permitted is 403; the probe already knows it exists.
	r, _ := h.as(fixture.TokenBob).DeleteRepositoryWithResponse(ctx, "acme", "widgets")
	if r.StatusCode() != 403 {
		t.Fatalf("writer deleting: %d, want 403", r.StatusCode())
	}
}

func TestListFiltersByVisibilityWithCursors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seen := func(token string) []string {
		var names []string
		params := &client.ListOrgRepositoriesParams{Limit: ptr(client.LimitParam(1))}
		for {
			r, err := h.as(token).ListOrgRepositoriesWithResponse(ctx, "acme", params)
			if err != nil || r.JSON200 == nil {
				t.Fatalf("list: %v %s", err, r.Body)
			}
			// Visibility is filtered in the query (RLS), so every page is
			// full: no short or empty page before the last, and no empty
			// last page after a cursor.
			if len(r.JSON200.Items) != 1 {
				t.Errorf("%s: page of %d, want exactly 1", token, len(r.JSON200.Items))
			}
			for _, it := range r.JSON200.Items {
				names = append(names, it.Name)
			}
			if r.JSON200.NextCursor == nil {
				return names
			}
			params.Cursor = r.JSON200.NextCursor
		}
	}
	if got := strings.Join(seen(fixture.TokenAlice), ","); got != "handbook,site,widgets" {
		t.Errorf("owner sees %s", got)
	}
	if got := strings.Join(seen(fixture.TokenCarol), ","); got != "site" {
		t.Errorf("other enterprise sees %s", got)
	}
}

func TestBranchCursorPagingAndSlashNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	var all []string
	params := &client.ListBranchesParams{Limit: ptr(client.LimitParam(2))}
	for pages := 0; ; pages++ {
		r, err := bob.ListBranchesWithResponse(ctx, "acme", "widgets", params)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("%v %s", err, r.Body)
		}
		if len(r.JSON200.Items) > 2 {
			t.Fatalf("page of %d with limit 2", len(r.JSON200.Items))
		}
		for _, b := range r.JSON200.Items {
			all = append(all, b.Name)
		}
		if r.JSON200.NextCursor == nil {
			break
		}
		params.Cursor = r.JSON200.NextCursor
	}
	if got := strings.Join(all, ","); got != "dev,feature/x,main,release-1,release-2" {
		t.Fatalf("branches %s", got)
	}
	// No limit sent: the validator fills in the spec's default of 30.
	if r, _ := bob.ListBranchesWithResponse(ctx, "acme", "widgets", nil); r.StatusCode() != 200 || len(r.JSON200.Items) != 5 {
		t.Fatalf("default limit: %d %s", r.StatusCode(), r.Body)
	}

	// A branch name with a slash travels as one %2F-escaped path segment.
	r, err := bob.GetBranchWithResponse(ctx, "acme", "widgets", "feature/x")
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != 200 || r.JSON200.Name != "feature/x" {
		t.Fatalf("get feature/x: %d %s (request %s)", r.StatusCode(), r.Body, r.HTTPResponse.Request.URL.EscapedPath())
	}
}

func TestSoftDeleteAndRestoreBranch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	if r, _ := bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev", nil); r.StatusCode() != 204 {
		t.Fatalf("delete: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.DeleteBranchWithResponse(ctx, "acme", "widgets", "main", nil); r.StatusCode() != 409 {
		t.Fatalf("delete default branch: %d, want 409", r.StatusCode())
	}
	r, _ := bob.ListBranchesWithResponse(ctx, "acme", "widgets", &client.ListBranchesParams{State: ptr(client.ListBranchesParamsState("deleted"))})
	if r.JSON200 == nil || len(r.JSON200.Items) != 1 || r.JSON200.Items[0].DeletedAt == nil {
		t.Fatalf("deleted list: %s", r.Body)
	}
	if r, _ := bob.RestoreBranchWithResponse(ctx, "acme", "widgets", "dev"); r.StatusCode() != 200 {
		t.Fatalf("restore: %d %s", r.StatusCode(), r.Body)
	}
}

func TestSoftDeleteAndRestoreRepository(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	if r, _ := alice.DeleteRepositoryWithResponse(ctx, "acme", "widgets"); r.StatusCode() != 204 {
		t.Fatalf("delete: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.GetRepositoryWithResponse(ctx, "acme", "widgets"); r.StatusCode() != 404 {
		t.Fatalf("get deleted: %d, want 404", r.StatusCode())
	}
	r, _ := alice.ListOrgRepositoriesWithResponse(ctx, "acme", &client.ListOrgRepositoriesParams{State: ptr(client.ListOrgRepositoriesParamsState("deleted"))})
	if r.JSON200 == nil || len(r.JSON200.Items) != 1 {
		t.Fatalf("deleted list: %s", r.Body)
	}
	rr, _ := alice.RestoreRepositoryWithResponse(ctx, "acme", "widgets")
	if rr.StatusCode() != 200 || rr.JSON200.DeletedAt != nil {
		t.Fatalf("restore: %d %s", rr.StatusCode(), rr.Body)
	}
}

func TestAgentsAreCappedAndGoverned(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	agent := h.as(fixture.TokenAgentBob)

	// allow: the agent creates a branch; the audit record names bob.
	r, _ := agent.CreateBranchWithResponse(ctx, "acme", "widgets",
		client.CreateBranchJSONRequestBody{Name: "agent/fix-1", From: "main"})
	if r.StatusCode() != 201 {
		t.Fatalf("agent create branch: %d %s", r.StatusCode(), r.Body)
	}
	last := h.srv.Last(t)
	if last.Event != "branch.created" || last.Actor != "agent-bob" || last.ActorKind != "agent" || last.OnBehalfOf != "bob" {
		t.Fatalf("audit %+v", last)
	}

	// deny: never, approval or not.
	if r, _ := agent.CreateUserRepositoryWithResponse(ctx, nil, client.CreateUserRepositoryJSONRequestBody{Name: "mine"}); r.StatusCode() != 403 || code(t, r.Body) != "agent_denied" {
		t.Fatalf("agent create user repo: %d %s", r.StatusCode(), r.Body)
	}

	// The agent's admin grant is capped by bob's write: no settings changes,
	// so 403 before x-agent is even consulted.
	u, _ := agent.UpdateRepositoryWithResponse(ctx, "acme", "widgets",
		&client.UpdateRepositoryParams{IfMatch: ptr(client.IfMatchParam(`"v1"`))}, client.UpdateRepositoryJSONRequestBody{Description: ptr("x")})
	if u.StatusCode() != 403 || code(t, u.Body) != "forbidden" {
		t.Fatalf("agent update: %d %s", u.StatusCode(), u.Body)
	}
}

func TestIfMatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	g, _ := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	tag := g.HTTPResponse.Header.Get("ETag")
	if tag == "" {
		t.Fatal("no ETag")
	}
	body := client.UpdateRepositoryJSONRequestBody{Archived: ptr(true)}
	if r, _ := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{}, body); r.StatusCode() != 428 {
		t.Fatalf("no If-Match: %d, want 446", r.StatusCode())
	}
	r, _ := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: &tag}, body)
	if r.StatusCode() != 200 || !r.JSON200.Archived {
		t.Fatalf("update: %d %s", r.StatusCode(), r.Body)
	}
	// Pointers in the update schema: false is sent and applied, not dropped.
	r2, _ := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets",
		&client.UpdateRepositoryParams{IfMatch: ptr(r.HTTPResponse.Header.Get("ETag"))},
		client.UpdateRepositoryJSONRequestBody{Archived: ptr(false)})
	if r2.StatusCode() != 200 || r2.JSON200.Archived {
		t.Fatalf("unarchive: %d %s", r2.StatusCode(), r2.Body)
	}
	if r, _ := alice.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: &tag}, body); r.StatusCode() != 412 {
		t.Fatalf("stale If-Match: %d, want 412", r.StatusCode())
	}
}

func TestValidationProblems(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", &client.CreateOrgRepositoryParams{},
		client.CreateOrgRepositoryJSONRequestBody{Name: "bad name!"})
	if r.StatusCode() != 400 || r.HTTPResponse.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("invalid name: %d %s", r.StatusCode(), r.Body)
	}
	if !strings.Contains(string(r.Body), `"field":"name"`) {
		t.Errorf("no field error for name: %s", r.Body)
	}
	l, _ := alice.ListBranchesWithResponse(ctx, "acme", "widgets", &client.ListBranchesParams{Limit: ptr(client.LimitParam(500))})
	if l.StatusCode() != 400 {
		t.Fatalf("limit 500: %d", l.StatusCode())
	}
	b, _ := alice.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranchJSONRequestBody{Name: "-x", From: "main"})
	if b.StatusCode() != 400 {
		t.Fatalf("option-like branch name: %d", b.StatusCode())
	}
}

func TestIdempotentCreateIsAuditedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	params := &client.CreateOrgRepositoryParams{IdempotencyKey: ptr(client.IdempotencyKeyParam("k-1"))}
	body := client.CreateOrgRepositoryJSONRequestBody{Name: "gadgets"}
	a, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", params, body)
	b, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", params, body)
	if a.StatusCode() != 201 || b.StatusCode() != 201 || a.JSON201.Id != b.JSON201.Id {
		t.Fatalf("idempotent create: %d %d", a.StatusCode(), b.StatusCode())
	}
	// Timestamps are UTC whatever the server's zone (store.Open).
	if _, off := a.JSON201.CreatedAt.Zone(); off != 0 {
		t.Errorf("created_at %s is not UTC", a.JSON201.CreatedAt)
	}
	if a.JSON201.DefaultBranch != "main" || a.JSON201.ObjectFormat != "sha1" || a.JSON201.Visibility != "private" {
		t.Errorf("defaults: %+v", a.JSON201)
	}
	n := 0
	for _, rec := range h.srv.Audit(t) {
		if rec.Event == "repo.created" {
			n++
			if rec.Resource != "repo:"+a.JSON201.Id.String() {
				t.Errorf("audit resource %q", rec.Resource)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d repo.created records, want 1", n)
	}
}

func TestUIMountSessionAndCrossOriginProtection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	do := func(method, path, site string) int {
		req, _ := http.NewRequest(method, h.ts.URL+"/api/ui"+path, strings.NewReader(`{"name":"ui-branch","from":"main"}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "__Host-session", Value: "sess-bob"})
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := do("GET", "/repos/acme/widgets", "cross-site"); got != 200 {
		t.Errorf("cross-site GET: %d (safe methods are allowed)", got)
	}
	if got := do("POST", "/repos/acme/widgets/branches", "cross-site"); got != 403 {
		t.Errorf("cross-site POST: %d, want 403", got)
	}
	if got := do("POST", "/repos/acme/widgets/branches", "same-origin"); got != 201 {
		t.Errorf("same-origin POST: %d, want 201", got)
	}
	// The cookie does nothing on the token mount.
	req, _ := http.NewRequest("GET", h.ts.URL+"/api/v1/repos/acme/widgets", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: "sess-bob"})
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("cookie on /api/v1: %d, want 404 (anonymous)", resp.StatusCode)
	}
}

func ptr[T any](v T) *T { return &v }

func approvalHeader(id string) *client.ApprovalHeaderParam {
	u := client.ApprovalHeaderParam(uuid.MustParse(id))
	return &u
}

func TestApprovalFlow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	agent, bob, alice := h.as(fixture.TokenAgentBob), h.as(fixture.TokenBob), h.as(fixture.TokenAlice)

	// 1. The agent's call doesn't run; it gets a pending Approval.
	d, _ := agent.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev", nil)
	if d.StatusCode() != 202 || d.JSON202.State != client.ApprovalStatePending || d.JSON202.OnBehalfOf != "bob" {
		t.Fatalf("agent delete branch: %d %s", d.StatusCode(), d.Body)
	}
	id := d.JSON202.Id.String()
	if loc := d.HTTPResponse.Header.Get("Location"); loc != "/approvals/"+id {
		t.Fatalf("Location %q", loc)
	}
	if b, _ := bob.GetBranchWithResponse(ctx, "acme", "widgets", "dev"); b.StatusCode() != 200 {
		t.Fatal("branch deleted before approval")
	}

	// 2. Bob sees it in his queue; alice (an org owner) does not, and can't decide it.
	q, _ := bob.ListMyApprovalsWithResponse(ctx, nil)
	if q.StatusCode() != 200 || len(q.JSON200.Items) != 1 || q.JSON200.Items[0].Operation != "deleteBranch" {
		t.Fatalf("bob's queue: %d %s", q.StatusCode(), q.Body)
	}
	if r, _ := alice.GetApprovalWithResponse(ctx, d.JSON202.Id); r.StatusCode() != 404 {
		t.Fatalf("alice sees bob's approval: %d", r.StatusCode())
	}
	if r, _ := alice.ApproveApprovalWithResponse(ctx, d.JSON202.Id, client.ApprovalDecision{}); r.StatusCode() != 404 {
		t.Fatalf("alice approves: %d", r.StatusCode())
	}

	// 3. The agent can't approve its own request.
	if r, _ := agent.ApproveApprovalWithResponse(ctx, d.JSON202.Id, client.ApprovalDecision{}); r.StatusCode() != 403 || code(t, r.Body) != "agent_denied" {
		t.Fatalf("agent self-approves: %d %s", r.StatusCode(), r.Body)
	}
	// Using it before it's approved fails.
	if r, _ := agent.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev",
		&client.DeleteBranchParams{ApprovalId: approvalHeader(id)}); r.StatusCode() != 403 || code(t, r.Body) != "approval_pending" {
		t.Fatalf("use pending: %d %s", r.StatusCode(), r.Body)
	}

	// 4. Bob approves. The approval is bound to the request: another branch doesn't match.
	if r, _ := bob.ApproveApprovalWithResponse(ctx, d.JSON202.Id, client.ApprovalDecision{Reason: ptr("ok")}); r.StatusCode() != 200 || r.JSON200.State != client.ApprovalStateApproved {
		t.Fatalf("approve: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := bob.RejectApprovalWithResponse(ctx, d.JSON202.Id, client.ApprovalDecision{}); r.StatusCode() != 409 {
		t.Fatalf("decide twice: %d", r.StatusCode())
	}
	if r, _ := agent.DeleteBranchWithResponse(ctx, "acme", "widgets", "release-1",
		&client.DeleteBranchParams{ApprovalId: approvalHeader(id)}); r.StatusCode() != 403 || code(t, r.Body) != "approval_mismatch" {
		t.Fatalf("use for another branch: %d %s", r.StatusCode(), r.Body)
	}

	// 5. The agent repeats the call with Approval-Id; it runs and is audited with the approver.
	if r, _ := agent.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev",
		&client.DeleteBranchParams{ApprovalId: approvalHeader(id)}); r.StatusCode() != 204 {
		t.Fatalf("use approved: %d %s", r.StatusCode(), r.Body)
	}
	last := h.srv.Last(t)
	if last.Event != "branch.deleted" || last.Actor != "agent-bob" || last.ApprovalID != id || last.ApprovedBy != "bob" {
		t.Fatalf("audit %+v", last)
	}
	events := []string{}
	for _, a := range h.srv.Audit(t) {
		events = append(events, a.Event)
	}
	if got := strings.Join(events, ","); got != "approval.requested,approval.granted,branch.deleted" {
		t.Fatalf("audit trail %s", got)
	}

	// 6. Single use.
	if r, _ := agent.RestoreBranchWithResponse(ctx, "acme", "widgets", "dev"); r.StatusCode() != 200 {
		t.Fatalf("restore: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := agent.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev",
		&client.DeleteBranchParams{ApprovalId: approvalHeader(id)}); r.StatusCode() != 403 || code(t, r.Body) != "approval_used" {
		t.Fatalf("reuse: %d %s", r.StatusCode(), r.Body)
	}

	// 7. Approvals expire.
	d2, _ := agent.DeleteBranchWithResponse(ctx, "acme", "widgets", "dev", nil)
	h.srv.Advance(2 * time.Hour)
	if r, _ := bob.ApproveApprovalWithResponse(ctx, d2.JSON202.Id, client.ApprovalDecision{}); r.StatusCode() != 409 || code(t, r.Body) != "approval_decided" {
		t.Fatalf("approve expired: %d %s", r.StatusCode(), r.Body)
	}

	// 8. An approval never grants a permission: the agent still can't change
	// settings, because bob's write caps it (403 before approval is considered).
	u, _ := agent.UpdateRepositoryWithResponse(ctx, "acme", "widgets",
		&client.UpdateRepositoryParams{IfMatch: ptr(client.IfMatchParam(`"v1"`))}, client.UpdateRepositoryJSONRequestBody{Description: ptr("x")})
	if u.StatusCode() != 403 || code(t, u.Body) != "forbidden" {
		t.Fatalf("agent update: %d %s", u.StatusCode(), u.Body)
	}
}

func TestTokenScopes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// repo:read narrows bob's write: reads work, writes are insufficient_scope.
	ro := h.as(fixture.TokenBobReadOnly)
	if r, _ := ro.GetBranchWithResponse(ctx, "acme", "widgets", "main"); r.StatusCode() != 200 {
		t.Fatalf("read: %d", r.StatusCode())
	}
	r, _ := ro.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranchJSONRequestBody{Name: "x", From: "main"})
	if r.StatusCode() != 403 || code(t, r.Body) != "insufficient_scope" ||
		r.HTTPResponse.Header.Get("WWW-Authenticate") != `Bearer error="insufficient_scope", scope="repo:admin repo:write"` {
		t.Fatalf("write with repo:read: %d %s %q", r.StatusCode(), r.Body, r.HTTPResponse.Header.Get("WWW-Authenticate"))
	}
	// Scopes never widen: bob's token with any scope still can't do what bob can't.
	if r, _ := ro.CreateBranchWithResponse(ctx, "acme", "site", client.CreateBranchJSONRequestBody{Name: "x", From: "main"}); code(t, r.Body) != "forbidden" {
		t.Fatalf("site write: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := ro.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{Name: "nope"}); r.StatusCode() != 403 {
		t.Fatalf("org create with repo:read: %d %s", r.StatusCode(), r.Body)
	}

	// Fine-grained: alice's token writes widgets only. Elsewhere it has only
	// what visibility gives anyone signed in, though alice owns the org.
	fg := h.as(fixture.TokenAliceWidgetsOnly)
	if r, _ := fg.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranchJSONRequestBody{Name: "fg", From: "main"}); r.StatusCode() != 201 {
		t.Fatalf("fine-grained widgets: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := fg.CreateBranchWithResponse(ctx, "acme", "site", client.CreateBranchJSONRequestBody{Name: "fg", From: "main"}); r.StatusCode() != 403 {
		t.Fatalf("fine-grained site write: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := fg.GetRepositoryWithResponse(ctx, "acme", "handbook"); r.StatusCode() != 200 {
		t.Fatalf("fine-grained internal read: %d", r.StatusCode())
	}
	l, _ := fg.ListOrgRepositoriesWithResponse(ctx, "acme", nil)
	if l.StatusCode() != 200 || len(l.JSON200.Items) != 3 {
		t.Fatalf("fine-grained list: %d %s", l.StatusCode(), l.Body)
	}
}

// gitdb's rules reach the API: SHA-1 only, and its name rules.
func TestGitdbRepoRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	sha256 := client.CreateRepositoryObjectFormat("sha256")
	r, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{Name: "x", ObjectFormat: &sha256})
	if r.StatusCode() != 400 || !strings.Contains(string(r.Body), "object_format") {
		t.Errorf("sha256: %d %s", r.StatusCode(), r.Body)
	}
	for _, name := range []string{"-lead", "a..b", "trail.", "x.git", "X.GIT"} {
		r, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{Name: name})
		if r.StatusCode() != 400 {
			t.Errorf("name %q: %d", name, r.StatusCode())
		}
	}
}

// A rename, a soft delete and a restore keep gitdb's path in step: the
// lowercase name, a tombstone while deleted, and back.
func TestGitdbPathFollowsTheRepo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{Name: "Gadgets"})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	id := c.JSON201.Id.String()
	var gitdbID *int64
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT gitdb_id FROM repos WHERE id = $1`, id).Scan(&gitdbID); err != nil || gitdbID == nil {
		t.Fatalf("gitdb_id not recorded: %v %v", gitdbID, err)
	}
	g, _ := alice.GetRepositoryWithResponse(ctx, "acme", "Gadgets")
	u, _ := alice.UpdateRepositoryWithResponse(ctx, "acme", "Gadgets", &client.UpdateRepositoryParams{IfMatch: ptr(client.IfMatchParam(g.HTTPResponse.Header.Get("ETag")))},
		client.UpdateRepositoryJSONRequestBody{Name: ptr("Gizmos")})
	if u.StatusCode() != 200 {
		t.Fatalf("rename: %d %s", u.StatusCode(), u.Body)
	}
	if d, _ := alice.DeleteRepositoryWithResponse(ctx, "acme", "Gizmos"); d.StatusCode() != 204 {
		t.Fatalf("delete: %d", d.StatusCode())
	}
	if r, _ := alice.RestoreRepositoryWithResponse(ctx, "acme", "Gizmos"); r.StatusCode() != 200 {
		t.Fatalf("restore: %d %s", r.StatusCode(), r.Body)
	}
	want := []string{"acme/gadgets -> acme/gizmos", "acme/gizmos -> acme/deleted-" + id, "acme/deleted-" + id + " -> acme/gizmos"}
	if got := h.srv.Git.Renames; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("gitdb renames:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
