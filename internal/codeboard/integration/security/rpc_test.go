package security

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	connectrpc "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/rpc"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
)

const ingestPath = "/rpc" + codeboardv1connect.GraphServiceIngestProcedure

type withToken struct{ token string }

func (b withToken) Do(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultClient.Do(r)
}

func graphRPC(url, token string) codeboardv1connect.GraphServiceClient {
	return codeboardv1connect.NewGraphServiceClient(connectrpc.NewClient(
		connecthttp.NewTransport(withToken{token}, url+"/rpc", connecthttp.WithSendGzip())))
}

func validIngest(t *testing.T, scope string) *codeboardv1.IngestRequest {
	t.Helper()
	req, err := rpc.IngestRequest(codegraph.IngestInput{Scope: scope, Repo: "api", Ref: "main", Commit: strings.Repeat("a", 40),
		Full: true, Extractor: "codeboard/1", Files: []codegraph.File{{Path: "main.go", Language: "go",
			Nodes: []codegraph.Node{{Key: "main.go", Kind: "file", Name: "main.go"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// TestRPCRejectsCredentials: missing, malformed, revoked, expired and
// disabled-principal credentials are refused with UNAUTHENTICATED, every
// rejected credential is audited, and no credential reaches the audit log
// or the error message.
func TestRPCRejectsCredentials(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.serve()
	pats := auth.NewPATs(w.db.Admin)
	revoked, _ := pats.Issue(ctx, w.paymentsWriter.ID, "revoked", 0)
	_ = pats.Revoke(ctx, revoked.ID)
	expired, _ := pats.WithClock(func() time.Time { return time.Now().Add(-2 * time.Hour) }).Issue(ctx, w.paymentsWriter.ID, "expired", time.Hour)
	disabled := w.member("Disabled writer", "acme/platform/payments", memory.RoleWriter, false)
	disabledTok := w.token(disabled)
	if _, err := w.db.Admin.Exec(ctx, "UPDATE principals SET disabled_at = now() WHERE id = $1", disabled.ID); err != nil {
		t.Fatal(err)
	}
	secrets := []string{revoked.Secret, expired.Secret, disabledTok}

	for name, tok := range map[string]string{
		"none": "", "malformed": "not-a-token", "unknown PAT": auth.TokenPrefix + strings.Repeat("x", 40),
		"revoked": revoked.Secret, "expired": expired.Secret, "disabled principal": disabledTok,
	} {
		_, err := graphRPC(url, tok).Ingest(ctx, validIngest(t, "acme/platform/payments"))
		if connectrpc.CodeOf(err) != connectrpc.CodeUnauthenticated {
			t.Errorf("%s credential: %v", name, err)
		}
		for _, s := range secrets {
			if err != nil && strings.Contains(err.Error(), s[6:20]) {
				t.Errorf("%s credential: the error echoes a credential", name)
			}
		}
	}
	if n := storedIngests(t, w); n != 0 {
		t.Fatalf("%d ingests stored from rejected credentials", n)
	}

	rows, err := w.db.Admin.Query(ctx, "SELECT details::text FROM audit_events WHERE action = 'auth.failure'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var details string
		if err := rows.Scan(&details); err != nil {
			t.Fatal(err)
		}
		n++
		for _, s := range secrets {
			if strings.Contains(details, s[6:20]) {
				t.Fatal("audit details contain a credential")
			}
		}
	}
	// Malformed, unknown, revoked, expired, disabled; a missing credential
	// is not an attempt.
	if n < 5 {
		t.Fatalf("auth failures audited: %d, want 5", n)
	}
}

// TestRPCScopeAuthorization: a valid credential cannot ingest into a scope
// it cannot write, whether it can read the scope, sees only a sibling, or
// belongs to another tenant, and nothing is stored.
func TestRPCScopeAuthorization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.serve()
	for _, c := range []struct {
		name  string
		token string
		scope string
		want  connectrpc.Code
	}{
		{"payments reader", w.token(w.paymentsReader), "acme/platform/payments", connectrpc.CodePermissionDenied},
		{"team reader", w.token(w.teamReader), "acme/platform/payments", connectrpc.CodeNotFound},
		{"billing writer", w.token(w.billingWriter), "acme/platform/payments", connectrpc.CodeNotFound},
		{"other tenant's owner", w.token(w.globexOwner), "acme/platform/payments", connectrpc.CodeNotFound},
		{"no grants", w.token(w.nobody), "acme/platform/payments", connectrpc.CodeNotFound},
		{"payments writer into globex", w.token(w.paymentsWriter), "globex/vault", connectrpc.CodeNotFound},
	} {
		_, err := graphRPC(url, c.token).Ingest(ctx, validIngest(t, c.scope))
		if got := connectrpc.CodeOf(err); got != c.want {
			t.Errorf("%s: got %v (%v), want %v", c.name, got, err, c.want)
		}
	}
	if n := storedIngests(t, w); n != 0 {
		t.Fatalf("%d unauthorized ingests stored", n)
	}
	if _, err := graphRPC(url, w.token(w.paymentsWriter)).Ingest(ctx, validIngest(t, "acme/platform/payments")); err != nil {
		t.Fatalf("the payments writer's own ingest: %v", err)
	}
}

// storedIngests counts every tenant's ingests, bypassing RLS.
func storedIngests(t *testing.T, w *world) int {
	t.Helper()
	var n int
	if err := w.db.Admin.QueryRow(context.Background(), "SELECT count(*) FROM code_graph_commits").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// gzipZeros is a gzip stream that inflates to n zero bytes.
func gzipZeros(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	chunk := make([]byte, 1<<20)
	for written := 0; written < n; written += len(chunk) {
		if _, err := zw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestRPCDecompressionBomb: a small compressed body that inflates far past
// the ingest limit is cut off while inflating, over the Connect and
// gRPC-Web protocols; an unauthenticated one is refused before any
// decompression.
func TestRPCDecompressionBomb(t *testing.T) {
	w := newWorld(t)
	url := w.serve()
	// Twice the default 64 MiB ingest limit, about 130 KiB compressed.
	bomb := gzipZeros(t, 2*rpc.DefaultMaxIngestBytes)
	if len(bomb) > 1<<20 {
		t.Fatalf("bomb is %d bytes compressed", len(bomb))
	}
	writer := w.token(w.paymentsWriter)

	send := func(t *testing.T, token, contentType string, body []byte, headers map[string]string) (int, http.Header, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, url+ingestPath, bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if d := time.Since(start); d > 20*time.Second {
			t.Errorf("refusing the bomb took %v", d)
		}
		return resp.StatusCode, resp.Header, b
	}
	connectCode := func(b []byte) string {
		var e struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(b, &e)
		return e.Code
	}

	t.Run("connect", func(t *testing.T) {
		status, _, b := send(t, writer, "application/proto", bomb, map[string]string{"Content-Encoding": "gzip"})
		if status != http.StatusTooManyRequests || connectCode(b) != "resource_exhausted" {
			t.Fatalf("got %d %s", status, b)
		}
	})
	t.Run("grpc-web", func(t *testing.T) {
		env := make([]byte, 5, 5+len(bomb))
		env[0] = 1 // compressed
		binary.BigEndian.PutUint32(env[1:], uint32(len(bomb)))
		env = append(env, bomb...)
		_, h, b := send(t, writer, "application/grpc-web+proto", env, map[string]string{"Grpc-Encoding": "gzip"})
		status := h.Get("Grpc-Status")
		if status == "" {
			// gRPC-Web carries the status in a trailer frame in the body.
			if i := bytes.Index(b, []byte("grpc-status:")); i >= 0 {
				status = strings.TrimSpace(strings.SplitN(string(b[i+len("grpc-status:"):]), "\r\n", 2)[0])
			}
		}
		if status != "8" { // RESOURCE_EXHAUSTED
			t.Fatalf("grpc-status %q, body %q", status, b)
		}
	})
	t.Run("unauthenticated", func(t *testing.T) {
		status, _, b := send(t, "", "application/proto", bomb, map[string]string{"Content-Encoding": "gzip"})
		if status != http.StatusUnauthorized || connectCode(b) != "unauthenticated" {
			t.Fatalf("got %d %s", status, b)
		}
	})
}

// TestRPCUnknownProcedures: paths under /rpc/ that are not registered
// procedures are refused without consulting the credential.
func TestRPCUnknownProcedures(t *testing.T) {
	w := newWorld(t)
	url := w.serve()
	for _, path := range []string{"/rpc/", "/rpc/codeboard.v1.GraphService/Drop", "/rpc/codeboard.v1.SignalService/Subscribe",
		"/rpc/../mcp", "/rpc/codeboard.v1.GraphService/Ingest/extra"} {
		req, _ := http.NewRequest(http.MethodPost, url+path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+w.token(w.paymentsWriter))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Errorf("%s: 200", path)
		}
	}
}

// TestRPCReportAuthorization: a graph's report reaches readers of its
// scope only. A sibling, another tenant, no grants and no credential all
// learn nothing, not even that the graph exists.
func TestRPCReportAuthorization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.serve()
	if _, err := graphRPC(url, w.token(w.paymentsWriter)).Ingest(ctx, validIngest(t, "acme/platform/payments")); err != nil {
		t.Fatal(err)
	}
	req := &codeboardv1.ReportRequest{Scope: "acme/platform/payments", Repo: "api", Ref: "main"}
	for _, c := range []struct {
		name  string
		token string
		want  connectrpc.Code
	}{
		{"none", "", connectrpc.CodeUnauthenticated},
		{"unknown PAT", auth.TokenPrefix + strings.Repeat("x", 40), connectrpc.CodeUnauthenticated},
		{"team reader", w.token(w.teamReader), connectrpc.CodeNotFound},
		{"billing writer", w.token(w.billingWriter), connectrpc.CodeNotFound},
		{"other tenant's owner", w.token(w.globexOwner), connectrpc.CodeNotFound},
		{"no grants", w.token(w.nobody), connectrpc.CodeNotFound},
	} {
		res, err := graphRPC(url, c.token).Report(ctx, req)
		if got := connectrpc.CodeOf(err); got != c.want {
			t.Errorf("%s: got %v (%v), want %v", c.name, got, err, c.want)
		}
		if res.GetMarkdown() != "" || res.GetHeadCommit() != "" {
			t.Errorf("%s: the report leaked", c.name)
		}
	}
	res, err := graphRPC(url, w.token(w.paymentsReader)).Report(ctx, req)
	if err != nil || res.GetHeadCommit() != strings.Repeat("a", 40) || !strings.HasPrefix(res.GetMarkdown(), "# Graph report: api@main") {
		t.Fatalf("the payments reader's report: %v %v", res, err)
	}
}

// TestRPCNodeStatsAuthorization: a graph's node statistics, which the
// client daemon's local index fetches (docs/decisions/client-graph-index.md),
// reach exactly the callers its report reaches. Anyone else learns nothing,
// not even that the graph exists or how many nodes it has.
func TestRPCNodeStatsAuthorization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.serve()
	if _, err := graphRPC(url, w.token(w.paymentsWriter)).Ingest(ctx, validIngest(t, "acme/platform/payments")); err != nil {
		t.Fatal(err)
	}
	req := &codeboardv1.NodeStatsRequest{Scope: "acme/platform/payments", Repo: "api", Ref: "main"}
	for _, c := range []struct {
		name  string
		token string
		want  connectrpc.Code
	}{
		{"none", "", connectrpc.CodeUnauthenticated},
		{"unknown PAT", auth.TokenPrefix + strings.Repeat("x", 40), connectrpc.CodeUnauthenticated},
		{"team reader", w.token(w.teamReader), connectrpc.CodeNotFound},
		{"billing writer", w.token(w.billingWriter), connectrpc.CodeNotFound},
		{"other tenant's owner", w.token(w.globexOwner), connectrpc.CodeNotFound},
		{"no grants", w.token(w.nobody), connectrpc.CodeNotFound},
	} {
		res, err := graphRPC(url, c.token).NodeStats(ctx, req)
		if got := connectrpc.CodeOf(err); got != c.want {
			t.Errorf("%s: got %v (%v), want %v", c.name, got, err, c.want)
		}
		if len(res.GetKeys()) != 0 || res.GetGraphId() != "" || res.GetHeadCommit() != "" {
			t.Errorf("%s: the statistics leaked", c.name)
		}
	}
	res, err := graphRPC(url, w.token(w.paymentsReader)).NodeStats(ctx, req)
	if err != nil || res.GetHeadCommit() != strings.Repeat("a", 40) || len(res.GetKeys()) == 0 ||
		len(res.GetDegrees()) != len(res.GetKeys()) || len(res.GetHubScores()) != len(res.GetKeys()) ||
		len(res.GetCommunities()) != len(res.GetKeys()) {
		t.Fatalf("the payments reader's statistics: %v %v", res, err)
	}
	if !slices.IsSorted(res.GetKeys()) {
		t.Errorf("keys not in byte order: %v", res.GetKeys())
	}
}
