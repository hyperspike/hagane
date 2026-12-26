package server_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestProjectAutoAddTemplate: an issue opened from a template, in a repo a
// project auto-adds from, gets the template's labels and assignees, and
// goes into the project.
func TestProjectAutoAddTemplate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Intake"})
	want(t, "project", r, err, 201)
	wf, err := alice.UpdateProjectWorkflowWithResponse(ctx, "acme", 1, client.WorkflowAutoAdd,
		client.UpdateProjectWorkflow{Enabled: ptr(true), Repository: ptr("acme/widgets")})
	want(t, "auto_add on", wf, err, 200)
	l, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bug", Color: "d73a4a"})
	want(t, "label", l, err, 201)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "templates", map[string]string{
		".github/ISSUE_TEMPLATE/bug.md": "---\nname: Bug\nlabels: [bug]\nassignees: [bob]\n---\nWhat broke?\n",
	})
	file := "bug.md"
	c, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "It broke", Template: &file})
	want(t, "open from the template", c, err, 201)
	i := c.JSON201
	if len(i.Labels) != 1 || i.Labels[0].Name != "bug" || len(i.Assignees) != 1 || i.Assignees[0].Login != "bob" {
		t.Fatalf("the template's labels %v and assignees %v", i.Labels, i.Assignees)
	}
	ps, err := alice.ListIssueProjectsWithResponse(ctx, "acme", "widgets", i.Number)
	want(t, "its projects", ps, err, 200)
	if len(ps.JSON200.Items) != 1 || ps.JSON200.Items[0].Project.Title != "Intake" {
		t.Fatalf("projects %+v", ps.JSON200.Items)
	}
}

// TestProjectReadsThroughOrgRole: someone who reads a repo through an org
// role (one carrying a repo role), not as its owner, adds its issues and
// sees them listed.
func TestProjectReadsThroughOrgRole(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Work"})
	want(t, "project", r, err, 201)
	c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, "dave", client.SetProjectRole{Role: client.ProjectRoleWrite})
	want(t, "dave writes", c, err, 200)
	i := openIssue(t, alice, "widgets", "private work")
	addIssue(t, dave, 1, "widgets", i.Number, 404)

	role, err := alice.CreateRoleWithResponse(ctx, "acme", client.CreateRole{Level: client.CreateRoleLevelOrg, Name: "reader",
		RepoRole: ptr("read"), Permissions: []string{"org.repos.list", "org.members.read"}})
	want(t, "an org role carrying repo read", role, err, 201)
	m, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: ptr("reader")})
	want(t, "dave reads", m, err, 200)
	it := addIssue(t, dave, 1, "widgets", i.Number, 201)
	if it.Content.Title != "private work" {
		t.Fatalf("added %+v", it.Content)
	}
	got, total := projectItems(t, dave, 1, nil)
	if !slices.Equal(got, []string{"private work"}) || total != 1 {
		t.Fatalf("dave lists %v (%d)", got, total)
	}
}

