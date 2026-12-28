package server_test

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/sbom"
	"github.com/hyperspike/hagane/internal/server"
)

// The gaps 00460 left (docs/design/agent-hidden-files.md), closed in
// 00541: each test is one of them.

// TestAgentHiddenCounts: a tree's total, a pull request's changed files,
// additions and conflicted paths, and a compare's conflicted paths leave
// out what is hidden from the agent; bob's count it all.
func TestAgentHiddenCounts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Secrets", map[string]string{"secret/key.txt": "hunter2\n", "keep.txt": "ok\n"})
	hiddenPulls(t, h)
	// main changes the hidden file too, so #1 conflicts there only.
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Rotate", map[string]string{"secret/key.txt": "hunter3\n"})
	hideSecret(t, h, true)

	tree := func(c *client.ClientWithResponses, limit int, cursor *string) *client.TreeView {
		t.Helper()
		p := &client.GetTreeParams{Cursor: cursor}
		if limit > 0 {
			p.Limit = ptr(client.LimitParam(limit))
		}
		r, err := c.GetTreeWithResponse(ctx, "acme", "widgets", p)
		want(t, "tree", r, err, 200)
		return r.JSON200
	}
	all, seen := tree(bob, 0, nil), tree(agent, 0, nil)
	if all.TotalEntries != len(all.Entries) || seen.TotalEntries != all.TotalEntries-1 || seen.TotalEntries != len(seen.Entries) {
		t.Fatalf("totals: bob %d of %d, the agent %d of %d", all.TotalEntries, len(all.Entries), seen.TotalEntries, len(seen.Entries))
	}
	// Paged, every page says the whole directory's total.
	var cursor *string
	for n := 0; ; n++ {
		pg := tree(agent, 1, cursor)
		if pg.TotalEntries != seen.TotalEntries {
			t.Fatalf("page %d's total: %d, want %d", n, pg.TotalEntries, seen.TotalEntries)
		}
		if pg.NextCursor == nil || *pg.NextCursor == "" {
			break
		}
		cursor = pg.NextCursor
	}

	pull := func(c *client.ClientWithResponses, n int64) *client.Pull {
		t.Helper()
		r, err := c.GetPullWithResponse(ctx, "acme", "widgets", n)
		want(t, "pull", r, err, 200)
		return r.JSON200
	}
	b1, a1 := pull(bob, 1), pull(agent, 1)
	if b1.ChangedFiles != 1 || b1.Additions != 1 || val(b1.ConflictedPaths) != 1 || val(b1.Mergeable) {
		t.Fatalf("bob's #1: %d files, +%d, %d conflicted, mergeable %v", b1.ChangedFiles, b1.Additions, val(b1.ConflictedPaths), val(b1.Mergeable))
	}
	if a1.ChangedFiles != 0 || a1.Additions != 0 || a1.Deletions != 0 || val(a1.ConflictedPaths) != 0 {
		t.Fatalf("the agent's #1: %d files, +%d -%d, %d conflicted", a1.ChangedFiles, a1.Additions, a1.Deletions, val(a1.ConflictedPaths))
	}
	if b2, a2 := pull(bob, 2), pull(agent, 2); a2.ChangedFiles != 1 || a2.ChangedFiles != b2.ChangedFiles || a2.Additions != b2.Additions {
		t.Fatalf("#2 changes nothing hidden: bob %d, the agent %d", b2.ChangedFiles, a2.ChangedFiles)
	}
	lp, err := agent.ListPullsWithResponse(ctx, "acme", "widgets", nil)
	want(t, "the agent's list", lp, err, 200)
	for _, p := range lp.JSON200.Items {
		if p.Number == 1 && p.ChangedFiles != 0 {
			t.Errorf("the agent's #1 in the list: %d files", p.ChangedFiles)
		}
	}
	cmp := func(c *client.ClientWithResponses) *client.CompareView {
		t.Helper()
		r, err := c.CompareCommitsWithResponse(ctx, "acme", "widgets", &client.CompareCommitsParams{Base: "main", Head: "feature/h", ThreeDot: ptr(true), Mergeable: ptr(true)})
		want(t, "compare", r, err, 200)
		return r.JSON200
	}
	// The agent's is {false, 0}, which the answer leaves out as zero.
	if bc, ac := cmp(bob), cmp(agent); val(bc.Mergeable).ConflictedPaths != 1 || val(ac.Mergeable).ConflictedPaths != 0 || val(ac.Mergeable).Mergeable {
		t.Fatalf("compare's conflicts: bob %+v, the agent %+v", val(bc.Mergeable), val(ac.Mergeable))
	}
}

