package integration

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/rpc"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
	"github.com/hyperspike/hagane/internal/codeboard/server"
)

const ingestPath = "/rpc" + codeboardv1connect.GraphServiceIngestProcedure

type graphEnv struct {
	*tree
	handler http.Handler
	url     string
	writer  string // PAT of a writer on acme/platform/payments
	reader  string // PAT of a reader on acme/platform/payments
	other   string // PAT of a writer on acme/platform/billing
}

func newGraphEnv(t *testing.T, maxIngest int64) *graphEnv {
	t.Helper()
	tr := newTree(t)
	h := server.New(server.Options{Pool: tr.pool, Search: tr.search, DisablePortal: true,
		DefaultScope: "acme/platform/payments", MaxIngestBytes: maxIngest, RatePerSecond: -1})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	pat := func(p memory.Principal) string {
		tok, err := auth.NewPATs(tr.db.Admin).Issue(context.Background(), p.ID, "test", 0)
		if err != nil {
			t.Fatal(err)
		}
		return tok.Secret
	}
	return &graphEnv{tree: tr, handler: h, url: srv.URL,
		writer: pat(tr.member(t, "Payments writer", "acme/platform/payments", memory.RoleWriter, false)),
		reader: pat(tr.member(t, "Payments reader", "acme/platform/payments", memory.RoleReader, false)),
		other:  pat(tr.member(t, "Billing writer", "acme/platform/billing", memory.RoleWriter, false)),
	}
}

// api is the Codeboard client's own API, as `codeboard client` uses it.
func (e *graphEnv) api(token string) *client.API {
	return &client.API{Base: e.url, Token: token, UserAgent: "codeboard-client/test"}
}

// authed adds a bearer token to every request of a generated client.
type authed struct {
	hc    *http.Client
	token string
}

func (a authed) Do(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if a.token != "" {
		r.Header.Set("Authorization", "Bearer "+a.token)
	}
	return a.hc.Do(r)
}

// graphClient is a generated GraphService client speaking the protocol the
// options choose (Connect by default).
func graphClient(hc *http.Client, base, token string, opts ...connecthttp.Option) codeboardv1connect.GraphServiceClient {
	return codeboardv1connect.NewGraphServiceClient(connect.NewClient(
		connecthttp.NewTransport(authed{hc: hc, token: token}, base+"/rpc", opts...)))
}

type rawOpts struct {
	token, method, contentType string
	gzip                       bool
	encoding                   string // Content-Encoding to claim, without encoding the body
}

