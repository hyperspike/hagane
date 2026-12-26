package server_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// projectItems is the titles a reader lists, in order, and how many it is
// told there are.
func projectItems(t *testing.T, c *client.ClientWithResponses, n int64, p *client.ListProjectItemsParams) ([]string, int) {
	t.Helper()
	if p == nil {
		p = &client.ListProjectItemsParams{}
	}
	p.Count = ptr(true)
	r, err := c.ListProjectItemsWithResponse(ctx, "acme", n, p)
	want(t, "list items", r, err, 200)
	if r.JSON200.TotalCount == nil {
		t.Fatal("list items: no total_count with count")
	}
	var out []string
	for _, it := range r.JSON200.Items {
		if it.ContentType == client.ItemDraftIssue {
			out = append(out, it.Draft.Title)
		} else {
			out = append(out, it.Content.Title)
		}
	}
	return out, *r.JSON200.TotalCount
}

func statusOf(it client.ProjectItem) string {
	for _, f := range it.Fields {
		if f.Name == "Status" {
			s, _ := f.Value.(string)
			return s
		}
	}
	return ""
}

func openIssue(t *testing.T, c *client.ClientWithResponses, repo, title string) client.Issue {
	t.Helper()
	r, err := c.CreateIssueWithResponse(ctx, "acme", repo, client.CreateIssue{Title: title})
	want(t, "open "+title, r, err, 201)
	return *r.JSON201
}

func addIssue(t *testing.T, c *client.ClientWithResponses, n int64, repo string, number int64, status int) *client.ProjectItem {
	t.Helper()
	r, err := c.AddProjectItemWithResponse(ctx, "acme", n, client.AddProjectItem{Repository: ptr("acme/" + repo), Number: &number})
	want(t, "add "+repo+"#"+strconv.FormatInt(number, 10), r, err, status)
	return r.JSON201
}

