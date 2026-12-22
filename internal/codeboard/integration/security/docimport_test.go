package security

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// docWorld adds a repository to payments and billing, imports on in
// payments, and one imported memory there.
func docWorld(t *testing.T) (w *world, repo, billingRepo uuid.UUID, src *sourcepolicy.Service) {
	t.Helper()
	w = newWorld(t)
	ctx := context.Background()
	src = sourcepolicy.New(w.db.App, sourcepolicy.Deployment{Default: sourcepolicy.Full, Max: sourcepolicy.Full})
	for scope, id := range map[string]*uuid.UUID{"acme/platform/payments": &repo, "acme/platform/billing": &billingRepo} {
		sc := w.scopes[scope]
		if err := w.db.Admin.QueryRow(ctx, `INSERT INTO code_repos (org_id, scope_id, name, created_by) VALUES ($1, $2, 'shop', $3) RETURNING id`,
			sc.OrgID, sc.ID, w.owner.ID).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := src.SetDocImports(ctx, w.paymentsMaint, "acme/platform/payments", true); err != nil {
		t.Fatal(err)
	}
	sc := w.scopes["acme/platform/payments"]
	if _, err := w.db.Admin.Exec(ctx, `INSERT INTO memory_doc_links (org_id, scope_id, repo_id, path, memory_id, blob, commit, updated_by)
		VALUES ($1, $2, $3, 'docs/decisions/a.md', $4, $5, $5, $6)`,
		sc.OrgID, sc.ID, repo, w.mem["acme/platform/payments"].ID, strings.Repeat("a", 40), w.owner.ID); err != nil {
		t.Fatal(err)
	}
	return w, repo, billingRepo, src
}

// TestDocImportTablesRLS: links and switches are visible only where the
// scope is, written only by its writers (links) or maintainers (switch),
// and a link cannot point at another scope's memory.
func TestDocImportTablesRLS(t *testing.T) {
	w, repo, _, _ := docWorld(t)
	for name, c := range map[string]struct {
		p    memory.Principal
		want int
	}{
		"payments reader":         {w.paymentsReader, 1},
		"team reader (inherited)": {w.teamReader, 0},
		"billing writer":          {w.billingWriter, 0},
		"globex owner":            {w.globexOwner, 0},
		"nobody":                  {w.nobody, 0},
	} {
		if n := w.count(c.p, "SELECT count(*) FROM memory_doc_links"); n != c.want {
			t.Errorf("%s sees %d links, want %d", name, n, c.want)
		}
	}
	if n := w.count(w.billingWriter, "SELECT count(*) FROM scope_doc_imports"); n != 0 {
		t.Errorf("billing writer sees %d switches", n)
	}

	pay, bill := w.scopes["acme/platform/payments"], w.scopes["acme/platform/billing"]
	blob := strings.Repeat("b", 40)
	insertLink := func(p memory.Principal, sc memory.Scope, memID uuid.UUID, by uuid.UUID) error {
		return w.asApp(p, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `INSERT INTO memory_doc_links (org_id, scope_id, repo_id, path, memory_id, blob, commit, updated_by)
				VALUES ($1, $2, $3, 'docs/decisions/x.md', $4, $5, $5, $6)`, sc.OrgID, sc.ID, repo, memID, blob, by)
			return err
		})
	}
	other, err := w.svc.Create(context.Background(), w.paymentsWriter, memory.CreateInput{Scope: "acme/platform/payments",
		Kind: "decision", Title: "t", Content: "c"})
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"reader inserts a link":              insertLink(w.paymentsReader, pay, other.ID, w.paymentsReader.ID),
		"writer forges updated_by":           insertLink(w.paymentsWriter, pay, other.ID, w.owner.ID),
		"billing writer links into payments": insertLink(w.billingWriter, pay, other.ID, w.billingWriter.ID),
		"link to another scope's memory":     insertLink(w.paymentsWriter, pay, w.mem["acme/platform/billing"].ID, w.paymentsWriter.ID),
		"link claims billing for payments":   insertLink(w.billingWriter, bill, other.ID, w.billingWriter.ID),
	} {
		if err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	if err := insertLink(w.paymentsWriter, pay, other.ID, w.paymentsWriter.ID); err != nil {
		t.Errorf("writer's own link refused: %v", err)
	}

	// The switch: only a maintainer of the scope itself.
	for name, p := range map[string]memory.Principal{
		"writer": w.paymentsWriter, "team maintainer (inherited)": w.teamMaintainer, "billing writer": w.billingWriter,
	} {
		err := w.asApp(p, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `INSERT INTO scope_doc_imports (scope_id, org_id, enabled_by) VALUES ($1, $2, $3)
				ON CONFLICT (scope_id) DO UPDATE SET enabled_at = now()`, bill.ID, bill.OrgID, p.ID)
			return err
		})
		if err == nil {
			t.Errorf("%s turned on billing's imports", name)
		}
	}
	var deleted int64
	_ = w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
		tag, err := tx.Exec(context.Background(), `DELETE FROM scope_doc_imports`)
		deleted = tag.RowsAffected()
		return err
	})
	if deleted != 0 {
		t.Error("a writer turned imports off")
	}
	// The definer function checks its caller.
	err = w.asApp(w.paymentsMaint, func(tx pgx.Tx) error {
		_, err := db.New(tx).DisableDocImportsBelowFullAs(context.Background(), db.DisableDocImportsBelowFullAsParams{
			Changed: w.scopes["acme"].ID, DepDefault: "off", DepMax: "off"})
		return err
	})
	if err == nil {
		t.Error("a project maintainer disabled imports across the organization")
	}
}

