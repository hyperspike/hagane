package security

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

func intStr(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// proposal creates an unverified memory the way an agent would.
func (w *world) proposal(scope string, who memory.Principal, title string) memory.Memory {
	w.t.Helper()
	m, err := w.svc.Create(context.Background(), who, memory.CreateInput{Scope: scope, Kind: "convention", Title: title,
		Content: "Proposed: " + title + " (keyword quokka)"})
	if err != nil {
		w.t.Fatal(err)
	}
	return m
}

func TestPortalApproveFlow(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	ctx := context.Background()
	scope := "acme/platform/payments"
	prop := w.proposal(scope, w.agent, "Use idempotency keys")
	id := prop.ID.String()

	maint := w.browser(url, w.paymentsMaint)
	queue := maint.apiGet("/scope/review?" + scopeQuery(scope))
	if queue.Status != 200 {
		t.Fatalf("queue: %d %s", queue.Status, queue.Body)
	}
	var queued *apigen.QueueRow
	for _, it := range decode[apigen.ReviewQueue](t, queue).Items {
		if it.Id == prop.ID {
			queued = &it
		}
	}
	if queued == nil || queued.Title != "Use idempotency keys" || queued.Revision != 1 || queued.Trust != "unverified" {
		t.Fatalf("queue lacks the proposal: %+v", queued)
	}
	// The review page states the exact revision under review and that it
	// is not yet trusted.
	page := maint.memoryPage(id)
	if !page.CanReview || page.Memory.Revision != 1 || page.Memory.Trust != apigen.MemoryFullTrust("unverified") || page.Memory.StateVersion != prop.StateVersion {
		t.Fatalf("review page: can_review=%v revision=%d trust=%s", page.CanReview, page.Memory.Revision, page.Memory.Trust)
	}

	// Readers and writers get no action and the server refuses them.
	for name, who := range map[string]memory.Principal{"reader": w.paymentsReader, "writer": w.paymentsWriter} {
		b := w.browser(url, who)
		p := b.memoryPage(id)
		if p.CanReview || p.Promote.Parent.Path != "" || len(p.Findings) != 0 {
			t.Errorf("%s is offered review: can_review=%v promote=%+v", name, p.CanReview, p.Promote)
		}
		wantAPIError(t, name+" queue", b.apiGet("/scope/review?"+scopeQuery(scope)), http.StatusForbidden, apigen.ErrorErrorForbidden)
		for _, action := range []string{"approve", "reject", "archive"} {
			r := b.api(http.MethodPost, "/memories/"+id+"/"+action, map[string]any{"revision": 1, "state_version": prop.StateVersion, "note": "x", "reason": "x"})
			wantAPIError(t, name+" "+action, r, http.StatusForbidden, apigen.ErrorErrorForbidden)
		}
	}

	// A new revision after the page was loaded: the approval is refused with a
	// clear message and nothing is approved.
	newRev, err := w.svc.Update(ctx, w.paymentsWriter, memory.UpdateInput{ID: prop.ID, ExpectedRevision: 1, Scope: scope,
		Content: ptr("Proposed: changed after you looked (quokka)")})
	if err != nil {
		t.Fatal(err)
	}
	r := maint.api(http.MethodPost, "/memories/"+id+"/approve", map[string]any{"revision": 1, "state_version": prop.StateVersion})
	wantAPIError(t, "stale approval", r, http.StatusConflict, apigen.ErrorErrorConflict)
	if !r.has("Someone changed this memory") {
		t.Errorf("stale approval message: %s", r.Body)
	}
	if got, _ := w.svc.Get(ctx, w.owner, prop.ID, ""); got.Trust == memory.TrustApproved {
		t.Fatal("stale approval was applied")
	}

	// Approve the current revision; double submit is a no-op.
	for i := 0; i < 2; i++ {
		res := maint.action("/memories/"+id+"/approve", map[string]any{"revision": newRev.Revision, "state_version": newRev.StateVersion, "note": "looks right"})
		if res.Outcome != apigen.ActionResultOutcomeApproved || res.MemoryId != prop.ID || res.Warning != "" {
			t.Fatalf("approve #%d: %+v", i+1, res)
		}
	}
	if got := maint.memoryPage(id); got.Memory.Trust != "approved" || got.Memory.ReviewRevision != newRev.Revision || got.Memory.ReviewerName != w.paymentsMaint.DisplayName {
		t.Errorf("memory page after approval: trust=%s review_revision=%d reviewer=%q", got.Memory.Trust, got.Memory.ReviewRevision, got.Memory.ReviewerName)
	}
	// MCP search now shows it approved, with the approver.
	cs := connect(t, w.serve(), w.token(w.paymentsReader))
	out, isErr := call(t, cs, "memory_search", map[string]any{"query": "quokka", "scope": scope})
	if isErr {
		t.Fatalf("search: %v", out)
	}
	var found bool
	for _, x := range out["results"].([]any) {
		res := x.(map[string]any)
		if res["id"] == id {
			found = true
			if res["trust"] != "approved" || res["approved_by"] != w.paymentsMaint.ID.String() {
				t.Errorf("MCP sees trust=%v approved_by=%v", res["trust"], res["approved_by"])
			}
		}
	}
	if !found {
		t.Fatal("approved memory not found through MCP")
	}
	// The audit log records it, through the service and the API.
	entries, err := w.svc.AuditLog(ctx, portal(w.paymentsMaint), scope, 50)
	if err != nil {
		t.Fatal(err)
	}
	var audited int
	for _, e := range entries {
		if e.Action == "memory.approve" && e.TargetID == id && e.Outcome == "success" {
			audited++
		}
	}
	if audited == 0 {
		t.Errorf("no memory.approve audit event")
	}
	log := decode[apigen.AuditLog](t, maint.apiGet("/scope/audit?"+scopeQuery(scope, "action", "memory.approve", "target", id)))
	if len(log.Rows) == 0 || log.Rows[0].ActorId != w.paymentsMaint.ID {
		t.Errorf("API audit log: %+v", log.Rows)
	}
	// Reject needs a note.
	other := w.proposal(scope, w.agent, "Another proposal")
	r = maint.api(http.MethodPost, "/memories/"+other.ID.String()+"/reject", map[string]any{"revision": 1, "state_version": other.StateVersion, "note": "  "})
	wantAPIError(t, "reject without a note", r, http.StatusBadRequest, apigen.ErrorErrorInvalid)
	if res := maint.action("/memories/"+other.ID.String()+"/reject", map[string]any{"revision": 1, "state_version": other.StateVersion, "note": "too vague"}); res.Outcome != apigen.ActionResultOutcomeRejected {
		t.Errorf("reject: %+v", res)
	}
	if got := w.get(w.owner, other.ID); got.Trust == memory.TrustApproved || got.Review == nil || got.Review.Decision != "rejected" {
		t.Errorf("after reject: %+v", got.Review)
	}
}

func ptr[T any](v T) *T { return &v }

// promoter is a maintainer of both payments and platform (cascading from the
// team), so one browser action can complete a promotion.
func (w *world) promoter() memory.Principal {
	return w.member("Team admin", "acme/platform", memory.RoleMaintainer, true)
}

func (w *world) approved(scope string, maker, reviewer memory.Principal, title string) memory.Memory {
	w.t.Helper()
	m := w.proposal(scope, maker, title)
	if _, err := w.svc.Approve(context.Background(), portal(reviewer), memory.ReviewInput{ID: m.ID, Revision: m.Revision}); err != nil {
		w.t.Fatal(err)
	}
	return w.get(w.owner, m.ID)
}

func (w *world) get(p memory.Principal, id uuid.UUID) memory.Memory {
	w.t.Helper()
	m, err := w.svc.Get(context.Background(), p, id, "")
	if err != nil {
		w.t.Fatal(err)
	}
	return m
}

// promoteBody is a PromoteRequest for m with consent.
func promoteBody(m memory.Memory) map[string]any {
	return map[string]any{"revision": m.Revision, "consent": true}
}

func approveBody(m memory.Memory) map[string]any {
	return map[string]any{"revision": m.Revision, "state_version": m.StateVersion}
}

func TestPortalPromotion(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	ctx := context.Background()
	src := "acme/platform/payments"

	t.Run("one person with both authorities promotes in one action", func(t *testing.T) {
		admin := w.promoter()
		m := w.proposal(src, w.agent, "Retry with backoff")
		id := m.ID.String()
		b := w.browser(url, admin)
		page := b.memoryPage(id)
		if page.Promote.Parent.Path != "acme/platform" || !page.Promote.DestMaintainer {
			t.Fatalf("approve-and-promote option: %+v", page.Promote)
		}
		// No consent, no promotion.
		f := approveBody(m)
		f["promote"] = true
		res := b.action("/memories/"+id+"/approve", f)
		if res.Outcome != apigen.ActionResultOutcomeApproved || !strings.Contains(res.Warning, "consent") {
			t.Fatalf("promotion without consent: %+v", res)
		}
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusActive || got.Trust != memory.TrustApproved {
			t.Fatalf("after approve-only: %+v", got)
		}
		if n := w.count(w.owner, `SELECT count(*) FROM promotion_requests WHERE source_memory_id = $1`, m.ID); n != 0 {
			t.Fatalf("%d promotion requests without consent", n)
		}
		// Promote without consent is refused outright.
		m = w.get(w.owner, m.ID)
		r := b.api(http.MethodPost, "/memories/"+id+"/promote", map[string]any{"revision": m.Revision, "consent": false})
		wantAPIError(t, "promote without consent", r, http.StatusBadRequest, apigen.ErrorErrorInvalid)
		// Explicit consent completes it.
		res = b.action("/memories/"+id+"/promote", promoteBody(m))
		if res.Outcome != apigen.ActionResultOutcomePromoted || res.MemoryId == m.ID || res.MemoryId == uuid.Nil {
			t.Fatalf("promote: %+v", res)
		}
		got := w.get(w.owner, m.ID)
		if got.Status != memory.StatusSuperseded || got.SupersededBy == nil || *got.SupersededBy != res.MemoryId {
			t.Fatalf("source not superseded by %s: %+v", res.MemoryId, got)
		}
		// Double submit lands on the same result: no error, no second copy.
		if again := b.action("/memories/"+id+"/promote", promoteBody(m)); again.Outcome != apigen.ActionResultOutcomePromoted || again.MemoryId != res.MemoryId {
			t.Errorf("double submit: %+v", again)
		}
		if n := w.count(w.owner, `SELECT count(*) FROM memories WHERE promoted_from_memory_id = $1`, m.ID); n != 1 {
			t.Errorf("%d promoted copies after a double submit", n)
		}
		// Team reader (not a project member) reads it; project members see it inherited, once.
		team := w.browser(url, w.teamReader).scopePage("acme/platform")
		if !slices.Contains(ownTitles(team), "Retry with backoff") {
			t.Errorf("team reader does not see the promoted memory: %v", ownTitles(team))
		}
		proj := w.browser(url, w.paymentsReader).scopePage(src)
		if slices.Contains(ownTitles(proj), "Retry with backoff") {
			t.Errorf("duplicate at the project: %v", ownTitles(proj))
		}
		n := 0
		for _, g := range proj.Inherited {
			for _, c := range g.Memories {
				if c.Title == "Retry with backoff" {
					n++
					if !c.Inherited || c.OriginScope != "acme/platform" || g.Scope.Path != "acme/platform" {
						t.Errorf("promoted memory is not labeled inherited from the team: %+v", c)
					}
				}
			}
		}
		if n != 1 {
			t.Errorf("project sees the promoted memory %d times as inherited", n)
		}
	})

	t.Run("approve and promote with consent is one browser action, and a repeat is harmless", func(t *testing.T) {
		admin := w.promoter()
		m := w.proposal(src, w.agent, "Timeouts everywhere")
		b := w.browser(url, admin)
		f := approveBody(m)
		f["promote"], f["consent"] = true, true
		for i := 0; i < 2; i++ {
			if res := b.action("/memories/"+m.ID.String()+"/approve", f); res.Outcome != apigen.ActionResultOutcomePromoted || res.Warning != "" {
				t.Fatalf("approve+promote #%d: %+v", i+1, res)
			}
		}
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusSuperseded {
			t.Errorf("source status %s", got.Status)
		}
		if n := w.count(w.owner, `SELECT count(*) FROM memories WHERE promoted_from_memory_id = $1`, m.ID); n != 1 {
			t.Errorf("%d promoted copies", n)
		}
	})

	t.Run("a forged dest_maintainer field does not skip the parent's review", func(t *testing.T) {
		// The API takes no dest_maintainer at all: authority comes from the
		// database. Unknown fields change nothing.
		m := w.approved(src, w.agent, w.paymentsMaint, "Forged field")
		b := w.browser(url, w.paymentsMaint)
		f := promoteBody(m)
		f["dest_maintainer"], f["destMaintainer"], f["promote"], f["scope"] = true, true, true, "acme/platform"
		res := b.action("/memories/"+m.ID.String()+"/promote", f)
		if res.Outcome != apigen.ActionResultOutcomeRequested || res.PromotionId == uuid.Nil {
			t.Fatalf("got %+v", res)
		}
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusActive {
			t.Errorf("source promoted without destination authority: %s", got.Status)
		}
		// The same through approve with promote and a forged field.
		m2 := w.proposal(src, w.agent, "Forged on approve")
		f = approveBody(m2)
		f["promote"], f["consent"], f["dest_maintainer"] = true, true, true
		if res := b.action("/memories/"+m2.ID.String()+"/approve", f); res.Outcome != apigen.ActionResultOutcomeRequested {
			t.Errorf("approve+promote as a source-only maintainer: %+v", res)
		}
		if got := w.get(w.owner, m2.ID); got.Status != memory.StatusActive {
			t.Errorf("source promoted on approve without destination authority: %s", got.Status)
		}
		if n := w.count(w.owner, `SELECT count(*) FROM memories WHERE promoted_from_memory_id = ANY($1)`, []uuid.UUID{m.ID, m2.ID}); n != 0 {
			t.Errorf("%d promoted copies", n)
		}
	})

	t.Run("membership counts are shown only to those who may list members", func(t *testing.T) {
		m := w.approved(src, w.agent, w.paymentsMaint, "Counts")
		res := w.browser(url, w.paymentsMaint).action("/memories/"+m.ID.String()+"/promote", promoteBody(m))
		if res.PromotionId == uuid.Nil {
			t.Fatalf("no request: %+v", res)
		}
		pid := res.PromotionId.String()
		if p := decode[apigen.PromotionPage](t, w.browser(url, w.paymentsMaint).apiGet("/promotions/"+pid)); p.Members != -1 || p.DestMaintainer {
			t.Errorf("source-only maintainer: members=%d dest_maintainer=%v", p.Members, p.DestMaintainer)
		}
		if p := decode[apigen.PromotionPage](t, w.browser(url, w.teamMaintainer).apiGet("/promotions/"+pid)); p.Members < 1 || !p.DestMaintainer {
			t.Errorf("destination maintainer: members=%d dest_maintainer=%v", p.Members, p.DestMaintainer)
		}
		wantAPIError(t, "destination reader opening a request", w.browser(url, w.teamReader).apiGet("/promotions/"+pid), http.StatusNotFound, apigen.ErrorErrorNotFound)
	})

	t.Run("source-only maintainer files a request the team accepts", func(t *testing.T) {
		m := w.approved(src, w.agent, w.paymentsMaint, "Log request IDs")
		b := w.browser(url, w.paymentsMaint)
		if page := b.memoryPage(m.ID.String()); page.Promote.Parent.Path != "acme/platform" || page.Promote.DestMaintainer {
			t.Fatalf("promote option for a source-only maintainer: %+v", page.Promote)
		}
		res := b.action("/memories/"+m.ID.String()+"/promote", promoteBody(m))
		if res.Outcome != apigen.ActionResultOutcomeRequested || res.PromotionId == uuid.Nil {
			t.Fatalf("request: %+v", res)
		}
		pid := res.PromotionId.String()
		// The submitter can read the source, so still active.
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusActive {
			t.Fatalf("source changed before acceptance: %s", got.Status)
		}
		if p := decode[apigen.PromotionPage](t, b.apiGet("/promotions/"+pid)); !p.SourceVisible || p.Request.SourceMemoryId != m.ID {
			t.Errorf("submitter's view of the request: source_visible=%v source=%s", p.SourceVisible, p.Request.SourceMemoryId)
		}
		// The team's queue lists it; a destination-only reviewer sees the snapshot
		// but no way into the source.
		tm := w.browser(url, w.teamMaintainer)
		qr := tm.apiGet("/scope/review?" + scopeQuery("acme/platform"))
		q := decode[apigen.ReviewQueue](t, qr)
		var queued bool
		for _, pr := range q.Promotions {
			if pr.Id == res.PromotionId && pr.Snapshot.Title == "Log request IDs" && pr.SourceMemoryId == uuid.Nil {
				queued = true
			}
		}
		if !queued {
			t.Fatalf("request not in the team queue (or it names the source): %d requests", len(q.Promotions))
		}
		pp := tm.apiGet("/promotions/" + pid)
		view := decode[apigen.PromotionPage](t, pp)
		if view.Request.Snapshot.Title != "Log request IDs" || view.SourceVisible || view.Request.SourceMemoryId != uuid.Nil || view.Request.SourceScopeId != uuid.Nil {
			t.Fatalf("destination view: %+v", view.Request)
		}
		for _, r := range []resp{pp, qr} {
			if r.has(m.ID.String()) || r.has(w.scopes[src].ID.String()) {
				t.Errorf("destination view leaks the source id")
			}
		}
		wantAPIError(t, "destination reviewer reads source memory", tm.apiGet("/memories/"+m.ID.String()), http.StatusNotFound, apigen.ErrorErrorNotFound)
		// Accept, twice.
		var first uuid.UUID
		for i := 0; i < 2; i++ {
			res := tm.action("/promotions/"+pid+"/accept", map[string]any{"note": "welcome"})
			if res.Outcome != apigen.ActionResultOutcomeAccepted || (i == 1 && res.MemoryId != first) {
				t.Fatalf("accept #%d: %+v", i+1, res)
			}
			first = res.MemoryId
		}
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusSuperseded {
			t.Errorf("source not superseded: %s", got.Status)
		}
		n := w.count(w.owner, `SELECT count(*) FROM memories WHERE promoted_from_memory_id = $1`, m.ID)
		if n != 1 {
			t.Errorf("%d promoted copies", n)
		}
		// A decided request cannot be withdrawn or rejected.
		wantAPIError(t, "cancel after acceptance", b.api(http.MethodPost, "/promotions/"+pid+"/cancel", nil), http.StatusConflict, apigen.ErrorErrorClosed)
	})

	t.Run("readers and writers have no action and the server refuses", func(t *testing.T) {
		m := w.approved(src, w.agent, w.paymentsMaint, "Use structured logs")
		for name, who := range map[string]memory.Principal{"reader": w.paymentsReader, "writer": w.paymentsWriter} {
			b := w.browser(url, who)
			if p := b.memoryPage(m.ID.String()); p.Promote.Parent.Path != "" || p.CanReview {
				t.Errorf("%s is offered promotion: %+v", name, p.Promote)
			}
			r := b.api(http.MethodPost, "/memories/"+m.ID.String()+"/promote", promoteBody(m))
			if r.Status != http.StatusForbidden && r.Status != http.StatusNotFound {
				t.Errorf("%s promote: %d", name, r.Status)
			}
		}
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusActive {
			t.Errorf("source status %s", got.Status)
		}
	})

	t.Run("a stale request cannot be accepted", func(t *testing.T) {
		m := w.approved(src, w.agent, w.paymentsMaint, "Pin dependencies")
		res := w.browser(url, w.paymentsMaint).action("/memories/"+m.ID.String()+"/promote", promoteBody(m))
		if res.PromotionId == uuid.Nil {
			t.Fatalf("no request: %+v", res)
		}
		if _, err := w.svc.Update(ctx, w.paymentsMaint, memory.UpdateInput{ID: m.ID, ExpectedRevision: m.Revision, Scope: src, Content: ptr("changed")}); err != nil {
			t.Fatal(err)
		}
		r := w.browser(url, w.teamMaintainer).api(http.MethodPost, "/promotions/"+res.PromotionId.String()+"/accept", map[string]any{})
		wantAPIError(t, "stale accept", r, http.StatusConflict, apigen.ErrorErrorStale)
	})

	t.Run("revoked source consent blocks acceptance", func(t *testing.T) {
		pm := w.member("Leaving maintainer", src, memory.RoleMaintainer, false)
		m := w.approved(src, w.agent, pm, "Rotate keys quarterly")
		res := w.browser(url, pm).action("/memories/"+m.ID.String()+"/promote", promoteBody(m))
		if res.PromotionId == uuid.Nil {
			t.Fatalf("no request: %+v", res)
		}
		if err := w.admin.RemoveMember(ctx, src, pm.ID); err != nil {
			t.Fatal(err)
		}
		r := w.browser(url, w.teamMaintainer).api(http.MethodPost, "/promotions/"+res.PromotionId.String()+"/accept", map[string]any{})
		if r.Status != http.StatusConflict {
			t.Errorf("accept after the submitter lost authority: %d %s", r.Status, r.Body)
		}
		if got := w.get(w.owner, m.ID); got.Status != memory.StatusActive {
			t.Errorf("source status %s", got.Status)
		}
	})
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
