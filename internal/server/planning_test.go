package server_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func typeNames(ts []client.IssueType) (out []string) {
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

func fieldNames(fs []client.IssueField) (out []string) {
	for _, f := range fs {
		out = append(out, f.Name)
	}
	return out
}

// valueOf is an issue's value of the field named name, or nil.
func valueOf(i client.Issue, name string) any {
	for _, v := range i.IssueFieldValues {
		if v.Name == name {
			return v.Value
		}
	}
	return nil
}

// TestIssueTypesAndFields: an owner's defaults, who defines them, the
// limit, and a user's own.
func TestIssueTypesAndFields(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)

	lt, err := bob.ListOrgIssueTypesWithResponse(ctx, "acme")
	want(t, "acme's types", lt, err, 200)
	if got := typeNames(lt.JSON200.Items); !slices.Equal(got, []string{"Task", "Bug", "Feature"}) {
		t.Fatalf("the default types: %v", got)
	}
	lf, err := bob.ListOrgIssueFieldsWithResponse(ctx, "acme")
	want(t, "acme's fields", lf, err, 200)
	if got := fieldNames(lf.JSON200.Items); !slices.Equal(got, []string{"Priority", "Effort", "Start date", "Target date"}) {
		t.Fatalf("the default fields: %v", got)
	}
	if p := lf.JSON200.Items[0]; p.DataType != client.FieldSingleSelect || len(p.Options) != 4 || p.Options[0].Name != "Urgent" {
		t.Fatalf("Priority: %+v", p)
	}
	// A new org gets them too.
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	lb, err := dave.ListOrgIssueTypesWithResponse(ctx, "beta")
	want(t, "beta's types", lb, err, 200)
	if len(lb.JSON200.Items) != 3 {
		t.Fatalf("beta's types: %v", typeNames(lb.JSON200.Items))
	}

	// Defining needs org.issues.types.write: the org's owners.
	mk := func(c *client.ClientWithResponses, b client.CreateIssueType, status int) client.IssueType {
		t.Helper()
		r, err := c.CreateOrgIssueTypeWithResponse(ctx, "acme", b)
		want(t, "type "+b.Name, r, err, status)
		if r.JSON201 != nil {
			return *r.JSON201
		}
		return client.IssueType{}
	}
	mk(bob, client.CreateIssueType{Name: "Epic"}, 403)
	epic := mk(alice, client.CreateIssueType{Name: "Epic", Color: ptr(client.ColorPurple), Description: ptr("Big")}, 201)
	if epic.Position != 3 || epic.Color != client.ColorPurple || !epic.IsEnabled {
		t.Fatalf("epic %+v", epic)
	}
	if a := h.srv.Last(t); a.Event != "issue.type.created" || a.Resource != "issue_type:"+epic.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	mk(alice, client.CreateIssueType{Name: "epic"}, 409)
	mk(carol, client.CreateIssueType{Name: "x"}, 403)
	for n := 5; n <= 25; n++ {
		mk(alice, client.CreateIssueType{Name: "T" + strconv.Itoa(n)}, 201)
	}
	mk(alice, client.CreateIssueType{Name: "One too many"}, 409)
	off := false
	u, err := alice.UpdateOrgIssueTypeWithResponse(ctx, "acme", epic.Id, client.UpdateIssueType{Name: ptr("Initiative"), IsEnabled: &off})
	want(t, "archive and rename", u, err, 200)
	if u.JSON200.Name != "Initiative" || u.JSON200.IsEnabled {
		t.Fatalf("updated %+v", u.JSON200)
	}
	u, err = bob.UpdateOrgIssueTypeWithResponse(ctx, "acme", epic.Id, client.UpdateIssueType{Name: ptr("x")})
	want(t, "bob changes a type", u, err, 403)

	// Fields.
	mf := func(b client.CreateIssueField, status int) client.IssueField {
		t.Helper()
		r, err := alice.CreateOrgIssueFieldWithResponse(ctx, "acme", b)
		want(t, "field "+b.Name, r, err, status)
		if r.JSON201 != nil {
			return *r.JSON201
		}
		return client.IssueField{}
	}
	mf(client.CreateIssueField{Name: "Size", DataType: client.FieldSingleSelect}, 400)
	mf(client.CreateIssueField{Name: "Size", DataType: client.FieldText, Options: &[]client.IssueFieldOptionInput{{Name: "S"}}}, 400)
	mf(client.CreateIssueField{Name: "Size", DataType: client.FieldSingleSelect, Options: &[]client.IssueFieldOptionInput{{Name: "S"}, {Name: "s"}}}, 400)
	size := mf(client.CreateIssueField{Name: "Size", DataType: client.FieldSingleSelect,
		Options: &[]client.IssueFieldOptionInput{{Name: "S"}, {Name: "M", Color: ptr(client.ColorGreen)}}, TypeIds: &[]uuid.UUID{epic.Id}}, 201)
	if len(size.Options) != 2 || size.Options[1].Color != client.ColorGreen || len(size.TypeIds) != 1 {
		t.Fatalf("size %+v", size)
	}
	mf(client.CreateIssueField{Name: "priority", DataType: client.FieldText}, 409)
	rb, err := bob.CreateOrgIssueFieldWithResponse(ctx, "acme", client.CreateIssueField{Name: "x", DataType: client.FieldText})
	want(t, "bob makes a field", rb, err, 403)
	uf, err := alice.UpdateOrgIssueFieldWithResponse(ctx, "acme", size.Id, client.UpdateIssueField{
		Options: &[]client.IssueFieldOptionInput{{Id: &size.Options[1].Id, Name: "Medium"}, {Name: "L"}}})
	want(t, "change the options", uf, err, 200)
	if o := uf.JSON200.Options; len(o) != 2 || o[0].Id != size.Options[1].Id || o[0].Name != "Medium" || o[1].Name != "L" {
		t.Fatalf("options %+v", o)
	}
	bad := uuid.New()
	uf, err = alice.UpdateOrgIssueFieldWithResponse(ctx, "acme", size.Id, client.UpdateIssueField{Options: &[]client.IssueFieldOptionInput{{Id: &bad, Name: "Z"}}})
	want(t, "an option the field hasn't", uf, err, 400)
	d, err := alice.DeleteOrgIssueTypeWithResponse(ctx, "acme", epic.Id)
	want(t, "delete a type", d, err, 204)
	g, err := alice.ListOrgIssueFieldsWithResponse(ctx, "acme")
	want(t, "fields", g, err, 200)
	for _, f := range g.JSON200.Items {
		if f.Name == "Size" && len(f.TypeIds) != 0 {
			t.Errorf("the deleted type is still on Size: %v", f.TypeIds)
		}
	}
	df, err := alice.DeleteOrgIssueFieldWithResponse(ctx, "acme", size.Id)
	want(t, "delete a field", df, err, 204)
	if a := h.srv.Last(t); a.Event != "issue.field.deleted" {
		t.Fatalf("audit %+v", a)
	}

	// A user's own: none until they have a personal org, then the defaults.
	ul, err := bob.ListUserIssueTypesWithResponse(ctx)
	want(t, "bob's types", ul, err, 200)
	if len(ul.JSON200.Items) != 0 {
		t.Fatalf("bob has types before a personal org: %v", typeNames(ul.JSON200.Items))
	}
	uc, err := bob.CreateUserIssueTypeWithResponse(ctx, client.CreateIssueType{Name: "Chore"})
	want(t, "bob makes a type", uc, err, 201)
	ul, err = bob.ListUserIssueTypesWithResponse(ctx)
	want(t, "bob's types", ul, err, 200)
	if got := typeNames(ul.JSON200.Items); !slices.Equal(got, []string{"Task", "Bug", "Feature", "Chore"}) {
		t.Fatalf("bob's types: %v", got)
	}
	uu, err := alice.UpdateUserIssueTypeWithResponse(ctx, uc.JSON201.Id, client.UpdateIssueType{Name: ptr("Mine")})
	want(t, "alice changes bob's type", uu, err, 404)
	uu, err = bob.UpdateUserIssueTypeWithResponse(ctx, uc.JSON201.Id, client.UpdateIssueType{Name: ptr("Chores")})
	want(t, "bob renames his", uu, err, 200)
	ufl, err := bob.ListUserIssueFieldsWithResponse(ctx)
	want(t, "bob's fields", ufl, err, 200)
	if len(ufl.JSON200.Items) != 4 {
		t.Fatalf("bob's fields: %v", fieldNames(ufl.JSON200.Items))
	}
	ag, err := h.as(fixture.TokenAgentBob).CreateUserIssueTypeWithResponse(ctx, client.CreateIssueType{Name: "x"})
	if err != nil || ag.StatusCode() < 400 {
		t.Fatalf("an agent makes a user type: %v %d", err, ag.StatusCode())
	}
	// A personal org is no org under /orgs.
	po, err := bob.ListOrgIssueTypesWithResponse(ctx, "bob")
	want(t, "bob's under /orgs", po, err, 404)
	pc, err := bob.CreateOrgIssueTypeWithResponse(ctx, "bob", client.CreateIssueType{Name: "Via org"})
	want(t, "bob makes one under /orgs", pc, err, 404)
	pu, err := bob.UpdateOrgIssueTypeWithResponse(ctx, "bob", uc.JSON201.Id, client.UpdateIssueType{Name: ptr("Via org")})
	want(t, "bob changes his under /orgs", pu, err, 404)
	pd, err := bob.DeleteOrgIssueTypeWithResponse(ctx, "bob", uc.JSON201.Id)
	want(t, "bob deletes his under /orgs", pd, err, 404)
	dd, err := bob.DeleteUserIssueTypeWithResponse(ctx, uc.JSON201.Id)
	want(t, "bob deletes his", dd, err, 204)
	dd, err = bob.DeleteUserIssueTypeWithResponse(ctx, uc.JSON201.Id)
	want(t, "bob deletes it again", dd, err, 404)
}

