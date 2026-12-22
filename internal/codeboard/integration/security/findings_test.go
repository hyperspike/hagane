package security

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// findingsWorld is the graph and findings services on the app role.
type findingsWorld struct {
	graphs   *codegraph.Service
	findings *findings.Service
}

func newFindingsWorld(w *world) findingsWorld {
	tw := findingsWorld{graphs: codegraph.NewService(w.db.App)}
	tw.findings = findings.New(w.db.App, tw.graphs)
	return tw
}

const (
	fc1 = "1111111111111111111111111111111111111111"
	fc2 = "2222222222222222222222222222222222222222"
)

// findingsGraph is a payments graph: a.go has a::F (lines 10-30), and hot.go
// a hotspot hot::P whose file changed in 16 commits.
func findingsGraph(complexity int) []codegraph.File {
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

// TestFindings: findings uploaded for a branch replace that tool's earlier
// ones, map to declarations and are listed only to writers.
func TestFindings(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tw := newFindingsWorld(w)
	const scope = "acme/platform/payments"
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{RepoID: testdb.RepoID(scope), OrgID: testdb.OrgID(scope), Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc1, Full: true, Files: findingsGraph(20)}); err != nil {
		t.Fatal(err)
	}
	upload := func(p access.Caller, runs []findings.Run) (findings.UploadResult, error) {
		return tw.findings.Upload(ctx, p, findings.UploadInput{RepoID: testdb.RepoID(scope), Ref: "main", Commit: fc1, Runs: runs})
	}
	semgrep := findings.Run{Tool: "semgrep", Findings: []findings.Finding{{RuleID: "sql-concat", Level: findings.LevelError,
		Category: findings.Security, Path: "a.go", StartLine: 40, Message: "SQL built by concatenation"}}}
	if res, err := upload(w.paymentsWriter, append(gosec(g104(12, findings.LevelWarn)), semgrep)); err != nil ||
		len(res.Tools) != 2 || res.Tools[0].Stored != 1 || res.Graph.Repo != "api" {
		t.Fatalf("upload: %+v, %v", res, err)
	}
	list, err := tw.findings.List(ctx, w.paymentsWriter, findings.ListInput{RepoID: testdb.RepoID(scope)})
	if err != nil || len(list.Findings) != 2 || len(list.Counts) != 2 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	for _, f := range list.Findings {
		if f.Tool == "gosec" {
			if f.Node != "a::F" || f.FoundCommit != fc1 {
				t.Errorf("gosec finding %+v", f)
			}
		} else if f.Node != "" {
			t.Errorf("line 40 is outside every declaration: %+v", f)
		}
	}
	if _, err := tw.findings.List(ctx, w.paymentsReader, findings.ListInput{RepoID: testdb.RepoID(scope)}); !errors.Is(err, access.ErrForbidden) {
		t.Errorf("a reader lists findings: %v", err)
	}
	if _, err := tw.findings.List(ctx, w.billingWriter, findings.ListInput{RepoID: testdb.RepoID(scope)}); err == nil {
		t.Error("another scope's writer lists findings")
	}
	// graph_report, graph_node and graph_affected add findings through
	// Overview and Within: a writer gets them, a reader and another
	// scope's writer get nothing, and no error that says they exist.
	branch := findings.Branch{RepoID: testdb.RepoID(scope), Ref: "main"}
	if o, err := tw.findings.Overview(ctx, w.paymentsWriter, branch, nil); err != nil || o == nil || o.Total == 0 {
		t.Fatalf("a writer's overview: %+v, %v", o, err)
	}
	if in, err := tw.findings.Within(ctx, w.paymentsWriter, branch, []string{"a::F"}, nil); err != nil || in == nil {
		t.Fatalf("a writer's findings within a::F: %+v, %v", in, err)
	}
	for name, p := range map[string]access.Caller{"a reader": w.paymentsReader, "another scope's writer": w.billingWriter} {
		if o, err := tw.findings.Overview(ctx, p, branch, nil); err != nil || o != nil {
			t.Errorf("%s's overview: %+v, %v", name, o, err)
		}
		if in, err := tw.findings.Within(ctx, p, branch, []string{"a::F"}, []findings.Span{{Path: "a.go"}}); err != nil || in != nil {
			t.Errorf("%s's findings within: %+v, %v", name, in, err)
		}
	}
	if _, err := upload(w.paymentsReader, gosec(g104(12, findings.LevelWarn))); !errors.Is(err, access.ErrForbidden) {
		t.Errorf("a reader uploads: %v", err)
	}

	// Gone from the next upload: the semgrep findings stay, since only
	// gosec's are replaced.
	if _, err := upload(w.paymentsWriter, gosec()); err != nil {
		t.Fatal(err)
	}
	if list, _ := tw.findings.List(ctx, w.paymentsWriter, findings.ListInput{RepoID: testdb.RepoID(scope)}); len(list.Findings) != 1 ||
		list.Findings[0].Tool != "semgrep" {
		t.Fatalf("semgrep's findings were replaced too: %+v", list.Findings)
	}
}