// TestAgentHiddenLanguages: the language breakdown leaves hidden files
// out for an agent.
func TestAgentHiddenLanguages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	const hiddenGo = "package secret\n\nconst Key = \"hunter2\"\n"
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Secrets", map[string]string{"secret/key.go": hiddenGo})
	goBytes := func(c *client.ClientWithResponses) int64 {
		t.Helper()
		r, err := c.GetLanguagesWithResponse(ctx, "acme", "widgets", nil)
		want(t, "languages", r, err, 200)
		for _, l := range r.JSON200.Languages {
			if l.Name == "Go" {
				return l.Bytes
			}
		}
		return 0
	}
	before := goBytes(agent)
	if before != goBytes(bob) || before == 0 {
		t.Fatalf("nothing hidden: the agent %d, bob %d", before, goBytes(bob))
	}
	hideSecret(t, h, true)
	if got := goBytes(agent); got != before-int64(len(hiddenGo)) {
		t.Fatalf("the agent's Go: %d, want %d", got, before-int64(len(hiddenGo)))
	}
	if got := goBytes(bob); got != before {
		t.Fatalf("bob's Go: %d, want %d", got, before)
	}
}

// TestAgentHiddenSBOM: an agent's SBOM, VEX and licence report leave out
// the dependencies only hidden manifests declare, and those only they
// reach; bob's list them all.
func TestAgentHiddenSBOM(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	g := server.SampleGraph("main", tip, fixture.Now)
	dep := func(name string, manifests ...string) sbom.Dep {
		return sbom.Dep{Key: "dep:go:" + name, Ecosystem: "go", Name: name, Direct: len(manifests) > 0, Versions: []string{"v1.0.0"}, Manifests: manifests}
	}
	g.SBOM = sbom.Doc{Commit: tip, Created: fixture.Now, Deps: []sbom.Dep{
		dep("example.com/seen", "go.mod"), dep("example.com/secretdep", "secret/go.mod"), dep("example.com/both", "go.mod", "secret/go.mod"),
		dep("example.com/seen-indirect"), dep("example.com/secret-indirect"), dep("example.com/orphan")},
		Edges: []sbom.Edge{{From: "dep:go:example.com/seen", To: "dep:go:example.com/seen-indirect"},
			{From: "dep:go:example.com/secretdep", To: "dep:go:example.com/secret-indirect"}}}
	g.Advisories = api.GraphAdvisories{Matches: []api.GraphAdvisoryMatch{
		{Advisory: "GO-2026-0001", Url: "https://osv.dev/vulnerability/GO-2026-0001", Dependency: "go:example.com/seen", Version: "v1.0.0", Level: api.AdvisoryPinned},
		{Advisory: "GO-2026-0002", Url: "https://osv.dev/vulnerability/GO-2026-0002", Dependency: "go:example.com/secretdep", Version: "v1.0.0", Level: api.AdvisoryPinned},
	}}
	h.srv.Graph.Put(fixture.RepoWidgets, "main", g)
	hideSecret(t, h, true)

	read := func(c *client.ClientWithResponses, what string) []byte {
		t.Helper()
		switch what {
		case "sbom":
			r, err := c.GetGraphSBOMWithResponse(ctx, "acme", "widgets", nil)
			want(t, what, r, err, 200)
			return r.Body
		case "spdx":
			r, err := c.GetGraphSBOMWithResponse(ctx, "acme", "widgets", &client.GetGraphSBOMParams{Format: ptr(client.GetGraphSBOMParamsFormatSpdx)})
			want(t, what, r, err, 200)
			return r.Body
		case "vex":
			r, err := c.GetGraphVEXWithResponse(ctx, "acme", "widgets", nil)
			want(t, what, r, err, 200)
			return r.Body
		default:
			r, err := c.GetGraphLicencesWithResponse(ctx, "acme", "widgets", nil)
			want(t, what, r, err, 200)
			return r.Body
		}
	}
	for _, what := range []string{"sbom", "spdx", "vex", "licences"} {
		all, seen := read(bob, what), read(agent, what)
		for _, name := range []string{"example.com/secretdep", "example.com/secret-indirect", "example.com/orphan", "secret/go.mod", "GO-2026-0002"} {
			if bytes.Contains(seen, []byte(name)) {
				t.Errorf("the agent's %s names %s: %s", what, name, seen)
			}
		}
		for _, name := range []string{"example.com/seen", "example.com/both", "example.com/seen-indirect"} {
			if !bytes.Contains(seen, []byte(name)) && (what != "vex" || name == "example.com/seen") {
				t.Errorf("the agent's %s leaves out %s: %s", what, name, seen)
			}
		}
		if what != "vex" && !bytes.Contains(all, []byte("example.com/secretdep")) || what == "vex" && !bytes.Contains(all, []byte("GO-2026-0002")) {
			t.Errorf("bob's %s: %s", what, all)
		}
	}
}

