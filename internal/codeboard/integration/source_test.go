package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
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
	g.write("README.md", "# Shop\n\n## Setup\n\nRun it.\n\n## Usage\n\nCall New.\n")
	g.write(".codeboard/source-ignore", "docs/\n")
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	s.Source = client.LoadSourceOptions(g.dir)

	if out := mustSync(t, s, "ingested"); out.SourceUploaded != 4 { // go.mod, cart.go, api.go, README.md
		t.Fatalf("first sync uploaded %d files, want 4", out.SourceUploaded)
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
	if len(stored) != 4 {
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
		WHERE n.kind = 'file'`).Scan(&linked); err != nil || linked != 4 {
		t.Fatalf("file nodes linked to blobs: %d, %v", linked, err)
	}
	var docBlob *string
	if err := e.db.Admin.QueryRow(ctx, `SELECT attrs->>'blob' FROM code_nodes WHERE kind = 'file' AND key = 'docs/private.md'`).Scan(&docBlob); err != nil || docBlob != nil {
		t.Fatalf("ignored document: %v, %v", docBlob, err)
	}

	// Reading stored source through MCP (step 4).
	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.reader, "")
	if err != nil {
		t.Fatal(err)
	}
	text := func(out map[string]any, field string) string {
		m, _ := out[field].(map[string]any)
		s, _ := m["text"].(string)
		return s
	}
	ok := func(name string, args map[string]any) map[string]any {
		t.Helper()
		args["scope"], args["repo"] = "acme/platform/payments", "shop"
		out, isErr := call(t, cs, name, args)
		if isErr {
			t.Fatalf("%s %v: %v", name, args, out)
		}
		return out
	}
	if got := text(ok("graph_source", map[string]any{"node": "cart::New"}), "source"); got != "func New() int { return 1 }\n" {
		t.Errorf("graph_source of New: %q", got)
	}
	if got := text(ok("graph_source", map[string]any{"node": "cart::New", "context": 2}), "source"); !strings.HasPrefix(got, "const dbPassword") {
		t.Errorf("with context: %q", got)
	}
	if got := text(ok("graph_source", map[string]any{"node": "cart/cart.go"}), "source"); strings.Contains(got, secret) ||
		!strings.Contains(got, `dbPassword = "[redacted]`) {
		t.Errorf("whole file: %q", got)
	}
	if got := text(ok("doc_section", map[string]any{"section": "README.md::setup"}), "section"); got != "## Setup\n\nRun it.\n" {
		t.Errorf("doc_section by key: %q", got)
	}
	if got := text(ok("doc_section", map[string]any{"section": "usage"}), "section"); got != "## Usage\n\nCall New.\n" {
		t.Errorf("doc_section by title: %q", got)
	}
	// include_source returns the text alongside graph_node, graph_find and
	// graph_search results.
	inline := func(n any) string {
		m, _ := n.(map[string]any)
		src, _ := m["source"].(map[string]any)
		s, _ := src["text"].(string)
		return s
	}
	if got := inline(ok("graph_node", map[string]any{"node": "cart::New", "include_source": true})["node"]); got != "func New() int { return 1 }\n" {
		t.Errorf("graph_node include_source: %q", got)
	}
	if out := ok("graph_node", map[string]any{"node": "cart::New"}); inline(out["node"]) != "" {
		t.Errorf("graph_node returned source unasked: %v", out["node"])
	}
	// Listings inline declarations, never whole files.
	for _, n := range ok("graph_find", map[string]any{"query": "cart", "include_source": true})["nodes"].([]any) {
		if m, _ := n.(map[string]any); m["kind"] == "file" && inline(n) != "" {
			t.Errorf("graph_find inlined a whole file: %v", m["key"])
		}
	}
	found := ok("graph_find", map[string]any{"query": "New", "kinds": []string{"function"}, "include_source": true})
	if nodes, _ := found["nodes"].([]any); len(nodes) != 1 || inline(nodes[0]) != "func New() int { return 1 }\n" {
		t.Errorf("graph_find include_source: %v", found["nodes"])
	}
	// A budget too small to start a node leaves it out and says so.
	if out := ok("graph_find", map[string]any{"query": "New", "include_source": true, "source_chars": 10}); out["source_note"] == nil {
		t.Errorf("no note for a spent budget: %v", out)
	}

	// graph_query quotes the best declarations' source with snippets.
	q := ok("graph_query", map[string]any{"query": "Serve", "snippets": true})
	res, _ := q["result"].(map[string]any)
	if txt, _ := res["text"].(string); !strings.Contains(txt, "source:\n--- api::Serve  api/api.go:3-3\nfunc Serve() {}\n") ||
		res["snippets"] == nil || res["source_note"] != nil {
		t.Errorf("graph_query snippets: %v", res)
	}
	if res, _ := ok("graph_query", map[string]any{"query": "Serve"})["result"].(map[string]any); strings.Contains(res["text"].(string), "source:") {
		t.Errorf("graph_query quoted source unasked: %v", res)
	}

	// Inherited reading reaches the graph, not the source.
	if _, err := e.admin.CreateScope(ctx, e.owner.ID, "acme/platform/payments", "team", "sub", "Sub"); err != nil {
		t.Fatal(err)
	}
	below := e.member(t, "Sub reader", "acme/platform/payments/sub", memory.RoleReader, false)
	tok, err := auth.NewPATs(e.db.Admin).Issue(ctx, below.ID, "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	csBelow, err := env.connect(t, tok.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"scope": "acme/platform/payments", "repo": "shop", "node": "cart::New"}
	if out, isErr := call(t, csBelow, "graph_node", map[string]any{"scope": "acme/platform/payments", "repo": "shop", "node": "cart::New"}); isErr {
		t.Fatalf("inherited reader cannot read the graph: %v", out)
	}
	if out, isErr := call(t, csBelow, "graph_source", args); !isErr || errCode(out) != "source_unavailable" {
		t.Fatalf("inherited reader read source: %v", out)
	}
	// include_source does not fail for them: the graph comes back, the text
	// does not, and the note says why.
	inArgs := map[string]any{"scope": "acme/platform/payments", "repo": "shop", "node": "cart::New", "include_source": true}
	if out, isErr := call(t, csBelow, "graph_node", inArgs); isErr || inline(out["node"]) != "" || out["source_note"] == nil {
		t.Fatalf("inherited reader with include_source: %v", out)
	}
	qArgs := map[string]any{"scope": "acme/platform/payments", "repo": "shop", "query": "Serve", "snippets": true}
	if out, isErr := call(t, csBelow, "graph_query", qArgs); isErr {
		t.Fatalf("inherited reader's graph_query with snippets failed: %v", out)
	} else if res, _ := out["result"].(map[string]any); strings.Contains(res["text"].(string), "source:") || res["source_note"] == nil {
		t.Fatalf("inherited reader's graph_query quoted source: %v", res)
	}
	grepArgs := map[string]any{"scope": "acme/platform/payments", "repo": "shop", "pattern": "return 1"}
	if out, isErr := call(t, csBelow, "graph_grep", grepArgs); !isErr || errCode(out) != "source_unavailable" {
		t.Fatalf("inherited reader searched source: %v", out)
	}

	// graph_grep: lines with the declaration they fall in.
	matches := func(args map[string]any) []map[string]any {
		t.Helper()
		out := ok("graph_grep", args)
		res, _ := out["result"].(map[string]any)
		var ms []map[string]any
		for _, m := range res["matches"].([]any) {
			ms = append(ms, m.(map[string]any))
		}
		return ms
	}
	if ms := matches(map[string]any{"pattern": "return 1"}); len(ms) != 1 || ms[0]["file"] != "cart/cart.go" ||
		ms[0]["line"] != float64(5) || ms[0]["node"] != "cart::New" {
		t.Errorf("literal: %v", ms)
	}
	if ms := matches(map[string]any{"pattern": `func \w+\(\)`, "regex": true}); len(ms) != 2 {
		t.Errorf("regex: %v", ms)
	}
	if ms := matches(map[string]any{"pattern": "DBPASSWORD"}); len(ms) != 1 {
		t.Errorf("case-insensitive: %v", ms)
	}
	if ms := matches(map[string]any{"pattern": "DBPASSWORD", "case_sensitive": true}); len(ms) != 0 {
		t.Errorf("case-sensitive: %v", ms)
	}
	if ms := matches(map[string]any{"pattern": "func", "path_prefix": "api/"}); len(ms) != 1 || ms[0]["file"] != "api/api.go" {
		t.Errorf("path prefix: %v", ms)
	}
	if ms := matches(map[string]any{"pattern": secret[:12]}); len(ms) != 0 {
		t.Errorf("found the redacted credential: %v", ms)
	}
	if out, isErr := call(t, cs, "graph_grep", map[string]any{"scope": "acme/platform/payments", "repo": "shop",
		"pattern": "(unclosed", "regex": true}); !isErr || errCode(out) != "invalid_argument" {
		t.Errorf("bad regex: %v", out)
	}
	// In index mode nothing is served.
	pol := sourcepolicy.New(e.db.Operator, sourcepolicy.Deployment{})
	if _, err := pol.SetModeOperator(ctx, "acme/platform/payments", "index"); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, cs, "graph_source", args); !isErr || errCode(out) != "source_unavailable" ||
		!strings.Contains(fmt.Sprint(out), "source mode index") {
		t.Fatalf("index mode: %v", out)
	}
	if _, err := pol.SetModeOperator(ctx, "acme/platform/payments", "inherit"); err != nil {
		t.Fatal(err)
	}
	// index purged the files: the next commit uploads them again.

	// An incremental commit uploads only what changed.
	g.write("api/api.go", "package api\n\nfunc Serve() int { return 2 }\n")
	g.commit("change api")
	if out := mustSync(t, s, "ingested"); out.SourceUploaded != 4 {
		t.Fatalf("sync after the purge uploaded %d files, want 4 (all, again)", out.SourceUploaded)
	}
	g.write("api/api.go", "package api\n\nfunc Serve() int { return 3 }\n")
	g.commit("change api again")
	if out := mustSync(t, s, "ingested"); out.SourceUploaded != 1 {
		t.Fatalf("incremental sync uploaded %d files, want 1", out.SourceUploaded)
	}

	// The graph worker's clean-up removes the replaced api.go, and keeps the
	// four files the graph references.
	var gone int64
	if err := e.db.Graph.QueryRow(ctx, `SELECT cb_gc_code_blobs(interval '0', 100)`).Scan(&gone); err != nil || gone != 1 || len(blobs()) != 4 {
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

// TestGraphGrepSkipsNULFiles: a file with a NUL byte is valid UTF-8 to Go
// but cannot be PostgreSQL text. The client treats it as binary and does
// not upload it, the server refuses it, and graph_grep keeps working when
// such a file is already stored in the scope (by an older client), whether
// or not a graph references it. Before migration 00029, one such blob
// anywhere in the scope failed every graph_grep with an internal error.
func TestGraphGrepSkipsNULFiles(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	g := newGitRepo(t)
	const nulFile = "export function highlight(terms: string[]) {\n  return terms.join(\"\x00\");\n}\n"
	g.write("web/highlight.ts", nulFile)
	g.write("api/api.go", "package api\n\nfunc Serve() {}\n")
	g.commit("first")
	s := e.syncer(t, g, t.TempDir())
	mustSync(t, s, "ingested")

	var nulLinked int
	if err := e.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE kind = 'file' AND key = 'web/highlight.ts' AND attrs ? 'blob'`).
		Scan(&nulLinked); err != nil || nulLinked != 0 {
		t.Fatalf("the client linked a file with a NUL byte: %d, %v", nulLinked, err)
	}
	api := e.api(e.writer)
	if _, err := api.PutBlobs(ctx, "acme/platform/payments", [][]byte{[]byte("a\x00b\n")}); !hasCode(err, connect.CodeInvalidArgument) {
		t.Errorf("NUL byte upload: %v", err)
	}

	// What an older client and server stored: one blob no graph references,
	// and one the file node names.
	for _, content := range []string{"orphan \x00 Serve\n", nulFile} {
		if _, err := e.db.Admin.Exec(ctx, `INSERT INTO code_blobs (scope_id, org_id, sha256, content, created_by)
			SELECT s.id, s.org_id, sha256($1::bytea), $1::bytea, $2 FROM scopes s WHERE s.path = 'acme/platform/payments'`,
			[]byte(content), e.owner.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.Admin.Exec(ctx, `UPDATE code_nodes SET attrs = attrs || jsonb_build_object('blob', encode(sha256($1::bytea), 'hex'))
		WHERE kind = 'file' AND key = 'web/highlight.ts'`,
		[]byte(nulFile)); err != nil {
		t.Fatal(err)
	}

	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.reader, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{"pattern": "Serve"}, {"pattern": `func \w+`, "regex": true}, {"pattern": "highlight"}} {
		args["scope"], args["repo"] = "acme/platform/payments", "shop"
		out, isErr := call(t, cs, "graph_grep", args)
		if isErr {
			t.Fatalf("graph_grep %v: %v", args, out)
		}
		res, _ := out["result"].(map[string]any)
		ms, _ := res["matches"].([]any)
		for _, m := range ms {
			if f := m.(map[string]any)["file"]; f != "api/api.go" {
				t.Errorf("graph_grep %v matched %v, a file with a NUL byte", args["pattern"], f)
			}
		}
		if args["pattern"] == "Serve" && len(ms) != 1 {
			t.Errorf("graph_grep Serve: %v", ms)
		}
	}
}

func hasCode(err error, code connect.Code) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Code == code
}
