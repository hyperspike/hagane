package security

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/findings"
	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/signals"
	"vouchersecurity.com/codeboard/internal/todos"
)

// todoWorld is the services as the server wires them: a sync, or a
// findings upload, re-checks the claimed todos citing the branch and
// signals their claimants.
type todoWorld struct {
	graphs   *codegraph.Service
	signals  *signals.Service
	todos    *todos.Service
	findings *findings.Service
}

func newTodoWorld(w *world) todoWorld {
	tw := todoWorld{graphs: codegraph.NewService(w.db.App, w.svc), signals: signals.New(w.db.App)}
	tw.todos = todos.New(w.db.App, tw.graphs)
	tw.todos.Signals = tw.signals
	tw.graphs.AfterIngest = tw.todos.AfterIngest
	tw.findings = findings.New(w.db.App, tw.graphs)
	tw.findings.AfterUpload = tw.todos.Recheck
	return tw
}

const (
	fc1 = "1111111111111111111111111111111111111111"
	fc2 = "2222222222222222222222222222222222222222"
)

// todoGraph is a payments graph: a.go has a::F (lines 10-30), and hot.go
// a hotspot hot::P whose file changed in 16 commits.
func todoGraph(complexity int) []codegraph.File {
	return []codegraph.File{
		{Path: "a.go", Language: "go", Nodes: []codegraph.Node{{Key: "a.go", Kind: "file", Name: "a.go"},
			{Key: "a::F", Kind: "function", Name: "F", StartLine: 10, EndLine: 30}}},
		{Path: "hot.go", Language: "go", Nodes: []codegraph.Node{{Key: "hot.go", Kind: "file", Name: "hot.go"},
			{Key: "hot::P", Kind: "function", Name: "P", StartLine: 3, EndLine: 40,
				Attrs: map[string]any{codegraph.AttrComplexity: complexity, codegraph.AttrNesting: 2}}}},
		{Path: codegraph.HistoryPath, Nodes: []codegraph.Node{{Key: codegraph.ChurnKey("hot.go"), Kind: codegraph.ChurnKind,
			Name: "hot.go", Attrs: map[string]any{"file": "hot.go", "commits": 16}}}},
	}
}

func gosec(fs ...findings.Finding) []findings.Run {
	return []findings.Run{{Tool: "gosec", Version: "2.21", Findings: fs}}
}

func g104(line int, level string) findings.Finding {
	return findings.Finding{RuleID: "G104", Level: level, Category: findings.Security, Path: "a.go", StartLine: line,
		Message: "Errors unhandled"}
}