// raw sends a hand-built Connect unary request, as curl would, and returns
// the HTTP status and the decoded JSON body (nil when it is not JSON).
func (e *graphEnv) raw(t *testing.T, body []byte, o rawOpts) (int, map[string]any) {
	t.Helper()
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
	req, _ := http.NewRequest(method, e.url+ingestPath, bytes.NewReader(body))
	if o.token != "" {
		req.Header.Set("Authorization", "Bearer "+o.token)
	}
	ct := o.contentType
	if ct == "" {
		ct = "application/json"
	}
	req.Header.Set("Content-Type", ct)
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
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

func ingestDoc(commit, base string, full bool, files []codegraph.File, removed ...string) codegraph.IngestInput {
	return codegraph.IngestInput{Scope: "acme/platform/payments", Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: commit, BaseCommit: base, Full: full, Files: files, Removed: removed}
}

func ingestReq(t *testing.T, in codegraph.IngestInput) *codeboardv1.IngestRequest {
	t.Helper()
	req, err := rpc.IngestRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func ingestJSON(t *testing.T, in codegraph.IngestInput) []byte {
	t.Helper()
	b, err := protojson.Marshal(ingestReq(t, in))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// errCode is the code of an MCP tool error result.
func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// conflictHead returns the IngestConflict detail's head of an ABORTED error.
func conflictHead(t *testing.T, err error) string {
	t.Helper()
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeAborted {
		t.Fatalf("want ABORTED, got %v", err)
	}
	for _, d := range ce.Details() {
		if m, err := connectproto.UnmarshalErrorDetail(d); err == nil {
			if c, ok := m.(*codeboardv1.IngestConflict); ok {
				return c.GetHeadCommit()
			}
		}
	}
	t.Fatalf("ABORTED without an IngestConflict detail: %v", err)
	return ""
}

func TestGraphIngestRPC(t *testing.T) {
	e := newGraphEnv(t, 64<<10)
	ctx := context.Background()
	full := ingestDoc(c1, "", true, repoV1())

	// Refusals through a generated client, before anything is stored.
	for _, c := range []struct {
		name  string
		token string
		want  connect.Code
	}{
		{"no credential", "", connect.CodeUnauthenticated},
		{"bad credential", auth.TokenPrefix + "nope", connect.CodeUnauthenticated},
		{"reader", e.reader, connect.CodePermissionDenied},
		{"sibling project writer", e.other, connect.CodeNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := graphClient(http.DefaultClient, e.url, c.token, connecthttp.WithSendGzip()).Ingest(ctx, ingestReq(t, full))
			if got := connect.CodeOf(err); got != c.want {
				t.Fatalf("got %v (%v), want %v", got, err, c.want)
			}
		})
	}

	// Malformed requests, sent by hand as Connect JSON.
	for _, c := range []struct {
		name   string
		body   []byte
		o      rawOpts
		status int
		code   string
	}{
		{"wrong method", ingestJSON(t, full), rawOpts{token: e.writer, method: http.MethodPut}, 405, ""},
		{"wrong content type", ingestJSON(t, full), rawOpts{token: e.writer, contentType: "text/plain"}, 415, ""},
		{"unknown field", []byte(`{"scope":"acme/platform/payments","bogus":1}`), rawOpts{token: e.writer}, 400, "invalid_argument"},
		{"trailing document", []byte(`{} {}`), rawOpts{token: e.writer}, 400, "invalid_argument"},
		{"charset parameter, empty document", []byte("{}"), rawOpts{token: e.writer, contentType: "application/json; charset=utf-8"}, 400, "invalid_argument"},
		{"truncated JSON", []byte(`{"scope":`), rawOpts{token: e.writer}, 400, "invalid_argument"},
		{"claims gzip, is not", []byte("{}"), rawOpts{token: e.writer, encoding: "gzip"}, 400, "invalid_argument"},
		{"unsupported encoding", []byte("{}"), rawOpts{token: e.writer, encoding: "br"}, 501, "unimplemented"},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := e.raw(t, c.body, c.o)
			if code, _ := body["code"].(string); status != c.status || code != c.code {
				t.Fatalf("got %d %v, want %d %q", status, body, c.status, c.code)
			}
		})
	}

	// Oversized: a plain body over the cap is refused before it is read; a
	// small gzip body that inflates past the cap is stopped while inflating.
	big := ingestDoc(c1, "", true, repoV1())
	big.Files[0].Nodes[1].Summary = strings.Repeat("x", 80<<10)
	if status, body := e.raw(t, ingestJSON(t, big), rawOpts{token: e.writer}); status != 429 || body["code"] != "resource_exhausted" {
		t.Fatalf("oversized plain body: %d %v", status, body)
	}
	if status, body := e.raw(t, ingestJSON(t, big), rawOpts{token: e.writer, gzip: true}); status != 429 || body["code"] != "resource_exhausted" {
		t.Fatalf("oversized after decompression: %d %v", status, body)
	}
	if _, err := e.api(e.writer).Ingest(ctx, big); err == nil {
		t.Fatal("oversized ingest through the client succeeded")
	}

	// The real thing through the client: full, incremental, then a stale
	// base, which the client reports as a conflict naming the head.
	api := e.api(e.writer)
	res, err := api.Ingest(ctx, full)
	if err != nil || res.NodesWritten != 7 || res.StateVersion != 2 {
		t.Fatalf("full ingest: %+v %v", res, err)
	}
	res, err = api.Ingest(ctx, ingestDoc(c2, c1, false, nil, "util.go"))
	if err != nil || res.FilesRemoved != 1 {
		t.Fatalf("incremental ingest: %+v %v", res, err)
	}
	_, err = api.Ingest(ctx, ingestDoc(c3, c1, false, nil, "lib.go"))
	var conflict *client.IngestConflict
	if !errors.As(err, &conflict) || conflict.CurrentHead != c2 {
		t.Fatalf("stale base: %v", err)
	}

	// Ingests are attributed to the API channel and the client's User-Agent.
	var channel, ua, tool string
	if err := e.db.Admin.QueryRow(ctx,
		`SELECT attribution->>'channel', attribution->>'client_name', attribution->>'tool' FROM code_graph_commits WHERE commit_sha = $1`, c2).
		Scan(&channel, &ua, &tool); err != nil {
		t.Fatal(err)
	}
	if channel != "api" || ua != "codeboard-client/test" || tool != "graph_ingest" {
		t.Fatalf("attribution channel=%q client=%q tool=%q", channel, ua, tool)
	}
}