// TestIssueValuesFit: a value of a field for some types goes when its
// issue's type changes, or its field's types do, with a timeline entry.
func TestIssueValuesFit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	lt, err := alice.ListOrgIssueTypesWithResponse(ctx, "acme")
	want(t, "types", lt, err, 200)
	ids := map[string]uuid.UUID{}
	for _, ty := range lt.JSON200.Items {
		ids[ty.Name] = ty.Id
	}
	sev, err := alice.CreateOrgIssueFieldWithResponse(ctx, "acme", client.CreateIssueField{Name: "Severity", DataType: client.FieldNumber,
		TypeIds: &[]uuid.UUID{ids["Bug"], ids["Task"]}})
	want(t, "severity", sev, err, 201)
	open := func(title string) int64 {
		t.Helper()
		r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: title, Type: ptr("Bug"),
			IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Severity", Value: 2}, {Field: "Effort", Value: 1}}})
		want(t, "open "+title, r, err, 201)
		return r.JSON201.Number
	}
	get := func(n int64) client.Issue {
		t.Helper()
		r, err := alice.GetIssueWithResponse(ctx, "acme", "site", n, nil)
		want(t, "get", r, err, 200)
		return *r.JSON200
	}
	a, b := open("a"), open("b")
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", a, client.UpdateIssue{Type: ptr("Task")})
	want(t, "to a task", u, err, 200)
	if valueOf(*u.JSON200, "Severity") != 2.0 {
		t.Fatalf("a task keeps its severity: %+v", u.JSON200.IssueFieldValues)
	}
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", a, client.UpdateIssue{Type: ptr("Feature")})
	want(t, "to a feature", u, err, 200)
	if valueOf(*u.JSON200, "Severity") != nil || valueOf(*u.JSON200, "Effort") != 1.0 {
		t.Fatalf("a feature has no severity: %+v", u.JSON200.IssueFieldValues)
	}
	tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "site", a, nil)
	want(t, "timeline", tl, err, 200)
	last := tl.JSON200.Items[len(tl.JSON200.Items)-1]
	if last.Kind != "field_changed" || last.Data == nil || (*last.Data)["field"] != "Severity" || (*last.Data)["from"] != 2.0 ||
		(*last.Data)["reason"] != "retyped" || last.Actor == nil || last.Actor.Login != "alice" {
		t.Fatalf("the prune's entry: %+v %+v", last.Kind, last.Data)
	}
	// Setting it for a type it isn't for is refused.
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", a, client.UpdateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Severity", Value: 1}}})
	want(t, "severity on a feature", u, err, 400)
	// The field no longer for bugs: b's goes.
	f, err := alice.UpdateOrgIssueFieldWithResponse(ctx, "acme", sev.JSON201.Id, client.UpdateIssueField{TypeIds: &[]uuid.UUID{ids["Task"]}})
	want(t, "severity for tasks", f, err, 200)
	if v := valueOf(get(b), "Severity"); v != nil {
		t.Fatalf("a bug keeps a task's severity: %v", v)
	}
	// A type deleted takes itself off the field; an untyped issue has no
	// value of a field for some types.
	f, err = alice.UpdateOrgIssueFieldWithResponse(ctx, "acme", sev.JSON201.Id, client.UpdateIssueField{TypeIds: &[]uuid.UUID{ids["Task"], ids["Bug"]}})
	want(t, "severity for bugs again", f, err, 200)
	c := open("c")
	d, err := alice.DeleteOrgIssueTypeWithResponse(ctx, "acme", ids["Bug"])
	want(t, "delete Bug", d, err, 204)
	if i := get(c); i.Type != nil || valueOf(i, "Severity") != nil || valueOf(i, "Effort") != 1.0 {
		t.Fatalf("c after Bug went: %+v %+v", i.Type, i.IssueFieldValues)
	}
	// A type given to a field must be the owner's, and still there.
	f, err = alice.UpdateOrgIssueFieldWithResponse(ctx, "acme", sev.JSON201.Id, client.UpdateIssueField{TypeIds: &[]uuid.UUID{ids["Bug"]}})
	want(t, "a deleted type", f, err, 400)
}

