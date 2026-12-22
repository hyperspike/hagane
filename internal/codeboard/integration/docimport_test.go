package integration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

func record(title, status, decision string) string {
	return "# Decision: " + title + "\n\nStatus: " + status + "\n\n## Context\n\nWhy " + title + ".\n\n" +
		"## Decision\n\n" + decision + "\n\n## Alternatives considered\n\nNone.\n"
}

type docLinkRow struct {
	path, blob string
	memory     uuid.UUID
	pending    *uuid.UUID
}

func (e *graphEnv) docLinks(t *testing.T) map[string]docLinkRow {
	t.Helper()
	rows, err := e.db.Admin.Query(context.Background(),
		`SELECT path, blob, memory_id, pending_superseded_by FROM memory_doc_links ORDER BY path`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]docLinkRow{}
	for rows.Next() {
		var r docLinkRow
		if err := rows.Scan(&r.path, &r.blob, &r.memory, &r.pending); err != nil {
			t.Fatal(err)
		}
		out[r.path] = r
	}
	return out
}

// TestDecisionRecordImports: with imports enabled, a sync of the default
// branch turns decision records into cited-or-unverified decision memories
// as the syncing writer, updates them only when the imported text changes,
// follows renames, leaves memories of deleted records alone, and leaves a
// supersession it may not make for a maintainer.
func TestDecisionRecordImports(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	src := sourcepolicy.New(e.pool, sourcepolicy.Deployment{Default: sourcepolicy.Full, Max: sourcepolicy.Full})
	maint := e.member(t, "Payments maintainer", "acme/platform/payments", memory.RoleMaintainer, false)
	writer := e.member(t, "Payments importer", "acme/platform/payments", memory.RoleWriter, false)
	tok, err := auth.NewPATs(e.db.Admin).Issue(ctx, writer.ID, "test", 0)
	if err != nil {
		t.Fatal(err)
	}

	g := newGitRepo(t)
	g.write("main.go", "package main\n\nfunc main() {}\n")
	g.write("docs/decisions/retries.md", record("retries", "accepted", "Retry with backoff."))
	g.write("docs/decisions/queues.md", record("queues", "proposed", "Use one queue."))
	g.write("docs/notes/other.md", record("not a record", "accepted", "Ignored."))
	g.commit("start")
	s := e.syncer(t, g, t.TempDir())
	s.API.Token = tok.Secret

	// Off by default: nothing imported.
	if out := mustSync(t, s, "ingested"); out.Decisions != nil {
		t.Fatalf("imported while off: %+v", out.Decisions)
	}

	// Only a maintainer turns it on, and only in full mode.
	if _, err := src.SetDocImports(ctx, writer, "acme/platform/payments", true); !errors.Is(err, memory.ErrForbidden) {
		t.Fatalf("writer enabled imports: %v", err)
	}
	if _, err := src.SetMode(ctx, maint, "acme/platform/payments", "index"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SetDocImports(ctx, maint, "acme/platform/payments", true); !errors.Is(err, sourcepolicy.ErrImportsNeedFull) {
		t.Fatalf("enabled in index mode: %v", err)
	}
	if _, err := src.SetMode(ctx, maint, "acme/platform/payments", "full"); err != nil {
		t.Fatal(err)
	}
	if pol, err := src.SetDocImports(ctx, maint, "acme/platform/payments", true); err != nil || !pol.DocImports {
		t.Fatalf("enable: %+v, %v", pol, err)
	}

	g.write("main.go", "package main\n\nfunc main() { println() }\n")
	g.commit("touch")
	out := mustSync(t, s, "ingested")
	if out.Decisions == nil || out.Decisions.Created != 2 || out.Decisions.Failed != 0 {
		t.Fatalf("first import: %+v", out.Decisions)
	}
	links := e.docLinks(t)
	if len(links) != 2 || links["docs/notes/other.md"].path != "" {
		t.Fatalf("links: %+v", links)
	}
	retries := links["docs/decisions/retries.md"].memory
	m, err := e.svc.Get(ctx, writer, retries, "")
	if err != nil {
		t.Fatal(err)
	}
	// No portal here, so no source: unverified, never approved.
	if m.Kind != memory.KindDecision || m.Trust != memory.TrustUnverified || m.Title != "retries" || m.Revision != 1 ||
		!strings.Contains(m.Content, "Status: accepted") || !strings.Contains(m.Content, "Retry with backoff.") ||
		strings.Contains(m.Content, "Alternatives") || m.Rationale != "Why retries." || m.CreatedBy != writer.ID {
		t.Fatalf("imported memory: %+v", m)
	}

	// A change outside the imported sections keeps the revision.
	g.write("docs/decisions/retries.md", strings.Replace(record("retries", "accepted", "Retry with backoff."), "None.", "Give up.", 1))
	g.commit("alternatives")
	out = mustSync(t, s, "ingested")
	if out.Decisions != nil {
		t.Fatalf("unchanged text was imported: %+v", out.Decisions)
	}
	if m, _ := e.svc.Get(ctx, writer, retries, ""); m.Revision != 1 {
		t.Fatalf("revision %d after an unrelated edit", m.Revision)
	}
	if links := e.docLinks(t); links["docs/decisions/retries.md"].blob == "" {
		t.Fatal("link lost")
	}

	// A change to the Decision section is a new revision.
	g.write("docs/decisions/retries.md", record("retries", "accepted", "Retry with jittered backoff."))
	g.commit("decision")
	out = mustSync(t, s, "ingested")
	if out.Decisions == nil || out.Decisions.Updated != 1 {
		t.Fatalf("update: %+v", out.Decisions)
	}
	if m, _ := e.svc.Get(ctx, writer, retries, ""); m.Revision != 2 || !strings.Contains(m.Content, "jittered") {
		t.Fatalf("updated memory: %+v", m)
	}

	// A rename keeps the memory.
	queues := e.docLinks(t)["docs/decisions/queues.md"].memory
	body := record("queues", "proposed", "Use one queue.")
	g.write("docs/decisions/one-queue.md", body)
	g.commit("rename", "docs/decisions/queues.md")
	out = mustSync(t, s, "ingested")
	if out.Decisions == nil || out.Decisions.Renamed != 1 || out.Decisions.Created != 0 {
		t.Fatalf("rename: %+v", out.Decisions)
	}
	if l := e.docLinks(t)["docs/decisions/one-queue.md"]; l.memory != queues {
		t.Fatalf("renamed link: %+v", l)
	}

	// The record says it is superseded: a writer leaves that pending.
	g.write("docs/decisions/retries.md", record("retries", "superseded by [one queue](one-queue.md)", "Retry with jittered backoff."))
	g.commit("superseded")
	out = mustSync(t, s, "ingested")
	if out.Decisions == nil || out.Decisions.Pending != 1 || out.Decisions.Superseded != 0 {
		t.Fatalf("supersede as writer: %+v", out.Decisions)
	}
	if l := e.docLinks(t)["docs/decisions/retries.md"]; l.pending == nil || *l.pending != queues {
		t.Fatalf("pending: %+v", l)
	}
	if _, err := e.svc.PendingDocSupersessions(ctx, writer, "acme/platform/payments", 0); !errors.Is(err, memory.ErrForbidden) {
		t.Fatalf("writer listed pending supersessions: %v", err)
	}
	if _, err := e.svc.ApplyDocSupersession(ctx, writer, retries); !errors.Is(err, memory.ErrForbidden) {
		t.Fatalf("writer applied a supersession: %v", err)
	}
	pending, err := e.svc.PendingDocSupersessions(ctx, maint, "acme/platform/payments", 0)
	if err != nil || len(pending) != 1 || pending[0].MemoryID != retries || pending[0].SupersededBy != queues {
		t.Fatalf("pending list: %+v, %v", pending, err)
	}
	old, err := e.svc.ApplyDocSupersession(ctx, maint, retries)
	if err != nil || old.Status != memory.StatusSuperseded || old.SupersededBy == nil || *old.SupersededBy != queues {
		t.Fatalf("apply: %+v, %v", old, err)
	}
	if l := e.docLinks(t)["docs/decisions/retries.md"]; l.pending != nil {
		t.Fatal("pending supersession not cleared")
	}

	// A record with a credential is refused; the rest go on.
	g.write("docs/decisions/keys.md", record("keys", "accepted", "Use "+"AKIA"+"Q3EGRZ7J4K2XMPLT for the bucket."))
	g.write("docs/decisions/cache.md", record("cache", "accepted", "Cache for a minute."))
	g.commit("secret")
	out = mustSync(t, s, "ingested")
	if out.Decisions == nil || out.Decisions.Failed != 1 || out.Decisions.Created != 1 {
		t.Fatalf("secret: %+v", out.Decisions)
	}
	if _, ok := e.docLinks(t)["docs/decisions/keys.md"]; ok {
		t.Fatal("a record with a credential was imported")
	}

	// Deleting a record drops the link, not the memory.
	cache := e.docLinks(t)["docs/decisions/cache.md"].memory
	g.commit("delete", "docs/decisions/cache.md")
	out = mustSync(t, s, "ingested")
	if out.Decisions == nil || out.Decisions.Removed != 1 {
		t.Fatalf("delete: %+v", out.Decisions)
	}
	if m, err := e.svc.Get(ctx, writer, cache, ""); err != nil || m.Status != memory.StatusActive {
		t.Fatalf("memory of a deleted record: %+v, %v", m, err)
	}

	// Nothing an import does approves.
	var approved int
	if err := e.db.Admin.QueryRow(ctx, `SELECT count(*) FROM memories WHERE trust = 'approved'`).Scan(&approved); err != nil || approved != 0 {
		t.Fatalf("approved memories: %d, %v", approved, err)
	}

	// Another branch never imports.
	wt, err := g.repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName("feature"), Create: true}); err != nil {
		t.Fatal(err)
	}
	g.write("docs/decisions/branch.md", record("branch", "proposed", "Only on a branch."))
	g.commit("on a branch")
	if out := mustSync(t, s, "ingested"); out.Decisions != nil {
		t.Fatalf("a branch imported: %+v", out.Decisions)
	}
	if _, ok := e.docLinks(t)["docs/decisions/branch.md"]; ok {
		t.Fatal("a branch's record was imported")
	}

	// Lowering the mode turns imports off, and the server says so.
	if pol, err := src.SetMode(ctx, maint, "acme/platform/payments", "index"); err != nil || pol.DocImports {
		t.Fatalf("lower: %+v, %v", pol, err)
	}
	if _, err := src.SetMode(ctx, maint, "acme/platform/payments", "full"); err != nil {
		t.Fatal(err)
	}
	dl, err := s.API.DocumentLinks(ctx, "acme/platform/payments", "shop")
	if err != nil || dl.Enabled || !strings.Contains(dl.Reason, "not enabled") {
		t.Fatalf("after lowering: %+v, %v", dl, err)
	}

	// A writer elsewhere cannot import here, nor read the links.
	if _, err := src.SetDocImports(ctx, maint, "acme/platform/payments", true); err != nil {
		t.Fatal(err)
	}
	other := e.api(e.other)
	if _, err := other.ImportDocuments(ctx, &codeboardv1.ImportDocumentsRequest{Scope: "acme/platform/payments", Repo: "shop",
		Commit: strings.Repeat("a", 40)}); !rpcCode(err, connect.CodeNotFound, connect.CodePermissionDenied) {
		t.Fatalf("other scope's writer imported: %v", err)
	}
	if _, err := other.DocumentLinks(ctx, "acme/platform/payments", "shop"); !rpcCode(err, connect.CodeNotFound, connect.CodePermissionDenied) {
		t.Fatalf("other scope's writer read links: %v", err)
	}
	if _, err := e.api(e.reader).DocumentLinks(ctx, "acme/platform/payments", "shop"); !rpcCode(err, connect.CodePermissionDenied) {
		t.Fatalf("reader read links: %v", err)
	}
}

func rpcCode(err error, codes ...connect.Code) bool {
	var ae *client.APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, c := range codes {
		if ae.Code == c {
			return true
		}
	}
	return false
}
