package server_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestTopics(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	if g, _ := alice.GetTopicsWithResponse(ctx, "acme", "widgets"); g.StatusCode() != 200 || g.JSON200.Topics == nil || len(g.JSON200.Topics) != 0 {
		t.Fatalf("none yet: %d %s", g.StatusCode(), g.Body)
	}
	before, _ := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	p, err := alice.ReplaceTopicsWithResponse(ctx, "acme", "widgets", client.Topics{Topics: []string{"go", "forge", "go", "git.v2"}})
	if err != nil || p.StatusCode() != 200 || !slices.Equal(p.JSON200.Topics, []string{"go", "forge", "git.v2"}) {
		t.Fatalf("replace: %d %s %v", p.StatusCode(), p.Body, err)
	}
	if a := h.srv.Last(t); a.Event != "repo.topics.updated" {
		t.Fatalf("audit %+v", a)
	}
	after, _ := alice.GetRepositoryWithResponse(ctx, "acme", "widgets")
	if !slices.Equal(val(after.JSON200.Topics), []string{"go", "forge", "git.v2"}) ||
		after.HTTPResponse.Header.Get("ETag") == before.HTTPResponse.Header.Get("ETag") {
		t.Fatalf("repo: %s (ETag %s, was %s)", after.Body, after.HTTPResponse.Header.Get("ETag"), before.HTTPResponse.Header.Get("ETag"))
	}
	// Listed with the org's repos too.
	list, _ := alice.ListOrgRepositoriesWithResponse(ctx, "acme", nil)
	for _, r := range list.JSON200.Items {
		if r.Name == "widgets" && len(val(r.Topics)) != 3 {
			t.Errorf("listed: %+v", r)
		}
	}

	many := make([]string, 26)
	for i := range many {
		many[i] = fmt.Sprintf("t%d", i)
	}
	for name, c := range map[string]struct {
		tok    string
		topics []string
		want   int
	}{
		"uppercase":  {fixture.TokenAlice, []string{"Go"}, 400},
		"spaces":     {fixture.TokenAlice, []string{"two words"}, 400},
		"too many":   {fixture.TokenAlice, many, 400},
		"writer bob": {fixture.TokenBob, []string{"x"}, 403},
	} {
		if r, _ := h.as(c.tok).ReplaceTopicsWithResponse(ctx, "acme", "widgets", client.Topics{Topics: c.topics}); r.StatusCode() != c.want {
			t.Errorf("%s: %d %s", name, r.StatusCode(), r.Body)
		}
	}
	if p, _ := alice.ReplaceTopicsWithResponse(ctx, "acme", "widgets", client.Topics{Topics: []string{}}); p.StatusCode() != 200 || len(p.JSON200.Topics) != 0 {
		t.Fatalf("clear: %d %s", p.StatusCode(), p.Body)
	}
}
