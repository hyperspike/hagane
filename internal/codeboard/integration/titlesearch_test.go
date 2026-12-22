package integration

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/search"
)

// TestTrigramTitleRetriever: misspelled and fragmentary queries that
// full-text cannot match still find a memory by its title, and the trigram
// retriever stays out of strict (websearch-operator) queries.
func TestTrigramTitleRetriever(t *testing.T) {
	ctx := context.Background()
	tr := newTree(t)
	p := "acme/platform/payments"
	target := tr.create(t, tr.owner, p, "decision", "Session lifetime policy", "tokens expire after eight hours")
	other := tr.create(t, tr.owner, p, "fact", "Idempotency keys", "retries reuse the request key")
	tr.create(t, tr.owner, p, "lesson", "Coffee machine", "it is on floor three")

	// Typos: no lexeme matches, so full-text alone finds nothing.
	const typo = "sesion lifetme"
	if got := tr.find(t, tr.owner, search.Input{Scope: p, Query: typo, Mode: search.ModeFullText}); len(got) != 0 {
		t.Fatalf("full-text matched the misspelled query: %v", ids(got))
	}
	res, err := tr.search.Search(ctx, tr.owner, search.Input{Scope: p, Query: typo})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) == 0 || res.Results[0].ID != target.ID ||
		!slices.Equal(res.Results[0].Retrievers, []string{search.RetrieverTrigram}) {
		t.Fatalf("hybrid with typos: %+v", res.Results)
	}
	if !slices.Contains(res.Meta.Retrievers, search.RetrieverTrigram) {
		t.Fatalf("meta.retrievers should list trigram: %v", res.Meta.Retrievers)
	}
	if s := res.Results[0].Score; s <= 0 || s > 1 {
		t.Fatalf("score out of range: %v", s)
	}

	// A fragment of a longer word.
	if got := tr.find(t, tr.owner, search.Input{Scope: p, Query: "idempot", Mode: search.ModeTrigram}); len(got) != 1 || got[0].ID != other.ID {
		t.Fatalf("fragment: %v", ids(got))
	}
	// Kind filter applies to the trigram retriever too.
	if got := tr.find(t, tr.owner, search.Input{Scope: p, Query: typo, Mode: search.ModeTrigram, Kinds: []string{"fact"}}); len(got) != 0 {
		t.Fatalf("kind filter ignored: %v", ids(got))
	}
	// Unrelated and too-short queries find nothing.
	for _, q := range []string{"zzqxwv", "ab"} {
		if got := tr.find(t, tr.owner, search.Input{Scope: p, Query: q, Mode: search.ModeTrigram}); len(got) != 0 {
			t.Errorf("%q matched %v", q, ids(got))
		}
	}

	// Websearch operators keep strict full-text semantics: no trigram.
	res, err = tr.search.Search(ctx, tr.owner, search.Input{Scope: p, Query: `"session lifetime" -coffee`})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Meta.Retrievers, search.RetrieverTrigram) {
		t.Fatalf("trigram ran for a websearch query: %v", res.Meta.Retrievers)
	}

	var ve *memory.ValidationError
	if _, err := tr.search.Search(ctx, tr.owner, search.Input{Scope: p, Query: typo, Mode: "fuzzy"}); !errors.As(err, &ve) {
		t.Fatalf("unknown mode: err = %v, want a validation error", err)
	}
}