// TestFindingForgeryUnderRawSQL: findings are written only as the caller,
// by writers, never changed in place, and read by no one else.
func TestFindingForgeryUnderRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tw := newFindingsWorld(w)
	const scope = "acme/platform/payments"
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{RepoID: testdb.RepoID(scope), OrgID: testdb.OrgID(scope), Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc1, Full: true, Files: findingsGraph(20)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.findings.Upload(ctx, w.paymentsWriter, findings.UploadInput{RepoID: testdb.RepoID(scope), Ref: "main", Commit: fc1,
		Runs: gosec(g104(12, findings.LevelWarn))}); err != nil {
		t.Fatal(err)
	}
	sc := w.scopes[scope]
	exec := func(p access.Caller, sql string, args ...any) error {
		return w.asApp(p, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() == 0 {
				return errors.New("no rows")
			}
			return err
		})
	}
	count := func(p access.Caller) int {
		var n int
		_ = w.asApp(p, func(tx pgx.Tx) error { return tx.QueryRow(ctx, "SELECT count(*) FROM code_findings").Scan(&n) })
		return n
	}
	insert := "INSERT INTO code_findings (org_id, repo_id, ref, found_commit, tool, rule_id, severity, category, path, " +
		"fingerprint, uploaded_by) VALUES ($1, $2, 'main', 'abcdef0', 't', 'r', 'error', 'security', 'a.go', $3, $4)"
	fp := strings.Repeat("0", 32)
	for name, err := range map[string]error{
		"a reader inserting":         exec(w.paymentsReader, insert, sc.OrgID, sc.ID, fp, w.paymentsReader.ID),
		"inserting as someone else":  exec(w.paymentsWriter, insert, sc.OrgID, sc.ID, fp, w.paymentsMaint.ID),
		"inserting in another scope": exec(w.billingWriter, insert, sc.OrgID, sc.ID, fp, w.billingWriter.ID),
		"changing a finding":         exec(w.paymentsWriter, "UPDATE code_findings SET message = 'x'"),
		"a reader deleting":          exec(w.paymentsReader, "DELETE FROM code_findings"),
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
	for name, p := range map[string]access.Caller{"reader": w.paymentsReader, "billing writer": w.billingWriter, "globex": w.globexOwner} {
		if n := count(p); n != 0 {
			t.Errorf("%s sees %d findings", name, n)
		}
	}
	// Dropping the branch's graph drops its findings.
	if _, err := tw.graphs.DropGraphs(ctx, w.paymentsMaint, testdb.RepoID(scope), "main"); err != nil {
		t.Fatal(err)
	}
	if n := count(w.paymentsWriter); n != 0 {
		t.Errorf("%d findings outlived their graph", n)
	}
}

