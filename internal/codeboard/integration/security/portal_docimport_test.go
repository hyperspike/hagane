package security

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// TestPortalDocImports: the decision-import switch is shown to everyone who
// can read the scope but changed only by its maintainer, through a browser
// session; imported memories say where they came from; and a supersession
// an imported record asks for waits in the review queue until a maintainer
// applies it there.
func TestPortalDocImports(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	ingestSmallGraph(t, codegraph.NewService(w.db.App, w.svc), w.paymentsWriter, scope, "main", strings.Repeat("a", 40), nil)
	src := sourcepolicy.New(w.db.App, sourcepolicy.Deployment{})
	url := w.servePortal(portalpkg.Config{})
	maint, writer := w.browser(url, w.paymentsMaint), w.browser(url, w.paymentsWriter)
	q := "/scope/doc-imports?" + scopeQuery(scope)

	// Off by default; the writer sees it but may not change it.
	if s := decode[apigen.DocImports](t, writer.apiGet(q)); s.DocImports || s.CanChange || s.Mode != "full" {
		t.Fatalf("writer's view: %+v", s)
	}
	on := map[string]any{"scope": scope, "enabled": true}
	wantAPIError(t, "writer enables", writer.api(http.MethodPost, "/scope/doc-imports", on), http.StatusForbidden, apigen.ErrorErrorForbidden)
	wantAPIError(t, "maintainer without CSRF", maint.api(http.MethodPost, "/scope/doc-imports", on, "X-CSRF-Token", "-"),
		http.StatusForbidden, apigen.ErrorErrorCsrf)
	bearer, auth := bearerBrowser(t, url, w.token(w.paymentsMaint))
	wantAPIError(t, "bearer enables", bearer.api(http.MethodPost, "/scope/doc-imports", on, auth...), http.StatusForbidden, apigen.ErrorErrorForbidden)
	wantAPIError(t, "hidden scope", w.browser(url, w.globexOwner).apiGet(q), http.StatusNotFound, apigen.ErrorErrorNotFound)

	// Not below full.
	if _, err := src.SetMode(ctx, w.paymentsMaint, scope, "index"); err != nil {
		t.Fatal(err)
	}
	wantAPIError(t, "enable in index mode", maint.api(http.MethodPost, "/scope/doc-imports", on), http.StatusBadRequest, apigen.ErrorErrorInvalid)
	if _, err := src.SetMode(ctx, w.paymentsMaint, scope, "full"); err != nil {
		t.Fatal(err)
	}
	r := maint.api(http.MethodPost, "/scope/doc-imports", on)
	if s := decode[apigen.DocImports](t, r); r.Status != 200 || !s.DocImports || !s.CanChange {
		t.Fatalf("enable: %d %+v", r.Status, s)
	}

	// The writer imports two records; one says the other replaces it.
	doc := func(path, blob, title, supersededBy string) memory.ImportDocument {
		return memory.ImportDocument{Path: path, Blob: strings.Repeat(blob, 40), Title: title,
			Content: "Status: accepted\n\n## Decision\n\n" + title + ".", SupersededBy: supersededBy}
	}
	res, err := w.svc.ImportDocuments(ctx, w.paymentsWriter, memory.DocImportInput{Scope: scope, Repo: "api", Ref: "main",
		Commit: strings.Repeat("a", 40), Documents: []memory.ImportDocument{
			doc("docs/decisions/new.md", "1", "New way", ""),
			doc("docs/decisions/old.md", "2", "Old way", "docs/decisions/new.md"),
		}}, src.ModeTx)
	if err != nil || len(res) != 3 || res[2].Action != memory.DocSupersedePending {
		t.Fatalf("import: %+v, %v", res, err)
	}
	newID, oldID := res[0].MemoryID, res[1].MemoryID
	hand := w.proposal(scope, w.paymentsWriter, "Written by hand")

	page := writer.memoryPage(oldID.String())
	if f := page.ImportedFrom; f.Path != "docs/decisions/old.md" || f.Repo != "api" || f.Commit != strings.Repeat("a", 40) || f.PendingSupersededBy != newID {
		t.Fatalf("imported_from: %+v", f)
	}
	if p := writer.memoryPage(hand.ID.String()); p.ImportedFrom.Path != "" {
		t.Fatalf("a hand-written memory says it was imported: %+v", p.ImportedFrom)
	}

	// The queue marks imports and offers the supersession to maintainers only.
	queue := decode[apigen.ReviewQueue](t, maint.apiGet("/scope/review?"+scopeQuery(scope)))
	imported := map[string]bool{}
	for _, it := range queue.Items {
		imported[it.Title] = it.Imported
	}
	if !imported["New way"] || !imported["Old way"] || imported["Written by hand"] {
		t.Fatalf("imported flags: %v", imported)
	}
	if len(queue.PendingSupersessions) != 1 || queue.PendingSupersessions[0].MemoryId != oldID ||
		queue.PendingSupersessions[0].SupersededBy != newID || queue.PendingSupersessions[0].ReplacementTitle != "New way" {
		t.Fatalf("pending: %+v", queue.PendingSupersessions)
	}

	apply := "/memories/" + oldID.String() + "/apply-import-supersession"
	wantAPIError(t, "writer applies", writer.api(http.MethodPost, apply, nil), http.StatusForbidden, apigen.ErrorErrorForbidden)
	wantAPIError(t, "apply without CSRF", maint.api(http.MethodPost, apply, nil, "X-CSRF-Token", "-"), http.StatusForbidden, apigen.ErrorErrorCsrf)
	wantAPIError(t, "apply on a hand-written memory", maint.api(http.MethodPost, "/memories/"+hand.ID.String()+"/apply-import-supersession", nil),
		http.StatusNotFound, apigen.ErrorErrorNotFound)
	if got := maint.action(apply, nil); got.Outcome != apigen.ActionResultOutcomeImportSuperseded || got.MemoryId != newID {
		t.Fatalf("apply: %+v", got)
	}
	if p := maint.memoryPage(oldID.String()); p.Memory.Status != "superseded" || p.Memory.SupersededBy != newID {
		t.Fatalf("after apply: %+v", p.Memory)
	}
	if q := decode[apigen.ReviewQueue](t, maint.apiGet("/scope/review?"+scopeQuery(scope))); len(q.PendingSupersessions) != 0 {
		t.Fatalf("still pending: %+v", q.PendingSupersessions)
	}
	wantAPIError(t, "apply twice", maint.api(http.MethodPost, apply, nil), http.StatusBadRequest, apigen.ErrorErrorInvalid)

	// Off again; the memories stay.
	r = maint.api(http.MethodPost, "/scope/doc-imports", map[string]any{"scope": scope, "enabled": false})
	if s := decode[apigen.DocImports](t, r); r.Status != 200 || s.DocImports {
		t.Fatalf("disable: %d %+v", r.Status, s)
	}
	if p := writer.memoryPage(newID.String()); p.Memory.Status != "active" {
		t.Fatalf("disabling touched an imported memory: %+v", p.Memory)
	}
}