// TestFindingsAndTodoSignals: findings uploaded for a branch replace that
// tool's earlier ones, map to declarations and are listed only to writers;
// a todo can cite one; while it is claimed, an upload or sync that changes
// its check signals the claimant once per change; a maintainer acting on
// the claim tells the claimant too.
func TestFindingsAndTodoSignals(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tw := newTodoWorld(w)
	const scope = "acme/platform/payments"
	laptop := w.register(w.paymentsWriter, "laptop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)
	writer := w.as(w.paymentsWriter, laptop)
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc1, Full: true, Files: todoGraph(20)}); err != nil {
		t.Fatal(err)
	}
	upload := func(p memory.Principal, runs []findings.Run) (findings.UploadResult, error) {
		return tw.findings.Upload(ctx, p, findings.UploadInput{Scope: scope, Ref: "main", Commit: fc1, Runs: runs})
	}
	semgrep := findings.Run{Tool: "semgrep", Findings: []findings.Finding{{RuleID: "sql-concat", Level: findings.LevelError,
		Category: findings.Security, Path: "a.go", StartLine: 40, Message: "SQL built by concatenation"}}}
	if res, err := upload(w.paymentsWriter, append(gosec(g104(12, findings.LevelWarn)), semgrep)); err != nil ||
		len(res.Tools) != 2 || res.Tools[0].Stored != 1 || res.Graph.Repo != "api" {
		t.Fatalf("upload: %+v, %v", res, err)
	}
	list, err := tw.findings.List(ctx, w.paymentsWriter, findings.ListInput{Scope: scope})
	if err != nil || len(list.Findings) != 2 || len(list.Counts) != 2 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	var gosecKey string
	for _, f := range list.Findings {
		if f.Tool == "gosec" {
			gosecKey = f.Key
			if f.Node != "a::F" || f.FoundCommit != fc1 {
				t.Errorf("gosec finding %+v", f)
			}
		} else if f.Node != "" {
			t.Errorf("line 40 is outside every declaration: %+v", f)
		}
	}
	if _, err := tw.findings.List(ctx, w.paymentsReader, findings.ListInput{Scope: scope}); !errors.Is(err, memory.ErrForbidden) {
		t.Errorf("a reader lists findings: %v", err)
	}
	if _, err := tw.findings.List(ctx, w.billingWriter, findings.ListInput{Scope: scope}); err == nil {
		t.Error("another scope's writer lists findings")
	}
	// graph_report, graph_node and graph_affected add findings through
	// Overview and Within: a writer gets them, a reader and another
	// scope's writer get nothing, and no error that says they exist.
	branch := findings.Branch{Scope: scope, Repo: "api", Ref: "main"}
	if o, err := tw.findings.Overview(ctx, w.paymentsWriter, branch, nil); err != nil || o == nil || o.Total == 0 {
		t.Fatalf("a writer's overview: %+v, %v", o, err)
	}
	if in, err := tw.findings.Within(ctx, w.paymentsWriter, branch, []string{"a::F"}, nil); err != nil || in == nil {
		t.Fatalf("a writer's findings within a::F: %+v, %v", in, err)
	}
	for name, p := range map[string]memory.Principal{"a reader": w.paymentsReader, "another scope's writer": w.billingWriter} {
		if o, err := tw.findings.Overview(ctx, p, branch, nil); err != nil || o != nil {
			t.Errorf("%s's overview: %+v, %v", name, o, err)
		}
		if in, err := tw.findings.Within(ctx, p, branch, []string{"a::F"}, []findings.Span{{Path: "a.go"}}); err != nil || in != nil {
			t.Errorf("%s's findings within: %+v, %v", name, in, err)
		}
	}
	if _, err := upload(w.paymentsReader, gosec(g104(12, findings.LevelWarn))); !errors.Is(err, memory.ErrForbidden) {
		t.Errorf("a reader uploads: %v", err)
	}

	// A todo citing the gosec finding, claimed by the laptop agent.
	td, _, err := tw.todos.Create(ctx, writer, todos.CreateInput{Scope: scope,
		Source: &todos.SourceInput{Kind: codegraph.ProblemFinding, Key: gosecKey}})
	if err != nil || !slices.Contains(td.Source.Evidence, "in a::F") {
		t.Fatalf("todo: %+v, %v", td, err)
	}
	if _, err := tw.todos.Claim(ctx, writer, td.ID, 1); err != nil {
		t.Fatal(err)
	}
	if got, err := tw.todos.Get(ctx, w.paymentsReader, td.ID); err != nil || got.Check.Status != todos.CheckUnavailable {
		t.Errorf("a reader's check of a finding todo: %+v, %v", got.Check, err)
	}
	inbox := func() []string {
		t.Helper()
		return inboxSubjects(t, tw.signals, writer)
	}

	// The finding moved within a::F: the same finding, nothing to say.
	if _, err := upload(w.paymentsWriter, gosec(g104(20, findings.LevelWarn))); err != nil {
		t.Fatal(err)
	}
	if got := inbox(); len(got) != 0 {
		t.Fatalf("a moved finding signalled: %v", got)
	}
	// Its severity changed: stale, said once.
	for range 2 {
		if _, err := upload(w.paymentsWriter, gosec(g104(20, findings.LevelError))); err != nil {
			t.Fatal(err)
		}
	}
	if got := inbox(); len(got) != 1 || !strings.HasPrefix(got[0], "Todo evidence changed") {
		t.Fatalf("after a changed severity: %v", got)
	}
	// Gone from the next upload: no longer detected. The semgrep findings
	// stay, since only gosec's are replaced.
	if _, err := upload(w.paymentsWriter, gosec()); err != nil {
		t.Fatal(err)
	}
	if got := inbox(); len(got) != 2 || !strings.HasPrefix(got[1], "Todo problem no longer detected") {
		t.Fatalf("after the finding went: %v", got)
	}
	if list, _ := tw.findings.List(ctx, w.paymentsWriter, findings.ListInput{Scope: scope}); len(list.Findings) != 1 ||
		list.Findings[0].Tool != "semgrep" {
		t.Fatalf("semgrep's findings were replaced too: %+v", list.Findings)
	}

	// A sync: the hotspot a claimed todo cites grew.
	hot, _, err := tw.todos.Create(ctx, writer, todos.CreateInput{Scope: scope,
		Source: &todos.SourceInput{Kind: codegraph.ProblemHotspot, Key: "hot::P"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tw.todos.Claim(ctx, writer, hot.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc2, BaseCommit: fc1, Full: true, Files: todoGraph(25)}); err != nil {
		t.Fatal(err)
	}
	if got := inbox(); len(got) != 3 || !strings.Contains(got[2], "hotspot hot::P") {
		t.Fatalf("after the sync: %v", got)
	}

	// A maintainer takes the claim over: the former claimant is told.
	cur, err := tw.todos.Get(ctx, writer, hot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tw.todos.Claim(ctx, w.as(w.paymentsMaint, maint), hot.ID, cur.Revision); err != nil {
		t.Fatal(err)
	}
	if got := inbox(); len(got) != 4 || got[3] != "Your todo claim was taken over" {
		t.Fatalf("after the takeover: %v", got)
	}
	// The maintainer's own change of their claim tells no one else.
	if got := inboxSubjects(t, tw.signals, w.as(w.paymentsMaint, maint)); len(got) != 0 {
		t.Errorf("the maintainer was signalled: %v", got)
	}
}

// TestFindingForgeryUnderRawSQL: findings are written only as the caller,
// by writers, never changed in place, and read by no one else; todo
// checks are written only by writers, for todos of their own scope.
func TestFindingForgeryUnderRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tw := newTodoWorld(w)
	const scope = "acme/platform/payments"
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc1, Full: true, Files: todoGraph(20)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.findings.Upload(ctx, w.paymentsWriter, findings.UploadInput{Scope: scope, Ref: "main", Commit: fc1,
		Runs: gosec(g104(12, findings.LevelWarn))}); err != nil {
		t.Fatal(err)
	}
	td, _, err := tw.todos.Create(ctx, w.paymentsWriter, todos.CreateInput{Scope: scope, Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	sc := w.scopes[scope]
	exec := func(p memory.Principal, sql string, args ...any) error {
		return w.asApp(p, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() == 0 {
				return errors.New("no rows")
			}
			return err
		})
	}
	count := func(p memory.Principal) int {
		var n int
		_ = w.asApp(p, func(tx pgx.Tx) error { return tx.QueryRow(ctx, "SELECT count(*) FROM code_findings").Scan(&n) })
		return n
	}
	insert := "INSERT INTO code_findings (org_id, scope_id, repo, ref, found_commit, tool, rule_id, severity, category, path, " +
		"fingerprint, uploaded_by) VALUES ($1, $2, 'api', 'main', 'abcdef0', 't', 'r', 'error', 'security', 'a.go', $3, $4)"
	fp := strings.Repeat("0", 32)
	for name, err := range map[string]error{
		"a reader inserting":            exec(w.paymentsReader, insert, sc.OrgID, sc.ID, fp, w.paymentsReader.ID),
		"inserting as someone else":     exec(w.paymentsWriter, insert, sc.OrgID, sc.ID, fp, w.paymentsMaint.ID),
		"inserting in another scope":    exec(w.billingWriter, insert, sc.OrgID, sc.ID, fp, w.billingWriter.ID),
		"changing a finding":            exec(w.paymentsWriter, "UPDATE code_findings SET message = 'x'"),
		"a reader deleting":             exec(w.paymentsReader, "DELETE FROM code_findings"),
		"a reader writing a todo check": exec(w.paymentsReader, "INSERT INTO todo_checks (todo_id, org_id, scope_id, checked_commit, status, digest) VALUES ($1, $2, $3, 'a', 'stale', 'd')", td.ID, sc.OrgID, sc.ID),
		"a check for another scope's todo": exec(w.billingWriter, "INSERT INTO todo_checks (todo_id, org_id, scope_id, checked_commit, status, digest) VALUES ($1, $2, $3, 'a', 'stale', 'd')",
			td.ID, w.scopes["acme/platform/billing"].OrgID, w.scopes["acme/platform/billing"].ID),
	} {
		if err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	if err := exec(w.paymentsWriter, insert, sc.OrgID, sc.ID, fp, w.paymentsWriter.ID); err != nil {
		t.Errorf("a writer inserting as themselves (the control): %v", err)
	}
	// asApp rolls back, so the control left nothing: the upload's one.
	if n := count(w.paymentsWriter); n != 1 {
		t.Errorf("the writer sees %d findings", n)
	}
	for name, p := range map[string]memory.Principal{"reader": w.paymentsReader, "billing writer": w.billingWriter, "globex": w.globexOwner} {
		if n := count(p); n != 0 {
			t.Errorf("%s sees %d findings", name, n)
		}
	}
	// Dropping the branch's graph drops its findings.
	if _, err := tw.graphs.DropGraphs(ctx, w.paymentsMaint, scope, "api", "main"); err != nil {
		t.Fatal(err)
	}
	if n := count(w.paymentsWriter); n != 0 {
		t.Errorf("%d findings outlived their graph", n)
	}
}
