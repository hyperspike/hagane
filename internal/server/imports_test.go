package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
	"github.com/hyperspike/hagane/internal/secrets"
)

func (h *harness) github(repos ...*githubtest.Repo) *githubtest.Server {
	h.t.Helper()
	return githubtest.New(h.t, func() time.Time { return h.now() }, repos...)
}

// work runs the import worker until nothing is due.
func (h *harness) work() {
	h.t.Helper()
	for range 50 {
		worked, err := h.srv.Import(ctx)
		if err != nil {
			h.t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	h.t.Fatal("the import worker doesn't come to rest")
}

// now is the server's clock.
func (h *harness) now() time.Time { return h.srv.Clock() }

func (h *harness) lent() []string {
	h.t.Helper()
	fs, err := os.ReadDir(filepath.Join(h.srv.Handoff.Dir, h.srv.Handoff.Prefix))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	var out []string
	for _, f := range fs {
		out = append(out, f.Name())
	}
	return out
}

func (h *harness) connect(gh *githubtest.Server, orgs ...string) uuid.UUID {
	h.t.Helper()
	c, err := h.as(fixture.TokenAlice).CreateImportConnectionWithResponse(ctx, "acme", client.CreateImportConnection{Name: "Old GitHub", Host: &gh.URL,
		Auth: client.ImportAuthApp, AppId: ptr(int64(githubtest.AppID)), PrivateKey: &gh.Key, Orgs: &orgs})
	want(h.t, "connect", c, err, 201)
	return c.JSON201.Id
}

func TestImportConnections(t *testing.T) {
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	gh := h.github(&githubtest.Repo{ID: 7, FullName: "old-acme/tools", Private: true})
	app := client.CreateImportConnection{Name: "x", Host: &gh.URL, Auth: client.ImportAuthApp, AppId: ptr(int64(githubtest.AppID)), PrivateKey: &gh.Key}

	c, err := bob.CreateImportConnectionWithResponse(ctx, "acme", app)
	want(t, "a member connects", c, err, 403)
	c, err = h.as(fixture.TokenAgentBob).CreateImportConnectionWithResponse(ctx, "acme", app)
	want(t, "an agent connects", c, err, 403)
	other := githubtest.New(t, time.Now)
	for what, b := range map[string]client.CreateImportConnection{
		"no key":           {Name: "x", Host: &gh.URL, Auth: client.ImportAuthApp, AppId: ptr(int64(42))},
		"not a key":        {Name: "x", Host: &gh.URL, Auth: client.ImportAuthApp, AppId: ptr(int64(42)), PrivateKey: ptr("-----BEGIN nonsense")},
		"another's key":    {Name: "x", Host: &gh.URL, Auth: client.ImportAuthApp, AppId: ptr(int64(42)), PrivateKey: &other.Key},
		"a bad token":      {Name: "x", Host: &gh.URL, Auth: client.ImportAuthToken, Token: ptr("nope")},
		"a token and key":  {Name: "x", Host: &gh.URL, Auth: client.ImportAuthToken, Token: ptr("nope"), PrivateKey: &gh.Key},
		"a path":           {Name: "x", Host: ptr(gh.URL + "/x"), Auth: client.ImportAuthToken, Token: ptr("nope")},
		"an org elsewhere": {Name: "x", Host: &gh.URL, Auth: client.ImportAuthToken, Token: ptr(githubtest.PersonalToken), Orgs: &[]string{"beta-nope"}},
	} {
		c, err := alice.CreateImportConnectionWithResponse(ctx, "acme", b)
		want(t, what, c, err, 400)
		if strings.Contains(string(c.Body), "nonsense") || strings.Contains(string(c.Body), "BEGIN") {
			t.Errorf("%s: the answer has the secret: %s", what, c.Body)
		}
	}
	l, err := alice.ListImportConnectionsWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("refused connections were kept: %s", l.Body)
	}
	tk, err := alice.CreateImportConnectionWithResponse(ctx, "acme", client.CreateImportConnection{Name: "By token", Host: &gh.URL, Auth: client.ImportAuthToken,
		Token: ptr(githubtest.PersonalToken)})
	want(t, "a token", tk, err, 201)
	if tk.JSON201.Account != "olga" || tk.JSON201.ExpiresAt == nil || !tk.JSON201.ExpiresAt.Equal(h.now().Add(30*24*time.Hour).Truncate(time.Second)) {
		t.Errorf("token's connection %s", tk.Body)
	}

	// Registering an App, from a session: only that session finishes it.
	if s, err := alice.StartGithubAppWithResponse(ctx, "acme", client.StartGithubApp{Name: "Hagane", Organization: "old-acme"}); err != nil || s.StatusCode() != 404 {
		t.Errorf("with a token: %v %d", err, s.StatusCode())
	}
	ui := h.ui(fixture.SessionAlice)
	begin := func() string {
		t.Helper()
		s, err := ui.StartGithubAppWithResponse(ctx, "acme", client.StartGithubApp{Name: "Hagane", Organization: "old-acme", Host: &gh.URL})
		want(t, "begin", s, err, 200)
		if !strings.HasPrefix(s.JSON200.Action, gh.URL+"/organizations/old-acme/settings/apps/new?state=") ||
			!strings.Contains(s.JSON200.Manifest, `"redirect_url":"https://hagane.test/enterprises/acme/settings/imports/github"`) {
			t.Fatalf("form %s", s.Body)
		}
		_, state, _ := strings.Cut(s.JSON200.Action, "state=")
		return state
	}
	finish := func(c *client.ClientWithResponses, state string) *client.FinishGithubAppResponse {
		t.Helper()
		f, err := c.FinishGithubAppWithResponse(ctx, "acme", client.FinishGithubApp{Code: githubtest.Code, State: state})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	state := begin()
	if f := finish(h.ui(fixture.SessionBob), state); f.StatusCode() != 403 {
		t.Errorf("someone else finished it: %d", f.StatusCode())
	}
	var bobCred, aliceCred uuid.UUID
	su := h.srv.DB.Super
	if err := su.QueryRow(ctx, `SELECT credential_id FROM import_app_flows`).Scan(&aliceCred); err != nil {
		t.Fatal(err)
	}
	if err := su.QueryRow(ctx, `SELECT id FROM credentials WHERE id <> $1 LIMIT 1`, aliceCred).Scan(&bobCred); err != nil {
		t.Fatal(err)
	}
	setCred := func(id uuid.UUID) {
		t.Helper()
		if _, err := su.Exec(ctx, `UPDATE import_app_flows SET credential_id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	setCred(bobCred)
	if f := finish(ui, state); f.StatusCode() != 400 {
		t.Errorf("another session of theirs finished it: %d", f.StatusCode())
	}
	setCred(aliceCred)
	if f := finish(ui, "guess"); f.StatusCode() != 400 {
		t.Errorf("a guessed state: %d", f.StatusCode())
	}
	f := finish(ui, state)
	if f.StatusCode() != 201 || f.JSON201.Account != "old-acme" || *f.JSON201.AppId != githubtest.AppID || len(f.JSON201.Orgs) != 0 {
		t.Fatalf("finish: %d %s", f.StatusCode(), f.Body)
	}
	if again := finish(ui, state); again.StatusCode() != 400 {
		t.Errorf("a state worked twice: %d", again.StatusCode())
	}
	late := begin()
	h.srv.Advance(61 * time.Minute)
	if f := finish(ui, late); f.StatusCode() != 400 {
		t.Errorf("a state an hour old: %d", f.StatusCode())
	}
	id := f.JSON201.Id

	// The key is sealed, and is nowhere else.
	var sealed string
	if err := su.QueryRow(ctx, `SELECT secret FROM import_connections WHERE id = $1`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if v, err := h.srv.Secrets.Open(ctx, sealed, aad(id)); err != nil || v != gh.Key {
		t.Errorf("the stored key doesn't open: %v", err)
	}
	key := strings.Split(gh.Key, "\n")[1]
	if a := fmt.Sprintf("%+v", h.srv.Audit(t)); strings.Contains(a, key) || strings.Contains(a, githubtest.PersonalToken) || strings.Contains(string(f.Body), key) {
		t.Error("a secret is in the audit log or an answer")
	}

	gh.With(func() { gh.Missing = []string{"issues"} })
	ts, err := alice.TestImportConnectionWithResponse(ctx, "acme", id)
	want(t, "test", ts, err, 200)
	in := ts.JSON200.Installations
	if ts.JSON200.Problem != "" || len(in) != 1 || in[0].Account != "old-acme" || !slices.Equal(in[0].MissingPermissions, []string{"issues"}) || in[0].Url != "" {
		t.Errorf("test %s", ts.Body)
	}
	gh.With(func() { gh.Missing = nil })
	if b, err := bob.TestImportConnectionWithResponse(ctx, "acme", id); err != nil || b.StatusCode() != 403 {
		t.Errorf("a member tested it: %v %d", err, b.StatusCode())
	}

	// An org sees what it was given.
	ol, err := alice.ListOrgImportConnectionsWithResponse(ctx, "acme")
	want(t, "the org's", ol, err, 200)
	if len(ol.JSON200.Items) != 0 {
		t.Errorf("ungiven connections %s", ol.Body)
	}
	if s, err := alice.ListImportSourcesWithResponse(ctx, "acme", id, nil); err != nil || s.StatusCode() != 404 {
		t.Errorf("sources of one not given: %v %d", err, s.StatusCode())
	}
	im, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: id, Repos: []client.CreateImportRepo{{Source: "old-acme/tools"}}})
	want(t, "an import through one not given", im, err, 400)
	up, err := alice.UpdateImportConnectionWithResponse(ctx, "acme", id, client.UpdateImportConnection{Orgs: &[]string{"acme"}})
	want(t, "give it", up, err, 200)
	src, err := alice.ListImportSourcesWithResponse(ctx, "acme", id, nil)
	want(t, "sources", src, err, 200)
	if len(src.JSON200.Items) != 1 || src.JSON200.Items[0].Source != "old-acme/tools" || !src.JSON200.Items[0].Private {
		t.Errorf("sources %s", src.Body)
	}
	if s, err := bob.ListImportSourcesWithResponse(ctx, "acme", id, nil); err != nil || s.StatusCode() != 403 {
		t.Errorf("a member lists sources: %v %d", err, s.StatusCode())
	}

	// Not deleted while used.
	im, err = alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: id, Repos: []client.CreateImportRepo{{Source: "old-acme/tools"}}})
	want(t, "an import", im, err, 201)
	d, err := alice.DeleteImportConnectionWithResponse(ctx, "acme", id)
	want(t, "delete one in use", d, err, 409)
	x, err := alice.CancelImportWithResponse(ctx, "acme", im.JSON201.Id)
	want(t, "cancel", x, err, 200)
	d, err = alice.DeleteImportConnectionWithResponse(ctx, "acme", id)
	want(t, "delete", d, err, 204)
	g, err := alice.GetImportWithResponse(ctx, "acme", im.JSON201.Id)
	want(t, "its import is still read", g, err, 200)

	// A day later the other is tried again, and has been revoked.
	revoked, err := h.srv.Secrets.Seal(ctx, "revoked", aad(tk.JSON201.Id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE import_connections SET secret = $1 WHERE id = $2`, revoked, tk.JSON201.Id); err != nil {
		t.Fatal(err)
	}
	h.srv.Advance(25 * time.Hour)
	h.work()
	one, err := alice.GetImportConnectionWithResponse(ctx, "acme", tk.JSON201.Id)
	want(t, "get", one, err, 200)
	if !strings.Contains(one.JSON200.Problem, "refused the credential") {
		t.Errorf("a revoked token's problem is %q", one.JSON200.Problem)
	}
}

func aad(id uuid.UUID) string { return secrets.AAD("import_connections", "secret", id.String()) }

func TestImport(t *testing.T) {
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	gh := h.github(
		&githubtest.Repo{ID: 7, FullName: "old-acme/tools", Private: true, Branches: []string{"main", "dev"}, Tags: []string{"v1"},
			Files: map[string]string{".gitattributes": "*.bin filter=lfs", ".github/workflows/ci.yml": "on: push"}},
		&githubtest.Repo{ID: 8, FullName: "old-acme/widgets", Branches: []string{"main"}},
		&githubtest.Repo{ID: 9, FullName: "old-acme/empty"})
	tools := map[string]string{"refs/heads/main": "# tools\n", "refs/heads/dev": "# dev\n", "refs/tags/v1": "# one\n", "refs/pull/1/head": "# not this\n"}
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/tools.git": tools, gh.URL + "/old-acme/widgets.git": {"refs/heads/main": "# w\n"}}
	conn := h.connect(gh, "acme")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := h.srv.DB.Super.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	get := func(id uuid.UUID) *client.Import {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return g.JSON200
	}
	notes := func(r client.ImportRepo) (out []string) {
		for _, n := range r.Plan {
			out = append(out, string(n.Level)+" "+n.Code)
		}
		return out
	}
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	events := count(`SELECT count(*) FROM events`)

	// Plan.
	create := client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/tools", Name: ptr("kit"), Visibility: ptr(client.Public)},
		{Source: "old-acme/widgets"}, {Source: "old-acme/empty"}}}
	if c, err := dave.CreateImportWithResponse(ctx, "acme", create); err != nil || c.StatusCode() != 403 {
		t.Fatalf("a member imports: %v %d", err, c.StatusCode())
	}
	c, err := alice.CreateImportWithResponse(ctx, "acme", create)
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	if s, err := alice.StartImportWithResponse(ctx, "acme", id); err != nil || s.StatusCode() != 409 {
		t.Errorf("started before the plan was made: %v %d", err, s.StatusCode())
	}
	h.work()
	i := get(id)
	rs := *i.Repos
	if i.State != client.ImportStatePlanned || !slices.Equal(notes(rs[0]), []string{"warning wider", "warning lfs", "warning workflows", "info brings", "info leaves"}) ||
		!slices.Equal(notes(rs[1]), []string{"error name_taken", "info brings", "info leaves"}) {
		t.Fatalf("plan: %s %v %v", i.State, notes(rs[0]), notes(rs[1]))
	}
	if n := count(`SELECT count(*) FROM repos WHERE importing`); n != 0 {
		t.Fatalf("planning made %d repos", n)
	}
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start with a name taken", s, err, 409)
	u, err := alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{Repos: &[]client.ImportRepoChange{{Id: rs[1].Id, Name: ptr("KIT")}}})
	want(t, "two of a name", u, err, 400)
	u, err = alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{Repos: &[]client.ImportRepoChange{{Id: rs[1].Id, Name: ptr("old-widgets")}}})
	want(t, "rename", u, err, 200)
	h.work()
	s, err = alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start without accepting LFS", s, err, 409)
	if code(t, s.Body) != "lfs_not_accepted" {
		t.Errorf("code %s", s.Body)
	}
	u, err = alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{AcceptMissingLfs: ptr(true)})
	want(t, "accept it", u, err, 200)
	s, err = alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	u, err = alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{AcceptMissingLfs: ptr(false)})
	want(t, "change it now", u, err, 409)

	// A worker is killed in the middle of the first fetch: its lease and
	// its credential stay behind.
	var lentTo []string
	h.srv.Git.Fetch = func(_ context.Context, f importer.Fetch) error {
		lentTo = h.lent()
		return errors.New("killed")
	}
	if _, err := h.srv.Import(ctx); err != nil {
		t.Fatal(err)
	}
	if len(lentTo) != 1 || len(h.lent()) != 0 {
		t.Fatalf("lent %v during the fetch, %v after", lentTo, h.lent())
	}
	first := count(`SELECT count(*) FROM repos WHERE importing AND name = 'kit'`)
	if first != 1 {
		t.Fatalf("%d repos", first)
	}
	if _, err := h.srv.Handoff.Put(ctx, "hagane-import-dead", "old"); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE import_repos SET lease = gen_random_uuid(), leased_until = $1, not_before = $2, credential = 'hagane-import-dead' WHERE name = 'kit'`,
		h.now().Add(5*time.Minute), h.now())
	h.srv.Git.Fetch = nil
	h.work()
	if r := (*get(id).Repos)[0]; r.State != client.ImportRepoStateImporting {
		t.Fatalf("a leased repo was taken: %s", r.State)
	}
	h.srv.Advance(6 * time.Minute)
	h.work()
	i = get(id)
	rs = *i.Repos
	if i.State != client.ImportStateImported || i.DoneCount != 3 || len(h.lent()) != 0 {
		t.Fatalf("after the lease ran out: %s, %d done, lent %v: %+v", i.State, i.DoneCount, h.lent(), rs)
	}
	if n := count(`SELECT count(*) FROM repos WHERE importing AND name = 'kit'`); n != 1 {
		t.Errorf("resuming made %d repos", n)
	}
	if b := rs[0].Report.Branches; b.Source != 2 || b.Arrived != 2 || rs[0].Report.Tags.Arrived != 1 {
		t.Errorf("report %+v", rs[0].Report)
	}
	for _, g := range gh.Tokens {
		var x struct {
			Permissions map[string]string `json:"permissions"`
			Repos       []int64           `json:"repository_ids"`
		}
		if json.Unmarshal([]byte(g), &x) != nil || (x.Permissions["contents"] != "" && len(x.Repos) != 1) {
			t.Errorf("a token to read contents was for more than a repo: %s", g)
		}
	}

	// Closed until finished, and announced by nothing.
	if r, err := dave.GetRepositoryWithResponse(ctx, "acme", "kit"); err != nil || r.StatusCode() != 404 {
		t.Errorf("dave sees a repo that is to be public: %v %d", err, r.StatusCode())
	}
	if r, err := alice.GetBranchWithResponse(ctx, "acme", "kit", "dev"); err != nil || r.StatusCode() != 200 {
		t.Errorf("alice can't look at it: %v %d", err, r.StatusCode())
	}

	// A sync brings what changed, and drops what was deleted.
	delete(tools, "refs/heads/dev")
	tools["refs/heads/next"] = "# next\n"
	gh.With(func() { gh.Repos[0].Branches = []string{"main", "next"} })
	y, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	if f, err := alice.FinishImportWithResponse(ctx, "acme", id); err != nil || f.StatusCode() != 409 {
		t.Errorf("finished during a sync: %v %d", err, f.StatusCode())
	}
	h.work()
	if r, _ := alice.GetBranchWithResponse(ctx, "acme", "kit", "dev"); r.StatusCode() != 404 {
		t.Errorf("a branch deleted at the source: %d", r.StatusCode())
	}
	if r, _ := alice.GetBranchWithResponse(ctx, "acme", "kit", "next"); r.StatusCode() != 200 {
		t.Errorf("a branch new at the source: %d", r.StatusCode())
	}
	if n := count(`SELECT count(*) FROM events`); n != events {
		t.Errorf("%d events before the import is finished", n-events)
	}

	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	if f.JSON200.State != client.ImportStateFinished {
		t.Errorf("state %s", f.JSON200.State)
	}
	if a := h.srv.Last(t); a.Event != "import.finished" || a.Detail["excused"] == nil {
		t.Errorf("audit %+v", a)
	}
	// The push consumer comes to the import's ref changes only now.
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if n, all := count(`SELECT count(*) FROM events WHERE type = 'repo.imported'`), count(`SELECT count(*) FROM events`)-events; n != 3 || all != 3 {
		t.Errorf("%d repo.imported events of %d", n, all)
	}
	feed, err := dave.ListOrgActivityWithResponse(ctx, "acme", nil)
	want(t, "the feed", feed, err, 200)
	if b := string(feed.Body); !strings.Contains(b, "repo.imported") || strings.Contains(b, "old-acme") {
		t.Errorf("the feed should say kit was imported, and not from where: %s", b)
	}
	if n := count(`SELECT count(*) FROM graph_builds b JOIN repos r ON r.id = b.repo_id WHERE r.name = 'kit' AND b.branch = 'main'`); n != 1 {
		t.Errorf("%d graph builds queued", n)
	}
	r, err := dave.GetRepositoryWithResponse(ctx, "acme", "kit")
	want(t, "dave reads it now", r, err, 200)
	if *r.JSON200.Description != "About tools" || !slices.Equal(*r.JSON200.Topics, []string{"old"}) {
		t.Errorf("repo %s", r.Body)
	}
	if y, _ := alice.SyncImportWithResponse(ctx, "acme", id); y.StatusCode() != 409 {
		t.Errorf("synced once finished: %d", y.StatusCode())
	}
	if x, _ := alice.CancelImportWithResponse(ctx, "acme", id); x.StatusCode() != 409 {
		t.Errorf("cancelled once finished: %d", x.StatusCode())
	}
	l, err := alice.ListImportsWithResponse(ctx, "acme", nil)
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Repos != nil {
		t.Errorf("list %s", l.Body)
	}
	if l, _ := h.as(fixture.TokenCarol).ListImportsWithResponse(ctx, "acme", nil); l.StatusCode() == 200 {
		t.Errorf("another enterprise's user lists them: %s", l.Body)
	}
}

// TestImportGoesWrong: what is tried again and what isn't, and cancelling
// under a working worker.
func TestImportGoesWrong(t *testing.T) {
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	gh := h.github(&githubtest.Repo{ID: 7, FullName: "old-acme/a", Branches: []string{"main"}})
	refs := map[string]string{"refs/heads/main": "# a\n"}
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/a.git": refs}
	conn := h.connect(gh, "acme")
	begin := func(source, name string) uuid.UUID {
		t.Helper()
		c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: source, Name: &name}}})
		want(t, "create", c, err, 201)
		h.work()
		return c.JSON201.Id
	}
	start := func(id uuid.UUID, code int) {
		t.Helper()
		s, err := alice.StartImportWithResponse(ctx, "acme", id)
		want(t, "start", s, err, code)
	}
	repo := func(id uuid.UUID) client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}

	gone := begin("old-acme/nope", "nope")
	if r := repo(gone); r.State != client.ImportRepoStatePlanned || len(r.Plan) != 1 || r.Plan[0].Level != client.ImportNoteError {
		t.Errorf("a repo that isn't there: %+v", r)
	}
	start(gone, http.StatusConflict)

	// The rate limit is waited out, however often, and counts for nothing.
	id := begin("old-acme/a", "one")
	start(id, 200)
	until := h.now().Add(40 * time.Minute).Truncate(time.Second)
	gh.With(func() { gh.Limited = until })
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateImporting || r.RetryAt == nil || r.RetryAt.Before(until) || !strings.Contains(r.Problem, "rate limit") {
		t.Errorf("rate limited: %+v", r)
	}
	h.srv.Advance(41 * time.Minute)
	h.srv.Git.Scan = func() importer.Scan { return importer.Scan{} }
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateImporting || r.Phase != client.ImportPhaseScan {
		t.Errorf("being scanned: %+v", r)
	}
	h.srv.Git.Scan = func() importer.Scan { return importer.Scan{Done: true, LiveTokens: 1, Findings: 2} }
	h.srv.Advance(time.Minute)
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateFailed || !strings.Contains(r.Problem, "still work") {
		t.Errorf("a live token: %+v", r)
	}
	if f, _ := alice.FinishImportWithResponse(ctx, "acme", id); f.StatusCode() != 409 {
		t.Errorf("finished with a live token: %d", f.StatusCode())
	}
	h.srv.Git.Scan = nil
	start(id, 200)
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateImported {
		t.Errorf("started again: %+v", r)
	}

	// Losing a branch is a failure, not a smaller report.
	gh.With(func() { gh.Repos[0].Branches = []string{"main", "lost"} })
	id = begin("old-acme/a", "two")
	start(id, 200)
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateFailed || !strings.Contains(r.Problem, "lost") {
		t.Errorf("a lost branch: %+v", r)
	}
	gh.With(func() { gh.Repos[0].Branches = []string{"main"} })

	// gitdb being away is tried again, up to a point.
	id = begin("old-acme/a", "three")
	start(id, 200)
	h.srv.Git.Fetch = func(context.Context, importer.Fetch) error { return errors.New("connection refused") }
	tries := 0
	for ; tries < 20 && repo(id).State == client.ImportRepoStateImporting; tries++ {
		h.work()
		h.srv.Advance(2 * time.Hour)
	}
	if r := repo(id); r.State != client.ImportRepoStateFailed || tries < 4 || tries > 7 {
		t.Errorf("after %d tries: %+v", tries, r)
	}

	// Cancelled while a worker fetches: it writes nothing more, and the
	// repo and the credential go.
	id = begin("old-acme/a", "four")
	start(id, 200)
	h.srv.Git.Fetch = func(context.Context, importer.Fetch) error {
		h.srv.Git.Fetch = nil
		x, err := alice.CancelImportWithResponse(ctx, "acme", id)
		want(t, "cancel", x, err, 200)
		return nil
	}
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateCancelled || len(h.lent()) != 0 {
		t.Errorf("cancelled: %+v, lent %v", r, h.lent())
	}
	if g, _ := alice.GetRepositoryWithResponse(ctx, "acme", "four"); g.StatusCode() != 404 {
		t.Errorf("a cancelled import's repo: %d", g.StatusCode())
	}

	// The secret store is away when the credential should go: it is tried
	// until it goes, not in a tight loop, and the repo keeps its own state.
	prefix := filepath.Join(h.srv.Handoff.Dir, h.srv.Handoff.Prefix)
	if err := os.MkdirAll(filepath.Join(prefix, "stuck", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE import_repos SET credential = 'stuck' WHERE name = 'three'`); err != nil {
		t.Fatal(err)
	}
	for range 80 {
		h.work() // fails the test if it doesn't come to rest
		h.srv.Advance(time.Hour)
	}
	if err := os.RemoveAll(filepath.Join(prefix, "stuck", "x")); err != nil {
		t.Fatal(err)
	}
	h.work()
	var left int
	var why string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE credential <> ''), max(last_error) FILTER (WHERE name = 'three') FROM import_repos`).Scan(&left, &why); err != nil {
		t.Fatal(err)
	}
	if left != 0 || len(h.lent()) != 0 || why != "connection refused" {
		t.Errorf("%d credentials left, lent %v, and the repo says %q", left, h.lent(), why)
	}

	// The connection is taken from the org.
	id = begin("old-acme/a", "five")
	start(id, 200)
	u, err := alice.UpdateImportConnectionWithResponse(ctx, "acme", conn, client.UpdateImportConnection{Orgs: &[]string{}})
	want(t, "take it back", u, err, 200)
	h.work()
	if r := repo(id); r.State != client.ImportRepoStateFailed {
		t.Errorf("without its connection: %+v", r)
	}
}