// TestIssueTypeAndValues: giving issues a type and values, who may, the
// timeline, events, lists, search and archived types.
func TestIssueTypeAndValues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenCarol) // dave and carol read site

	open := func(c *client.ClientWithResponses, b client.CreateIssue, status int) client.Issue {
		t.Helper()
		if b.Title == "" {
			b.Title = "x"
		}
		r, err := c.CreateIssueWithResponse(ctx, "acme", "site", b)
		want(t, "open "+b.Title, r, err, status)
		if r.JSON201 != nil {
			return *r.JSON201
		}
		return client.Issue{}
	}
	// The opener may give a type; values need triage.
	bug := open(dave, client.CreateIssue{Title: "Broken", Type: ptr("bug")}, 201)
	if bug.Type == nil || bug.Type.Name != "Bug" || len(bug.IssueFieldValues) != 0 {
		t.Fatalf("dave's bug %+v", bug)
	}
	task := open(carol, client.CreateIssue{Type: ptr("Task")}, 201) // another enterprise's reader, on a public repo
	open(dave, client.CreateIssue{Type: ptr("Nope")}, 400)
	open(dave, client.CreateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: 3}}}, 403)
	feat := open(alice, client.CreateIssue{Title: "Shiny", Type: ptr("Feature"), IssueFieldValues: &[]client.SetIssueFieldValue{
		{Field: "Effort", Value: 5}, {Field: "priority", Value: "high"}, {Field: "Target date", Value: "2027-03-01"}}}, 201)
	if feat.Type == nil || feat.Type.Name != "Feature" || valueOf(feat, "Effort") != 5.0 || valueOf(feat, "Priority") != "High" ||
		valueOf(feat, "Target date") != "2027-03-01" {
		t.Fatalf("alice's feature %+v", feat.IssueFieldValues)
	}
	open(alice, client.CreateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: "lots"}}}, 400)
	open(alice, client.CreateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Priority", Value: "Whenever"}}}, 400)
	open(alice, client.CreateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Start date", Value: "soon"}}}, 400)
	open(alice, client.CreateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Colour", Value: "red"}}}, 400)

	// Changing them needs triage.
	upd := func(c *client.ClientWithResponses, n int64, b client.UpdateIssue, status int) client.Issue {
		t.Helper()
		r, err := c.UpdateIssueWithResponse(ctx, "acme", "site", n, b)
		want(t, "update", r, err, status)
		if r.JSON200 != nil {
			return *r.JSON200
		}
		return client.Issue{}
	}
	upd(dave, bug.Number, client.UpdateIssue{Type: ptr("Task")}, 403)
	upd(dave, bug.Number, client.UpdateIssue{ClearType: ptr(true)}, 403)
	upd(dave, bug.Number, client.UpdateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: 1}}}, 403)
	got := upd(alice, bug.Number, client.UpdateIssue{Type: ptr("Task"), IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: 1}}}, 200)
	if got.Type == nil || got.Type.Name != "Task" || valueOf(got, "Effort") != 1.0 {
		t.Fatalf("retyped %+v", got)
	}
	if a := h.srv.Last(t); a.Event != "issue.updated" {
		t.Fatalf("audit %+v", a)
	}
	got = upd(alice, bug.Number, client.UpdateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort"}}}, 200)
	if valueOf(got, "Effort") != nil {
		t.Fatalf("cleared %+v", got.IssueFieldValues)
	}
	got = upd(alice, bug.Number, client.UpdateIssue{ClearType: ptr(true)}, 200)
	if got.Type != nil {
		t.Fatalf("untyped %+v", got.Type)
	}
	tl, err := dave.ListIssueTimelineWithResponse(ctx, "acme", "site", bug.Number, nil)
	want(t, "timeline", tl, err, 200)
	var kinds []string
	for _, e := range tl.JSON200.Items {
		kinds = append(kinds, string(e.Kind))
	}
	if !slices.Equal(kinds, []string{"typed", "typed", "field_changed", "field_changed", "untyped"}) {
		t.Fatalf("timeline %v", kinds)
	}
	if d := tl.JSON200.Items[1].Data; d == nil || (*d)["from"] == nil {
		t.Errorf("a retype says what it was: %+v", d)
	}
	ev, err := dave.ListRepoEventsWithResponse(ctx, "acme", "site", nil)
	want(t, "events", ev, err, 200)
	var types []string
	for _, e := range ev.JSON200.Items {
		if e.Type == "issue.typed" || e.Type == "issue.untyped" || e.Type == "issue.field_changed" {
			types = append(types, e.Type)
		}
	}
	if !slices.Equal(types, []string{"issue.typed", "issue.field_changed", "issue.field_changed", "issue.untyped"}) {
		t.Fatalf("events %v", types)
	}

	// An archived type is given to no new issue, and stays on its issues.
	lt, err := alice.ListOrgIssueTypesWithResponse(ctx, "acme")
	want(t, "types", lt, err, 200)
	off := false
	for _, ty := range lt.JSON200.Items {
		if ty.Name == "Feature" {
			u, err := alice.UpdateOrgIssueTypeWithResponse(ctx, "acme", ty.Id, client.UpdateIssueType{IsEnabled: &off})
			want(t, "archive Feature", u, err, 200)
		}
	}
	open(alice, client.CreateIssue{Type: ptr("Feature")}, 400)
	gi, err := dave.GetIssueWithResponse(ctx, "acme", "site", feat.Number, nil)
	want(t, "get", gi, err, 200)
	if gi.JSON200.Type == nil || gi.JSON200.Type.Name != "Feature" || gi.JSON200.Type.IsEnabled {
		t.Fatalf("an archived type on its issue: %+v", gi.JSON200.Type)
	}
	// carol, of another enterprise, sees them on a public repo.
	gi, err = carol.GetIssueWithResponse(ctx, "acme", "site", feat.Number, nil)
	want(t, "carol gets", gi, err, 200)
	if gi.JSON200.Type == nil || valueOf(*gi.JSON200, "Priority") != "High" {
		t.Fatalf("carol sees %+v %+v", gi.JSON200.Type, gi.JSON200.IssueFieldValues)
	}
	rt, err := carol.ListRepoIssueTypesWithResponse(ctx, "acme", "site")
	want(t, "carol lists site's types", rt, err, 200)
	if len(rt.JSON200.Items) != 3 {
		t.Fatalf("site's types: %v", typeNames(rt.JSON200.Items))
	}

	// Lists filter and sort.
	e2 := open(alice, client.CreateIssue{Title: "e2", Type: ptr("Bug"), IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: 2}}}, 201)
	e8 := open(alice, client.CreateIssue{Title: "e8", Type: ptr("Bug"), IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: "8"}}}, 201)
	list := func(p client.ListIssuesParams, status int) []int64 {
		t.Helper()
		r, err := dave.ListIssuesWithResponse(ctx, "acme", "site", &p)
		want(t, "list", r, err, status)
		if r.JSON200 == nil {
			return nil
		}
		var out []int64
		for _, i := range r.JSON200.Items {
			out = append(out, i.Number)
		}
		return out
	}
	byField := client.ListIssuesParamsSortIssueSortField
	asc := client.ListIssuesParamsDirectionDirectionAsc
	if got := list(client.ListIssuesParams{Sort: &byField, SortField: ptr("effort"), Direction: &asc}, 200); len(got) != 5 ||
		!slices.Equal(got[:3], []int64{e2.Number, feat.Number, e8.Number}) {
		t.Fatalf("by effort: %v", got)
	}
	if got := list(client.ListIssuesParams{Field: &[]string{"Effort:>2"}}, 200); !slices.Equal(got, []int64{e8.Number, feat.Number}) {
		t.Fatalf("effort > 2: %v", got)
	}
	if got := list(client.ListIssuesParams{Field: &[]string{"Effort:2..5", "Priority:High"}}, 200); !slices.Equal(got, []int64{feat.Number}) {
		t.Fatalf("effort 2..5 and high: %v", got)
	}
	if got := list(client.ListIssuesParams{Field: &[]string{"Target date:<=2027-03-01"}}, 200); !slices.Equal(got, []int64{feat.Number}) {
		t.Fatalf("target date: %v", got)
	}
	if got := list(client.ListIssuesParams{Type: ptr("bug")}, 200); !slices.Equal(got, []int64{e8.Number, e2.Number}) {
		t.Fatalf("bugs: %v", got)
	}
	if got := list(client.ListIssuesParams{Type: ptr("none")}, 200); !slices.Equal(got, []int64{bug.Number}) {
		t.Fatalf("no type: %v", got)
	}
	if got := list(client.ListIssuesParams{Type: ptr("any")}, 200); slices.Contains(got, bug.Number) || !slices.Contains(got, task.Number) {
		t.Fatalf("any type: %v", got)
	}
	list(client.ListIssuesParams{Field: &[]string{"Nope:1"}}, 400)
	list(client.ListIssuesParams{Field: &[]string{"Effort:lots"}}, 400)
	list(client.ListIssuesParams{Sort: &byField}, 400)

	// Search: type: and field.<name>: across what the caller reads.
	search := func(q string, status int) []int64 {
		t.Helper()
		r, err := dave.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
		want(t, "search "+q, r, err, status)
		if r.JSON200 == nil {
			return nil
		}
		var out []int64
		for _, i := range r.JSON200.Items {
			out = append(out, i.Number)
		}
		return out
	}
	if got := search("type:Bug repo:acme/site", 200); !slices.Equal(got, []int64{e8.Number, e2.Number}) {
		t.Fatalf("type:Bug: %v", got)
	}
	if got := search("type:Bug type:task repo:acme/site", 200); !slices.Equal(got, []int64{e8.Number, e2.Number, task.Number}) {
		t.Fatalf("type:Bug type:task: %v", got)
	}
	if got := search("field.effort:>=5 repo:acme/site", 200); !slices.Equal(got, []int64{e8.Number, feat.Number}) {
		t.Fatalf("field.effort:>=5: %v", got)
	}
	if got := search(`field."target date":2027-03-01`, 200); !slices.Equal(got, []int64{feat.Number}) {
		t.Fatalf("a quoted field name: %v", got)
	}
	if got := search("type:Nothing", 200); len(got) != 0 {
		t.Fatalf("type:Nothing: %v", got)
	}
	search("field.effort:lots", 400)
	if got := search("type:issue repo:acme/site", 200); len(got) != 5 {
		t.Fatalf("type:issue is still the kind: %v", got)
	}
}