// TestProjects: who reads and changes an org's project, its defaults, and
// a user's own.
func TestProjects(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol, anon := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol), h.as("")

	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Roadmap"})
	want(t, "alice makes one", r, err, 201)
	p := *r.JSON201
	if p.Number != 1 || p.Public || p.BaseRole != client.ProjectBaseRead || p.Owner.Login != "acme" || p.Owner.Kind != client.ProjectOwnerOrg ||
		!slices.Contains(p.ViewerPermissions, "project.admin") {
		t.Fatalf("project %+v", p)
	}
	if a := h.srv.Last(t); a.Event != "project.created" || a.Resource != "project:"+p.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	fs, err := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", fs, err, 200)
	if len(fs.JSON200.Items) != 1 || fs.JSON200.Items[0].Name != "Status" || len(fs.JSON200.Items[0].Options) != 3 ||
		fs.JSON200.Items[0].Options[1].Name != "In progress" {
		t.Fatalf("fields %+v", fs.JSON200.Items)
	}
	vs, err := dave.ListProjectViewsWithResponse(ctx, "acme", 1)
	want(t, "dave (a member) reads its views", vs, err, 200)
	if len(vs.JSON200.Items) != 2 || vs.JSON200.Items[0].Layout != client.ViewBoard || vs.JSON200.Items[1].Layout != client.ViewTable {
		t.Fatalf("views %+v", vs.JSON200.Items)
	}
	ws, err := dave.ListProjectWorkflowsWithResponse(ctx, "acme", 1)
	want(t, "workflows", ws, err, 200)
	on := map[string]bool{}
	for _, w := range ws.JSON200.Items {
		on[string(w.Kind)] = w.Enabled
	}
	if len(on) != 7 || !on["item_added"] || !on["item_closed"] || !on["pull_merged"] || !on["item_reopened"] || on["status_closes"] || on["auto_add"] {
		t.Fatalf("workflows %v", on)
	}

	// A member reads it; writing needs a role.
	g, err := bob.GetProjectWithResponse(ctx, "acme", 1)
	want(t, "bob reads", g, err, 200)
	if !slices.Equal(g.JSON200.ViewerPermissions, []string{"project.read"}) {
		t.Fatalf("bob's %v", g.JSON200.ViewerPermissions)
	}
	d, err := bob.CreateProjectViewWithResponse(ctx, "acme", 1, client.ProjectViewInput{Name: ptr("Board")})
	want(t, "bob writes", d, err, 403)
	for what, c := range map[string]*client.ClientWithResponses{"carol (another enterprise)": carol, "anonymous": anon} {
		g, err := c.GetProjectWithResponse(ctx, "acme", 1)
		want(t, what, g, err, 404)
	}
	u, err := alice.UpdateProjectWithResponse(ctx, "acme", 1, client.UpdateProject{BaseRole: ptr(client.ProjectBaseNone)})
	want(t, "no base role", u, err, 200)
	g, err = dave.GetProjectWithResponse(ctx, "acme", 1)
	want(t, "dave now", g, err, 404)
	l, err := dave.ListOrgProjectsWithResponse(ctx, "acme", nil)
	want(t, "dave lists", l, err, 200)
	if len(l.JSON200.Items) != 0 {
		t.Fatalf("dave lists %+v", l.JSON200.Items)
	}
	c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, "dave", client.SetProjectRole{Role: client.ProjectRoleWrite})
	want(t, "dave writes", c, err, 200)
	d, err = dave.CreateProjectViewWithResponse(ctx, "acme", 1, client.ProjectViewInput{Name: ptr("Board"), Layout: ptr(client.ViewBoard),
		ColumnField: ptr("Status")})
	want(t, "dave makes a board", d, err, 400) // a column field is the field's id
	d, err = dave.CreateProjectViewWithResponse(ctx, "acme", 1, client.ProjectViewInput{Name: ptr("Board"), Layout: ptr(client.ViewBoard),
		ColumnField: ptr(fs.JSON200.Items[0].Id.String()), Filter: ptr("is:open -label:wontfix")})
	want(t, "dave makes a board", d, err, 201)
	if d.JSON201.Number != 3 {
		t.Fatalf("view %+v", d.JSON201)
	}
	c, err = alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, "carol", client.SetProjectRole{Role: client.ProjectRoleRead})
	want(t, "carol is of another enterprise", c, err, 404)
	pu, err := dave.UpdateProjectWithResponse(ctx, "acme", 1, client.UpdateProject{Public: ptr(true)})
	want(t, "dave writes, and isn't an admin", pu, err, 403)
	pu, err = alice.UpdateProjectWithResponse(ctx, "acme", 1, client.UpdateProject{Public: ptr(true), Title: ptr("Plans")})
	want(t, "public", pu, err, 200)
	g, err = anon.GetProjectWithResponse(ctx, "acme", 1)
	want(t, "anyone reads a public one", g, err, 200)
	if g.JSON200.Title != "Plans" || len(g.JSON200.ViewerPermissions) != 1 {
		t.Fatalf("anonymous %+v", g.JSON200)
	}

	// A user's own: theirs alone to change.
	ur, err := bob.CreateUserProjectWithResponse(ctx, client.CreateProject{Title: "Mine"})
	want(t, "bob makes his own", ur, err, 201)
	if ur.JSON201.Owner.Login != "bob" || ur.JSON201.Owner.Kind != client.ProjectOwnerUser || ur.JSON201.Number != 1 {
		t.Fatalf("bob's %+v", ur.JSON201)
	}
	ul, err := bob.ListUserProjectsWithResponse(ctx, "bob", nil)
	want(t, "bob lists his", ul, err, 200)
	al, err := alice.ListUserProjectsWithResponse(ctx, "bob", nil)
	want(t, "alice lists bob's", al, err, 200)
	if len(ul.JSON200.Items) != 1 || len(al.JSON200.Items) != 0 {
		t.Fatalf("bob lists %d, alice %d", len(ul.JSON200.Items), len(al.JSON200.Items))
	}
	ag, err := h.as(fixture.TokenAgentBob).CreateUserProjectWithResponse(ctx, client.CreateProject{Title: "Agent's"})
	want(t, "an agent makes none", ag, err, 403)

	// Deleting: an admin's.
	del, err := dave.DeleteProjectWithResponse(ctx, "acme", 1)
	want(t, "dave deletes", del, err, 403)
	del, err = alice.DeleteProjectWithResponse(ctx, "acme", 1)
	want(t, "alice deletes", del, err, 204)
	g, err = alice.GetProjectWithResponse(ctx, "acme", 1)
	want(t, "gone", g, err, 404)
	r, err = alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Again"})
	want(t, "another", r, err, 201)
	if r.JSON201.Number != 2 {
		t.Fatalf("numbers aren't used again: %d", r.JSON201.Number)
	}
}

