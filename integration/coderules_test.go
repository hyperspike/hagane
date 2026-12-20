package integration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/rules"
	"vouchersecurity.com/codeboard/internal/memory"
)

// TestCodeGraphRules: graph_rules checks the rules a graph's own
// .codeboard/rules recorded, against its module graph, and with a
// baseline branch marks the violations that already exist there.
func TestCodeGraphRules(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	goPkg := func(pkg, file string, imports ...string) codegraph.File {
		g := importer(file, "go", false, imports...)
		g.Nodes = append(g.Nodes, codegraph.Node{Key: pkg, Kind: "package", Name: pkg})
		g.Edges = append(g.Edges, codegraph.Edge{Src: pkg, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		return g
	}
	ruleText := "allow db <- svc   # only the service layer opens the database\nforbid db -> svc\nforbid nosuch -> db\n"
	main := []codegraph.File{goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"), goPkg("cmd", "cmd/main.go", "db"), rules.File(ruleText)}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: main})
	feature := append([]codegraph.File{goPkg("api", "api/api.go", "db")}, main...)
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "feature", Extractor: "codeboard/1", Commit: c2, Full: true, Files: feature})

	rep, err := f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{Scope: scope, Ref: "feature"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if s := rep.Summary; s.Rules != 3 || s.Holds != 1 || s.Violated != 1 || s.Invalid != 1 || s.New != 2 {
		t.Fatalf("summary %+v; rules %+v", s, rep.Rules)
	}
	allow := rep.Rules[0]
	if allow.Reason != "only the service layer opens the database" || allow.Total != 2 ||
		allow.Violations[0].From != "api" || allow.Violations[0].Path[0].File != "api/api.go" {
		t.Fatalf("allow rule: %+v", allow)
	}

	base := ""
	rep, err = f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{Scope: scope, Ref: "feature"}, &base, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Baseline == nil || rep.Baseline.Ref != "main" || rep.Summary.New != 1 {
		t.Fatalf("against main: baseline %+v, summary %+v", rep.Baseline, rep.Summary)
	}
	if v := rep.Rules[0].Violations; len(v) != 2 || v[0].From != "api" || v[0].InBaseline || !v[1].InBaseline {
		t.Fatalf("against main, api -> db is new and cmd -> db existing: %+v", v)
	}

	_, r, err := f.graphs.GraphReport(ctx, f.writer, codegraph.GraphRef{Scope: scope, Ref: "feature"})
	if err != nil || r.Rules == nil || r.Rules.Violated != 1 || len(r.Broken) != 2 {
		t.Fatalf("report rules: %+v %+v, %v", r.Rules, r.Broken, err)
	}
	if md := r.Markdown(codegraph.Graph{Repo: "r", Ref: "feature"}); !strings.Contains(md, "## Architecture rules") ||
		!strings.Contains(md, "3 rules: 1 hold, 1 violated, 1 invalid.") {
		t.Fatalf("markdown:\n%s", md)
	}

	outsider := f.member(t, "Billing writer", "acme/platform/billing", memory.RoleWriter, false)
	if _, err := f.graphs.Rules(ctx, outsider, codegraph.GraphRef{Scope: scope}, nil, 0); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}
