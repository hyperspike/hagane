package security

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

// TestFindingStyle: style findings are stored only in a scope that opts
// in; the switch is shown to the scope's members, changed only by a
// maintainer of the scope itself through a browser session (or the
// operator), and turning it off deletes the stored style findings.
func TestFindingStyle(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	tw := newTodoWorld(w)
	const scope = "acme/platform/payments"
	if _, err := tw.graphs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main",
		Extractor: "codeboard/1", Commit: fc1, Full: true, Files: todoGraph(20)}); err != nil {
		t.Fatal(err)
	}
	lint := findings.Finding{RuleID: "ST1003", Level: findings.LevelNote, Category: findings.Style, Path: "a.go", StartLine: 12,
		Message: "should be Id"}
	upload := func() findings.ToolResult {
		t.Helper()
		res, err := tw.findings.Upload(ctx, w.paymentsWriter, findings.UploadInput{Scope: scope, Ref: "main", Commit: fc1,
			Runs: []findings.Run{{Tool: "staticcheck", Findings: []findings.Finding{lint, g104(12, findings.LevelWarn)}}}})
		if err != nil || len(res.Tools) != 1 {
			t.Fatalf("upload: %+v, %v", res, err)
		}
		return res.Tools[0]
	}
	if r := upload(); r.Stored != 1 || r.StyleSkipped != 1 {
		t.Fatalf("style stored while off: %+v", r)
	}

	url := w.servePortal(portalpkg.Config{})
	maint, writer := w.browser(url, w.paymentsMaint), w.browser(url, w.paymentsWriter)
	q := "/scope/finding-style?" + scopeQuery(scope)
	if s := decode[apigen.FindingStyle](t, writer.apiGet(q)); s.Style || s.CanChange {
		t.Fatalf("writer's view: %+v", s)
	}
	on := map[string]any{"scope": scope, "enabled": true}
	wantAPIError(t, "writer enables", writer.api(http.MethodPost, "/scope/finding-style", on), http.StatusForbidden, apigen.ErrorErrorForbidden)
	wantAPIError(t, "maintainer without CSRF", maint.api(http.MethodPost, "/scope/finding-style", on, "X-CSRF-Token", "-"),
		http.StatusForbidden, apigen.ErrorErrorCsrf)
	bearer, auth := bearerBrowser(t, url, w.token(w.paymentsMaint))
	wantAPIError(t, "bearer enables", bearer.api(http.MethodPost, "/scope/finding-style", on, auth...), http.StatusForbidden, apigen.ErrorErrorForbidden)
	wantAPIError(t, "hidden scope", w.browser(url, w.globexOwner).apiGet(q), http.StatusNotFound, apigen.ErrorErrorNotFound)
	if _, err := tw.findings.SetStyle(ctx, w.billingWriter, scope, true); err == nil {
		t.Error("another scope's member turned style on")
	}
	r := maint.api(http.MethodPost, "/scope/finding-style", on)
	if s := decode[apigen.FindingStyle](t, r); r.Status != 200 || !s.Style || !s.CanChange {
		t.Fatalf("enable: %d %+v", r.Status, s)
	}
	if r := upload(); r.Stored != 2 || r.StyleSkipped != 0 {
		t.Fatalf("style not stored while on: %+v", r)
	}
	if l, err := tw.findings.List(ctx, w.paymentsWriter, findings.ListInput{Scope: scope, Category: findings.Style}); err != nil ||
		len(l.Findings) != 1 {
		t.Fatalf("style findings listed: %+v, %v", l, err)
	}

	// Raw SQL: only a maintainer of the scope itself, as themselves.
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
	insert := "INSERT INTO scope_finding_style (scope_id, org_id, enabled_by) VALUES ($1, $2, $3)"
	billing := w.scopes["acme/platform/billing"]
	for name, err := range map[string]error{
		"a writer turning it on":           exec(w.billingWriter, insert, billing.ID, billing.OrgID, w.billingWriter.ID),
		"a maintainer as someone else":     exec(w.paymentsMaint, insert, billing.ID, billing.OrgID, w.paymentsMaint.ID),
		"a writer turning it off":          exec(w.paymentsWriter, "DELETE FROM scope_finding_style WHERE scope_id = $1", sc.ID),
		"another scope's writer seeing it": exec(w.billingWriter, "DELETE FROM scope_finding_style"),
	} {
		if err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}

	// Off again: the stored style findings go.
	r = maint.api(http.MethodPost, "/scope/finding-style", map[string]any{"scope": scope, "enabled": false})
	if s := decode[apigen.FindingStyle](t, r); r.Status != 200 || s.Style {
		t.Fatalf("disable: %d %+v", r.Status, s)
	}
	if l, _ := tw.findings.List(ctx, w.paymentsWriter, findings.ListInput{Scope: scope}); len(l.Findings) != 1 ||
		l.Findings[0].Category == findings.Style {
		t.Fatalf("after disable: %+v", l.Findings)
	}
	// The operator, too.
	if st, err := findings.New(w.db.Operator, nil).SetStyleOperator(ctx, scope, true); err != nil || !st.Style {
		t.Fatalf("operator: %+v, %v", st, err)
	}
}