// TestProjectStatusClosesScopes: Status sets closed closes an issue only
// for a credential that may close it as updateIssue does, and the repo's
// audit log has the close.
func TestProjectStatusClosesScopes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, bobUI := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.ui(fixture.SessionBob)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Work"})
	want(t, "project", r, err, 201)
	wf, err := alice.UpdateProjectWorkflowWithResponse(ctx, "acme", 1, client.WorkflowStatusCloses, client.UpdateProjectWorkflow{Enabled: ptr(true)})
	want(t, "status_closes on", wf, err, 200)
	c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, "bob", client.SetProjectRole{Role: client.ProjectRoleWrite})
	want(t, "bob writes", c, err, 200)
	i := openIssue(t, bob, "widgets", "bob's own")
	it := addIssue(t, bob, 1, "widgets", i.Number, 201)

	tok, err := bobUI.CreateUserTokenWithResponse(ctx, client.CreateUserToken{Name: "board",
		Scopes: &[]string{"projects:write", "issues:read"}})
	want(t, "a token that reads issues and writes projects", tok, err, 201)
	board := h.as(tok.JSON201.Token)
	set, err := board.UpdateProjectItemWithResponse(ctx, "acme", 1, it.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Done"}}})
	want(t, "the token says done", set, err, 200)
	is, err := bob.GetIssueWithResponse(ctx, "acme", "widgets", i.Number, nil)
	want(t, "the issue", is, err, 200)
	if is.JSON200.State != client.Open {
		t.Fatal("a token without repo.issues.create closed the issue")
	}

	set, err = bob.UpdateProjectItemWithResponse(ctx, "acme", 1, it.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Todo"}}})
	want(t, "back to todo", set, err, 200)
	set, err = bob.UpdateProjectItemWithResponse(ctx, "acme", 1, it.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Done"}}})
	want(t, "bob says done", set, err, 200)
	if is, _ = bob.GetIssueWithResponse(ctx, "acme", "widgets", i.Number, nil); is.JSON200.State != client.Closed {
		t.Fatal("bob's own token didn't close it")
	}
	a := h.srv.Audit(t)
	var closed, moved bool
	for _, rec := range a[len(a)-2:] {
		switch rec.Event {
		case "issue.updated":
			closed = rec.Operation == "updateIssue" && rec.Resource == "issue:"+i.Id.String() && rec.Actor == "bob"
		case "project.item.updated":
			moved = true
		}
	}
	if !closed || !moved {
		t.Fatalf("audit %+v", a[len(a)-2:])
	}
}

// TestProjectRelationsInItems: an item's issue shows its parent and
// sub-issues as its reader reads them, and has:parent-issue holds only of
// a parent the reader reads.
func TestProjectRelationsInItems(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Open", Public: ptr(true)})
	want(t, "a public project", r, err, 201)
	parent := openIssue(t, alice, "widgets", "the plan")
	child := openIssue(t, alice, "site", "a step")
	s, err := alice.AddSubIssueWithResponse(ctx, "acme", "widgets", parent.Number, client.AddSubIssue{Repository: ptr("acme/site"), Number: &child.Number})
	want(t, "a sub-issue", s, err, 201)
	pi := addIssue(t, alice, 1, "widgets", parent.Number, 201)
	if pi.Content.SubIssuesSummary == nil || pi.Content.SubIssuesSummary.Total != 1 {
		t.Fatalf("the parent's sub-issues %+v", pi.Content.SubIssuesSummary)
	}
	ci := addIssue(t, alice, 1, "site", child.Number, 201)
	if ci.Content.Parent == nil || ci.Content.Parent.Number != parent.Number {
		t.Fatalf("the child's parent %+v", ci.Content.Parent)
	}

	// Dave reads site, not widgets: the step has no parent he can see.
	for _, c := range []struct {
		who  *client.ClientWithResponses
		q    string
		want []string
	}{
		{alice, "has:parent-issue", []string{"a step"}},
		{alice, "no:parent-issue", []string{"the plan"}},
		{dave, "has:parent-issue", nil},
		{dave, "no:parent-issue", []string{"a step"}},
	} {
		got, _ := projectItems(t, c.who, 1, &client.ListProjectItemsParams{Q: ptr(c.q)})
		if !slices.Equal(got, c.want) {
			t.Errorf("%q finds %v, want %v", c.q, got, c.want)
		}
	}
	l, err := dave.ListProjectItemsWithResponse(ctx, "acme", 1, nil)
	want(t, "dave lists", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Content.Parent != nil {
		t.Fatalf("a parent dave can't read is shown: %+v", l.JSON200.Items)
	}
}

// TestProjectCountsAndQuotes: counts_by counts the matching items by a
// select's option, and a quoted option name may have a comma.
func TestProjectCountsAndQuotes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Board"})
	want(t, "project", r, err, 201)
	f, err := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", f, err, 200)
	st := f.JSON200.Items[0]
	opts := []client.IssueFieldOptionInput{}
	for _, o := range st.Options {
		opts = append(opts, client.IssueFieldOptionInput{Id: &o.Id, Name: o.Name})
	}
	opts = append(opts, client.IssueFieldOptionInput{Name: "Blocked, waiting"})
	u, err := alice.UpdateProjectFieldWithResponse(ctx, "acme", 1, st.Id, client.UpdateProjectField{Options: &opts})
	want(t, "an option with a comma", u, err, 200)
	for n, status := range []string{"Todo", "Todo", "Blocked, waiting", ""} {
		d, err := alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr("d" + strconv.Itoa(n))})
		want(t, "a draft", d, err, 201)
		v := []client.SetProjectItemValue{{Field: "Status", Value: status}}
		if status == "" {
			v[0].Value = nil
		}
		set, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, d.JSON201.Id, client.UpdateProjectItem{Fields: &v})
		want(t, "its status", set, err, 200)
	}
	l, err := alice.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{CountsBy: ptr("Status"), Limit: ptr(client.LimitParam(1))})
	want(t, "counts", l, err, 200)
	got := map[string]int{}
	for _, c := range *l.JSON200.Counts {
		name := ""
		if c.Name != nil {
			name = *c.Name
		}
		got[name] = c.Count
	}
	if got["Todo"] != 2 || got["Blocked, waiting"] != 1 || got[""] != 1 || got["Done"] != 0 || len(l.JSON200.Items) != 1 {
		t.Fatalf("counts %v", got)
	}
	l, err = alice.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{CountsBy: ptr("Title")})
	want(t, "counts by a column that isn't a select", l, err, 400)
	names, _ := projectItems(t, alice, 1, &client.ListProjectItemsParams{Q: ptr(`status:"Blocked, waiting"`)})
	if !slices.Equal(names, []string{"d2"}) {
		t.Fatalf("quoted: %v", names)
	}
	names, _ = projectItems(t, alice, 1, &client.ListProjectItemsParams{Q: ptr(`status:Todo,"Blocked, waiting"`)})
	if len(names) != 3 {
		t.Fatalf("two values, one quoted: %v", names)
	}
}

