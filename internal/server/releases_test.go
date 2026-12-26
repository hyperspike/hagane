package server_test

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

type releaseHarness struct {
	*harness
	t *testing.T
}

func newReleases(t *testing.T) releaseHarness {
	h := releaseHarness{newHarness(t), t}
	r, err := h.as(fixture.TokenAlice).SetCollaboratorWithResponse(ctx, "acme", "widgets", "dave", client.SetCollaborator{Role: "read"})
	if err != nil || r.StatusCode() >= 300 {
		t.Fatalf("dave reads widgets: %v %v", r, err)
	}
	return h
}

func (h releaseHarness) create(c *client.ClientWithResponses, b client.CreateRelease, status int) *client.Release {
	h.t.Helper()
	r, err := c.CreateReleaseWithResponse(ctx, "acme", "widgets", nil, b)
	want(h.t, "release "+b.Tag, r, err, status)
	return r.JSON201
}

func (h releaseHarness) upload(c *client.ClientWithResponses, id uuid.UUID, name, body string, status int) *client.ReleaseAsset {
	h.t.Helper()
	r, err := c.CreateReleaseAssetWithBodyWithResponse(ctx, "acme", "widgets", id, &client.CreateReleaseAssetParams{Name: name},
		"application/octet-stream", strings.NewReader(body))
	want(h.t, "upload "+name, r, err, status)
	return r.JSON201
}

func (h releaseHarness) tags(c *client.ClientWithResponses) []string {
	h.t.Helper()
	l, err := c.ListReleasesWithResponse(ctx, "acme", "widgets", nil)
	want(h.t, "list", l, err, 200)
	out := []string{}
	for _, r := range l.JSON200.Items {
		out = append(out, r.Tag)
	}
	return out
}

