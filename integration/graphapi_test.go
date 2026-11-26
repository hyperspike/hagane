package integration

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"vouchersecurity.com/codeboard/internal/auth"
	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/graphapi"
	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/server"
)

type graphEnv struct {
	*tree
	url    string
	writer string // PAT of a writer on acme/platform/payments
	reader string // PAT of a reader on acme/platform/payments
	other  string // PAT of a writer on acme/platform/billing
}

func newGraphEnv(t *testing.T, maxIngest int64) *graphEnv {
	t.Helper()
	tr := newTree(t)
	srv := httptest.NewServer(server.New(server.Options{Pool: tr.pool, Search: tr.search, DisablePortal: true,
		DefaultScope: "acme/platform/payments", MaxIngestBytes: maxIngest, RatePerSecond: -1}))
	t.Cleanup(srv.Close)
	pat := func(p memory.Principal) string {
		tok, err := auth.NewPATs(tr.db.Admin).Issue(context.Background(), p.ID, "test", 0)
		if err != nil {
			t.Fatal(err)
		}
		return tok.Secret
	}
	return &graphEnv{tree: tr, url: srv.URL,
		writer: pat(tr.member(t, "Payments writer", "acme/platform/payments", memory.RoleWriter, false)),
		reader: pat(tr.member(t, "Payments reader", "acme/platform/payments", memory.RoleReader, false)),
		other:  pat(tr.member(t, "Billing writer", "acme/platform/billing", memory.RoleWriter, false)),
	}
}

type postOpts struct {
	token, method, contentType string
	gzip                       bool
	raw                        []byte
	encoding                   string // Content-Encoding to claim, without encoding the body
}

// post sends an ingest and returns the status and decoded JSON body.
func (e *graphEnv) post(t *testing.T, in any, o postOpts) (int, map[string]any) {
	t.Helper()
	body := o.raw
	if body == nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			t.Fatal(err)
		}
	}
	if o.gzip {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(body)
		_ = zw.Close()
		body = buf.Bytes()
	}
	method := o.method
	if method == "" {
		method = http.MethodPost
	}
	req, _ := http.NewRequest(method, e.url+graphapi.Path, bytes.NewReader(body))
	if o.token != "" {
		req.Header.Set("Authorization", "Bearer "+o.token)
	}
	ct := o.contentType
	if ct == "" {
		ct = "application/json"
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("User-Agent", "codeboard-client/test")
	if o.gzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	if o.encoding != "" {
		req.Header.Set("Content-Encoding", o.encoding)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("non-JSON response %d: %q", resp.StatusCode, raw)
	}
	return resp.StatusCode, out
}