// TestProjectItems: items from repos of every visibility, each reader
// seeing only those whose issues they read; values, filters, views,
// order, drafts, and the workflows.
func TestProjectItems(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Work"})
	want(t, "project", r, err, 201)
	c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, "bob", client.SetProjectRole{Role: client.ProjectRoleWrite})
	want(t, "bob writes", c, err, 200)

	secret := openIssue(t, bob, "widgets", "Private widget bug")
	open := openIssue(t, dave, "site", "Public site bug")
	wi := addIssue(t, bob, 1, "widgets", secret.Number, 201)
	if statusOf(*wi) != "Todo" || wi.ContentType != client.ItemIssue || wi.Content.Repository.Name != "widgets" {
		t.Fatalf("item_added: %+v", wi)
	}
	si := addIssue(t, bob, 1, "site", open.Number, 201)
	again := addIssue(t, alice, 1, "site", open.Number, 200)
	_ = again
	dr, err := bob.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr("Write the plan"),
		Fields: &[]client.SetProjectItemValue{{Field: "status", Value: "In progress"}}})
	want(t, "a draft", dr, err, 201)
	if statusOf(*dr.JSON201) != "In progress" {
		t.Fatalf("draft %+v", dr.JSON201)
	}
	nope := addIssue(t, dave, 1, "widgets", secret.Number, 403)
	_ = nope

	// Dave reads the project (base read) but not widgets.
	got, total := projectItems(t, dave, 1, nil)
	if total != 2 || !slices.Equal(got, []string{"Public site bug", "Write the plan"}) {
		t.Fatalf("dave lists %v (%d)", got, total)
	}
	got, total = projectItems(t, alice, 1, nil)
	if total != 3 {
		t.Fatalf("alice lists %v (%d)", got, total)
	}
	gi, err := dave.GetProjectItemWithResponse(ctx, "acme", 1, wi.Id)
	want(t, "dave gets the widgets item", gi, err, 404)
	ui, err := dave.UpdateProjectItemWithResponse(ctx, "acme", 1, wi.Id, client.UpdateProjectItem{Archived: ptr(true)})
	want(t, "dave, a reader, archives it", ui, err, 403)
	mv, err := bob.UpdateProjectItemWithResponse(ctx, "acme", 1, si.Id, client.UpdateProjectItem{Move: &client.ProjectItemMove{}})
	want(t, "bob moves the site item first", mv, err, 200)
	got, _ = projectItems(t, alice, 1, nil)
	if got[0] != "Public site bug" {
		t.Fatalf("order %v", got)
	}
	mv, err = dave.UpdateProjectItemWithResponse(ctx, "acme", 1, dr.JSON201.Id, client.UpdateProjectItem{Move: &client.ProjectItemMove{After: &wi.Id}})
	want(t, "dave, a reader, moves nothing", mv, err, 403)

	// Filters, and a field of the project's own.
	f, err := bob.CreateProjectFieldWithResponse(ctx, "acme", 1, client.CreateProjectField{Name: "Points", DataType: client.ProjectFieldNumber})
	want(t, "a number field", f, err, 201)
	it, err := alice.CreateProjectFieldWithResponse(ctx, "acme", 1, client.CreateProjectField{Name: "Sprint", DataType: client.ProjectFieldIteration,
		Configuration: &client.ProjectIterationConfigInput{Duration: ptr(7), StartDate: ptr(isoDate(fixture.Now.AddDate(0, 0, -3)))}})
	want(t, "an iteration field", it, err, 201)
	if n := len(it.JSON201.Configuration.Iterations); n != 3 {
		t.Fatalf("iterations %+v", it.JSON201.Configuration)
	}
	tf, err := alice.CreateProjectFieldWithResponse(ctx, "acme", 1, client.CreateProjectField{Name: "Title", DataType: client.ProjectFieldText})
	want(t, "an issue's own column's name", tf, err, 409)
	set, err := bob.UpdateProjectItemWithResponse(ctx, "acme", 1, wi.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{
		{Field: "Points", Value: 5}, {Field: "Sprint", Value: "@current"}}})
	if set != nil && set.StatusCode() != 200 {
		t.Logf("%s", set.Body)
	}
	want(t, "bob sets points", set, err, 200)
	set, err = bob.UpdateProjectItemWithResponse(ctx, "acme", 1, si.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{
		{Field: "Points", Value: 2}}})
	want(t, "and more", set, err, 200)
	for q, wants := range map[string][2][]string{
		"Points:>3":                 {{"Private widget bug"}, {}},
		"points:1..3":               {{"Public site bug"}, {"Public site bug"}},
		"status:Todo":               {{"Public site bug", "Private widget bug"}, {"Public site bug"}},
		"-status:Todo":              {{"Write the plan"}, {"Write the plan"}},
		"is:draft":                  {{"Write the plan"}, {"Write the plan"}},
		"is:issue is:open":          {{"Public site bug", "Private widget bug"}, {"Public site bug"}},
		"sprint:@current":           {{"Private widget bug"}, {}},
		"no:points":                 {{"Write the plan"}, {"Write the plan"}},
		"repo:acme/widgets":         {{"Private widget bug"}, {}},
		"author:dave":               {{"Public site bug"}, {"Public site bug"}},
		"bug":                       {{"Public site bug", "Private widget bug"}, {"Public site bug"}},
		`status:"In progress",Done`: {{"Write the plan"}, {"Write the plan"}},
		"updated:>=@today-1w":       {{"Public site bug", "Private widget bug", "Write the plan"}, {"Public site bug", "Write the plan"}},
	} {
		for n, c := range []*client.ClientWithResponses{alice, dave} {
			got, total := projectItems(t, c, 1, &client.ListProjectItemsParams{Q: ptr(q)})
			if !slices.Equal(got, wants[n]) && !(len(got) == 0 && len(wants[n]) == 0) || total != len(wants[n]) {
				t.Errorf("%q as %s: %v (%d), want %v", q, []string{"alice", "dave"}[n], got, total, wants[n])
			}
		}
	}
	bad, err := dave.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{Q: ptr("status:Nope")})
	want(t, "an option the field hasn't", bad, err, 400)
	bad, err = dave.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{Q: ptr("color:red")})
	want(t, "a field the project hasn't", bad, err, 400)
	sv, err := alice.CreateProjectViewWithResponse(ctx, "acme", 1, client.ProjectViewInput{Filter: ptr("is:issue"), SortBy: ptr(f.JSON201.Id.String()),
		SortDirection: ptr(client.ProjectViewInputSortDirection("desc"))})
	want(t, "a sorted view", sv, err, 201)
	got, _ = projectItems(t, alice, 1, &client.ListProjectItemsParams{View: ptr(sv.JSON201.Number)})
	if !slices.Equal(got, []string{"Private widget bug", "Public site bug"}) {
		t.Fatalf("by points: %v", got)
	}

	// Workflows: closing sets Done, reopening In progress.
	cl, err := dave.UpdateIssueWithResponse(ctx, "acme", "site", open.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "dave closes his", cl, err, 200)
	gi, err = dave.GetProjectItemWithResponse(ctx, "acme", 1, si.Id)
	want(t, "the item", gi, err, 200)
	if statusOf(*gi.JSON200) != "Done" {
		t.Fatalf("item_closed: %q", statusOf(*gi.JSON200))
	}
	cl, err = dave.UpdateIssueWithResponse(ctx, "acme", "site", open.Number, client.UpdateIssue{State: ptr(client.Open)})
	want(t, "and reopens it", cl, err, 200)
	gi, _ = dave.GetProjectItemWithResponse(ctx, "acme", 1, si.Id)
	if statusOf(*gi.JSON200) != "In progress" {
		t.Fatalf("item_reopened: %q", statusOf(*gi.JSON200))
	}
	tl, err := dave.ListIssueTimelineWithResponse(ctx, "acme", "site", open.Number, nil)
	want(t, "timeline", tl, err, 200)
	kinds := []string{}
	for _, e := range tl.JSON200.Items {
		kinds = append(kinds, string(e.Kind))
	}
	if !slices.Contains(kinds, "added_to_project") || !slices.Contains(kinds, "project_status_changed") {
		t.Fatalf("timeline %v", kinds)
	}

	// Status sets closed, for who may close: dave his own; bob not dave's.
	wf, err := alice.UpdateProjectWorkflowWithResponse(ctx, "acme", 1, client.WorkflowStatusCloses, client.UpdateProjectWorkflow{Enabled: ptr(true)})
	want(t, "status_closes on", wf, err, 200)
	if !wf.JSON200.Enabled || !slices.Equal(wf.JSON200.Values, []string{"Done"}) {
		t.Fatalf("workflow %+v", wf.JSON200)
	}
	c, err = alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, "dave", client.SetProjectRole{Role: client.ProjectRoleWrite})
	want(t, "dave writes", c, err, 200)
	set, err = bob.UpdateProjectItemWithResponse(ctx, "acme", 1, si.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Done"}}})
	want(t, "bob says done", set, err, 200)
	is, err := dave.GetIssueWithResponse(ctx, "acme", "site", open.Number, nil)
	want(t, "the issue", is, err, 200)
	if is.JSON200.State != client.Open {
		t.Fatal("bob, who doesn't triage site, closed dave's issue")
	}
	mv, err = dave.UpdateProjectItemWithResponse(ctx, "acme", 1, si.Id, client.UpdateProjectItem{Move: &client.ProjectItemMove{After: &wi.Id}})
	want(t, "after an item dave can't read is after none", mv, err, 400)
	ui, err = dave.UpdateProjectItemWithResponse(ctx, "acme", 1, wi.Id, client.UpdateProjectItem{Archived: ptr(true)})
	want(t, "dave, a writer, archives one he can't read", ui, err, 404)
	dl0, err := dave.DeleteProjectItemWithResponse(ctx, "acme", 1, wi.Id)
	want(t, "or removes it", dl0, err, 404)
	set, err = dave.UpdateProjectItemWithResponse(ctx, "acme", 1, si.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Todo"}}})
	want(t, "dave back to todo", set, err, 200)
	set, err = dave.UpdateProjectItemWithResponse(ctx, "acme", 1, si.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Done"}}})
	want(t, "dave says done", set, err, 200)
	is, _ = dave.GetIssueWithResponse(ctx, "acme", "site", open.Number, nil)
	if is.JSON200.State != client.Closed {
		t.Fatal("status_closes didn't close dave's issue")
	}
	if statusOf(*set.JSON200) != "Done" {
		t.Fatalf("status after %q", statusOf(*set.JSON200))
	}

	// A draft becomes an issue, where its converter may open one.
	cv, err := dave.ConvertProjectItemWithResponse(ctx, "acme", 1, dr.JSON201.Id, client.ConvertProjectItem{Repository: "acme/widgets"})
	want(t, "dave can't see widgets", cv, err, 404)
	cv, err = bob.ConvertProjectItemWithResponse(ctx, "acme", 1, dr.JSON201.Id, client.ConvertProjectItem{Repository: "acme/widgets"})
	want(t, "bob converts", cv, err, 200)
	if cv.JSON200.ContentType != client.ItemIssue || cv.JSON200.Content.Title != "Write the plan" || statusOf(*cv.JSON200) != "In progress" {
		t.Fatalf("converted %+v", cv.JSON200)
	}
	got, total = projectItems(t, dave, 1, nil)
	if total != 1 {
		t.Fatalf("dave lists %v (%d) once the draft is a widgets issue", got, total)
	}

	// The issue's projects, and search.
	ip, err := alice.ListIssueProjectsWithResponse(ctx, "acme", "widgets", secret.Number)
	want(t, "the issue's projects", ip, err, 200)
	if len(ip.JSON200.Items) != 1 || val(ip.JSON200.Items[0].Status) != "Todo" {
		t.Fatalf("issue projects %+v", ip.JSON200.Items)
	}
	for who, c := range map[string]*client.ClientWithResponses{"alice": alice, "dave": dave} {
		s, err := c.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: "project:acme/1"})
		want(t, who+" searches", s, err, 200)
		if n := map[string]int{"alice": 3, "dave": 1}[who]; s.JSON200.TotalCount != n {
			t.Errorf("%s finds %d in the project, want %d", who, s.JSON200.TotalCount, n)
		}
	}
	s, err := dave.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: "project:acme/9"})
	want(t, "no such project", s, err, 200)
	if s.JSON200.TotalCount != 0 {
		t.Fatal("a project that isn't has items")
	}

	// A deleted issue drops out.
	dl, err := alice.DeleteIssueWithResponse(ctx, "acme", "widgets", secret.Number)
	want(t, "alice deletes the widget bug", dl, err, 204)
	got, total = projectItems(t, alice, 1, nil)
	if total != 2 || slices.Contains(got, "Private widget bug") {
		t.Fatalf("after deleting: %v (%d)", got, total)
	}
}