func (h releaseHarness) latest(c *client.ClientWithResponses) string {
	h.t.Helper()
	l, err := c.GetLatestReleaseWithResponse(ctx, "acme", "widgets", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if l.JSON200 == nil {
		return ""
	}
	return l.JSON200.Tag
}

func (h releaseHarness) get(token, path, etag string) (int, http.Header, string) {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.ts.URL+"/api/v1/repos/acme/widgets"+path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// TestReleases: drafts are the writers' own, publishing makes the tag or
// takes the one there is, and the latest is the newest that can be.
func TestReleases(t *testing.T) {
	t.Parallel()
	h := newReleases(t)
	git, W := h.srv.Git, fixture.RepoWidgets
	bob, dave := h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	yes, no := true, false

	// dave reads widgets, and can't release.
	h.create(dave, client.CreateRelease{Tag: "v1"}, 403)
	for _, tag := range []string{"a..b", "-x", "x.lock", "a b"} {
		h.create(bob, client.CreateRelease{Tag: tag}, 400)
	}
	h.create(bob, client.CreateRelease{Tag: "v1", Target: ptr("nope")}, 400)

	d := h.create(bob, client.CreateRelease{Tag: "v1", Title: ptr(" One "), Body: ptr("**Hi**"), Draft: &yes}, 201)
	if d.Title != "One" || !d.Draft || d.CommitId != nil || d.PublishedAt != nil || d.Latest || !d.CanBeLatest {
		t.Errorf("the draft: %+v", d)
	}
	h.create(bob, client.CreateRelease{Tag: "v1"}, 409)
	if got := h.tags(bob); !slices.Equal(got, []string{"v1"}) {
		t.Errorf("bob sees %v", got)
	}
	if got := h.tags(dave); len(got) != 0 {
		t.Errorf("dave sees drafts: %v", got)
	}
	g, err := dave.GetReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil)
	want(t, "dave gets the draft", g, err, 404)
	bt, err := dave.GetReleaseByTagWithResponse(ctx, "acme", "widgets", "v1", nil)
	want(t, "dave gets the draft by its tag", bt, err, 404)
	if git.Tip(W, "main") == "" || h.latest(bob) != "" {
		t.Error("a draft is the latest")
	}

	// Publishing makes the tag at the target's commit.
	tip := git.Tip(W, "main")
	up, err := bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Draft: &no})
	want(t, "publish", up, err, 200)
	if r := up.JSON200; r.Draft || r.CommitId == nil || *r.CommitId != tip || r.PublishedAt == nil || !r.Latest {
		t.Errorf("published: %+v", r)
	}
	if at, ok, err := git.ResolveCommit(ctx, server.RepoKey{ID: W}, "refs/tags/v1"); err != nil || !ok || at != tip {
		t.Errorf("the tag is at %q %v %v", at, ok, err)
	}
	html := client.GetReleaseByTagParamsRenderRenderHTML
	bt, err = dave.GetReleaseByTagWithResponse(ctx, "acme", "widgets", "v1", &client.GetReleaseByTagParams{Render: &html})
	want(t, "dave gets it", bt, err, 200)
	if b := bt.JSON200.BodyHtml; b == nil || !strings.Contains(*b, "<strong>Hi</strong>") {
		t.Errorf("rendered: %v", b)
	}

	// Published, it keeps its tag and stays published.
	for _, b := range []client.UpdateRelease{{Tag: ptr("v2")}, {Draft: &yes}, {Target: ptr("other")}} {
		up, err := bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, b)
		want(t, "change what's kept", up, err, 409)
	}

	// An existing tag's commit, wherever the target says.
	next := git.Push(W, "main", "Next", map[string]string{"n.txt": "n"})
	git.Tag(W, "v0.9", tip)
	h.srv.Advance(time.Minute)
	if r := h.create(bob, client.CreateRelease{Tag: "v0.9", Target: ptr("main"), CanBeLatest: &no}, 201); *r.CommitId != tip || r.Latest {
		t.Errorf("an old line's: %+v", r)
	}
	h.srv.Advance(time.Minute)
	if r := h.create(bob, client.CreateRelease{Tag: "v2-rc/1", Prerelease: &yes}, 201); *r.CommitId != next || r.Latest {
		t.Errorf("a prerelease: %+v", r)
	}
	if got := h.latest(dave); got != "v1" {
		t.Errorf("the latest is %q", got)
	}
	h.srv.Advance(time.Minute)
	h.create(bob, client.CreateRelease{Tag: "v2", Target: &next}, 201)
	if got := h.latest(dave); got != "v2" {
		t.Errorf("the latest is %q", got)
	}
	if got := h.tags(dave); !slices.Equal(got, []string{"v2", "v2-rc/1", "v0.9", "v1"}) {
		t.Errorf("in order: %v", got)
	}

	// Deleting one leaves its tag.
	bt, err = bob.GetReleaseByTagWithResponse(ctx, "acme", "widgets", "v2", nil)
	want(t, "v2", bt, err, 200)
	x, err := dave.DeleteReleaseWithResponse(ctx, "acme", "widgets", bt.JSON200.Id, nil)
	want(t, "dave deletes", x, err, 403)
	x, err = bob.DeleteReleaseWithResponse(ctx, "acme", "widgets", bt.JSON200.Id, nil)
	want(t, "delete", x, err, 204)
	if _, ok, _ := git.ResolveCommit(ctx, server.RepoKey{ID: W}, "refs/tags/v2"); !ok || h.latest(bob) != "v1" {
		t.Error("deleting a release took its tag, or left it the latest")
	}

	// A ruleset on tags holds for publishing.
	alice := h.as(fixture.TokenAlice)
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "tags", Target: ptr(client.RulesetTargetTag),
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~ALL"}}}, Rules: []client.RulesetRule{{Type: client.Creation}}})
	want(t, "ruleset", rs, err, 201)
	h.create(bob, client.CreateRelease{Tag: "v3"}, 403)
	if got := h.tags(bob); slices.Contains(got, "v3") {
		t.Error("a refused release was kept")
	}
	h.create(bob, client.CreateRelease{Tag: "v3", Draft: &yes}, 201)

	var events []string
	for _, a := range h.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "release.") {
			events = append(events, a.Event)
		}
	}
	if n := len(events); n != 7 {
		t.Errorf("audited %d: %v", n, events)
	}
}

