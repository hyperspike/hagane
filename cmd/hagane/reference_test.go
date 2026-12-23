package main

import (
	"context"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// TestReferenceWorker: by default the dependency worker fetches every
// ecosystem Codeboard has a fetcher for, from its public registry, and
// imports their advisories; the registries and advisories can be narrowed
// or turned off.
func TestReferenceWorker(t *testing.T) {
	ctx := context.Background()
	ecos := func(w *reference.Worker) []string {
		out := slices.Sorted(maps.Keys(w.Packages))
		if w.Fetcher != nil {
			out = append([]string{reference.EcosystemGo}, out...)
		}
		return out
	}
	unset := func(k string) {
		t.Helper()
		t.Setenv(k, "") // so it's restored after the test
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"HAGANE_GRAPH_REFERENCE_REGISTRIES", "HAGANE_GRAPH_REFERENCE_FETCH", "HAGANE_GRAPH_ADVISORIES",
		"HAGANE_GRAPH_ADVISORIES_URL"} {
		unset(k)
	}
	t.Setenv("HAGANE_BASE_URL", "https://forge.example")

	w, err := referenceWorker(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ecos(w), []string{"go", "cargo", "maven", "npm", "nuget", "pypi"}; !slices.Equal(got, want) {
		t.Errorf("default ecosystems %v, want %v", got, want)
	}
	if w.Advisories == nil || len(w.Advisories.Ecosystems) != 6 || w.Advisories.HTTP == nil {
		t.Errorf("default advisories %+v", w.Advisories)
	}
	if w.Private != "forge.example" {
		t.Errorf("Hagane's own host %q", w.Private)
	}

	t.Setenv("HAGANE_GRAPH_REFERENCE_REGISTRIES", "go=https://proxy.golang.org,pypi=https://pypi.example")
	t.Setenv("HAGANE_GRAPH_ADVISORIES", "off")
	if w, err = referenceWorker(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := ecos(w); !slices.Equal(got, []string{"go", "pypi"}) || w.Advisories != nil {
		t.Errorf("narrowed: %v, advisories %+v", got, w.Advisories)
	}

	t.Setenv("HAGANE_GRAPH_REFERENCE_FETCH", "off")
	unset("HAGANE_GRAPH_ADVISORIES")
	if w, err = referenceWorker(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := ecos(w); len(got) != 0 || w.Advisories != nil {
		t.Errorf("fetching off: %v, advisories %+v", got, w.Advisories)
	}

	t.Setenv("HAGANE_GRAPH_REFERENCE_REGISTRIES", "cobol=https://x.example")
	if _, err := referenceWorker(ctx, nil); err == nil {
		t.Error("an unknown ecosystem was accepted")
	}
}
