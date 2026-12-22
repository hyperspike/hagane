package security

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

func TestPortalOverrides(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.servePortal(portalpkg.Config{})
	proj := "acme/platform/payments"

	org, err := w.svc.Create(ctx, w.owner, memory.CreateInput{Scope: "acme", Kind: "convention", Title: "Use Postgres 16", Content: "All services use Postgres 16."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Approve(ctx, portal(w.owner), memory.ReviewInput{ID: org.ID, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	mine, err := w.svc.Create(ctx, w.paymentsWriter, memory.CreateInput{Scope: proj, Kind: "convention", Title: "Use Postgres 17 for payments", Content: "Payments runs Postgres 17."})
	if err != nil {
		t.Fatal(err)
	}
	var model string
	if err := w.db.Admin.QueryRow(ctx, `SELECT name FROM embedding_models LIMIT 1`).Scan(&model); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Admin.Exec(ctx, `INSERT INTO conflict_candidates (org_id, scope_id, memory_id, revision, candidate_scope_id, candidate_memory_id, candidate_revision, model, similarity)
		SELECT m.org_id, m.scope_id, m.id, 1, o.scope_id, o.id, 1, $3, 0.93 FROM memories m, memories o WHERE m.id = $1 AND o.id = $2`,
		mine.ID, org.ID, model); err != nil {
		t.Fatal(err)
	}
	id := mine.ID.String()
	inherited := func(b *pbrowser, scope string, kv ...string) apigen.ScopePage {
		t.Helper()
		return b.scopePage(scope, kv...)
	}
	hasInh := func(pg apigen.ScopePage, title string) bool { return slices.Contains(inheritedTitles(pg), title) }

	writer := w.browser(url, w.paymentsWriter)
	page := writer.memoryPage(id)
	if len(page.Conflicts) != 1 || page.Conflicts[0].Other.Id != org.ID || !page.Conflicts[0].CanMark {
		t.Fatalf("the conflict is not offered to a writer as Mark as overriding: %+v", page.Conflicts)
	}
	reader := w.browser(url, w.paymentsReader)
	for _, c := range reader.memoryPage(id).Conflicts {
		if c.CanMark {
			t.Error("a reader is offered Mark as overriding")
		}
	}
	r := reader.api(http.MethodPost, "/memories/"+id+"/override", map[string]any{"revision": 1, "overridden": org.ID.String()})
	wantAPIError(t, "reader override", r, http.StatusForbidden, apigen.ErrorErrorForbidden)

	// An inherited memory nothing overrides carries no override note.
	if pg := inherited(reader, proj); len(pg.Overrides) != 0 || pg.Hidden != 0 || !hasInh(pg, "Use Postgres 16") {
		t.Fatalf("a plain inherited memory is marked overridden: overrides=%d hidden=%d", len(pg.Overrides), pg.Hidden)
	}
	// Drafting the link hides nothing and shows the proposal.
	if res := writer.action("/memories/"+id+"/override", map[string]any{"revision": 1, "overridden": org.ID.String()}); res.Outcome != apigen.ActionResultOutcomeOverride {
		t.Fatalf("mark override: %+v", res)
	}
	if pg := inherited(reader, proj); !hasInh(pg, "Use Postgres 16") || pg.Hidden != 0 {
		t.Error("a draft override hid the inherited memory")
	}
	if p := writer.memoryPage(id); p.Memory.OverrideStatus != "proposed" || !slices.Contains(p.Memory.Overrides, org.ID) {
		t.Errorf("the proposal is not labeled: status %q overrides %v", p.Memory.OverrideStatus, p.Memory.Overrides)
	}

	// The maintainer approves the exact revision: now it takes effect here and below.
	maint := w.browser(url, w.paymentsMaint)
	cur := w.get(w.owner, mine.ID)
	if cur.Revision != 2 {
		t.Fatalf("revision = %d", cur.Revision)
	}
	maint.action("/memories/"+id+"/approve", approveBody(cur))
	inh := inherited(reader, proj)
	if hasInh(inh, "Use Postgres 16") || inh.Hidden != 1 || len(inh.Overrides) != 1 ||
		inh.Overrides[0].Overridden.Id != org.ID || inh.Overrides[0].By.Id != mine.ID {
		t.Errorf("approved override does not collapse the inherited memory: %v hidden=%d overrides=%+v", inheritedTitles(inh), inh.Hidden, inh.Overrides)
	}
	if shown := inherited(reader, proj, "overridden", "true"); !hasInh(shown, "Use Postgres 16") || len(shown.Overrides) != 1 || shown.Hidden != 0 {
		t.Error("the toggle does not reveal the overridden memory")
	}
	// A filter that hides the overriding memory must not resurrect the overridden one.
	if f := inherited(reader, proj, "kind", "decision"); hasInh(f, "Use Postgres 16") {
		t.Error("filtering out the overriding memory un-collapsed the overridden one")
	}
	if p := reader.memoryPage(id); p.Memory.OverrideStatus != "approved" || len(p.Overrides) != 1 || p.Overrides[0].Id != org.ID {
		t.Errorf("the overriding memory lacks its note: %q %+v", p.Memory.OverrideStatus, p.Overrides)
	}
	if !hasInh(inherited(w.browser(url, w.billingWriter), "acme/platform/billing"), "Use Postgres 16") {
		t.Error("a sibling project lost the inherited memory")
	}
	if pg := w.browser(url, w.owner).scopePage("acme"); !slices.Contains(ownTitles(pg), "Use Postgres 16") {
		t.Error("the organization's view changed")
	}

	// An update resets approval and disables the override.
	if _, err := w.svc.Update(ctx, w.paymentsWriter, memory.UpdateInput{ID: mine.ID, ExpectedRevision: 2, Scope: proj, Content: ptr("Payments runs Postgres 17.1.")}); err != nil {
		t.Fatal(err)
	}
	if !hasInh(inherited(reader, proj), "Use Postgres 16") {
		t.Error("an updated override still hides the inherited memory")
	}
	// Re-approve, then archive: archival disables it too.
	maint.action("/memories/"+id+"/approve", approveBody(w.get(w.owner, mine.ID)))
	if hasInh(inherited(reader, proj), "Use Postgres 16") {
		t.Fatal("re-approval did not restore the override")
	}
	cur = w.get(w.owner, mine.ID)
	if res := maint.action("/memories/"+id+"/archive", map[string]any{"state_version": cur.StateVersion, "reason": "obsolete"}); res.Outcome != apigen.ActionResultOutcomeArchived {
		t.Fatalf("archive: %+v", res)
	}
	if !hasInh(inherited(reader, proj), "Use Postgres 16") {
		t.Error("an archived override still hides the inherited memory")
	}
}

// TestPortalScopePageLimitsAreSeparate: a busy ancestor must not push the
// scope's own memories off its page.
func TestPortalScopePageLimitsAreSeparate(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.servePortal(portalpkg.Config{})
	for i := 0; i < 110; i++ {
		if _, err := w.svc.Create(ctx, w.owner, memory.CreateInput{Scope: "acme", Kind: "fact", Title: "org note " + intStr(int64(i)), Content: "noise"}); err != nil {
			t.Fatal(err)
		}
	}
	b := w.browser(url, w.paymentsReader)
	pg := b.scopePage("acme/platform/payments")
	if got := ownTitles(pg); len(got) != 1 || got[0] != titleFor("acme/platform/payments") || pg.OwnCount != "1" {
		t.Errorf("own: %v (count %q)", got, pg.OwnCount)
	}
	if got := len(inheritedTitles(pg)); got != memory.MaxLimit || pg.Limit != memory.MaxLimit || pg.InheritedCount != intStr(int64(memory.MaxLimit))+"+" {
		t.Errorf("inherited lists %d (count %q, limit %d), want exactly the limit, marked truncated", got, pg.InheritedCount, pg.Limit)
	}
	// The navigator gives depth as data (the UI indents with classes).
	tree := decode[apigen.ScopeTree](t, w.browser(url, w.owner).apiGet("/scopes"))
	indent := map[string]int{}
	for _, sc := range tree.Scopes {
		indent[sc.Path] = sc.Indent
	}
	if indent["acme"] != 0 || indent["acme/platform"] != 1 || indent["acme/platform/payments"] != 2 || len(indent) != 6 {
		t.Errorf("navigator indents: %v", indent)
	}
}