// TestReleaseFiles: files are streamed in, served only as downloads to
// those who read the release, and counted.
func TestReleaseFiles(t *testing.T) {
	t.Parallel()
	h := newReleases(t)
	bob, dave, carol := h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	yes, no := true, false
	d := h.create(bob, client.CreateRelease{Tag: "v1/x", Draft: &yes}, 201)

	a := h.upload(bob, d.Id, `C:\out\app 1.html`, "<script>1</script>", 201)
	if a.Name != "app 1.html" || a.Size != 18 || a.Uploader.Login != "bob" || len(a.Sha256) != 64 {
		t.Errorf("uploaded: %+v", a)
	}
	h.upload(bob, d.Id, "app 1.html", "again", 409)
	h.upload(bob, d.Id, "..", "x", 400)
	h.upload(bob, d.Id, "empty", "", 201)
	h.upload(dave, d.Id, "x", "x", 403)
	h.upload(carol, d.Id, "x", "x", 404)
	h.upload(h.as(""), d.Id, "x", "x", 404)
	h.upload(bob, uuid.New(), "x", "x", 404)
	// Over what the validator takes of any other body.
	big := strings.Repeat("0123456789abcdef", 65<<16)
	h.upload(bob, d.Id, "big.bin", big, 201)

	at := "/tags/v1%2Fx/release/assets/" + url.PathEscape("app 1.html")
	if code, _, _ := h.get(fixture.TokenDave, at, ""); code != 404 {
		t.Errorf("a draft's file, by a reader: %d", code)
	}
	up, err := bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Draft: &no})
	want(t, "publish", up, err, 200)
	if n := len(up.JSON200.Assets); n != 3 {
		t.Errorf("%d files", n)
	}
	code, hd, body := h.get(fixture.TokenDave, at, "")
	if code != 200 || body != "<script>1</script>" || hd.Get("Content-Type") != "application/octet-stream" ||
		hd.Get("Content-Disposition") != "attachment; filename*=UTF-8''app%201.html" || !strings.Contains(hd.Get("Content-Security-Policy"), "sandbox") ||
		hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("ETag") != `"`+a.Sha256+`"` || !strings.HasPrefix(hd.Get("Repr-Digest"), "sha-256=:") {
		t.Errorf("download: %d %q %v", code, body, hd)
	}
	if code, _, _ := h.get(fixture.TokenDave, at, hd.Get("ETag")); code != 304 {
		t.Errorf("not modified: %d", code)
	}
	if code, _, body := h.get(fixture.TokenDave, "/tags/v1%2Fx/release/assets/big.bin", ""); code != 200 || body != big {
		t.Errorf("the big one: %d, %d bytes", code, len(body))
	}
	if code, _, _ := h.get(fixture.TokenCarol, at, hd.Get("ETag")); code != 404 {
		t.Errorf("carol, who can't read the repo: %d", code)
	}

	// The quota, then a legal hold, which keeps the files.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE release_assets SET size = 20::bigint << 30 WHERE name = 'empty'`); err != nil {
		t.Fatal(err)
	}
	h.upload(bob, d.Id, "one more", "x", 409)
	alice := h.as(fixture.TokenAlice)
	hold, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"),
		Repo: ptr("widgets"), Reason: "Matter"})
	want(t, "hold", hold, err, 201)
	da, err := bob.DeleteReleaseAssetWithResponse(ctx, "acme", "widgets", d.Id, a.Id, nil)
	want(t, "a held file", da, err, 409)
	dr, err := bob.DeleteReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil)
	want(t, "a held release", dr, err, 409)
	free, err := alice.ReleaseLegalHoldWithResponse(ctx, "acme", hold.JSON201.Id)
	want(t, "let go", free, err, 200)
	da, err = bob.DeleteReleaseAssetWithResponse(ctx, "acme", "widgets", d.Id, a.Id, nil)
	want(t, "delete a file", da, err, 204)
	dr, err = bob.DeleteReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil)
	want(t, "delete the release", dr, err, 204)
	var garbage int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM blob_garbage WHERE key LIKE 'releases/%'`).Scan(&garbage); err != nil || garbage != 3 {
		t.Errorf("%d blobs to delete, %v", garbage, err)
	}
}

// TestReleaseAgent: an agent fills a draft; publishing waits for its human,
// and it adds nothing to what's published.
func TestReleaseAgent(t *testing.T) {
	t.Parallel()
	h := newReleases(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	yes, no := true, false
	h.create(agent, client.CreateRelease{Tag: "v1"}, 202)
	d := h.create(bob, client.CreateRelease{Tag: "v1", Draft: &yes}, 201)
	h.upload(agent, d.Id, "a", "a", 201)
	up, err := agent.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Draft: &no})
	want(t, "the agent publishes", up, err, 202)
	up, err = bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Draft: &no})
	want(t, "bob publishes", up, err, 200)
	h.upload(agent, d.Id, "b", "b", 403)
}

// TestReleaseNotes: the pull requests merged since the release before.
func TestReleaseNotes(t *testing.T) {
	t.Parallel()
	h := newReleases(t)
	git, W := h.srv.Git, fixture.RepoWidgets
	bob := h.as(fixture.TokenBob)
	merge := func(branch, title string) {
		t.Helper()
		b, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: branch, From: "main"})
		want(t, "branch", b, err, 201)
		git.Push(W, branch, title, map[string]string{branch + ".txt": branch})
		pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: title, Head: branch, Base: "main"})
		want(t, "pull", pr, err, 201)
		m, err := bob.MergePullWithResponse(ctx, "acme", "widgets", pr.JSON201.Number, nil, client.MergePull{})
		want(t, "merge", m, err, 200)
	}
	notes := func(p client.GenerateReleaseNotesParams, status int) *client.ReleaseNotes {
		t.Helper()
		n, err := bob.GenerateReleaseNotesWithResponse(ctx, "acme", "widgets", &p)
		want(t, "notes", n, err, status)
		return n.JSON200
	}
	merge("one", "Add [one] @alice")
	n := notes(client.GenerateReleaseNotesParams{Tag: "v1"}, 200)
	if n.Pulls != 1 || n.Since != nil || !strings.Contains(n.Body, `- Add \[one\]`) || !strings.Contains(n.Body, " by @bob in #") || !strings.Contains(n.Body, "/acme/widgets/commits/v1)") {
		t.Errorf("the first: %+v", n)
	}
	h.create(bob, client.CreateRelease{Tag: "v1"}, 201)
	merge("two", "Two")
	n = notes(client.GenerateReleaseNotesParams{Tag: "v2"}, 200)
	if n.Pulls != 1 || n.Since == nil || *n.Since != "v1" || !strings.Contains(n.Body, "- Two by @bob") || strings.Contains(n.Body, "one") ||
		!strings.Contains(n.Body, "/acme/widgets/compare?base=v1&head=v2)") {
		t.Errorf("the second: %+v", n)
	}
	notes(client.GenerateReleaseNotesParams{Tag: "v2", Since: ptr("nope")}, 400)
	notes(client.GenerateReleaseNotesParams{Tag: "v2", Target: ptr("nope")}, 400)
}

// TestReleaseWorkflow: publishing runs on: release at the tag, once; a
// draft and an edit don't.
func TestReleaseWorkflow(t *testing.T) {
	t.Parallel()
	r := callsRig(t)
	bob := r.h.as(fixture.TokenBob)
	h := releaseHarness{r.h, t}
	wf := func(on string) string {
		return "name: R\non:\n  release:\n    types: [" + on + "]\njobs:\n  a:\n    runs-on: linux\n    steps: [{run: \"echo ${{ github.event.release.tag_name }}\"}]\n"
	}
	r.h.srv.Git.PushAs(fixture.RepoWidgets, "main", "Workflows", map[string]string{
		".github/workflows/pub.yml": wf("published"), ".github/workflows/rel.yml": wf("released"), ".github/workflows/pre.yml": wf("prereleased"),
		".github/workflows/ed.yml": wf("edited")}, 42)
	r.drain(t)
	runs := func() []string {
		t.Helper()
		r.drain(t)
		l, err := bob.ListWorkflowRunsWithResponse(ctx, "acme", "widgets", nil)
		want(t, "runs", l, err, 200)
		var out []string
		for _, x := range l.JSON200.Items {
			if x.Event == "release" {
				out = append(out, x.Workflow+" "+x.Ref)
			}
		}
		slices.Sort(out)
		return out
	}
	yes, no := true, false
	d := h.create(bob, client.CreateRelease{Tag: "v1", Draft: &yes}, 201)
	if got := runs(); len(got) != 0 {
		t.Fatalf("a draft ran %v", got)
	}
	up, err := bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Draft: &no})
	want(t, "publish", up, err, 200)
	up, err = bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", d.Id, nil, client.UpdateRelease{Title: ptr("x")})
	want(t, "edit", up, err, 200)
	if got := runs(); len(got) != 2 || !strings.HasSuffix(got[0], "pub.yml refs/tags/v1") || !strings.HasSuffix(got[1], "rel.yml refs/tags/v1") {
		t.Fatalf("publishing ran %v", got)
	}
	h.create(bob, client.CreateRelease{Tag: "v2", Prerelease: &yes}, 201)
	if got := runs(); len(got) != 4 {
		t.Fatalf("a prerelease ran %v", got)
	}

	// And the activity feed has both, once each.
	l, err := bob.ListRepoActivityWithResponse(ctx, "acme", "widgets", &client.ListRepoActivityParams{Types: ptr("releases")})
	want(t, "activity", l, err, 200)
	if it := l.JSON200.Items; len(it) != 2 || it[0].Subject.Release == nil || it[0].Subject.Release.Tag != "v2" || !it[0].Subject.Release.Prerelease {
		t.Fatalf("activity: %+v", it)
	}
}