// TestGraphIngestProtocols: the server speaks gRPC (over HTTP/2) and
// gRPC-Web as well as Connect, and the conflict detail survives each.
func TestGraphIngestProtocols(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	if _, err := e.api(e.writer).Ingest(ctx, ingestDoc(c1, "", true, repoV1())); err != nil {
		t.Fatal(err)
	}
	h2 := httptest.NewUnstartedServer(e.handler)
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)

	stale := ingestDoc(c3, c2, false, nil, "lib.go")
	for name, gc := range map[string]codeboardv1connect.GraphServiceClient{
		"connect":  graphClient(http.DefaultClient, e.url, e.writer),
		"grpc-web": graphClient(http.DefaultClient, e.url, e.writer, connecthttp.WithGRPCWeb()),
		"grpc":     graphClient(h2.Client(), h2.URL, e.writer, connecthttp.WithGRPC()),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := gc.Ingest(ctx, ingestReq(t, stale))
			if head := conflictHead(t, err); head != c1 {
				t.Fatalf("conflict head %q, want %q", head, c1)
			}
		})
	}
	_, err := graphClient(h2.Client(), h2.URL, e.reader, connecthttp.WithGRPC()).Ingest(ctx, ingestReq(t, stale))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("grpc reader: %v", err)
	}
}

// TestGraphIngestRateLimit: ingests are limited per principal, and the
// client reads the delay from the RetryInfo detail.
func TestGraphIngestRateLimit(t *testing.T) {
	e := newGraphEnv(t, 0)
	api := e.api(e.writer)
	for range 200 {
		// An invalid ingest is cheap and still counts against the limit.
		_, err := api.Ingest(context.Background(), codegraph.IngestInput{})
		var ae *client.APIError
		if !errors.As(err, &ae) {
			t.Fatalf("want *client.APIError, got %v", err)
		}
		if ae.Code == connect.CodeInvalidArgument {
			continue
		}
		if ae.Code != connect.CodeResourceExhausted || ae.RetryAfter <= 0 {
			t.Fatalf("rate limited without a retry delay: %+v", ae)
		}
		// Another principal is unaffected.
		_, err = e.api(e.reader).Ingest(context.Background(), codegraph.IngestInput{})
		if connect.CodeOf(err) == connect.CodeResourceExhausted || errors.As(err, &ae) && ae.Code == connect.CodeResourceExhausted {
			t.Fatalf("reader throttled by the writer's ingests: %v", err)
		}
		return
	}
	t.Fatal("200 ingests were never rate-limited")
}