func isoDate(t time.Time) openapi_types.Date { return openapi_types.Date{Time: t} }

// TestProjectAgent: an agent reads a view's items and moves them, as its
// human may.
func TestProjectAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	_, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Queue"})
	if err != nil {
		t.Fatal(err)
	}
	fs, _ := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	st := fs.JSON200.Items[0]
	opts := []client.IssueFieldOptionInput{}
	for _, o := range st.Options {
		opts = append(opts, client.IssueFieldOptionInput{Id: &o.Id, Name: o.Name})
	}
	opts = append(opts[:1], append([]client.IssueFieldOptionInput{{Name: "Ready"}}, opts[1:]...)...)
	u, err := alice.UpdateProjectFieldWithResponse(ctx, "acme", 1, st.Id, client.UpdateProjectField{Options: &opts})
	want(t, "Ready", u, err, 200)
	v, err := alice.CreateProjectViewWithResponse(ctx, "acme", 1, client.ProjectViewInput{Name: ptr("Ready"), Filter: ptr("status:Ready")})
	want(t, "a view", v, err, 201)
	for _, title := range []string{"one", "two"} {
		i := openIssue(t, bob, "widgets", title)
		it := addIssue(t, alice, 1, "widgets", i.Number, 201)
		up, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, it.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Ready"}}})
		want(t, "ready", up, err, 200)
	}
	l, err := agent.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{View: ptr(v.JSON201.Number)})
	want(t, "the agent lists the view", l, err, 200)
	if len(l.JSON200.Items) != 2 || l.JSON200.TotalCount != nil {
		t.Fatalf("agent lists %d (total %v, not asked for)", len(l.JSON200.Items), l.JSON200.TotalCount)
	}
	take := l.JSON200.Items[0].Id
	up, err := agent.UpdateProjectItemWithResponse(ctx, "acme", 1, take, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "In progress"}}})
	want(t, "the agent takes one, a reader only", up, err, 403)
	for _, who := range []string{"bob", "agent-bob"} {
		c, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, who, client.SetProjectRole{Role: client.ProjectRoleWrite})
		want(t, who+" writes", c, err, 200)
	}
	up, err = agent.UpdateProjectItemWithResponse(ctx, "acme", 1, take, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "In progress"}}})
	want(t, "the agent takes one", up, err, 200)
	l, _ = agent.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{View: ptr(v.JSON201.Number)})
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("ready now %d", len(l.JSON200.Items))
	}
	if a := h.srv.Last(t); a.Event != "project.item.updated" || a.Actor != "agent-bob" || a.OnBehalfOf != "bob" {
		t.Fatalf("audit %+v", a)
	}
	del, err := agent.DeleteProjectItemWithResponse(ctx, "acme", 1, take)
	want(t, "an agent removes none", del, err, 403)
}