// TestDocImportService: the service path refuses importers outside the
// scope, imports only as cited or unverified proposals, and a writer can
// never supersede, only leave it pending.
func TestDocImportService(t *testing.T) {
	w, _, _, src := docWorld(t)
	ctx := context.Background()
	commit := strings.Repeat("c", 40)
	in := memory.DocImportInput{Scope: "acme/platform/payments", Repo: "shop", Ref: "main", Commit: commit,
		Documents: []memory.ImportDocument{
			{Path: "docs/decisions/new.md", Blob: strings.Repeat("d", 40), Title: "New", Content: "Status: accepted\n\nNew.",
				SourceURI: "https://codeboard.example.com/portal/graph/node?node=docs%2Fdecisions%2Fnew.md"},
			{Path: "docs/decisions/a.md", Blob: strings.Repeat("e", 40), Title: "Old", Content: "Status: superseded by new.md",
				SupersededBy: "docs/decisions/new.md"},
		}}
	for name, p := range map[string]memory.Principal{
		"reader": w.paymentsReader, "billing writer": w.billingWriter, "team maintainer (inherited)": w.teamMaintainer,
		"globex owner": w.globexOwner, "nobody": w.nobody,
	} {
		if _, err := w.svc.ImportDocuments(ctx, p, in, src.ModeTx); err == nil {
			t.Errorf("%s imported", name)
		}
	}
	res, err := w.svc.ImportDocuments(ctx, w.paymentsWriter, in, src.ModeTx)
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]string{}
	for _, r := range res {
		actions[r.Path+" "+r.Action] = r.Message
	}
	for _, want := range []string{"docs/decisions/new.md created", "docs/decisions/a.md updated", "docs/decisions/a.md supersede_pending"} {
		if _, ok := actions[want]; !ok {
			t.Errorf("missing %q in %v", want, actions)
		}
	}
	if n := w.count(w.owner, "SELECT count(*) FROM memories WHERE status <> 'active' OR trust = 'approved'"); n != 0 {
		t.Errorf("%d memories superseded or approved by a writer's import", n)
	}
	if n := w.count(w.owner, "SELECT count(*) FROM memories m JOIN memory_doc_links l ON l.memory_id = m.id WHERE l.path = 'docs/decisions/new.md' AND m.trust = 'cited'"); n != 1 {
		t.Errorf("import with a source is not cited (%d)", n)
	}

	// An import outside a full scope is refused, whoever asks.
	if _, err := src.SetMode(ctx, w.paymentsMaint, "acme/platform/payments", "index"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ImportDocuments(ctx, w.paymentsMaint, in, src.ModeTx); err == nil {
		t.Error("imported below full")
	}
	if n := w.count(w.owner, "SELECT count(*) FROM scope_doc_imports"); n != 0 {
		t.Error("lowering the mode left the switch on")
	}
}
