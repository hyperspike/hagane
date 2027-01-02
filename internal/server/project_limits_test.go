package server_test

import (
	"strings"
	"sync"
	"testing"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// hardLimitProject is acme's project 1, its board's In progress column
// limited to limit, hard, and Todo to 1, soft.
func hardLimitProject(t *testing.T, alice *client.ClientWithResponses, limit int) (client.ProjectField, client.IssueFieldOption, client.IssueFieldOption, client.IssueFieldOption) {
	t.Helper()
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Work"})
	want(t, "project", r, err, 201)
	fs, err := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", fs, err, 200)
	status := fs.JSON200.Items[0]
	todo, doing, done := status.Options[0], status.Options[1], status.Options[2]
	lims := []client.ProjectColumnLimit{{OptionId: doing.Id.String(), Limit: limit, Hard: ptr(true)}, {OptionId: todo.Id.String(), Limit: 1}}
	u, err := alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, client.ProjectViewInput{ColumnLimits: &lims})
	want(t, "limits", u, err, 200)
	for _, l := range u.JSON200.ColumnLimits {
		if (l.Hard != nil && *l.Hard) != (l.OptionId == doing.Id.String()) {
			t.Fatalf("limits %+v", u.JSON200.ColumnLimits)
		}
	}
	return status, todo, doing, done
}

func draft(t *testing.T, c *client.ClientWithResponses, title string, status int, sets ...client.SetProjectItemValue) *client.ProjectItem {
	t.Helper()
	in := client.AddProjectItem{Title: ptr(title)}
	if len(sets) > 0 {
		in.Fields = &sets
	}
	r, err := c.AddProjectItemWithResponse(ctx, "acme", 1, in)
	want(t, "add "+title, r, err, status)
	if status == 409 && !strings.Contains(string(r.Body), "column_full") {
		t.Fatalf("add %s: %s", title, r.Body)
	}
	return r.JSON201
}

func setStatus(t *testing.T, c *client.ClientWithResponses, id openapi_types.UUID, to string, status int) {
	t.Helper()
	r, err := c.UpdateProjectItemWithResponse(ctx, "acme", 1, id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: to}}})
	want(t, "to "+to, r, err, status)
	if status == 409 && (!strings.Contains(string(r.Body), "column_full") || !strings.Contains(string(r.Body), "The column "+to+" is full")) {
		t.Fatalf("to %s: %s", to, r.Body)
	}
}

