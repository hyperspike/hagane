package integration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/sourcepolicy"
)

// TestClientSyncUploadsSource: in a full-mode scope a sync uploads each
// extracted file, redacted, once; file nodes name their content; paths in
// .codeboard/source-ignore stay home; lowering the mode purges what was
// stored and later syncs send nothing.
func TestClientSyncUploadsSource(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	g := newGitRepo(t)
	secret := "h7Gq2LmZ9" + "xVb4Rt1Nc8K"
	cart := "package cart\n\nconst dbPassword = \"" + secret + "\"\n\nfunc New() int { return 1 }\n"
	g.write("cart/cart.go", cart)
	g.write("api/api.go", "package api\n\nfunc Serve() {}\n")
	g.write("docs/private.md", "# Private\n\nInternal notes.\n")
	g.write(".codeboard/source-ignore", "docs/\n")
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	s.Source = client.LoadSourceOptions(g.dir)

	if out := mustSync(t, s, "ingested"); out.SourceUploaded != 2 {
		t.Fatalf("first sync uploaded %d files, want 2", out.SourceUploaded)
	}
	blobs := func() []string {
		t.Helper()
		rows, err := e.db.Admin.Query(ctx, `SELECT convert_from(content, 'UTF8') FROM code_blobs ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var c string
			_ = rows.Scan(&c)
			out = append(out, c)
		}
		return out
	}
	stored := blobs()
	if len(stored) != 2 {
		t.Fatalf("stored %d blobs", len(stored))
	}
	for _, c := range stored {
		if strings.Contains(c, secret) {
			t.Fatal("a credential was stored")
		}
		if strings.HasPrefix(c, "package cart") && (len(c) != len(cart) || !strings.Contains(c, `dbPassword = "[redacted]`)) {
			t.Fatalf("cart.go stored as %q", c)
		}
	}
	// File nodes point at stored content; the ignored document has none.
	var linked int
	if err := e.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes n JOIN code_blobs b ON n.attrs->>'blob' = encode(b.sha256, 'hex')
		WHERE n.kind = 'file'`).Scan(&linked); err != nil || linked != 2 {
		t.Fatalf("file nodes linked to blobs: %d, %v", linked, err)
	}
	var docBlob *string
	if err := e.db.Admin.QueryRow(ctx, `SELECT attrs->>'blob' FROM code_nodes WHERE kind = 'file' AND key = 'docs/private.md'`).Scan(&docBlob); err != nil || docBlob != nil {
		t.Fatalf("ignored document: %v, %v", docBlob, err)
	}

	// An incremental commit uploads only what changed.
	g.write("api/api.go", "package api\n\nfunc Serve() int { return 2 }\n")
	g.commit("change api")
	if out := mustSync(t, s, "ingested"); out.SourceUploaded != 1 {
		t.Fatalf("incremental sync uploaded %d files, want 1", out.SourceUploaded)
	}

	// The graph worker's clean-up removes the replaced api.go, and keeps the
	// two files the graph references.
	var gone int64
	if err := e.db.Graph.QueryRow(ctx, `SELECT cb_gc_code_blobs(interval '0', 100)`).Scan(&gone); err != nil || gone != 1 || len(blobs()) != 2 {
		t.Fatalf("clean-up deleted %d (%v), %d left", gone, err, len(blobs()))
	}

	// The server checks what clients send.
	api := e.api(e.writer)
	if _, err := api.PutBlobs(ctx, "acme/platform/payments", [][]byte{[]byte("token = \"" + "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8\"")}); !hasCode(err, connect.CodeInvalidArgument) {
		t.Errorf("unredacted credential: %v", err)
	}
	if _, err := api.PutBlobs(ctx, "acme/platform/payments", [][]byte{{0xff, 0xfe}}); !hasCode(err, connect.CodeInvalidArgument) {
		t.Errorf("binary: %v", err)
	}
	if _, err := e.api(e.reader).PutBlobs(ctx, "acme/platform/payments", [][]byte{[]byte("x")}); !hasCode(err, connect.CodePermissionDenied) {
		t.Errorf("reader upload: %v", err)
	}

	// Lowering the mode purges at once, and later syncs send nothing.
	pol := sourcepolicy.New(e.db.Operator, sourcepolicy.Deployment{})
	if _, err := pol.SetModeOperator(ctx, "acme/platform", "off"); err != nil {
		t.Fatal(err)
	}
	if n := len(blobs()); n != 0 {
		t.Fatalf("%d blobs left after turning source off", n)
	}
	if _, err := api.PutBlobs(ctx, "acme/platform/payments", [][]byte{[]byte("x")}); !hasCode(err, connect.CodeFailedPrecondition) {
		t.Errorf("upload with source off: %v", err)
	}
	g.write("cart/cart.go", cart+"\nfunc Extra() {}\n")
	g.commit("extra")
	if out := mustSync(t, s, "ingested"); out.SourceUploaded != 0 {
		t.Fatalf("sync with source off uploaded %d", out.SourceUploaded)
	}
	var stillLinked int
	if err := e.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE kind = 'file' AND key = 'cart/cart.go' AND attrs ? 'blob'`).Scan(&stillLinked); err != nil || stillLinked != 0 {
		t.Fatalf("cart.go still names a blob: %d, %v", stillLinked, err)
	}
}

func hasCode(err error, code connect.Code) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Code == code
}