// TestFindingHistoryForgeryUnderRawSQL: the findings history is as
// guarded as the findings: only writers read it, an upload is logged only
// as oneself, a change only under one's own upload, rows never change, and
// dropping the graph drops it.
func TestFindingHistoryForgeryUnderRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tw := newFindingsWorld(w)
	const scope = "acme/platform/payments"
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{RepoID: testdb.RepoID(scope), OrgID: testdb.OrgID(scope), Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc1, Full: true, Files: findingsGraph(20)}); err != nil {
		t.Fatal(err)
	}
	for _, line := range []int{12, 40} { // the second upload fixes one, introduces another
		if _, err := tw.findings.Upload(ctx, w.paymentsWriter, findings.UploadInput{RepoID: testdb.RepoID(scope), Ref: "main", Commit: fc1,
			Runs: gosec(g104(line, findings.LevelWarn))}); err != nil {
			t.Fatal(err)
		}
	}
	sc := w.scopes[scope]
	exec := func(p access.Caller, sql string, args ...any) error {
		return w.asApp(p, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() == 0 {
				return errors.New("no rows")
			}
			return err
		})
	}
	count := func(p access.Caller, table string) int {
		var n int
		_ = w.asApp(p, func(tx pgx.Tx) error { return tx.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n) })
		return n
	}
	var upload int64
	if err := w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT max(id) FROM code_finding_uploads").Scan(&upload)
	}); err != nil {
		t.Fatal(err)
	}
	logUpload := "INSERT INTO code_finding_uploads (org_id, repo_id, ref, tool, commit_sha, findings, introduced, fixed, " +
		"baseline, uploaded_by) VALUES ($1, $2, 'main', 't', 'abcdef0', 0, 0, 0, false, $3)"
	logChange := "INSERT INTO code_finding_changes (upload_id, org_id, repo_id, change, fingerprint, rule_id, severity, category, path) " +
		"VALUES ($1, $2, $3, 'fixed', $4, 'r', 'error', 'security', 'a.go')"
	fp := strings.Repeat("1", 32)
	for name, err := range map[string]error{
		"a reader logging an upload":              exec(w.paymentsReader, logUpload, sc.OrgID, sc.ID, w.paymentsReader.ID),
		"logging an upload as someone else":       exec(w.paymentsWriter, logUpload, sc.OrgID, sc.ID, w.paymentsMaint.ID),
		"logging an upload in another scope":      exec(w.billingWriter, logUpload, sc.OrgID, sc.ID, w.billingWriter.ID),
		"a change under someone else's upload":    exec(w.paymentsMaint, logChange, upload, sc.OrgID, sc.ID, fp),
		"a reader logging a change":               exec(w.paymentsReader, logChange, upload, sc.OrgID, sc.ID, fp),
		"rewriting an upload":                     exec(w.paymentsWriter, "UPDATE code_finding_uploads SET fixed = 0"),
		"rewriting a change":                      exec(w.paymentsWriter, "UPDATE code_finding_changes SET change = 'introduced'"),
		"a reader deleting the history":           exec(w.paymentsReader, "DELETE FROM code_finding_uploads"),
		"another scope's writer deleting history": exec(w.billingWriter, "DELETE FROM code_finding_changes"),
	} {
		if err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	if err := exec(w.paymentsWriter, logChange, upload, sc.OrgID, sc.ID, fp); err != nil {
		t.Errorf("a change under one's own upload (the control): %v", err)
	}
	if n, m := count(w.paymentsWriter, "code_finding_uploads"), count(w.paymentsWriter, "code_finding_changes"); n != 2 || m != 2 {
		t.Errorf("the writer sees %d uploads and %d changes, want 2 and 2", n, m)
	}
	for name, p := range map[string]access.Caller{"reader": w.paymentsReader, "billing writer": w.billingWriter, "globex": w.globexOwner} {
		if n, m := count(p, "code_finding_uploads"), count(p, "code_finding_changes"); n+m != 0 {
			t.Errorf("%s sees %d uploads and %d changes", name, n, m)
		}
	}
	// The history keeps a tool's last 100 uploads on the branch.
	for i := range 100 {
		if _, err := tw.findings.Upload(ctx, w.paymentsWriter, findings.UploadInput{RepoID: testdb.RepoID(scope), Ref: "main", Commit: fc1,
			Runs: gosec(g104([]int{12, 40}[i%2], findings.LevelWarn))}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(w.paymentsWriter, "code_finding_uploads"); n != 100 {
		t.Errorf("%d uploads kept, want 100", n)
	}
	// The 100 kept are the loop's, each fixing one and introducing one.
	if m := count(w.paymentsWriter, "code_finding_changes"); m != 100*2 {
		t.Errorf("%d changes kept, want the kept uploads' 200", m)
	}
	if _, err := tw.graphs.DropGraphs(ctx, w.paymentsMaint, testdb.RepoID(scope), "main"); err != nil {
		t.Fatal(err)
	}
	if n, m := count(w.paymentsWriter, "code_finding_uploads"), count(w.paymentsWriter, "code_finding_changes"); n+m != 0 {
		t.Errorf("%d uploads and %d changes outlived their graph", n, m)
	}
}