// TestProjectHardLimits: a hard limit refuses an item coming into a full
// column, whether moved, added or restored there, and never one moving
// within it or out; a soft limit refuses nothing; a limit below the count
// only stops more; every item counts, even one the writer can't read;
// the item_closed workflow isn't refused.
func TestProjectHardLimits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	_, _, doing, _ := hardLimitProject(t, alice, 2)

	// Three drafts in Todo (item_added), over its soft limit of 1.
	a, b, c := draft(t, alice, "a", 201), draft(t, alice, "b", 201), draft(t, alice, "c", 201)
	setStatus(t, alice, a.Id, "In progress", 200)
	setStatus(t, alice, b.Id, "In progress", 200)
	setStatus(t, alice, c.Id, "In progress", 409)
	// Within the column: the same value again, and a move in its order.
	setStatus(t, alice, a.Id, "In progress", 200)
	mv, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, a.Id, client.UpdateProjectItem{Move: &client.ProjectItemMove{View: ptr(1), After: &b.Id}})
	want(t, "a reordered in its column", mv, err, 200)
	// Added straight in: refused, and nothing was added.
	draft(t, alice, "d", 409, client.SetProjectItemValue{Field: "Status", Value: "In progress"})
	if _, total := projectItems(t, alice, 1, nil); total != 3 {
		t.Fatalf("a refused add left %d items", total)
	}

	// Archived, a's place is free; restored while the column is full, refused.
	ar, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, a.Id, client.UpdateProjectItem{Archived: ptr(true)})
	want(t, "archive a", ar, err, 200)
	setStatus(t, alice, c.Id, "In progress", 200)
	ar, err = alice.UpdateProjectItemWithResponse(ctx, "acme", 1, a.Id, client.UpdateProjectItem{Archived: ptr(false)})
	want(t, "restore a into a full column", ar, err, 409)

	// A limit lowered below the count: kept; out goes, in is refused.
	lims := []client.ProjectColumnLimit{{OptionId: doing.Id.String(), Limit: 1, Hard: ptr(true)}}
	u, err := alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, client.ProjectViewInput{ColumnLimits: &lims})
	want(t, "a limit below the count", u, err, 200)
	setStatus(t, alice, b.Id, "Done", 200)
	setStatus(t, alice, b.Id, "In progress", 409)
	setStatus(t, alice, c.Id, "Todo", 200)
	setStatus(t, alice, b.Id, "In progress", 200)

	// Soft again: nothing is refused.
	lims[0].Hard = ptr(false)
	u, err = alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, client.ProjectViewInput{ColumnLimits: &lims})
	want(t, "soft", u, err, 200)
	if h := u.JSON200.ColumnLimits[0].Hard; h != nil && *h {
		t.Fatalf("limits %+v", u.JSON200.ColumnLimits)
	}
	setStatus(t, alice, c.Id, "In progress", 200)
	lims[0] = client.ProjectColumnLimit{OptionId: doing.Id.String(), Limit: 2, Hard: ptr(true)}
	u, err = alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, client.ProjectViewInput{ColumnLimits: &lims})
	want(t, "hard at 2, with 2 in", u, err, 200)

	// Every item counts: dave writes, but doesn't read widgets, and sees
	// In progress with room in it.
	for _, who := range []string{"bob", "dave"} {
		cl, err := alice.SetProjectCollaboratorWithResponse(ctx, "acme", 1, who, client.SetProjectRole{Role: client.ProjectRoleWrite})
		want(t, who+" writes", cl, err, 200)
	}
	setStatus(t, alice, c.Id, "Todo", 200)
	secret := openIssue(t, bob, "widgets", "Private widget bug")
	wi := addIssue(t, bob, 1, "widgets", secret.Number, 201)
	setStatus(t, bob, wi.Id, "In progress", 200)
	setStatus(t, dave, c.Id, "In progress", 409)

	// The item_closed workflow moves a closed issue to Done whatever Done's
	// limit: it records what happened, and Done shows over its limit.
	fs, err := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", fs, err, 200)
	done := fs.JSON200.Items[0].Options[2]
	lims = append(lims, client.ProjectColumnLimit{OptionId: done.Id.String(), Limit: 1, Hard: ptr(true)})
	u, err = alice.UpdateProjectViewWithResponse(ctx, "acme", 1, 1, client.ProjectViewInput{ColumnLimits: &lims})
	want(t, "Done limited", u, err, 200)
	setStatus(t, alice, c.Id, "Done", 200)
	cl, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", secret.Number, client.UpdateIssue{State: ptr(client.Closed)})
	want(t, "close the widget bug", cl, err, 200)
	got, err := bob.GetProjectItemWithResponse(ctx, "acme", 1, wi.Id)
	want(t, "the widget item", got, err, 200)
	if statusOf(*got.JSON200) != "Done" {
		t.Fatalf("item_closed left it in %q", statusOf(*got.JSON200))
	}
	setStatus(t, alice, b.Id, "Done", 409)
}

// TestProjectHardLimitRace: many writes racing for a hard-limited
// column's places: exactly as many as it has room for go through.
func TestProjectHardLimitRace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	const limit, racers = 3, 10
	_, _, doing, _ := hardLimitProject(t, alice, limit)
	draft(t, alice, "first", 201, client.SetProjectItemValue{Field: "Status", Value: "In progress"})
	items := []openapi_types.UUID{}
	for i := range racers {
		items = append(items, draft(t, alice, "racer "+string(rune('a'+i)), 201).Id)
	}
	codes := make([]int, racers)
	var wg sync.WaitGroup
	for i, id := range items {
		wg.Go(func() {
			r, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "In progress"}}})
			if err != nil {
				codes[i] = -1
				return
			}
			codes[i] = r.StatusCode()
		})
	}
	wg.Wait()
	n := map[int]int{}
	for _, c := range codes {
		n[c]++
	}
	if n[200] != limit-1 || n[409] != racers-(limit-1) {
		t.Fatalf("outcomes %v, want %d moved and the rest refused", n, limit-1)
	}
	var in int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM project_item_values WHERE option_id = $1`, doing.Id).Scan(&in); err != nil {
		t.Fatal(err)
	}
	if in != limit {
		t.Fatalf("In progress holds %d, limit %d", in, limit)
	}
	// A soft limit is kept as a number, as before hard ones; a hard one as
	// an object.
	var soft, hard string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT jsonb_typeof(v.column_limits->(f.options->0->>'id')), jsonb_typeof(v.column_limits->($1::text))
		FROM project_views v JOIN project_fields f ON f.project_id = v.project_id AND f.name = 'Status' WHERE v.number = 1`, doing.Id.String()).Scan(&soft, &hard); err != nil {
		t.Fatal(err)
	}
	if soft != "number" || hard != "object" {
		t.Fatalf("kept as %s and %s", soft, hard)
	}
}
