package server_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestProjectValueClearedByNull: a field's value null clears it, as the
// API describes (a card dropped on a board's "No Status" column sends
// that), for a project's field and for an issue's. The request check used
// to refuse the null before the handler saw it.
func TestProjectValueClearedByNull(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Board"})
	want(t, "project", r, err, 201)
	d, err := alice.AddProjectItemWithResponse(ctx, "acme", 1, client.AddProjectItem{Title: ptr("A card"),
		Fields: &[]client.SetProjectItemValue{{Field: "Status", Value: "Done"}}})
	want(t, "a draft in Done", d, err, 201)
	status := func(it client.ProjectItem) string {
		for _, f := range it.Fields {
			if f.Name == "Status" {
				return f.SingleSelectOption.Name
			}
		}
		return ""
	}
	if got := status(*d.JSON201); got != "Done" {
		t.Fatalf("status %q, want Done", got)
	}

	patch := func(path, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPatch, h.ts.URL+"/api/v1"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	code, out := patch("/projects/acme/1/items/"+d.JSON201.Id.String(), `{"fields":[{"field":"Status","value":null}]}`)
	if code != 200 {
		t.Fatalf("clearing Status with null: %d %v", code, out)
	}
	g, err := alice.GetProjectItemWithResponse(ctx, "acme", 1, d.JSON201.Id)
	want(t, "the item", g, err, 200)
	if got := status(*g.JSON200); got != "" {
		t.Fatalf("status %q after null, want none", got)
	}

	// An issue's field values take null the same way: past the request
	// check, the handler answers (here, that there is no such field).
	i := openIssue(t, alice, "widgets", "planned")
	code, out = patch("/repos/acme/widgets/issues/"+strconv.FormatInt(i.Number, 10), `{"issue_field_values":[{"field":"Nope","value":null}]}`)
	if code == 400 && out["code"] == "invalid_request" {
		t.Fatalf("an issue field's null refused by the request check: %v", out)
	}
}
