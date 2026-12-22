package security

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

func mdFile(path, summary, heading string) codegraph.File {
	sec := path + "::top"
	return codegraph.File{Path: path, Language: "markdown", Nodes: []codegraph.Node{
		{Key: path, Kind: "file", Name: path[strings.LastIndex(path, "/")+1:], Summary: summary},
		{Key: sec, Kind: "section", Name: heading, StartLine: 1, EndLine: 10},
	}, Edges: []codegraph.Edge{{Src: path, Dst: sec, Kind: "contains", Provenance: "extracted", Confidence: 100}}}
}

// TestPortalDecisionGraph: /graph/decisions returns the records, their own
// statuses, the references and supersessions between them, and the memory
// imported from a record only to those who can read that memory.
func TestPortalDecisionGraph(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gs := codegraph.NewService(w.db.App, w.svc)
	a := mdFile("docs/decisions/a.md", "Status: accepted, 2026-01-01.", "Decision: the foundation")
	b := mdFile("docs/decisions/b.md", "Status: superseded by [a](a.md).", "Old idea")
	c := mdFile("docs/decisions/c.md", "Status: proposed", "Decision: builds on a")
	adr := mdFile("docs/adr/2026/0001-x.md", "", "ADR one")
	notes := mdFile("docs/notes/n.md", "Status: accepted", "Not a record")
	c.Edges = append(c.Edges, codegraph.Edge{Src: "docs/decisions/c.md::top", Dst: "docs/decisions/a.md", Kind: "references", Provenance: "extracted", Confidence: 100, Line: 3})
	b.Edges = append(b.Edges, codegraph.Edge{Src: "docs/decisions/b.md::top", Dst: "docs/decisions/c.md", Kind: "references", Provenance: "inferred", Confidence: 60, Line: 4},
		codegraph.Edge{Src: "docs/decisions/b.md::top", Dst: "docs/notes/n.md", Kind: "references", Provenance: "extracted", Confidence: 100, Line: 5})
	if _, err := gs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: "acme/platform/payments", Repo: "api", Ref: "main",
		Commit: strings.Repeat("a", 40), Full: true, Extractor: "codeboard/1", Files: []codegraph.File{a, b, c, adr, notes}}); err != nil {
		t.Fatal(err)
	}
	// a.md was imported as a memory of payments.
	pay := w.scopes["acme/platform/payments"]
	mem := w.mem["acme/platform/payments"]
	if _, err := w.db.Admin.Exec(ctx, `INSERT INTO memory_doc_links (org_id, scope_id, repo_id, path, memory_id, blob, commit)
		SELECT $1, $2, r.id, 'docs/decisions/a.md', $3, $4, $4 FROM code_repos r WHERE r.scope_id = $2 AND r.name = 'api'`,
		pay.OrgID, pay.ID, mem.ID, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}

	url := w.servePortal(portalpkg.Config{})
	type out struct {
		Decisions apigen.DecisionGraph `json:"decisions"`
	}
	get := func(p memory.Principal) (resp, out) {
		r := w.browser(url, p).apiGet("/graph/decisions?" + scopeQuery("acme/platform/payments", "repo", "api", "ref", "main"))
		if r.Status != http.StatusOK {
			return r, out{}
		}
		return r, decode[out](t, r)
	}
	r, got := get(w.paymentsReader)
	if r.Status != http.StatusOK {
		t.Fatalf("reader: %d %s", r.Status, r.Body)
	}
	dg := got.Decisions
	var paths []string
	status := map[string]string{}
	titles := map[string]string{}
	for _, r := range dg.Records {
		paths = append(paths, r.Path)
		status[r.Path], titles[r.Path] = r.Status, r.Title
	}
	if !slices.Equal(paths, []string{"docs/adr/2026/0001-x.md", "docs/decisions/a.md", "docs/decisions/b.md", "docs/decisions/c.md"}) {
		t.Fatalf("records: %v", paths)
	}
	if status["docs/decisions/a.md"] != "accepted" || status["docs/decisions/b.md"] != "superseded" ||
		status["docs/decisions/c.md"] != "proposed" || status["docs/adr/2026/0001-x.md"] != "" {
		t.Errorf("statuses: %v", status)
	}
	if titles["docs/decisions/a.md"] != "the foundation" || titles["docs/decisions/b.md"] != "Old idea" {
		t.Errorf("titles: %v", titles)
	}
	type link struct {
		from, to, kind string
		conf           int
	}
	var links []link
	for _, l := range dg.Links {
		links = append(links, link{l.From, l.To, l.Kind, l.Confidence})
	}
	for _, want := range []link{
		{"docs/decisions/c.md", "docs/decisions/a.md", "references", 100},
		{"docs/decisions/b.md", "docs/decisions/c.md", "references", 60},
		{"docs/decisions/b.md", "docs/decisions/a.md", "superseded_by", 100},
	} {
		if !slices.Contains(links, want) {
			t.Errorf("missing %+v in %+v", want, links)
		}
	}
	if len(links) != 3 {
		t.Errorf("links to non-records: %+v", links)
	}
	for _, r := range dg.Records {
		if r.Path == "docs/decisions/a.md" && (r.MemoryID == nil || *r.MemoryID != mem.ID || r.Trust == "") {
			t.Errorf("imported memory missing: %+v", r)
		}
	}

	// Another project's writer sees neither the graph nor the memory.
	if r, _ := get(w.billingWriter); r.Status != http.StatusNotFound {
		t.Errorf("sibling: %d %s", r.Status, r.Body)
	}
}