// TestProjectConfidential: a confidential issue in a public project is
// seen in it only by those who see the issue; its events and timeline
// entries likewise.
func TestProjectConfidential(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenCarol)
	_, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Triage", Public: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	r, err := carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "A hole: " + secretWord, Confidential: ptr(true)})
	want(t, "carol reports", r, err, 201)
	n := r.JSON201.Number
	it := addIssue(t, alice, 1, "site", n, 201)
	up, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, it.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "In progress"}}})
	want(t, "in progress", up, err, 200)
	for who, token := range map[string]string{"dave": fixture.TokenDave, "anonymous": "", "bob, whose app has repo:read": fixture.TokenBobReadOnly} {
		if got := h.sweep(token, n); len(got) != 0 {
			t.Errorf("%s reads it from %v", who, got)
		}
		if token == fixture.TokenBobReadOnly {
			continue // repo:read has no projects:read
		}
		_, total := projectItems(t, h.as(token), 1, nil)
		if total != 0 {
			t.Errorf("%s counts %d items", who, total)
		}
	}
	got := h.sweep(fixture.TokenAlice, n)
	for _, op := range []string{"listProjectItems", "getIssue"} {
		if !slices.Contains(got, op) {
			t.Errorf("alice doesn't read it from %s, only %v", op, got)
		}
	}
	// The events say nothing of it to those who can't read it.
	var leaked int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE project_id IS NOT NULL AND payload::text LIKE '%' || $1 || '%'`,
		secretWord).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Errorf("%d project events have the title", leaked)
	}
	var perms []string
	rows, err := h.srv.DB.Super.Query(ctx, `SELECT perm FROM events WHERE type LIKE 'project_item.%'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		_ = rows.Scan(&p)
		perms = append(perms, p)
	}
	rows.Close()
	if len(perms) == 0 || slices.ContainsFunc(perms, func(p string) bool { return p != "repo.issues.confidential.read" }) {
		t.Errorf("the item's events are read with %v", perms)
	}
}