// TestAgentHiddenGraphKeys: a graph answer that names a hidden file's
// node only by key (a cycle's members and hops, a community's top
// members) leaves it out for an agent, and a community label naming a
// hidden directory or member is redacted.
func TestAgentHiddenGraphKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	g := server.SampleGraph("main", tip, fixture.Now)
	key := map[string]string{}
	for _, n := range g.Nodes {
		key[n.Name] = n.Key
	}
	const storePkg = "widgets/internal/store"
	g.Nodes = append(g.Nodes, api.GraphNode{Key: storePkg, Kind: "package", Name: "store", File: "internal/store/store.go"},
		api.GraphNode{Key: "widgets/internal/widget", Kind: "package", Name: "widget", File: "internal/widget/widget.go"})
	g.Report.Cycles = append(g.Report.Cycles, api.GraphCycle{Members: []string{"widgets/internal/widget", storePkg},
		Path: []api.GraphCycleHop{{From: "widgets/internal/widget", To: storePkg, File: "internal/widget/validate.go", Line: 3},
			{From: storePkg, To: "widgets/internal/widget", File: "internal/store/pg.go", Line: 4}}})
	g.Report.Communities[0].Top = []string{key["Widget"], key["Validate"], key["Open"]} // Open is the store's
	g.Report.Communities[1].Top = []string{key["Open"], key["Store"]}
	g.Report.Communities[2].Top = []string{key["Handle"], key["Server"]}
	h.srv.Graph.Put(fixture.RepoWidgets, "main", g)
	if _, err := h.as(fixture.TokenAlice).SetRepoAgentHiddenPathsWithResponse(ctx, "acme", "widgets",
		client.SetAgentHiddenPaths{Patterns: []string{"internal/store/"}}); err != nil {
		t.Fatal(err)
	}

	rb, err := bob.GetGraphReportWithResponse(ctx, "acme", "widgets", nil)
	want(t, "bob's report", rb, err, 200)
	if !bytes.Contains(rb.Body, []byte(storePkg)) || !bytes.Contains(rb.Body, []byte("internal/store: Open")) {
		t.Fatalf("bob's report: %s", rb.Body)
	}
	ra, err := agent.GetGraphReportWithResponse(ctx, "acme", "widgets", nil)
	want(t, "the agent's report", ra, err, 200)
	for _, s := range []string{storePkg, "internal/store", key["Open"], key["Store"], "Open", "Tx"} {
		if bytes.Contains(ra.Body, []byte(s)) {
			t.Errorf("the agent's report names %q: %s", s, ra.Body)
		}
	}
	rep := ra.JSON200
	labels := map[int]string{}
	for _, c := range rep.Communities {
		labels[c.Id] = c.Label
	}
	if labels[0] != "internal/widget" || labels[1] != "community 1" || labels[2] != "internal/api: Handle, Server, routes" {
		t.Errorf("labels: %v", labels)
	}
	for _, cy := range rep.Cycles {
		if slices.Contains(cy.Members, storePkg) || len(cy.Members) == 0 {
			t.Errorf("a cycle: %+v", cy)
		}
	}
	// A read about a hidden node is not found.
	if code := status(agent.GetGraphNodeWithResponse(ctx, "acme", "widgets", key["Open"], nil)); code != http.StatusNotFound {
		t.Errorf("the agent's read of a hidden node: %d", code)
	}
	if code := status(bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", key["Open"], nil)); code != 200 {
		t.Errorf("bob's read of it: %d", code)
	}
	// Neighbours of a node it may see: none of the hidden ones.
	nd, err := agent.GetGraphNodeWithResponse(ctx, "acme", "widgets", key["Validate"], nil)
	want(t, "the agent's Validate", nd, err, 200)
	if bytes.Contains(nd.Body, []byte(key["Open"])) || bytes.Contains(nd.Body, []byte("internal/store")) {
		t.Errorf("Validate's neighbours name the store: %s", nd.Body)
	}
}