// TestIssueTypeFromTemplate: a template's front matter names a type,
// which an opener without triage gets; one the owner lacks is left out.
func TestIssueTypeFromTemplate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dave := h.as(fixture.TokenDave)
	h.srv.Git.Push(fixture.RepoSite, "main", "templates", map[string]string{
		".github/ISSUE_TEMPLATE/bug.md":  "---\nname: Bug\nabout: It broke\ntype: Bug\n---\nWhat?\n",
		".github/ISSUE_TEMPLATE/odd.md":  "---\nname: Odd\ntype: Nope\n---\n",
		".github/ISSUE_TEMPLATE/task.md": "---\nname: Task\ntype: Task\n---\n",
	})
	tr, err := dave.GetRepoTemplatesWithResponse(ctx, "acme", "site", nil)
	want(t, "templates", tr, err, 200)
	if tr.JSON200.Issues[0].Type == nil || *tr.JSON200.Issues[0].Type != "Bug" {
		t.Fatalf("templates %+v", tr.JSON200.Issues[0])
	}
	open := func(file string, typ *string) client.Issue {
		t.Helper()
		r, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x", Template: &file, Type: typ})
		want(t, "open "+file, r, err, 201)
		return *r.JSON201
	}
	if i := open("bug.md", nil); i.Type == nil || i.Type.Name != "Bug" {
		t.Fatalf("from bug.md: %+v", i.Type)
	}
	if i := open("odd.md", nil); i.Type != nil {
		t.Fatalf("from odd.md: %+v", i.Type)
	}
	if i := open("task.md", ptr("Feature")); i.Type == nil || i.Type.Name != "Feature" {
		t.Fatalf("the opener's wins: %+v", i.Type)
	}
}