func ingestDoc(commit, base string, full bool, files []codegraph.File, removed ...string) codegraph.IngestInput {
	return codegraph.IngestInput{Scope: "acme/platform/payments", Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: commit, BaseCommit: base, Full: full, Files: files, Removed: removed}
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestGraphIngestEndpoint(t *testing.T) {
	e := newGraphEnv(t, 64<<10)
	full := ingestDoc(c1, "", true, repoV1())

	for _, c := range []struct {
		name   string
		o      postOpts
		status int
		code   string
	}{
		{"no credential", postOpts{}, 401, "unauthenticated"},
		{"bad credential", postOpts{token: auth.TokenPrefix + "nope"}, 401, "unauthenticated"},
		{"wrong method", postOpts{token: e.writer, method: http.MethodPut}, 405, "method_not_allowed"},
		{"wrong content type", postOpts{token: e.writer, contentType: "text/plain"}, 415, "unsupported_media_type"},
		{"reader", postOpts{token: e.reader, gzip: true}, 403, "permission_denied"},
		{"sibling project writer", postOpts{token: e.other}, 404, "not_found"},
		{"unknown field", postOpts{token: e.writer, raw: []byte(`{"scope":"acme/platform/payments","bogus":1}`)}, 400, "invalid_argument"},
		{"trailing document", postOpts{token: e.writer, raw: []byte(`{} {}`)}, 400, "invalid_argument"},
		{"charset parameter, empty document", postOpts{token: e.writer, raw: []byte("{}"), contentType: "application/json; charset=utf-8"}, 400, "invalid_argument"},
		{"claims gzip, is not", postOpts{token: e.writer, raw: []byte("{}"), encoding: "gzip"}, 400, "invalid_argument"},
		{"unsupported encoding", postOpts{token: e.writer, raw: []byte("{}"), encoding: "br"}, 415, "unsupported_media_type"},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := e.post(t, full, c.o)
			if status != c.status || errCode(body) != c.code {
				t.Fatalf("got %d %v, want %d %s", status, body, c.status, c.code)
			}
		})
	}

	// Oversized: plain, and a small gzip body that inflates past the limit.
	big := ingestDoc(c1, "", true, repoV1())
	big.Files[0].Nodes[1].Summary = strings.Repeat("x", 80<<10)
	if status, body := e.post(t, big, postOpts{token: e.writer}); status != 413 || errCode(body) != "too_large" {
		t.Fatalf("oversized plain body: %d %v", status, body)
	}
	if status, body := e.post(t, big, postOpts{token: e.writer, gzip: true}); status != 413 || errCode(body) != "too_large" {
		t.Fatalf("oversized after decompression: %d %v", status, body)
	}

	// The real thing: full (gzip), incremental (plain), then a stale base.
	status, body := e.post(t, full, postOpts{token: e.writer, gzip: true})
	if status != 200 || body["nodes_written"] != float64(7) || body["state_version"] != float64(2) {
		t.Fatalf("full ingest: %d %v", status, body)
	}
	status, body = e.post(t, ingestDoc(c2, c1, false, nil, "util.go"), postOpts{token: e.writer})
	if status != 200 || body["files_removed"] != float64(1) {
		t.Fatalf("incremental ingest: %d %v", status, body)
	}
	status, body = e.post(t, ingestDoc(c3, c1, false, nil, "lib.go"), postOpts{token: e.writer})
	if status != 409 || errCode(body) != "conflict" || body["error"].(map[string]any)["current_head"] != c2 {
		t.Fatalf("stale base: %d %v", status, body)
	}
	if status, body := e.post(t, ingestDoc(c3, c2, true, nil), postOpts{token: e.writer, raw: []byte(`{"scope":`)}); status != 400 {
		t.Fatalf("truncated JSON: %d %v", status, body)
	}

	// Ingests are attributed to the API channel and the client's User-Agent.
	var channel, client string
	if err := e.db.Admin.QueryRow(context.Background(),
		`SELECT attribution->>'channel', attribution->>'client_name' FROM code_graph_commits WHERE commit_sha = $1`, c2).
		Scan(&channel, &client); err != nil {
		t.Fatal(err)
	}
	if channel != "api" || client != "codeboard-client/test" {
		t.Fatalf("attribution channel=%q client=%q", channel, client)
	}
}

