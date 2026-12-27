package server_test

import (
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestCadences: an org's cadence makes numbered iterations, which an
// iteration field that follows it takes (and keeps up with); time on the
// issues in each is summed on the cadence.
func TestCadences(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	start := openapi_types.Date{Time: fixture.Now.Truncate(24 * time.Hour).AddDate(0, 0, -15)} // into the second of 2-week iterations
	d, err := dave.CreateOrgCadenceWithResponse(ctx, "acme", client.CreateCadence{Title: "Sprint", StartDate: start, Weeks: 2})
	want(t, "dave", d, err, 403)
	c, err := alice.CreateOrgCadenceWithResponse(ctx, "acme", client.CreateCadence{Title: "Sprint", StartDate: start, Weeks: 2})
	want(t, "cadence", c, err, 201)
	if c.JSON201.Current == nil || *c.JSON201.Current != 2 || c.JSON201.Ahead != 3 {
		t.Fatalf("cadence %+v", c.JSON201)
	}
	again, err := alice.CreateOrgCadenceWithResponse(ctx, "acme", client.CreateCadence{Title: "Sprint", StartDate: start, Weeks: 1})
	want(t, "same title", again, err, 409)

	pr, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Plans"})
	want(t, "project", pr, err, 201)
	n := pr.JSON201.Number
	f, err := alice.CreateProjectFieldWithResponse(ctx, "acme", n, client.CreateProjectField{Name: "Sprint", DataType: client.ProjectFieldIteration,
		CadenceId: &c.JSON201.Id})
	want(t, "field", f, err, 201)
	cfg := f.JSON201.Configuration
	if cfg == nil || len(cfg.Iterations)+len(cfg.CompletedIterations) != 5 || f.JSON201.CadenceId == nil {
		t.Fatalf("field %+v", f.JSON201)
	}
	g, err := alice.GetOrgCadenceWithResponse(ctx, "acme", c.JSON201.Id)
	want(t, "read", g, err, 200)
	its := *g.JSON200.Iterations
	if len(its) != 5 || its[0].Number != 5 || its[3].Title != "Sprint 2" {
		t.Fatalf("iterations %+v", its)
	}
	ids := map[openapi_types.UUID]bool{}
	for _, it := range append(cfg.Iterations, cfg.CompletedIterations...) {
		ids[it.Id] = true
	}
	for _, it := range its {
		if !ids[it.Id] {
			t.Errorf("the field lacks %s (%s)", it.Title, it.Id)
		}
	}
	text, err := alice.CreateProjectFieldWithResponse(ctx, "acme", n, client.CreateProjectField{Name: "Notes", DataType: client.ProjectFieldText,
		CadenceId: &c.JSON201.Id})
	want(t, "a text field", text, err, 400)
	hand, err := alice.UpdateProjectFieldWithResponse(ctx, "acme", n, f.JSON201.Id, client.UpdateProjectField{
		Configuration: &client.ProjectIterationConfigInput{Duration: ptr(7)}})
	want(t, "by hand", hand, err, 409)

	// An issue in the current sprint, with time: summed on Sprint 2.
	is, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Sprinted"})
	want(t, "issue", is, err, 201)
	item := addIssue(t, alice, n, "site", is.JSON201.Number, 201)
	set, err := alice.UpdateProjectItemWithResponse(ctx, "acme", n, item.Id, client.UpdateProjectItem{Fields: &[]client.SetProjectItemValue{
		{Field: "Sprint", Value: "@current"}}})
	want(t, "@current", set, err, 200)
	e, err := alice.SetIssueEstimateWithResponse(ctx, "acme", "site", is.JSON201.Number, client.SetIssueEstimate{Minutes: 120})
	want(t, "estimate", e, err, 200)
	sp, err := alice.AddIssueTimeWithResponse(ctx, "acme", "site", is.JSON201.Number, client.AddIssueTime{Minutes: 45})
	want(t, "spend", sp, err, 201)
	g, err = dave.GetOrgCadenceWithResponse(ctx, "acme", c.JSON201.Id)
	want(t, "dave reads", g, err, 200)
	if it := (*g.JSON200.Iterations)[3]; it.Number != 2 || it.Issues != 1 || it.EstimateMinutes != 120 || it.SpentMinutes != 45 {
		t.Errorf("sprint 2 %+v", it)
	}

	// Fewer ahead: the field follows at once.
	u, err := alice.UpdateOrgCadenceWithResponse(ctx, "acme", c.JSON201.Id, client.UpdateCadence{Ahead: ptr(1)})
	want(t, "ahead", u, err, 200)
	fl, err := alice.ListProjectFieldsWithResponse(ctx, "acme", n)
	want(t, "fields", fl, err, 200)
	for _, x := range fl.JSON200.Items {
		if x.Id == f.JSON201.Id && len(x.Configuration.Iterations)+len(x.Configuration.CompletedIterations) != 3 {
			t.Errorf("after ahead 1 %+v", x.Configuration)
		}
	}
	if err := h.srv.AdvanceCadences(ctx); err != nil {
		t.Fatal(err)
	}
	del, err := alice.DeleteOrgCadenceWithResponse(ctx, "acme", c.JSON201.Id)
	want(t, "delete", del, err, 204)
	hand, err = alice.UpdateProjectFieldWithResponse(ctx, "acme", n, f.JSON201.Id, client.UpdateProjectField{
		Configuration: &client.ProjectIterationConfigInput{Duration: ptr(7)}})
	want(t, "its own again", hand, err, 200)
}