// TestIssuePlanningMoves: a repo moved to another owner keeps a type and
// values by name, and drops the rest.
func TestIssuePlanningMoves(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	r, err := alice.CreateOrgIssueTypeWithResponse(ctx, "acme", client.CreateIssueType{Name: "Epic"})
	want(t, "epic", r, err, 201)
	mk := func(typ string) int64 {
		t.Helper()
		r, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: typ, Type: &typ,
			IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Effort", Value: 3}, {Field: "Priority", Value: "Low"}}})
		want(t, "open", r, err, 201)
		return r.JSON201.Number
	}
	bugN, epicN := mk("Bug"), mk("Epic")
	// Size is anyone's at acme, and only features' at beta: the bug's goes.
	sz, err := alice.CreateOrgIssueFieldWithResponse(ctx, "acme", client.CreateIssueField{Name: "Size", DataType: client.FieldNumber})
	want(t, "acme's size", sz, err, 201)
	sv, err := alice.UpdateIssueWithResponse(ctx, "acme", "widgets", bugN, client.UpdateIssue{IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Size", Value: 8}}})
	want(t, "the bug's size", sv, err, 200)
	bt, err := dave.ListOrgIssueTypesWithResponse(ctx, "beta")
	want(t, "beta's types", bt, err, 200)
	var feature uuid.UUID
	for _, ty := range bt.JSON200.Items {
		if ty.Name == "Feature" {
			feature = ty.Id
		}
	}
	bs, err := dave.CreateOrgIssueFieldWithResponse(ctx, "beta", client.CreateIssueField{Name: "size", DataType: client.FieldNumber, TypeIds: &[]uuid.UUID{feature}})
	want(t, "beta's size", bs, err, 201)
	// beta's Priority has other options: Low goes.
	lf, err := dave.ListOrgIssueFieldsWithResponse(ctx, "beta")
	want(t, "beta's fields", lf, err, 200)
	u, err := dave.UpdateOrgIssueFieldWithResponse(ctx, "beta", lf.JSON200.Items[0].Id,
		client.UpdateIssueField{Options: &[]client.IssueFieldOptionInput{{Name: "Now"}}})
	want(t, "beta's priority", u, err, 200)

	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer", tr, err, 202)
	ac, err := dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept", ac, err, 200)

	get := func(n int64) client.Issue {
		t.Helper()
		r, err := dave.GetIssueWithResponse(ctx, "beta", "widgets", n, nil)
		want(t, "get", r, err, 200)
		return *r.JSON200
	}
	lt, err := dave.ListOrgIssueTypesWithResponse(ctx, "beta")
	want(t, "beta's types", lt, err, 200)
	b := get(bugN)
	if b.Type == nil || b.Type.Name != "Bug" || !slices.ContainsFunc(lt.JSON200.Items, func(x client.IssueType) bool { return x.Id == b.Type.Id }) {
		t.Fatalf("Bug isn't beta's: %+v", b.Type)
	}
	if valueOf(b, "Effort") != 3.0 || valueOf(b, "Priority") != nil || valueOf(b, "size") != nil {
		t.Fatalf("values %+v", b.IssueFieldValues)
	}
	if e := get(epicN); e.Type != nil {
		t.Fatalf("beta has no Epic: %+v", e.Type)
	}
}

// TestIssueFieldIndexes: a number field's filter reads its index, and a
// sort's lookup of each issue's value reads the key.
func TestIssueFieldIndexes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	plan := func(sql string) string {
		t.Helper()
		tx, err := h.srv.DB.Super.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		var out json.RawMessage
		if err := tx.QueryRow(ctx, `EXPLAIN (FORMAT JSON) `+sql).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if p := plan(`SELECT issue_id FROM issue_field_values WHERE field_id = ANY(ARRAY['00000000-0000-0000-0000-000000000001'::uuid]) AND number_value BETWEEN 1 AND 5`); !strings.Contains(p, "issue_field_values_number") {
		t.Errorf("the number filter's plan: %s", p)
	}
	if p := plan(`SELECT number_value FROM issue_field_values WHERE issue_id = '00000000-0000-0000-0000-000000000001' AND field_id = '00000000-0000-0000-0000-000000000002'`); !strings.Contains(p, "issue_field_values_pkey") {
		t.Errorf("the sort's lookup: %s", p)
	}
}
