package security

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

func stagedPart(scope string, files ...string) codegraph.IngestInput {
	in := codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main", Commit: "cccccccccccccccccccccccccccccccccccccccc",
		Full: true, Extractor: "codeboard/1"}
	for _, f := range files {
		in.Files = append(in.Files, codegraph.File{Path: f, Language: "go",
			Nodes: []codegraph.Node{{Key: f, Kind: "file", Name: f}}})
	}
	return in
}

// TestStagedIngestIsolation: an upload is usable only by the principal
// that started it, in the scope it started in, while it can still write
// there; staged parts can never be applied to another scope's graph.
func TestStagedIngestIsolation(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := codegraph.NewService(w.db.App, w.svc)
	const payments, billing = "acme/platform/payments", "acme/platform/billing"
	both := w.member("Writer on both", payments, memory.RoleWriter, false)
	w.grant(billing, both, memory.RoleWriter, false)
	peer := w.member("Other payments writer", payments, memory.RoleWriter, false)

	up, n, err := svc.Stage(ctx, both, uuid.Nil, stagedPart(payments, "a.go"))
	if err != nil || n != 1 {
		t.Fatalf("stage: %v %d", err, n)
	}

	// Another principal, even with the same access, cannot use it.
	if _, _, err := svc.Stage(ctx, peer, up, stagedPart(payments, "b.go")); !errors.Is(err, codegraph.ErrUploadNotFound) {
		t.Errorf("peer staging into the upload: %v", err)
	}
	if _, err := svc.IngestUpload(ctx, peer, up, stagedPart(payments, "b.go")); !errors.Is(err, codegraph.ErrUploadNotFound) {
		t.Errorf("peer committing the upload: %v", err)
	}
	if n := w.count(peer, "SELECT count(*) FROM code_ingest_parts WHERE upload_id = $1", up); n != 0 {
		t.Errorf("peer sees %d of the upload's parts", n)
	}
	// The uploader cannot move it to another scope it can also write.
	var ve *memory.ValidationError
	if _, _, err := svc.Stage(ctx, both, up, stagedPart(billing, "b.go")); !errors.As(err, &ve) {
		t.Errorf("staging into another scope: %v", err)
	}
	if _, err := svc.IngestUpload(ctx, both, up, stagedPart(billing, "b.go")); err == nil {
		t.Error("committing the upload to another scope succeeded")
	}
	if n := w.count(w.owner, "SELECT count(*) FROM code_graphs g JOIN scopes s ON s.id = g.scope_id WHERE s.path = $1", billing); n != 0 {
		t.Errorf("a billing graph exists after a cross-scope commit: %d", n)
	}

	// Readers cannot stage.
	if _, _, err := svc.Stage(ctx, w.paymentsReader, uuid.Nil, stagedPart(payments, "a.go")); !errors.Is(err, memory.ErrForbidden) {
		t.Errorf("reader staging: %v", err)
	}
	// Losing write access hides the upload.
	up2, _, err := svc.Stage(ctx, peer, uuid.Nil, stagedPart(payments, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE scope_members SET role = 'reader' WHERE principal_id = $1", peer.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Stage(ctx, peer, up2, stagedPart(payments, "b.go")); !errors.Is(err, codegraph.ErrUploadNotFound) {
		t.Errorf("staging after losing write access: %v", err)
	}

	// Raw SQL: no forged parts or uploads for someone else.
	sc := w.scopes[payments]
	if err := w.asApp(peer, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO code_ingest_parts (upload_id, n, principal_id, scope_id, payload) VALUES ($1, 9, $2, $3, '{}')",
			up, both.ID, sc.ID)
		return err
	}); err == nil {
		t.Error("forged a part for another principal's upload")
	}
	if err := w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO code_ingest_uploads (org_id, scope_id, principal_id, repo, ref, commit_sha, full_extract, extractor)
			VALUES ($1, $2, $3, 'api', 'main', 'cccccccccccccccccccccccccccccccccccccccc', true, 'x')`, sc.OrgID, sc.ID, both.ID)
		return err
	}); err == nil {
		t.Error("created an upload for another principal")
	}
}

// TestStagedIngestRules: duplicates across parts are refused like
// duplicates within one request, the upload's header is fixed, and expired
// uploads are refused and purged.
func TestStagedIngestRules(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := codegraph.NewService(w.db.App, w.svc)
	const payments = "acme/platform/payments"
	p := w.paymentsWriter
	var ve *memory.ValidationError

	up, _, err := svc.Stage(ctx, p, uuid.Nil, stagedPart(payments, "a.go", "b.go"))
	if err != nil {
		t.Fatal(err)
	}
	// The same path with a different node key, so only the path check can
	// catch it.
	again := stagedPart(payments, "b.go")
	again.Files[0].Nodes[0].Key = "b.go#again"
	if _, err := svc.IngestUpload(ctx, p, up, again); !errors.As(err, &ve) {
		t.Errorf("a path in two parts: %v", err)
	}
	if n := w.count(w.owner, "SELECT count(*) FROM code_graphs"); n != 0 {
		t.Errorf("a refused staged ingest left %d graphs", n)
	}

	// A node key defined in two parts.
	up, _, err = svc.Stage(ctx, p, uuid.Nil, stagedPart(payments, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	dup := stagedPart(payments, "c.go")
	dup.Files[0].Nodes = append(dup.Files[0].Nodes, codegraph.Node{Key: "a.go", Kind: "function", Name: "x"})
	if _, err := svc.IngestUpload(ctx, p, up, dup); !errors.As(err, &ve) {
		t.Errorf("a key in two parts: %v", err)
	}

	// The header cannot change between parts.
	up, _, err = svc.Stage(ctx, p, uuid.Nil, stagedPart(payments, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	other := stagedPart(payments, "b.go")
	other.Commit = "dddddddddddddddddddddddddddddddddddddddd"
	if _, _, err := svc.Stage(ctx, p, up, other); !errors.As(err, &ve) {
		t.Errorf("a part for another commit: %v", err)
	}

	// Expired: refused, then purged; live uploads stay.
	live, _, err := svc.Stage(ctx, p, uuid.Nil, stagedPart(payments, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE code_ingest_uploads SET expires_at = now() - interval '1 minute' WHERE id = $1", up); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IngestUpload(ctx, p, up, stagedPart(payments, "b.go")); !errors.Is(err, codegraph.ErrUploadNotFound) {
		t.Errorf("expired upload: %v", err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE code_ingest_uploads SET expires_at = now() - interval '1 minute' WHERE id <> $1", live); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PurgeUploads(ctx); err != nil {
		t.Fatal(err)
	}
	var left []uuid.UUID
	rows, _ := w.db.Admin.Query(ctx, "SELECT id FROM code_ingest_uploads")
	for rows.Next() {
		var id uuid.UUID
		_ = rows.Scan(&id)
		left = append(left, id)
	}
	if len(left) != 1 || left[0] != live {
		t.Errorf("after purge: %v, want only %s", left, live)
	}
	// The live one still commits.
	res, err := svc.IngestUpload(ctx, p, live, stagedPart(payments, "b.go"))
	if err != nil || res.FilesChanged != 2 {
		t.Fatalf("commit: %+v, %v", res, err)
	}
}
