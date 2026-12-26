package server_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// repoProjects is the titles of a repo's projects a reader lists.
func repoProjects(t *testing.T, c *client.ClientWithResponses, repo string, status int) []string {
	t.Helper()
	r, err := c.ListRepoProjectsWithResponse(ctx, "acme", repo, &client.ListRepoProjectsParams{State: ptr(client.RepoProjectsAll)})
	want(t, "list "+repo+"'s projects", r, err, status)
	if status != 200 {
		return nil
	}
	out := []string{}
	for _, p := range r.JSON200.Items {
		out = append(out, p.Title)
	}
	return out
}

func linkCount(t *testing.T, h *harness, where string, args ...any) int {
	t.Helper()
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM project_repos l JOIN repos r ON r.id = l.repo_id `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestProjectRepos: projects and repos, many to many (00173). Who links,
// within one owner; a repo's list shows only the projects its reader
// reads; and a repo deleted or moved, or a project deleted, takes its
// links with it.
func TestProjectRepos(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	alice, bob, dave, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenAgentBob)

	// 1: private, and only alice's. 2: public.
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Secret plan"})
	want(t, "secret", r, err, 201)
	u, err := alice.UpdateProjectWithResponse(ctx, "acme", 1, client.UpdateProject{BaseRole: ptr(client.ProjectBaseNone)})
	want(t, "base none", u, err, 200)
	r, err = alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Open plan", Public: ptr(true)})
	want(t, "public", r, err, 201)

	for _, l := range []struct {
		n    int64
		repo string
	}{{1, "widgets"}, {2, "widgets"}, {2, "site"}} {
		lr, err := alice.LinkProjectRepoWithResponse(ctx, "acme", l.n, l.repo)
		want(t, "link", lr, err, 200)
		if lr.JSON200.Name != l.repo {
			t.Fatalf("linked %+v", lr.JSON200)
		}
	}
	if a := h.srv.Last(t); a.Event != "project.repo.linked" || !strings.HasPrefix(a.Resource, "project:") || a.Detail["repository"] != "site" {
		t.Fatalf("audit %+v", a)
	}
	again, err := alice.LinkProjectRepoWithResponse(ctx, "acme", 2, "site")
	want(t, "linked already: nothing changes", again, err, 200)
	var events int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'project.repo_linked' AND repo_id IS NOT NULL
		AND project_id IS NOT NULL AND perm = 'repo.metadata.read'`).Scan(&events); err != nil || events != 3 {
		t.Fatalf("%d link events (%v)", events, err)
	}

	// Who may: the project's admins who change the repo's settings.
	c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 2, "bob", client.SetProjectRole{Role: client.ProjectRoleAdmin})
	want(t, "bob administers 2", c, err, 200)
	lr, err := bob.LinkProjectRepoWithResponse(ctx, "acme", 2, "handbook")
	want(t, "bob writes no settings of handbook", lr, err, 403)
	lr, err = dave.LinkProjectRepoWithResponse(ctx, "acme", 2, "handbook")
	want(t, "dave isn't 2's admin", lr, err, 403)
	lr, err = alice.LinkProjectRepoWithResponse(ctx, "acme", 2, "nothing")
	want(t, "no such repo", lr, err, 404)
	c, err = alice.SetProjectCollaboratorWithResponse(ctx, "acme", 2, "agent-bob", client.SetProjectRole{Role: client.ProjectRoleAdmin})
	want(t, "the agent administers 2, as bob does", c, err, 200)
	lr, err = agent.LinkProjectRepoWithResponse(ctx, "acme", 2, "widgets")
	want(t, "an agent links nothing (x-agent deny)", lr, err, 403)

	// A repo's list: only what its reader reads, by name and by count.
	if got := repoProjects(t, alice, "widgets", 200); !slices.Equal(got, []string{"Open plan", "Secret plan"}) {
		t.Fatalf("alice lists %v", got)
	}
	if got := repoProjects(t, bob, "widgets", 200); !slices.Equal(got, []string{"Open plan"}) {
		t.Fatalf("bob lists %v", got)
	}
	raw, err := bob.ListRepoProjectsWithResponse(ctx, "acme", "widgets", &client.ListRepoProjectsParams{State: ptr(client.RepoProjectsAll)})
	if err != nil || strings.Contains(string(raw.Body), "Secret") {
		t.Fatalf("bob's list names the private project: %s (%v)", raw.Body, err)
	}
	if got := repoProjects(t, dave, "site", 200); !slices.Equal(got, []string{"Open plan"}) {
		t.Fatalf("dave lists %v", got)
	}
	repoProjects(t, dave, "widgets", 404)
	if got := repoProjects(t, h.as(""), "site", 200); !slices.Equal(got, []string{"Open plan"}) {
		t.Fatalf("anyone lists %v", got)
	}
	cl, err := alice.UpdateProjectWithResponse(ctx, "acme", 2, client.UpdateProject{Closed: ptr(true)})
	want(t, "close 2", cl, err, 200)
	open, err := alice.ListRepoProjectsWithResponse(ctx, "acme", "site", nil)
	want(t, "open ones", open, err, 200)
	if len(open.JSON200.Items) != 0 {
		t.Fatalf("closed listed as open: %s", open.Body)
	}
	if got := repoProjects(t, alice, "site", 200); len(got) != 1 {
		t.Fatalf("all: %v", got)
	}

	// A project's repos: those its reader reads.
	pr, err := dave.ListProjectReposWithResponse(ctx, "acme", 2, nil)
	want(t, "dave lists 2's repos", pr, err, 200)
	if len(pr.JSON200.Items) != 1 || pr.JSON200.Items[0].Name != "site" {
		t.Fatalf("dave sees %s", pr.Body)
	}
	pr, err = alice.ListProjectReposWithResponse(ctx, "acme", 2, &client.ListProjectReposParams{Limit: ptr(1)})
	want(t, "a page", pr, err, 200)
	if len(pr.JSON200.Items) != 1 || pr.JSON200.Items[0].Name != "site" || pr.JSON200.NextCursor == nil {
		t.Fatalf("page %s", pr.Body)
	}
	pr, err = alice.ListProjectReposWithResponse(ctx, "acme", 2, &client.ListProjectReposParams{Cursor: pr.JSON200.NextCursor})
	want(t, "the next", pr, err, 200)
	if len(pr.JSON200.Items) != 1 || pr.JSON200.Items[0].Name != "widgets" {
		t.Fatalf("next %s", pr.Body)
	}

	// Unlinking.
	ul, err := dave.UnlinkProjectRepoWithResponse(ctx, "acme", 2, "site")
	want(t, "dave unlinks nothing", ul, err, 403)
	ul, err = alice.UnlinkProjectRepoWithResponse(ctx, "acme", 2, "site")
	want(t, "unlink", ul, err, 204)
	if a := h.srv.Last(t); a.Event != "project.repo.unlinked" {
		t.Fatalf("audit %+v", a)
	}
	ul, err = alice.UnlinkProjectRepoWithResponse(ctx, "acme", 2, "site")
	want(t, "not linked", ul, err, 404)

	// Either side alone takes a link away. The repo's side: dave, made
	// site's admin, administers no project, and can't read 1.
	for _, n := range []int64{1, 2} {
		lr, err = alice.LinkProjectRepoWithResponse(ctx, "acme", n, "site")
		want(t, "link site", lr, err, 200)
	}
	ru, err := dave.UnlinkRepoProjectWithResponse(ctx, "acme", "site", 2)
	want(t, "dave doesn't administer site yet", ru, err, 403)
	sc, err := alice.SetCollaboratorWithResponse(ctx, "acme", "site", "dave", client.SetCollaborator{Role: "admin"})
	want(t, "dave administers site", sc, err, 200)
	ru, err = dave.UnlinkRepoProjectWithResponse(ctx, "acme", "site", 1)
	want(t, "dave takes 1, which he can't read, off site", ru, err, 204)
	if a := h.srv.Last(t); a.Event != "project.repo.unlinked" || a.Detail["repository"] != "site" {
		t.Fatalf("audit %+v", a)
	}
	ru, err = dave.UnlinkRepoProjectWithResponse(ctx, "acme", "site", 1)
	want(t, "and again: the same answer, so nothing is learnt", ru, err, 204)
	ru, err = dave.UnlinkRepoProjectWithResponse(ctx, "acme", "site", 99)
	want(t, "no such project: the same", ru, err, 204)
	ru, err = dave.UnlinkRepoProjectWithResponse(ctx, "acme", "site", 2)
	want(t, "dave takes 2 off site", ru, err, 204)
	ru, err = dave.UnlinkRepoProjectWithResponse(ctx, "acme", "site", 2)
	want(t, "2, which he reads, isn't linked", ru, err, 404)
	if linkCount(t, h, `WHERE r.name = 'site'`) != 0 {
		t.Fatal("site's links stay")
	}
	rc, err := alice.RemoveCollaboratorWithResponse(ctx, "acme", "site", "dave")
	want(t, "dave no longer administers site", rc, err, 204)
	// The project's side: dave administers 2 and can't read widgets, so
	// names it by its id; the answer is the same linked or not.
	c, err = alice.SetProjectCollaboratorWithResponse(ctx, "acme", 2, "dave", client.SetProjectRole{Role: client.ProjectRoleAdmin})
	want(t, "dave administers 2", c, err, 200)
	ul, err = dave.UnlinkProjectRepoWithResponse(ctx, "acme", 2, "widgets")
	want(t, "by a name he can't see", ul, err, 404)
	ul, err = dave.UnlinkProjectRepoWithResponse(ctx, "acme", 2, fixture.RepoWidgets)
	want(t, "by its id", ul, err, 204)
	if linkCount(t, h, `WHERE r.name = 'widgets' AND l.project_id = (SELECT id FROM projects WHERE title = 'Open plan')`) != 0 {
		t.Fatal("2 is still linked to widgets")
	}
	ul, err = dave.UnlinkProjectRepoWithResponse(ctx, "acme", 2, fixture.RepoWidgets)
	want(t, "again: the same", ul, err, 204)
	d0, err := alice.RemoveProjectCollaboratorWithResponse(ctx, "acme", 2, "dave")
	want(t, "dave no longer", d0, err, 204)
	lr, err = alice.LinkProjectRepoWithResponse(ctx, "acme", 2, "widgets")
	want(t, "link widgets again", lr, err, 200)

	// Made from a repo: linked to it, which takes what linking takes.
	mr, err := bob.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Bob's", Repository: ptr("widgets")})
	want(t, "bob writes widgets, not its settings", mr, err, 403)
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM projects WHERE title = 'Bob''s'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused project was made: %d (%v)", n, err)
	}
	mr, err = alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Site work", Repository: ptr("site")})
	want(t, "from site", mr, err, 201)
	if got := repoProjects(t, dave, "site", 200); !slices.Contains(got, "Site work") {
		t.Fatalf("site lists %v", got)
	}
	ur, err := alice.CreateUserProjectWithResponse(ctx, client.CreateProject{Title: "Alice's", Repository: ptr("site")})
	want(t, "a user's project links only the user's repos", ur, err, 404)
	// A deleted project takes its links.
	del, err := alice.DeleteProjectWithResponse(ctx, "acme", mr.JSON201.Number)
	want(t, "delete Site work", del, err, 204)
	if linkCount(t, h, `WHERE r.name = 'site'`) != 0 {
		t.Fatal("a deleted project kept its links")
	}
	lr, err = alice.LinkProjectRepoWithResponse(ctx, "acme", 2, "site")
	want(t, "link site again", lr, err, 200)

	// Adding an issue doesn't link its repo.
	is := openIssue(t, alice, "handbook", "Docs")
	addIssue(t, alice, 1, "handbook", is.Number, 201)
	if linkCount(t, h, `WHERE r.name = 'handbook'`) != 0 {
		t.Fatal("adding an issue linked its repo")
	}

	// The code graph: a linked project enters with no items there.
	var plan []byte
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_graph_planning($1, 'main')`, fixture.RepoWidgets).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Projects []struct {
			Number int64 `json:"number"`
			Linked bool  `json:"linked"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(plan, &doc); err != nil || len(doc.Projects) != 2 || !doc.Projects[0].Linked || !doc.Projects[1].Linked {
		t.Fatalf("planning %s (%v)", plan, err)
	}

	// One owner only, whatever writes it.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET org_id = (SELECT id FROM orgs WHERE login = 'beta') WHERE name = 'handbook'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO project_repos (project_id, repo_id, linked_at) SELECT j.id, r.id, now()
		FROM projects j, repos r WHERE j.number = 2 AND r.name = 'handbook'`); err == nil || !strings.Contains(err.Error(), "own owner") {
		t.Fatalf("another owner's repo linked: %v", err)
	}

	// A repo moved to another owner, or deleted, loses its links.
	if linkCount(t, h, `WHERE r.name = 'widgets'`) != 2 {
		t.Fatal("widgets' links")
	}
	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer", tr, err, 202)
	ac, err := dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept", ac, err, 200)
	if linkCount(t, h, `WHERE r.name = 'widgets'`) != 0 {
		t.Fatal("a moved repo kept its links")
	}
	if linkCount(t, h, `WHERE r.name = 'site'`) != 1 {
		t.Fatal("site's link")
	}
	d, err := alice.DeleteRepositoryWithResponse(ctx, "acme", "site")
	want(t, "delete site", d, err, 204)
	if linkCount(t, h, `WHERE r.name = 'site'`) != 0 {
		t.Fatal("a deleted repo kept its links")
	}
	lr, err = alice.LinkProjectRepoWithResponse(ctx, "acme", 1, "site")
	want(t, "a deleted repo isn't linked", lr, err, 404)
	if linkCount(t, h, ``) != 0 {
		t.Fatal("links left")
	}
	h.srv.DB.CheckProjectPermsSet(t)
	h.srv.DB.CheckRepoPermsSet(t)
}

// TestProjectBoardColumns: a new project's board and table, and a view's
// column limits and hidden columns, kept by option id through renames and
// pruned when their columns go.
func TestProjectBoardColumns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Work"})
	want(t, "project", r, err, 201)
	fs, err := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", fs, err, 200)
	status := fs.JSON200.Items[0]
	todo, doing, done := status.Options[0], status.Options[1], status.Options[2]

	vs, err := alice.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "views", vs, err, 200)
	if len(vs.JSON200.Items) != 2 {
		t.Fatalf("views %s", vs.Body)
	}
	board, table := vs.JSON200.Items[0], vs.JSON200.Items[1]
	if board.Number != 1 || board.Name != "Board" || board.Layout != client.ViewBoard || board.ColumnField == nil || *board.ColumnField != status.Id.String() ||
		table.Number != 2 || table.Layout != client.ViewTable || len(board.ColumnLimits) != 0 || len(board.HiddenColumns) != 0 {
		t.Fatalf("board %+v, table %+v", board, table)
	}

	set := func(what string, status int, limits []client.ProjectColumnLimit, hidden []string) *client.ProjectView {
		t.Helper()
		in := client.ProjectViewInput{}
		if limits != nil {
			in.ColumnLimits = &limits
		}
		if hidden != nil {
			in.HiddenColumns = &hidden
		}
		u, err := alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, in)
		want(t, what, u, err, status)
		return u.JSON200
	}
	v := set("limits", 200, []client.ProjectColumnLimit{{OptionId: todo.Id.String(), Limit: 2}, {OptionId: "none", Limit: 5}},
		[]string{"none", done.Id.String()})
	if len(v.ColumnLimits) != 2 || !slices.Equal(v.HiddenColumns, []string{"none", done.Id.String()}) {
		t.Fatalf("view %+v", v)
	}
	set("an unknown column", 400, []client.ProjectColumnLimit{{OptionId: "00000000-0000-4000-8000-000000000001", Limit: 2}}, nil)
	set("an unknown hidden column", 400, nil, []string{"elsewhere"})
	set("two limits for one", 400, []client.ProjectColumnLimit{{OptionId: "none", Limit: 2}, {OptionId: "none", Limit: 3}}, nil)
	set("a limit of nothing", 400, []client.ProjectColumnLimit{{OptionId: "none", Limit: 0}}, nil)
	g, err := alice.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "views", g, err, 200)
	if b := g.JSON200.Items[0]; len(b.ColumnLimits) != 2 || len(b.HiddenColumns) != 2 {
		t.Fatalf("a refused change changed it: %+v", b)
	}

	// An item in Todo; Todo renamed (its id kept), Done deleted.
	dr, err := alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr("Plan")})
	want(t, "draft", dr, err, 201)
	opts := []client.IssueFieldOptionInput{{Id: &todo.Id, Name: "Ready"}, {Id: &doing.Id, Name: doing.Name}, {Name: "Shipped"}}
	uf, err := alice.UpdateProjectFieldWithResponse(ctx, "acme", 1, status.Id, client.UpdateProjectField{Options: &opts})
	want(t, "rename and delete", uf, err, 200)
	it, err := alice.GetProjectItemWithResponse(ctx, "acme", 1, dr.JSON201.Id)
	want(t, "item", it, err, 200)
	if statusOf(*it.JSON200) != "Ready" {
		t.Fatalf("a rename lost the value: %+v", it.JSON200.Fields)
	}
	g, err = alice.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "views", g, err, 200)
	if b := g.JSON200.Items[0]; len(b.ColumnLimits) != 2 || !slices.Equal(b.HiddenColumns, []string{"none"}) {
		t.Fatalf("Done's hidden column stays: %+v", b)
	}

	// A field changed from a list read before: refused, so no change of
	// another's is undone; with the list read now, done.
	stale := []client.IssueFieldOptionInput{{Id: &todo.Id, Name: "Todo"}, {Id: &doing.Id, Name: doing.Name}}
	sf, err := alice.UpdateProjectFieldWithResponse(ctx, "acme", 1, status.Id, client.UpdateProjectField{Options: &stale, ExpectedVersion: &status.Version})
	want(t, "a stale list", sf, err, 409)
	if !strings.Contains(string(sf.Body), "field_changed") {
		t.Fatalf("409 %s", sf.Body)
	}
	fs, err = alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", fs, err, 200)
	if fresh := fs.JSON200.Items[0]; len(fresh.Options) != 3 || fresh.Options[2].Name != "Shipped" {
		t.Fatalf("a refused change changed it: %+v", fresh.Options)
	} else {
		ok := []client.IssueFieldOptionInput{{Id: &fresh.Options[0].Id, Name: "Ready"}, {Id: &fresh.Options[1].Id, Name: "Doing"}, {Id: &fresh.Options[2].Id, Name: "Shipped"}}
		sf, err = alice.UpdateProjectFieldWithResponse(ctx, "acme", 1, status.Id, client.UpdateProjectField{Options: &ok, ExpectedVersion: &fresh.Version})
		want(t, "a fresh list", sf, err, 200)
	}

	// Columns of another field: nothing of Status's stays, none's neither.
	sz, err := alice.CreateProjectFieldWithResponse(ctx, "acme", 1, client.CreateProjectField{Name: "Size", DataType: client.ProjectFieldSingleSelect,
		Options: &[]client.IssueFieldOptionInput{{Name: "S"}, {Name: "L"}}})
	want(t, "size", sz, err, 201)
	u, err := alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, client.ProjectViewInput{ColumnField: ptr(sz.JSON201.Id.String())})
	want(t, "by size", u, err, 200)
	if len(u.JSON200.ColumnLimits) != 0 || len(u.JSON200.HiddenColumns) != 0 {
		t.Fatalf("limits %+v, hidden %v", u.JSON200.ColumnLimits, u.JSON200.HiddenColumns)
	}
	small := sz.JSON201.Options[0].Id.String()
	set("a size's limit", 200, []client.ProjectColumnLimit{{OptionId: small, Limit: 1}, {OptionId: "none", Limit: 3}}, []string{small})
	df, err := alice.DeleteProjectFieldWithResponse(ctx, "acme", 1, sz.JSON201.Id)
	want(t, "delete size", df, err, 204)
	g, err = alice.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "views", g, err, 200)
	if b := g.JSON200.Items[0]; len(b.ColumnLimits) != 0 || len(b.HiddenColumns) != 0 || (b.ColumnField != nil && *b.ColumnField != "") {
		t.Fatalf("a deleted field's columns stay: %+v", b)
	}

	// Without a column field the board is by Status (named in any case):
	// its none's limit is Status's, and goes with it, not to the field the
	// board falls back to next.
	rn, err := alice.UpdateProjectFieldWithResponse(ctx, "acme", 1, status.Id, client.UpdateProjectField{Name: ptr("status")})
	want(t, "status in lower case", rn, err, 200)
	set("none's limit, by Status", 200, []client.ProjectColumnLimit{{OptionId: "none", Limit: 4}}, []string{"none"})
	area, err := alice.CreateProjectFieldWithResponse(ctx, "acme", 1, client.CreateProjectField{Name: "Area", DataType: client.ProjectFieldSingleSelect,
		Options: &[]client.IssueFieldOptionInput{{Name: "Web"}}})
	want(t, "area", area, err, 201)
	g, err = alice.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "views", g, err, 200)
	if b := g.JSON200.Items[0]; len(b.ColumnLimits) != 1 || len(b.HiddenColumns) != 1 {
		t.Fatalf("Status's none (case aside) lost: %+v", b)
	}
	df, err = alice.DeleteProjectFieldWithResponse(ctx, "acme", 1, status.Id)
	want(t, "delete Status", df, err, 204)
	g, err = alice.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "views", g, err, 200)
	if b := g.JSON200.Items[0]; len(b.ColumnLimits) != 0 || len(b.HiddenColumns) != 0 {
		t.Fatalf("Status's none went to Area: %+v", b)
	}
}
