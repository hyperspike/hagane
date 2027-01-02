package server_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestProjectSwimlaneCells: what a board with swimlanes asks of the API.
// A cell is listed by the lane's term and the column's together (by id,
// as the SPA writes them, no:<field> for a lane or column without a
// value); counts_by with a lane's term counts its cells; and a card moved
// to another lane and column sets both fields and its place in one write.
func TestProjectSwimlaneCells(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Lanes"})
	want(t, "project", r, err, 201)
	tf, err := alice.CreateProjectFieldWithResponse(ctx, "acme", 1, client.CreateProjectField{Name: "Team", DataType: client.ProjectFieldSingleSelect,
		Options: &[]client.IssueFieldOptionInput{{Name: "Web"}, {Name: "API"}}})
	want(t, "the lanes' field", tf, err, 201)
	team := tf.JSON201
	fs, err := alice.ListProjectFieldsWithResponse(ctx, "acme", 1)
	want(t, "fields", fs, err, 200)
	var status client.ProjectField
	for _, f := range fs.JSON200.Items {
		if f.Name == "Status" {
			status = f
		}
	}
	opt := func(f client.ProjectField, name string) string {
		for _, o := range f.Options {
			if o.Name == name {
				return o.Id.String()
			}
		}
		t.Fatalf("%s has no option %s", f.Name, name)
		return ""
	}
	todo, done := opt(status, "Todo"), opt(status, "Done")
	web, api := opt(*team, "Web"), opt(*team, "API")
	ids := map[string]client.ProjectItem{}
	for _, c := range []struct{ name, status, team string }{
		{"a", "Todo", "Web"}, {"b", "Todo", "API"}, {"c", "Done", "Web"}, {"d", "Todo", ""}, {"e", "", "Web"}, {"f", "Todo", "Web"},
	} {
		d, err := alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr(c.name)})
		want(t, "a draft", d, err, 201)
		// A new item may get a Status from the project's workflows: set it, or clear it.
		v := []client.SetProjectItemValue{{Field: "Status", Value: nil}}
		if c.status != "" {
			v[0].Value = c.status
		}
		if c.team != "" {
			v = append(v, client.SetProjectItemValue{Field: "Team", Value: c.team})
		}
		set, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, d.JSON201.Id, client.UpdateProjectItem{Fields: &v})
		want(t, "its values", set, err, 200)
		ids[c.name] = *set.JSON200
	}
	cell := func(q string) []string {
		t.Helper()
		names, n := projectItems(t, alice, 1, &client.ListProjectItemsParams{Q: ptr(q)})
		if n != len(names) {
			t.Fatalf("%s: %d counted, %v listed", q, n, names)
		}
		return names
	}
	for q, w := range map[string][]string{
		team.Id.String() + ":" + web + " " + status.Id.String() + ":" + todo: {"a", "f"},
		team.Id.String() + ":" + web + " no:" + status.Id.String():           {"e"},
		"no:" + team.Id.String() + " " + status.Id.String() + ":" + todo:     {"d"},
		team.Id.String() + ":" + api + " " + status.Id.String() + ":" + done: nil,
	} {
		if got := cell(q); !slices.Equal(got, w) {
			t.Fatalf("cell %s: %v, want %v", q, got, w)
		}
	}
	counts := func(q, by string) map[string]int {
		t.Helper()
		l, err := alice.ListProjectItemsWithResponse(ctx, "acme", 1, &client.ListProjectItemsParams{Q: ptr(q), CountsBy: ptr(by), Limit: ptr(client.LimitParam(1))})
		want(t, "counts", l, err, 200)
		got := map[string]int{}
		for _, c := range *l.JSON200.Counts {
			name := ""
			if c.Name != nil {
				name = *c.Name
			}
			got[name] = c.Count
		}
		return got
	}
	// A lane's cells, counted by the column field in one call.
	if got := counts(team.Id.String()+":"+web, status.Id.String()); got["Todo"] != 2 || got["Done"] != 1 || got[""] != 1 {
		t.Fatalf("the Web lane's cells: %v", got)
	}
	// The lanes, counted by their field; and the columns across every lane.
	if got := counts("", team.Id.String()); got["Web"] != 4 || got["API"] != 1 || got[""] != 1 {
		t.Fatalf("the lanes: %v", got)
	}
	if got := counts("", "Status"); got["Todo"] != 4 || got["Done"] != 1 || got[""] != 1 {
		t.Fatalf("the columns: %v", got)
	}

	// b moves from Todo in API to Done in Web, after c: one write.
	after := ids["c"].Id
	v := []client.SetProjectItemValue{{Field: status.Id.String(), Value: done}, {Field: team.Id.String(), Value: web}}
	mv, err := alice.UpdateProjectItemWithResponse(ctx, "acme", 1, ids["b"].Id, client.UpdateProjectItem{Fields: &v, Move: &client.ProjectItemMove{After: &after}})
	want(t, "a move to another lane", mv, err, 200)
	got := map[string]string{}
	for _, f := range mv.JSON200.Fields {
		if f.SingleSelectOption != nil {
			got[f.Name] = f.SingleSelectOption.Name
		}
	}
	if got["Status"] != "Done" || got["Team"] != "Web" {
		t.Fatalf("after the move: %v", got)
	}
	if got := cell(team.Id.String() + ":" + web + " " + status.Id.String() + ":" + done); !slices.Equal(got, []string{"c", "b"}) {
		t.Fatalf("the cell it moved to: %v", got)
	}
	if got := cell(team.Id.String() + ":" + api + " " + status.Id.String() + ":" + todo); len(got) != 0 {
		t.Fatalf("the cell it left: %v", got)
	}
}