func TestGraphMCPTools(t *testing.T) {
	e := newGraphEnv(t, 0)
	files := append(repoV1(), goFile("cmd/tool/main.go", []string{"main"}, map[string]string{"main": "lib.go::Helper"}))
	if _, err := e.api(e.writer).Ingest(context.Background(), ingestDoc(c1, "", true, files)); err != nil {
		t.Fatalf("ingest: %v", err)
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
	for _, want := range []string{"graph_list", "graph_query", "graph_find", "graph_search", "graph_node", "graph_neighbors", "graph_traverse",
		"graph_path", "graph_affected", "graph_hubs", "graph_community", "graph_report", "graph_cycles", "graph_diff", "graph_stats"} {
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
	// The default direction, any, follows edges both ways: Run's caller and
	// its callee. pgGraph's own "any" followed outgoing edges only.
	for dir, want := range map[string][]string{
		"":    {"lib.go::Run", "lib.go", "main.go::main", "util.go::Clean"},
		"any": {"lib.go::Run", "lib.go", "main.go::main", "util.go::Clean"},
		"in":  {"lib.go::Run", "lib.go", "main.go::main"},
		"out": {"lib.go::Run", "util.go::Clean"},
	} {
		args := map[string]any{"node": "lib.go::Run", "depth": 1}
		if dir != "" {
			args["direction"] = dir
		}
		around := ok("graph_traverse", args)
		if got := keysOf(around["nodes"], ""); !slices.Equal(got, want) {
			t.Errorf("graph_traverse from Run, direction %q: %v, want %v", dir, got, want)
		}
		if dir == "any" && len(around["edges"].([]any)) != 3 {
			t.Errorf("graph_traverse any edges: %v", around["edges"])
		}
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
	// By score, Clean (depended on by both main and Run) leads; by degree, Run.
	if hub := ok("graph_hubs", map[string]any{"limit": 1})["hubs"].([]any); hub[0].(map[string]any)["key"] != "util.go::Clean" {
		t.Fatalf("graph_hubs: %v", hub)
	}
	if hub := ok("graph_hubs", map[string]any{"limit": 1, "by_degree": true})["hubs"].([]any); hub[0].(map[string]any)["key"] != "lib.go::Run" {
		t.Fatalf("graph_hubs by_degree: %v", hub)
	}
	comms := ok("graph_community", nil)["communities"].([]any)
	if len(comms) == 0 || comms[0].(map[string]any)["label"] == "" {
		t.Fatalf("graph_community list: %v", comms)
	}
	comm := ok("graph_community", map[string]any{"node": "lib.go::Run"})
	if members := keysOf(comm["members"], ""); !slices.Contains(members, "lib.go::Run") {
		t.Fatalf("graph_community of Run: %v", comm)
	}
	id := comm["community"].(map[string]any)["id"]
	if again := ok("graph_community", map[string]any{"community": id}); again["community"].(map[string]any)["size"] != comm["community"].(map[string]any)["size"] {
		t.Fatalf("graph_community by number: %v", again)
	}
	if rep := ok("graph_report", nil)["report"].(map[string]any); len(rep["hubs"].([]any)) == 0 || rep["stats"] == nil {
		t.Fatalf("graph_report: %v", rep)
	}
	if md, _ := ok("graph_report", map[string]any{"format": "markdown"})["markdown"].(string); !strings.HasPrefix(md, "# Graph report: ") {
		t.Fatalf("graph_report markdown: %q", md)
	}
	if out, isErr := call(t, cs, "graph_report", map[string]any{"format": "xml"}); !isErr || errCode(out) != "invalid_argument" {
		t.Fatalf("graph_report with a bad format: %v", out)
	}
	if res := ok("graph_query", map[string]any{"query": "what does Run call", "budget": 500})["result"].(map[string]any); !strings.Contains(res["text"].(string), "lib.go::Run [function]") {
		t.Fatalf("graph_query: %v", res)
	}
	// The organization has no setting: the deployment default applies.
	if sp, isErr := call(t, cs, "source_policy", map[string]any{"scope": "acme/platform/payments"}); isErr ||
		!strings.Contains(fmt.Sprint(sp), "full") || !strings.Contains(fmt.Sprint(sp), "deployment default") {
		t.Fatalf("source_policy: %v", sp)
	}
	if c := ok("graph_cycles", nil); c["total"] != float64(0) {
		t.Fatalf("graph_cycles: %v", c)
	}
	if out, isErr := call(t, cs, "graph_diff", map[string]any{"head": "nope"}); !isErr || errCode(out) != "not_found" {
		t.Fatalf("graph_diff to an unknown branch: %v", out)
	}
	if d := ok("graph_diff", map[string]any{"since": c1[:8]}); d["ingests"] != nil || d["base"].(map[string]any)["head_commit"] != c1 {
		t.Fatalf("graph_diff since the head: %v", d)
	}
	if out, isErr := call(t, cs, "graph_diff", map[string]any{"since": c1, "base": "main"}); !isErr || errCode(out) != "invalid_argument" {
		t.Fatalf("graph_diff with base and since: %v", out)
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
	// This server has no code search configured: graph_search says so.
	if out, isErr := call(t, cs, "graph_search", map[string]any{"query": "clean up"}); !isErr || errCode(out) != "unavailable" {
		t.Fatalf("graph_search without a provider: %v", out)
	}
	// A principal without access to the scope sees no graph at all.
	other, err := env.connect(t, e.other, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]map[string]any{
		"graph_list":       {"scope": "acme/platform/payments"},
		"graph_find":       {"scope": "acme/platform/payments", "query": "run"},
		"graph_traverse":   {"scope": "acme/platform/payments", "node": "main.go::main"},
		"graph_path":       {"scope": "acme/platform/payments", "from": "main.go::main", "to": "util.go::Clean"},
		"graph_community":  {"scope": "acme/platform/payments"},
		"graph_report":     {"scope": "acme/platform/payments"},
		"graph_query":      {"scope": "acme/platform/payments", "query": "run"},
		"graph_cycles":     {"scope": "acme/platform/payments"},
		"graph_diff":       {"scope": "acme/platform/payments", "head": "main", "base": "main"},
		"graph_diff since": {"scope": "acme/platform/payments", "since": c1},
	} {
		out, isErr := call(t, other, strings.Fields(name)[0], args)
		if !isErr || errCode(out) != "not_found" {
			t.Fatalf("%s by a billing writer: %v", name, out)
		}
	}
	// Edge kinds absent from the graph narrow the walk instead of failing.
	if n := len(ok("graph_traverse", map[string]any{"node": "main.go::main", "edge_kinds": []string{"no_such_kind"}})["nodes"].([]any)); n != 1 {
		t.Fatalf("traverse along an absent edge kind returned %d nodes, want the start node only", n)
	}
}
