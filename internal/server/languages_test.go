package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestLanguages: a repo's languages by bytes, prose left out; an empty
// repo has none; someone who can't read it gets a 404.
func TestLanguages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.GetLanguagesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "languages", r, err, 200)
	if l := r.JSON200.Languages; len(l) != 1 || l[0].Name != "Go" || l[0].Share != 1 || l[0].Bytes <= 0 {
		t.Fatalf("widgets: %+v", l)
	}
	if r.HTTPResponse.Header.Get("ETag") == "" {
		t.Fatal("no ETag")
	}
	ref := "main"
	if r, err := alice.GetLanguagesWithResponse(ctx, "acme", "widgets", &client.GetLanguagesParams{Ref: &ref}); err != nil || r.StatusCode() != 200 || len(r.JSON200.Languages) != 1 {
		t.Fatalf("at main: %v %d", err, r.StatusCode())
	}
	c, err := alice.CreateUserRepositoryWithResponse(ctx, &client.CreateUserRepositoryParams{IdempotencyKey: ptr(client.IdempotencyKeyParam("langs-blank"))}, client.CreateRepository{Name: "blank", Visibility: ptr(client.Private)})
	want(t, "an empty repo", c, err, 201)
	e, err := alice.GetLanguagesWithResponse(ctx, "alice", "blank", nil)
	want(t, "an empty repo's languages", e, err, 200)
	if len(e.JSON200.Languages) != 0 {
		t.Fatalf("blank: %+v", e.JSON200.Languages)
	}
	n, err := h.as(fixture.TokenCarol).GetLanguagesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "carol, who can't read widgets", n, err, 404)
}