func TestGraphMCPTools(t *testing.T) {
	e := newGraphEnv(t, 0)
	files := append(repoV1(), goFile("cmd/tool/main.go", []string{"main"}, map[string]string{"main": "lib.go::Helper"}))
	if status, body := e.post(t, ingestDoc(c1, "", true, files), postOpts{token: e.writer, gzip: true}); status != 200 {
		t.Fatalf("ingest: %d %v", status, body)
	}
	if _, err := codegraph.NewMaintainer(e.db.Graph).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	env := &mcpEnv{url: e.url + "/mcp", tr: e.tree}
	cs, err := env.connect(t, e.reader, "")
	if err != nil {
		t.Fatal(err)
	}
	list, err := cs.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		if strings.HasPrefix(tool.Name, "graph_") && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s is not marked read-only", tool.Name)
		}
	}
	for _, want := range []string{"graph_list", "graph_find", "graph_node", "graph_neighbors", "graph_traverse",
		"graph_path", "graph_affected", "graph_hubs", "graph_stats"} {
		if !slices.Contains(names, want) {
			t.Errorf("tool %s not listed", want)
		}
	}

	ok := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, isErr := call(t, cs, name, args)
		if isErr {
			t.Fatalf("%s(%v): %v", name, args, out)
		}
		if n, _ := out["notice"].(string); !strings.HasPrefix(n, "UNTRUSTED DATA") {
			t.Fatalf("%s result lacks the untrusted-data notice", name)
		}
		return out
	}
	keysOf := func(v any, field string) []string {
		var out []string
		for _, x := range v.([]any) {
			m := x.(map[string]any)
			if field != "" {
				m = m[field].(map[string]any)
			}
			out = append(out, m["key"].(string))
		}
		return out
	}

	graphs := ok("graph_list", nil)["graphs"].([]any)
	if len(graphs) != 1 || graphs[0].(map[string]any)["head_commit"] != c1 {
		t.Fatalf("graph_list: %v", graphs)
	}
	if got := keysOf(ok("graph_find", map[string]any{"query": "run"})["nodes"], ""); !slices.Equal(got, []string{"lib.go::Run"}) {
		t.Fatalf("graph_find run: %v", got)
	}
	node := ok("graph_node", map[string]any{"node": "Run"})
	if node["node"].(map[string]any)["degree"] != float64(3) {
		t.Fatalf("graph_node Run: %v", node["node"])
	}
	if got := keysOf(ok("graph_neighbors", map[string]any{"node": "lib.go::Run", "direction": "in", "edge_kinds": []string{"calls"}})["neighbors"], "node"); !slices.Equal(got, []string{"main.go::main"}) {
		t.Fatalf("graph_neighbors in: %v", got)
	}
	sg := ok("graph_traverse", map[string]any{"node": "main.go::main", "direction": "out", "depth": 3})
	if got := keysOf(sg["nodes"], ""); !slices.Equal(got, []string{"main.go::main", "lib.go::Run", "util.go::Clean"}) {
		t.Fatalf("graph_traverse nodes: %v", got)
	}
	if n := len(sg["edges"].([]any)); n != 2 {
		t.Fatalf("graph_traverse edges: %v", sg["edges"])
	}
	for _, c := range []struct{ from, to, dir string }{
		{"main.go::main", "util.go::Clean", "forward"},
		{"util.go::Clean", "main.go::main", "reverse"},
	} {
		path := ok("graph_path", map[string]any{"from": c.from, "to": c.to})["path"].(map[string]any)
		if path["found"] != true || path["direction"] != c.dir || len(path["steps"].([]any)) != 3 {
			t.Fatalf("graph_path %s -> %s: %v", c.from, c.to, path)
		}
	}
	impact := ok("graph_affected", map[string]any{"node": "util.go::Clean"})
	if got := keysOf(impact["dependents"], ""); !slices.Equal(got, []string{"lib.go::Run", "main.go::main"}) {
		t.Fatalf("graph_affected dependents: %v", got)
	}
	if files := impact["files"].([]any); len(files) != 2 {
		t.Fatalf("graph_affected files: %v", files)
	}
	if hub := ok("graph_hubs", map[string]any{"limit": 1})["hubs"].([]any); hub[0].(map[string]any)["key"] != "lib.go::Run" {
		t.Fatalf("graph_hubs: %v", hub)
	}
	stats := ok("graph_stats", nil)["stats"].(map[string]any)
	if stats["files"] != float64(4) {
		t.Fatalf("graph_stats: %v", stats)
	}

	// "main" names two functions: the tool says so and lists both keys.
	out, isErr := call(t, cs, "graph_node", map[string]any{"node": "main"})
	if !isErr || errCode(out) != "ambiguous" || !strings.Contains(fmt.Sprint(out), "cmd/tool/main.go::main") {
		t.Fatalf("ambiguous node: %v", out)
	}
	// A principal without access to the scope sees no graph at all.
	other, err := env.connect(t, e.other, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]map[string]any{
		"graph_list":     {"scope": "acme/platform/payments"},
		"graph_find":     {"scope": "acme/platform/payments", "query": "run"},
		"graph_traverse": {"scope": "acme/platform/payments", "node": "main.go::main"},
		"graph_path":     {"scope": "acme/platform/payments", "from": "main.go::main", "to": "util.go::Clean"},
	} {
		out, isErr := call(t, other, name, args)
		if !isErr || errCode(out) != "not_found" {
			t.Fatalf("%s by a billing writer: %v", name, out)
		}
	}
	// Edge kinds absent from the graph narrow the walk instead of failing.
	if n := len(ok("graph_traverse", map[string]any{"node": "main.go::main", "edge_kinds": []string{"no_such_kind"}})["nodes"].([]any)); n != 1 {
		t.Fatalf("traverse along an absent edge kind returned %d nodes, want the start node only", n)
	}
}