// TestAgentHiddenWiki: the repo's patterns hide its wiki's pages from an
// agent: a hidden page isn't listed, read, raw, in history, nor written.
func TestAgentHiddenWiki(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	if r, err := alice.UpdateWikiWithResponse(ctx, "acme", "widgets", client.SetWiki{Enabled: true}); err != nil || r.StatusCode() != 200 {
		t.Fatalf("wiki on: %v %d", err, status(r, err))
	}
	for _, name := range []string{"Home", "secret/Keys"} {
		r, err := bob.SaveWikiPageWithResponse(ctx, "acme", "widgets", &client.SaveWikiPageParams{Name: name}, client.SaveWikiPage{Body: "# " + name})
		want(t, "save "+name, r, err, 200)
	}
	hideSecret(t, h, true)
	names := func(c *client.ClientWithResponses) []string {
		t.Helper()
		r, err := c.ListWikiPagesWithResponse(ctx, "acme", "widgets")
		want(t, "pages", r, err, 200)
		var out []string
		for _, p := range r.JSON200.Items {
			out = append(out, p.Name)
		}
		return out
	}
	if got := names(bob); !slices.Contains(got, "secret/Keys") || !slices.Contains(got, "Home") {
		t.Fatalf("bob's pages: %v", got)
	}
	if got := names(agent); slices.Contains(got, "secret/Keys") || !slices.Contains(got, "Home") {
		t.Fatalf("the agent's pages: %v", got)
	}
	for what, code := range map[string]int{
		"read":    status(agent.GetWikiPageWithResponse(ctx, "acme", "widgets", &client.GetWikiPageParams{Name: "secret/Keys"})),
		"raw":     status(agent.GetWikiRawWithResponse(ctx, "acme", "widgets", &client.GetWikiRawParams{Path: "secret/Keys.md"})),
		"history": status(agent.ListWikiPageHistoryWithResponse(ctx, "acme", "widgets", &client.ListWikiPageHistoryParams{Name: "secret/Keys"})),
		"write": status(agent.SaveWikiPageWithResponse(ctx, "acme", "widgets", &client.SaveWikiPageParams{Name: "secret/Keys"},
			client.SaveWikiPage{Body: "x"})),
		"delete": status(agent.DeleteWikiPageWithResponse(ctx, "acme", "widgets", &client.DeleteWikiPageParams{Name: "secret/Keys"})),
	} {
		// An agent's delete is refused before it is read (x-agent).
		if code != http.StatusNotFound && !(what == "delete" && code == http.StatusForbidden) {
			t.Errorf("the agent's %s of a hidden page: %d", what, code)
		}
	}
	if code := status(agent.GetWikiPageWithResponse(ctx, "acme", "widgets", &client.GetWikiPageParams{Name: "Home"})); code != 200 {
		t.Errorf("the agent's read of Home: %d", code)
	}
	if code := status(bob.GetWikiPageWithResponse(ctx, "acme", "widgets", &client.GetWikiPageParams{Name: "secret/Keys"})); code != 200 {
		t.Errorf("bob's read of the hidden page: %d", code)
	}
}

