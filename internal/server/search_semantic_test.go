package server_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuesem"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// synonyms is the fake provider with some words read as others: a
// paraphrase shares no words with what it means, but embeds the same.
type synonyms struct {
	*embeddings.Fake
	as map[string]string
}

func (s synonyms) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([]string, len(texts))
	for i, t := range texts {
		w := strings.Fields(strings.ToLower(t))
		for j, x := range w {
			if y, ok := s.as[x]; ok {
				w[j] = y
			}
		}
		out[i] = strings.Join(w, " ")
	}
	return s.Fake.Embed(ctx, out)
}

// TestSearchIssuesByMeaning: issues are found by meaning once embedded,
// as they are by words, under the same filters and permissions; an
// issue's likely duplicates are those closest to it.
func TestSearchIssuesByMeaning(t *testing.T) {
	t.Parallel()
	gdb := testdb.NewDB(t)
	prov := synonyms{embeddings.NewFake("issues-test", 64), map[string]string{"panic": "crash", "panics": "crash"}}
	if err := embeddings.AddModel(ctx, gdb.Admin, prov.Model(), false); err != nil {
		t.Fatal(err)
	}
	sem := &issuesem.Searcher{Pool: gdb.App, Provider: prov, MinSimilarity: 0.3}
	f := servertest.NewWithIssueSemantic(t, sem)
	ts := httptest.NewServer(newConformance(t).wrap(server.New(f.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: f, ts: ts}
	far := time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC) // past every fixture write
	emb := &issuesem.Embedder{Hagane: f.DB.App, Graph: gdb.Worker, Provider: prov, Now: func() time.Time { return far }}
	embed := func() {
		t.Helper()
		for {
			n, err := emb.Step(ctx)
			if err != nil {
				t.Fatalf("embed: %v", err)
			}
			if n == 0 {
				return
			}
		}
	}
	bob, dave := h.as(fixture.TokenBob), h.as(fixture.TokenDave)

	r1, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Crash when frobbing",
		Body: ptr("It runs out of memory.")})
	want(t, "widgets issue", r1, err, 201)
	r2, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Typo on the front page"})
	want(t, "site issue", r2, err, 201)
	f.Advance(time.Minute)
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Stop the crash when frobbing",
		Head: "feature/x", Base: "main"})
	want(t, "a pull request", pr, err, 201)

	issues := func(c *client.ClientWithResponses, q string, wantHits ...string) {
		t.Helper()
		r, err := c.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
		want(t, "search "+q, r, err, 200)
		var got []string
		for _, it := range r.JSON200.Items {
			got = append(got, fmt.Sprintf("%s#%d", it.Repository.Name, it.Number))
		}
		if !slices.Equal(got, wantHits) || r.JSON200.TotalCount != len(wantHits) {
			t.Fatalf("%q: got %v (total %d), want %v", q, got, r.JSON200.TotalCount, wantHits)
		}
	}
	similar := func(c *client.ClientWithResponses, repo string, n client.IssueNumberParam, pending bool, wantHits ...string) {
		t.Helper()
		r, err := c.ListSimilarIssuesWithResponse(ctx, "acme", repo, n, nil)
		want(t, "similar", r, err, 200)
		var got []string
		for _, it := range r.JSON200.Items {
			got = append(got, fmt.Sprintf("%s#%d", it.Repository.Name, it.Number))
		}
		if !slices.Equal(got, wantHits) || r.JSON200.Pending != pending {
			t.Fatalf("like %s#%d: got %v (pending %v), want %v (pending %v)", repo, n, got, r.JSON200.Pending, wantHits, pending)
		}
	}

	// Before the embedder has run, only words find them.
	issues(bob, "panic")
	similar(bob, "widgets", 1, true)

	embed()
	issues(bob, "panic", "widgets#1", "widgets#2") // by meaning alone, most alike first
	issues(bob, "panic is:issue", "widgets#1")     // and the filters still apply
	issues(bob, "panic repo:acme/site")
	issues(dave, "panic")                             // dave can't read widgets
	issues(bob, "frobbing", "widgets#2", "widgets#1") // found both ways, counted once
	issues(bob, "panics sort:created")                // a sort other than best match is by words alone
	similar(bob, "widgets", 1, false, "widgets#2")
	sem.MinLike = 0.99 // its own floor, which a query's matches don't have
	similar(bob, "widgets", 1, false)
	issues(bob, "panic is:issue", "widgets#1")
	sem.MinLike = 0
	similar(dave, "site", 1, false) // nothing like it that dave can read
	r, err := h.as(fixture.TokenBobReadOnly).ListSimilarIssuesWithResponse(ctx, "acme", "widgets", 1, nil)
	want(t, "similar without issue read", r, err, 403)

	// Only what changed is embedded again.
	f.Advance(time.Minute)
	u, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 1, client.UpdateIssue{Title: ptr("Slow when frobbing")})
	want(t, "retitle", u, err, 200)
	calls := prov.Calls() // searches embed their queries too
	embed()
	if got := prov.Calls() - calls; got != 1 {
		t.Errorf("re-embedded in %d calls, want 1", got)
	}
	issues(bob, "panic", "widgets#2")
	calls = prov.Calls()
	embed()
	if got := prov.Calls() - calls; got != 0 {
		t.Errorf("an embedder caught up embedded again: %d calls", got)
	}
}
