package integration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rules"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/todos"
)

// TestTodos: todos cite problems the graph found (a rule violation, an
// import cycle, a hotspot), one per problem; claims are exclusive and need
// the revision read; each read checks the cited problem against the
// branch's graph now, saying stale when its facts changed and
// no_longer_detected when it is gone; finding a done problem again
// reopens its todo (docs/decisions/todos.md).
func TestTodos(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	svc := todos.New(f.pool, f.graphs)
	other := f.member(t, "Second writer", scope, memory.RoleWriter, false)
	reader := f.member(t, "Payments reader", scope, memory.RoleReader, false)

	goPkg := func(pkg, file string, imports ...string) codegraph.File {
		g := importer(file, "go", false, imports...)
		g.Nodes = append(g.Nodes, codegraph.Node{Key: pkg, Kind: "package", Name: pkg})
		g.Edges = append(g.Edges, codegraph.Edge{Src: pkg, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		return g
	}
	hot := func(complexity int) []codegraph.File {
		return []codegraph.File{
			{Path: "hot.go", Language: "go", Nodes: []codegraph.Node{{Key: "hot.go", Kind: "file", Name: "hot.go"},
				{Key: "hot::Parse", Kind: "function", Name: "Parse", StartLine: 3, EndLine: 40,
					Attrs: map[string]any{codegraph.AttrComplexity: complexity, codegraph.AttrNesting: 3}}}},
			{Path: codegraph.HistoryPath, Nodes: []codegraph.Node{{Key: codegraph.ChurnKey("hot.go"), Kind: codegraph.ChurnKind,
				Name: "hot.go", Attrs: map[string]any{"file": "hot.go", "commits": 16}}}},
		}
	}
	// commit is the graph at a commit: cmd imports db from cmdFile; a and
	// b import each other when cycle is set.
	base := ""
	commit := func(c, cmdFile string, cycle bool, complexity int) {
		files := []codegraph.File{goPkg("db", "db/db.go"), goPkg("svc", "svc/svc.go", "db"), goPkg("cmd", cmdFile, "db"),
			goPkg("a", "a/a.go", "b"), rules.File("allow db <- svc   # only the service layer opens the database\n")}
		if cycle {
			files = append(files, goPkg("b", "b/b.go", "a"))
		} else {
			files = append(files, goPkg("b", "b/b.go"))
		}
		f.ingest(t, f.writer, codegraph.IngestInput{Commit: c, BaseCommit: base, Full: true, Files: append(files, hot(complexity)...)})
		base = c
	}
	commit(c1, "cmd/main.go", true, 20)

	rep, err := f.graphs.Rules(ctx, f.writer, codegraph.GraphRef{Scope: scope}, nil, 0)
	if err != nil || len(rep.Rules) != 1 || len(rep.Rules[0].Violations) != 1 {
		t.Fatalf("rules: %+v, %v", rep, err)
	}
	ruleKey := rep.Rules[0].Violations[0].Key

	create := func(p memory.Principal, kind, key string) (todos.Todo, string, error) {
		return svc.Create(ctx, p, todos.CreateInput{Scope: scope, Source: &todos.SourceInput{Kind: kind, Key: key}})
	}
	rule, outcome, err := create(f.writer, codegraph.ProblemRule, ruleKey)
	if err != nil || outcome != todos.Created {
		t.Fatalf("create rule todo: %s, %v", outcome, err)
	}
	if !strings.Contains(rule.Title, "cmd -> db") || rule.Source.FoundCommit != c1 || rule.Source.Reason == "" ||
		rule.Check == nil || rule.Check.Status != todos.CheckCurrent || rule.Revision != 1 || rule.CreatedBy.Name != "Payments writer" {
		t.Fatalf("rule todo %+v, check %+v", rule, rule.Check)
	}
	if again, outcome, err := create(other, codegraph.ProblemRule, ruleKey); err != nil || outcome != todos.Existing || again.ID != rule.ID {
		t.Fatalf("one todo per problem: %s %v %v", outcome, again.ID, err)
	}
	var ve *memory.ValidationError
	if _, _, err := create(f.writer, codegraph.ProblemRule, "nonsense"); !errors.As(err, &ve) {
		t.Fatalf("unknown key: %v", err)
	}
	if _, _, err := create(f.writer, "lint", "x"); !errors.As(err, &ve) {
		t.Fatalf("unknown kind: %v", err)
	}
	cycle, _, err := create(f.writer, codegraph.ProblemCycle, codegraph.CycleKey([]string{"a", "b"}))
	if err != nil || !slices.Equal(cycle.Source.Subjects, []string{"a", "b"}) {
		t.Fatalf("cycle todo %+v, %v", cycle, err)
	}
	hotspot, _, err := create(f.writer, codegraph.ProblemHotspot, "hot::Parse")
	if err != nil || !slices.Contains(hotspot.Source.Evidence, "complexity 20") {
		t.Fatalf("hotspot todo %+v, %v", hotspot, err)
	}
	plain, _, err := svc.Create(ctx, f.writer, todos.CreateInput{Scope: scope, Title: "write the release notes"})
	if err != nil || plain.Source != nil {
		t.Fatalf("plain todo %+v, %v", plain, err)
	}
	if _, _, err := svc.Create(ctx, reader, todos.CreateInput{Scope: scope, Title: "x"}); !errors.Is(err, memory.ErrForbidden) {
		t.Fatalf("a reader creating: %v", err)
	}

	// Claims are exclusive and need the revision read.
	claimed, err := svc.Claim(ctx, f.writer, rule.ID, 1)
	if err != nil || claimed.Status != todos.StatusClaimed || claimed.Revision != 2 || claimed.ClaimedBy.Name != "Payments writer" {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}
	var ce *todos.ConflictError
	if _, err := svc.Claim(ctx, f.writer, rule.ID, 1); !errors.As(err, &ce) || ce.Current != 2 {
		t.Fatalf("stale revision: %v", err)
	}
	var cl *todos.ClaimedError
	if _, err := svc.Claim(ctx, other, rule.ID, 2); !errors.As(err, &cl) || cl.By.Name != "Payments writer" {
		t.Fatalf("someone else's claim: %v", err)
	}
	if _, err := svc.Complete(ctx, other, rule.ID, 2, "done"); !errors.As(err, &cl) {
		t.Fatalf("completing someone else's claim: %v", err)
	}
	if _, err := svc.Claim(ctx, reader, plain.ID, 1); !errors.Is(err, memory.ErrForbidden) {
		t.Fatalf("a reader claiming: %v", err)
	}
	if mine, err := svc.List(ctx, f.writer, todos.ListInput{Scope: scope, Mine: true}); err != nil || len(mine) != 1 || mine[0].ID != rule.ID {
		t.Fatalf("mine: %+v, %v", mine, err)
	}

	// The code moves on: the violating import is in another file, the
	// cycle is gone, and the hotspot grew.
	commit(c2, "cmd/run.go", false, 25)
	list, err := svc.List(ctx, reader, todos.ListInput{Scope: scope})
	if err != nil || len(list) != 4 {
		t.Fatalf("list: %d, %v", len(list), err)
	}
	checks := map[string]*todos.Check{}
	for _, td := range list {
		if td.Source != nil {
			checks[td.Source.Kind] = td.Check
		}
	}
	if c := checks[codegraph.ProblemRule]; c == nil || c.Status != todos.CheckStale || c.Commit != c2 ||
		!slices.Equal(c.Added, []string{"cmd/run.go: cmd imports db"}) || !slices.Equal(c.Removed, []string{"cmd/main.go: cmd imports db"}) {
		t.Errorf("rule check %+v", c)
	}
	if c := checks[codegraph.ProblemCycle]; c == nil || c.Status != todos.CheckGone {
		t.Errorf("cycle check %+v", c)
	}
	if c := checks[codegraph.ProblemHotspot]; c == nil || c.Status != todos.CheckStale || !slices.Equal(c.Added, []string{"complexity 25"}) {
		t.Errorf("hotspot check %+v", c)
	}

	// Done, then found again: the same todo reopens.
	done, err := svc.Complete(ctx, f.writer, cycle.ID, 1, "b no longer imports a")
	if err != nil || done.Status != todos.StatusDone || done.CompletedBy == nil || done.Resolution == "" {
		t.Fatalf("complete: %+v, %v", done, err)
	}
	if _, _, err := create(f.writer, codegraph.ProblemCycle, "a,b"); !errors.As(err, &ve) {
		t.Fatalf("a problem the graph does not have: %v", err)
	}
	commit(c3, "cmd/run.go", true, 25)
	back, outcome, err := create(other, codegraph.ProblemCycle, "a,b")
	if err != nil || outcome != todos.Reopened || back.ID != cycle.ID || back.Status != todos.StatusOpen ||
		back.Source.FoundCommit != c3 || back.CompletedBy != nil || back.Check.Status != todos.CheckCurrent {
		t.Fatalf("reopen: %s %+v, %v", outcome, back, err)
	}

	// Releasing a claim, and editing.
	rel, err := svc.Update(ctx, f.writer, rule.ID, 2, todos.UpdateInput{Status: todos.StatusOpen})
	if err != nil || rel.Status != todos.StatusOpen || rel.ClaimedBy != nil || rel.Revision != 3 {
		t.Fatalf("release: %+v, %v", rel, err)
	}
	title := "move cmd's database access behind svc"
	if ed, err := svc.Update(ctx, other, rule.ID, 3, todos.UpdateInput{Title: &title}); err != nil || ed.Title != title {
		t.Fatalf("edit: %+v, %v", ed, err)
	}
	var se *memory.SecretError
	secret := "token ghp_" + strings.Repeat("a", 36)
	if _, err := svc.Update(ctx, other, rule.ID, 4, todos.UpdateInput{Body: &secret}); !errors.As(err, &se) {
		t.Fatalf("a secret in the body: %v", err)
	}

	outsider := f.member(t, "Billing writer", "acme/platform/billing", memory.RoleWriter, false)
	if _, err := svc.Get(ctx, outsider, rule.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("another scope's todo: %v", err)
	}
	if _, err := svc.List(ctx, outsider, todos.ListInput{Scope: scope}); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("another scope's list: %v", err)
	}
}