// TestAgentHiddenCI: on a repo with patterns, an agent reads the logs,
// summaries and artifacts of its own runs only: the agent-trust run whose
// job token it holds, or with its own token its task's run. Others' are
// refused; bob reads them all; without patterns the agent does too.
func TestAgentHiddenCI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  build:\n    runs-on: linux\n    permissions: {actions: read, contents: read}\n    steps: [{run: echo}]\n", 1)
	job := h.as(jobs["build"])
	su := h.srv.DB.Super
	type run struct {
		id, number, job, artifact int64
	}
	var mine run // the job token's
	if err := su.QueryRow(ctx, `SELECT r.id, r.number, j.id FROM workflow_runs r JOIN workflow_jobs j ON j.run_id = r.id
		WHERE r.repo_id = $1 AND j.job_key = 'build'`, fixture.RepoWidgets).Scan(&mine.id, &mine.number, &mine.job); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE workflow_runs SET trust = 'agent' WHERE id = $1`, mine.id); err != nil {
		t.Fatal(err)
	}
	// A person's run, and a run of the agent's task.
	newRun := func(number int) run {
		t.Helper()
		var r run
		if err := su.QueryRow(ctx, `
			WITH r AS (INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, trust, status, created_at, finished_at)
				VALUES ($1, $2, $3, '.hagane/workflows/ci.yml', 'CI', 'push', 'refs/heads/main', repeat('a', 40), repeat('a', 40), 'trusted', 'success', $4, $4)
				RETURNING id, number),
			j AS (INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, status, created_at)
				SELECT r.id, $1, $2, 'test', 'test', '{}', '{ubuntu}', 'standard', 'success', $4 FROM r RETURNING id, run_id)
			SELECT r.id, r.number, j.id FROM r, j`, fixture.EnterpriseAcme, fixture.RepoWidgets, number, fixture.Now).Scan(&r.id, &r.number, &r.job); err != nil {
			t.Fatal(err)
		}
		return r
	}
	people, tasks := newRun(901), newRun(902)
	if _, err := su.Exec(ctx, `INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, source, base, branch, max_cost, state, runner, run_id, created_at)
		VALUES ($1, $2, 900, $3, 'api', 'main', 'agent/agent-bob/900', 100, 'running', 'actions', $4, $5)`,
		fixture.EnterpriseAcme, fixture.RepoWidgets, fixture.AgentBob, tasks.id, fixture.Now); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*run{&mine, &people, &tasks} {
		if err := su.QueryRow(ctx, `INSERT INTO workflow_artifacts (enterprise_id, org_id, repo_id, run_id, job_id, attempt, name, status, size, blocks, created_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, 1, 'out', 'uploaded', 0, '{}', $6, $6::timestamptz + interval '90 days') RETURNING id`,
			fixture.EnterpriseAcme, fixture.OrgAcme, fixture.RepoWidgets, r.id, r.job, fixture.Now).Scan(&r.artifact); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(c *client.ClientWithResponses, r run) map[string]int {
		return map[string]int{
			"log":       status(c.GetJobLogsWithResponse(ctx, "acme", "widgets", r.job, nil)),
			"summaries": status(c.ListRunSummariesWithResponse(ctx, "acme", "widgets", r.number)),
			"artifacts": status(c.ListRunArtifactsWithResponse(ctx, "acme", "widgets", r.number)),
			"download":  status(c.DownloadArtifactWithResponse(ctx, "acme", "widgets", r.artifact)),
		}
	}
	expect := func(who string, c *client.ClientWithResponses, r run, runName string, code int) {
		t.Helper()
		for what, got := range reads(c, r) {
			if got != code {
				t.Errorf("%s's %s of %s: %d, want %d", who, what, runName, got, code)
			}
		}
	}
	hideSecret(t, h, true)
	for name, r := range map[string]run{"its run": mine, "a person's run": people, "the task's run": tasks} {
		expect("bob", bob, r, name, 200)
	}
	expect("the job token", job, mine, "its run", 200)
	expect("the job token", job, people, "a person's run", http.StatusForbidden)
	expect("the job token", job, tasks, "the task's run", http.StatusForbidden)
	expect("the agent", agent, tasks, "its task's run", 200)
	expect("the agent", agent, people, "a person's run", http.StatusForbidden)
	expect("the agent", agent, mine, "another agent-trust run", http.StatusForbidden)
	if r, _ := agent.GetJobLogsWithResponse(ctx, "acme", "widgets", people.job, nil); r != nil && code(t, r.Body) != "hidden_from_agents" {
		t.Errorf("the refusal: %s", r.Body)
	}
	hideSecret(t, h, false)
	expect("the agent", agent, people, "a person's run, nothing hidden", 200)
}

// TestAgentHiddenLFS: on a repo with patterns, an agent can't download
// Git LFS files by id, through the batch API, the object's URL or the
// REST API, nor see a lock on a hidden path; bob can.
func TestAgentHiddenLFS(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	l := newLFS(t, h)
	const w = "acme/widgets"
	bob, agent := fixture.TokenBob, fixture.TokenAgentBob
	file := strings.Repeat("big ", 100)
	l.is("upload", l.batch(bob, w, "upload", file, 200), "upload")
	l.put(bob, w, oidOf(file), file, 200)
	if st, b, _ := l.do(bob, "POST", w, "locks", map[string]any{"path": "secret/big.bin"}); st != 201 {
		t.Fatalf("lock: %d %s", st, b)
	}
	l.is("the agent, nothing hidden", l.batch(agent, w, "download", file, 200), "download")
	hideSecret(t, h, true)
	l.batch(agent, w, "download", file, http.StatusForbidden)
	if st, _, _ := l.do(agent, "GET", w, "objects/"+oidOf(file), nil); st != http.StatusForbidden {
		t.Errorf("the agent's GET of the object: %d", st)
	}
	if r, err := h.as(agent).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf(file), nil); err != nil ||
		r.StatusCode() != http.StatusForbidden || code(t, r.Body) != "hidden_from_agents" {
		t.Errorf("the agent's API object: %v %d", err, status(r, err))
	}
	if r, err := h.as(bob).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf(file), nil); err != nil || r.StatusCode() != 200 {
		t.Errorf("bob's API object: %v %d", err, status(r, err))
	}
	if r, err := h.as(agent).DownloadLfsObjectWithResponse(ctx, "acme", "widgets", oidOf(file), nil); err != nil ||
		r.StatusCode() != http.StatusForbidden || code(t, r.Body) != "hidden_from_agents" {
		t.Errorf("the agent's API download: %v %d", err, status(r, err))
	}
	if st, b, _ := l.do(agent, "GET", w, "locks", nil); st != 200 || bytes.Contains(b, []byte("secret/big.bin")) {
		t.Errorf("the agent's locks: %d %s", st, b)
	}
	l.is("bob", l.batch(bob, w, "download", file, 200), "download")
	if st, b, _ := l.do(bob, "GET", w, "locks", nil); st != 200 || !bytes.Contains(b, []byte("secret/big.bin")) {
		t.Errorf("bob's locks: %d %s", st, b)
	}
}

// TestAgentHiddenQueueRun: an entry an agent's run put in the merge queue
// with its job token is recorded as an agent's, so the queue's worker
// drops it once it would change a hidden file; bob's entry stays.
func TestAgentHiddenQueueRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	jobs, _ := jobTokens(t, h, "on: push\njobs:\n  merges:\n    runs-on: linux\n    permissions: {contents: write, pull-requests: write, issues: read}\n    steps: [{run: echo}]\n", 1)
	var runID int64
	if err := h.srv.DB.Super.QueryRow(ctx, `UPDATE workflow_runs SET trust = 'agent', actor_id = $1 RETURNING id`, fixture.AgentBob).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	job := h.as(jobs["merges"])
	h.srv.Git.Push(fixture.RepoWidgets, "main", "Secrets", map[string]string{"secret/key.txt": "hunter2\n"})
	hiddenPulls(t, h)
	squash := client.MergeMethodSquash
	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "queue",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules:      []client.RulesetRule{{Type: client.RuleMergeQueue, Parameters: &client.PullRequestRuleParameters{MergeMethod: &squash}}}})
	want(t, "the ruleset", rs, err, 201)
	enqueue := func(c *client.ClientWithResponses, n int64) {
		t.Helper()
		r, err := c.EnqueuePullWithResponse(ctx, "acme", "widgets", n, nil)
		if err == nil && r.StatusCode() == http.StatusAccepted {
			a, err := bob.ApproveApprovalWithResponse(ctx, r.JSON202.Id, client.ApprovalDecision{})
			want(t, "approve", a, err, 200)
			r, err = c.EnqueuePullWithResponse(ctx, "acme", "widgets", n, &client.EnqueuePullParams{ApprovalId: approvalHeader(r.JSON202.Id.String())})
			want(t, "enqueue, approved", r, err, 200)
			return
		}
		want(t, "enqueue", r, err, 200)
	}
	// Nothing hidden yet: the run enqueues #1, which changes secret/.
	enqueue(job, 1)
	var asAgent bool
	var by *int64
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT e.enqueued_as_agent, e.enqueued_run FROM merge_queue_entries e JOIN issues i ON i.id = e.issue_id
		WHERE i.repo_id = $1 AND i.number = 1`, fixture.RepoWidgets).Scan(&asAgent, &by); err != nil || !asAgent || by == nil || *by != runID {
		t.Fatalf("#1's entry: as agent %v, run %v (want %d), %v", asAgent, by, runID, err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) = 0 FROM merge_queue_entries e JOIN principals p ON p.id = e.enqueued_by
		WHERE p.kind = 'agent'`).Scan(&asAgent); err != nil || !asAgent {
		t.Fatalf("the entry's principal is the Actions bot, not an agent: %v", err)
	}
	hideSecret(t, h, true)
	if err := h.srv.MergeQueues(ctx); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT e.reason FROM merge_queue_entries e JOIN issues i ON i.id = e.issue_id
		WHERE i.repo_id = $1 AND i.number = 1 AND e.state = 'failed'`, fixture.RepoWidgets).Scan(&reason); err != nil || reason != "hidden_from_agents" {
		t.Errorf("#1's removal: %q %v", reason, err)
	}
	// A person's entry of the same change isn't an agent's.
	enqueue(bob, 1)
	if err := h.srv.MergeQueues(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM merge_queue_entries e JOIN issues i ON i.id = e.issue_id
		WHERE i.repo_id = $1 AND i.number = 1 AND e.reason = 'hidden_from_agents'`, fixture.RepoWidgets).Scan(&n); err != nil || n != 1 {
		t.Errorf("bob's entry was dropped as an agent's: %d %v", n, err)
	}
}

// The small reads closed in 00542: advisories, a pull request's licences,
// an LFS object's metadata (in TestAgentHiddenLFS) and check runs' output.

// hiddenDeps puts a graph at main whose SBOM has one dependency only a
// hidden manifest declares (example.com/secretdep), with an advisory for
// it and one for a visible dependency.
func hiddenDeps(t *testing.T, h *harness, branch, commit string, deps ...sbom.Dep) {
	t.Helper()
	g := server.SampleGraph(branch, commit, fixture.Now)
	g.SBOM = sbom.Doc{Commit: commit, Created: fixture.Now, Deps: deps}
	g.Advisories = api.GraphAdvisories{Ref: branch, CommitId: commit, AdvisoriesImported: map[string]time.Time{"go": fixture.Now},
		DependenciesChecked: len(deps), Matches: []api.GraphAdvisoryMatch{
			{Advisory: "GO-2026-0001", Url: "https://osv.dev/vulnerability/GO-2026-0001", Dependency: "go:example.com/seen", Version: "v1.0.0", Level: api.AdvisoryPinned},
			{Advisory: "GO-2026-0002", Url: "https://osv.dev/vulnerability/GO-2026-0002", Dependency: "go:example.com/secretdep", Version: "v1.0.0", Level: api.AdvisoryPinned},
		}}
	h.srv.Graph.Put(fixture.RepoWidgets, branch, g)
}

func goDep(name, licence string, manifests ...string) sbom.Dep {
	return sbom.Dep{Key: "dep:go:" + name, Ecosystem: "go", Name: name, Direct: true, Versions: []string{"v1.0.0"},
		Licences: map[string]string{"v1.0.0": licence}, Manifests: manifests}
}

// TestAgentHiddenAdvisories: an agent's advisories leave out those of
// dependencies only hidden files declare, by the SBOM's rule.
func TestAgentHiddenAdvisories(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	hiddenDeps(t, h, "main", h.srv.Git.Tip(fixture.RepoWidgets, "main"),
		goDep("example.com/seen", "MIT", "go.mod"), goDep("example.com/secretdep", "MIT", "secret/go.mod"))
	read := func(c *client.ClientWithResponses, who string) []byte {
		t.Helper()
		r, err := c.ListGraphAdvisoriesWithResponse(ctx, "acme", "widgets", nil)
		want(t, who+"'s advisories", r, err, 200)
		return r.Body
	}
	if b := read(agent, "the agent"); !bytes.Contains(b, []byte("GO-2026-0002")) {
		t.Errorf("nothing hidden, the agent's: %s", b)
	}
	hideSecret(t, h, true)
	if b := read(agent, "the agent"); bytes.Contains(b, []byte("GO-2026-0002")) || bytes.Contains(b, []byte("secretdep")) ||
		!bytes.Contains(b, []byte("GO-2026-0001")) {
		t.Errorf("the agent's: %s", b)
	}
	if b := read(bob, "bob"); !bytes.Contains(b, []byte("GO-2026-0002")) {
		t.Errorf("bob's: %s", b)
	}
}

// TestAgentHiddenPullLicences: a pull request's licence changes, for an
// agent, leave out dependencies only hidden files declare, at base or
// head.
func TestAgentHiddenPullLicences(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	hiddenDeps(t, h, "main", h.srv.Git.Tip(fixture.RepoWidgets, "main"), goDep("example.com/seen", "MIT", "go.mod"))
	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "deps", From: "main"})
	want(t, "branch", br, err, 201)
	head := h.srv.Git.Push(fixture.RepoWidgets, "deps", "deps", map[string]string{"go.mod": "module widgets\n"})
	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "deps", Head: "deps", Base: "main"})
	want(t, "open", cr, err, 201)
	hiddenDeps(t, h, "deps", head, goDep("example.com/seen", "MIT", "go.mod"), goDep("example.com/new", "MIT", "go.mod"),
		goDep("example.com/secretdep", "GPL-3.0-only", "secret/go.mod"))
	hideSecret(t, h, true)
	read := func(c *client.ClientWithResponses, who string) client.PullLicences {
		t.Helper()
		r, err := c.GetPullLicencesWithResponse(ctx, "acme", "widgets", cr.JSON201.Number)
		want(t, who+"'s pull licences", r, err, 200)
		if bytes.Contains(r.Body, []byte("secretdep")) != (who == "bob") {
			t.Errorf("%s's: %s", who, r.Body)
		}
		return *r.JSON200
	}
	if a := read(agent, "the agent"); a.State != client.PullLicencesChecked || len(a.Changes) != 1 || a.Changes[0].Dependency.Name != "example.com/new" ||
		a.Summary.Added != 1 {
		t.Errorf("the agent's: %+v", a)
	}
	if b := read(bob, "bob"); len(b.Changes) != 2 || b.Summary.Added != 2 {
		t.Errorf("bob's: %+v", b)
	}
}

// TestAgentHiddenChecks: on a repo with patterns, an agent reads a check
// run's output (title, summary, text), its annotations' messages and its
// reports only of check runs from its own run: an Actions job's of the
// run, or one posted with the run's job token and written by no one else
// since. A person's, an app's or another run's are blanked or refused;
// bob reads them all.
func TestAgentHiddenChecks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	jobs, sha := jobTokens(t, h, "on: push\njobs:\n  build:\n    runs-on: linux\n    permissions: {checks: write, contents: read}\n    steps: [{run: echo}]\n", 1)
	job := h.as(jobs["build"])
	su := h.srv.DB.Super
	if _, err := su.Exec(ctx, `UPDATE workflow_runs SET trust = 'agent' WHERE repo_id = $1`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	success := client.ConclusionSuccess
	post := func(c *client.ClientWithResponses, name string) uuid.UUID {
		t.Helper()
		r, err := c.CreateCheckRunWithResponse(ctx, "acme", "widgets", client.CreateCheckRun{Name: name, HeadSha: sha, Conclusion: &success,
			Output: &client.CheckOutput{Title: ptr("title of " + name), Summary: ptr("summary of " + name), Text: ptr("text of " + name),
				Annotations: &[]client.NewCheckAnnotation{{Path: "src/a.go", StartLine: 1, EndLine: 1, AnnotationLevel: client.AnnotationLevel("warning"),
					Message: "message of " + name}}}})
		want(t, name, r, err, 201)
		return r.JSON201.Id
	}
	byJob, byBob, rewritten := post(job, "by-job"), post(bob, "by-bob"), post(job, "rewritten")
	// Only its creator, the Actions bot, may update a job token's check run
	// through the API, so another run's token could; any write by a caller
	// that isn't its run clears the run it came from, as this one does.
	var after *int64
	if err := su.QueryRow(ctx, `UPDATE check_runs SET summary = 'summary of rewritten, by another' WHERE id = $1 RETURNING created_run`,
		rewritten).Scan(&after); err != nil || after != nil {
		t.Fatalf("the rewrite: %v, created_run %v", err, after)
	}
	var before *int64
	if err := su.QueryRow(ctx, `SELECT created_run FROM check_runs WHERE id = $1`, byJob).Scan(&before); err != nil || before == nil {
		t.Fatalf("the job's check run's run: %v %v", err, before)
	}
	// The agent's task's run, with an Actions job's check run.
	var taskJob int64
	if err := su.QueryRow(ctx, `
		WITH r AS (INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, trust, status, created_at, finished_at)
			VALUES ($1, $2, 902, '.hagane/workflows/ci.yml', 'CI', 'push', 'refs/heads/main', $3, $3, 'agent', 'success', $4, $4) RETURNING id),
		j AS (INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, status, created_at)
			SELECT r.id, $1, $2, 'test', 'test', '{}', '{ubuntu}', 'standard', 'success', $4 FROM r RETURNING id, run_id),
		a AS (INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, source, base, branch, max_cost, state, runner, run_id, created_at)
			SELECT $1, $2, 900, $5, 'api', 'main', 'agent/agent-bob/900', 100, 'running', 'actions', r.id, $4 FROM r)
		SELECT j.id FROM j`, fixture.EnterpriseAcme, fixture.RepoWidgets, sha, fixture.Now, fixture.AgentBob).Scan(&taskJob); err != nil {
		t.Fatal(err)
	}
	var byTask uuid.UUID
	if err := su.QueryRow(ctx, `WITH c AS (INSERT INTO check_runs (repo_id, head_sha, name, status, conclusion, title, summary, text, job_id, created_at, updated_at)
			VALUES ($1, $2, 'by-task', 'completed', 'success', 'title of by-task', 'summary of by-task', 'text of by-task', $3, $4, $4) RETURNING id),
		a AS (INSERT INTO check_run_annotations (check_run_id, repo_id, path, start_line, end_line, level, message)
			SELECT c.id, $1, 'src/a.go', 1, 1, 'warning', 'message of by-task' FROM c)
		SELECT id FROM c`, fixture.RepoWidgets, sha, taskJob, fixture.Now).Scan(&byTask); err != nil {
		t.Fatal(err)
	}
	all := map[string]uuid.UUID{"by-job": byJob, "by-bob": byBob, "rewritten": rewritten, "by-task": byTask}

	// seen says which check runs' output c reads, by every read.
	seen := func(c *client.ClientWithResponses, who string) map[string]bool {
		t.Helper()
		out := map[string]bool{}
		list, err := c.ListCommitCheckRunsWithResponse(ctx, "acme", "widgets", sha)
		want(t, who+"'s check runs", list, err, 200)
		notes, err := c.ListCommitCheckAnnotationsWithResponse(ctx, "acme", "widgets", sha)
		want(t, who+"'s annotations", notes, err, 200)
		for name, id := range all {
			one, err := c.GetCheckRunWithResponse(ctx, "acme", "widgets", id, &client.GetCheckRunParams{Render: ptr(client.GetCheckRunParamsRenderRenderHTML)})
			want(t, who+"'s "+name, one, err, 200)
			reads := map[string]bool{
				"get":      strings.Contains(string(one.Body), "summary of "+name) && strings.Contains(string(one.Body), "title of "+name),
				"list":     bytes.Contains(list.Body, []byte("text of "+name)),
				"commit":   bytes.Contains(notes.Body, []byte("message of "+name)),
				"notes":    status(c.ListCheckRunAnnotationsWithResponse(ctx, "acme", "widgets", id, nil)) == 200,
				"reports":  status(c.ListCheckRunReportsWithResponse(ctx, "acme", "widgets", id)) == 200,
				"get html": one.JSON200 != nil && val(one.JSON200.SummaryHtml) != "",
			}
			if name == "rewritten" { // another's summary, the job's text and annotation
				reads["get"] = strings.Contains(string(one.Body), "summary of rewritten")
				reads["list"] = bytes.Contains(list.Body, []byte("text of rewritten"))
			}
			for what, ok := range reads {
				if ok != reads["get"] {
					t.Errorf("%s's %s of %s: %v, but its get: %v", who, what, name, ok, reads["get"])
				}
			}
			out[name] = reads["get"]
		}
		return out
	}
	hideSecret(t, h, true)
	for who, c := range map[string]*client.ClientWithResponses{"bob": bob, "the job token": job, "the agent": agent} {
		got := seen(c, who)
		for name := range all {
			mine := who == "bob" || who == "the job token" && name == "by-job" || who == "the agent" && name == "by-task"
			if got[name] != mine {
				t.Errorf("%s reads %s's output: %v, want %v", who, name, got[name], mine)
			}
		}
	}
	if r, _ := agent.ListCheckRunAnnotationsWithResponse(ctx, "acme", "widgets", byBob, nil); r == nil || code(t, r.Body) != "hidden_from_agents" {
		t.Errorf("the refusal: %v", r)
	}
	hideSecret(t, h, false)
	if got := seen(agent, "the agent, nothing hidden"); !got["by-bob"] {
		t.Errorf("nothing hidden, the agent's: %v", got)
	}
}