// TestProjectRanks: a few hundred moves into one place keep the order, the
// ranks spaced out again when they run out of room.
func TestProjectRanks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Order"})
	want(t, "project", r, err, 201)
	ids := map[string]client.ProjectItem{}
	for _, n := range []string{"a", "b", "c", "z"} {
		d, err := alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr(n)})
		want(t, "a draft", d, err, 201)
		ids[n] = *d.JSON201
	}
	a := ids["a"].Id
	for n := 0; n < 300; n++ {
		mover := []string{"b", "c"}[n%2]
		mv, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, ids[mover].Id, client.UpdateProjectItem{Move: &client.ProjectItemMove{After: &a}})
		want(t, "move "+mover, mv, err, 200)
		if n%50 == 49 {
			got, _ := projectItems(t, alice, 1, nil)
			other := map[string]string{"b": "c", "c": "b"}[mover]
			if !slices.Equal(got, []string{"a", mover, other, "z"}) {
				t.Fatalf("after %d moves: %v", n+1, got)
			}
		}
	}
}

// TestProjectFull: a project of 50,000 items takes no more; auto_add
// passes over it and says so to its admins; and a page of a big project
// is quick.
func TestProjectFull(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Big"})
	want(t, "project", r, err, 201)
	wf, err := alice.UpdateProjectWorkflowWithResponse(ctx, "acme", 1, client.WorkflowAutoAdd,
		client.UpdateProjectWorkflow{Enabled: ptr(true), Repository: ptr("acme/site")})
	want(t, "auto_add on", wf, err, 200)
	for n := 0; n < 20; n++ {
		i := openIssue(t, alice, "site", "issue "+strconv.Itoa(n))
		_ = i
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO project_items (project_id, draft_title, rank, created_at, updated_at)
		SELECT $1, 'draft ' || n, n, $2, $2 FROM generate_series(1, 49980) n`, r.JSON201.Id, fixture.Now); err != nil {
		t.Fatal(err)
	}

	// A filtered, counted page, as a reader with no role of his own on it.
	start := time.Now()
	l, err := dave.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{Q: ptr("is:issue status:Todo"),
		Count: ptr(true), CountsBy: ptr("Status")})
	took := time.Since(start)
	want(t, "a page of a big project", l, err, 200)
	if *l.JSON200.TotalCount != 20 || len(l.JSON200.Items) != 20 {
		t.Fatalf("total %d, %d items", *l.JSON200.TotalCount, len(l.JSON200.Items))
	}
	start = time.Now()
	l, err = dave.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{Count: ptr(true)})
	tookAll := time.Since(start)
	want(t, "the first page of all", l, err, 200)
	t.Logf("50,000 items: filtered and counted %v, the first page of all, counted %v", took, tookAll)
	if *l.JSON200.TotalCount != 50000 {
		t.Fatalf("total %d", *l.JSON200.TotalCount)
	}

	d, err := alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr("one more")})
	want(t, "the 50,001st", d, err, 409)
	if strings.Contains(string(d.Body), "5000") {
		t.Fatalf("the refusal says how many: %s", d.Body)
	}
	openIssue(t, alice, "site", "passed over")
	skipped := func(c *client.ClientWithResponses) int {
		t.Helper()
		w, err := c.ListProjectWorkflowsWithResponse(ctx, "acme", 1)
		want(t, "workflows", w, err, 200)
		for _, x := range w.JSON200.Items {
			if x.Kind == client.WorkflowAutoAdd {
				if x.Skipped == nil {
					return 0
				}
				return *x.Skipped
			}
		}
		return -1
	}
	if n := skipped(alice); n != 1 {
		t.Fatalf("auto_add skipped %d, to its admin", n)
	}
	if n := skipped(dave); n != 0 {
		t.Fatalf("auto_add skipped %d, to a reader", n)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `DELETE FROM project_items WHERE project_id = $1 AND draft_title = 'draft 1'`, r.JSON201.Id); err != nil {
		t.Fatal(err)
	}
	d, err = alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr("room again")})
	want(t, "one taken away makes room", d, err, 201)
}