// TestProjectWebhooks: GitHub's projects_v2 and projects_v2_item, to an
// org's hooks whose creators read the project, and the item's issue.
func TestProjectWebhooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	rcv := newReceiver(t)
	now := fixture.Now
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return now }})
	oh, err := alice.CreateOrgWebhookWithResponse(ctx, "acme", client.CreateWebhook{Url: rcv.URL + "/github",
		Events: []string{"project.*", "project_item.*"}, Format: ptr(client.WebhookGitHub)})
	want(t, "an org hook", oh, err, 201)
	gh, err := alice.CreateOrgWebhookWithResponse(ctx, "acme", client.CreateWebhook{Url: rcv.URL + "/gitea",
		Events: []string{"project.*", "project_item.*"}, Format: ptr(client.WebhookGitea)})
	want(t, "a gitea hook", gh, err, 201)
	_, err = alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Hooks"})
	if err != nil {
		t.Fatal(err)
	}
	i := openIssue(t, bob, "widgets", "Hooked")
	it := addIssue(t, alice, 1, "widgets", i.Number, 201)
	up, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, it.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Done"}}})
	want(t, "done", up, err, 200)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got := rcv.take("/github")
	var events []string
	for _, g := range got {
		var b map[string]any
		_ = json.Unmarshal(g.body, &b)
		events = append(events, g.header.Get("X-GitHub-Event")+"."+b["action"].(string))
		if g.header.Get("X-GitHub-Event") == "projects_v2_item" {
			item := b["projects_v2_item"].(map[string]any)
			if !strings.HasPrefix(item["content_node_id"].(string), "I_") || item["content_type"] != "Issue" {
				t.Errorf("item %v", item)
			}
		}
	}
	slices.Sort(events)
	if !slices.Equal(events, []string{"projects_v2.created", "projects_v2_item.created", "projects_v2_item.edited"}) {
		t.Fatalf("github got %v", events)
	}
	if g := rcv.take("/gitea"); len(g) != 0 {
		t.Fatalf("gitea has no projects, and got %d", len(g))
	}
}
