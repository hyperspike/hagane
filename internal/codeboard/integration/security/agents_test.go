package security

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	connectrpc "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/genproto/googleapis/rpc/errdetails"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
)

// registered is an agent as its client holds it.
type registered struct {
	id      uuid.UUID
	token   string
	session uuid.UUID
	handle  string
}

func (w *world) register(p memory.Principal, name string, scopes ...string) registered {
	w.t.Helper()
	reg, err := agents.New(w.db.App).Register(context.Background(), p, agents.RegisterInput{Name: name, Scopes: scopes})
	if err != nil {
		w.t.Fatalf("register %s: %v", name, err)
	}
	return registered{id: reg.Agent.ID, token: reg.Credential, session: reg.SessionID, handle: reg.Agent.Handle()}
}

func reasonOf(err error) string {
	var ae *agents.Error
	if errors.As(err, &ae) {
		return ae.Reason
	}
	return ""
}

// TestAgentCredentialsIsolateAgents: an agent credential works only for
// its own agent and its own principal, a principal credential alone never
// re-attaches to an existing agent, and stale credentials and sessions are
// refused with a reason that reveals nothing about other principals.
func TestAgentCredentialsIsolateAgents(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := agents.New(w.db.App)
	a := w.register(w.paymentsWriter, "laptop", "acme/platform/payments")
	b := w.register(w.paymentsWriter, "desktop", "acme/platform/payments")
	if a.id == b.id || a.token == b.token {
		t.Fatal("two registrations shared an agent")
	}
	if !strings.HasPrefix(a.handle, "@payments-writer/laptop-") || len(a.handle) != len("@payments-writer/laptop-")+8 {
		t.Errorf("handle %q, want @payments-writer/laptop-<8 hex>", a.handle)
	}

	// Re-attaching needs the credential; without it a new agent is made.
	again, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Credential: a.token})
	if err != nil || again.Agent.ID != a.id || again.Created || again.Credential != "" {
		t.Fatalf("re-attach: %+v, %v", again, err)
	}
	fresh, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Name: "laptop"})
	if err != nil || fresh.Agent.ID == a.id || !fresh.Created || fresh.Agent.Name != "laptop-2" {
		t.Fatalf("principal credential alone must create a new agent: %+v, %v", fresh, err)
	}

	// Another principal presenting the credential gets "unknown", exactly
	// like a made-up one.
	for name, cred := range map[string]string{"other principal": a.token, "made up": agents.CredentialPrefix + "nope",
		"no prefix": strings.TrimPrefix(a.token, agents.CredentialPrefix)} {
		_, _, err := svc.Authenticate(ctx, w.billingWriter, cred, uuid.Nil)
		if reasonOf(err) != agents.ReasonUnknown {
			t.Errorf("%s: %v, want %s", name, err, agents.ReasonUnknown)
		}
		if _, err := svc.Register(ctx, w.billingWriter, agents.RegisterInput{Credential: cred}); reasonOf(err) != agents.ReasonUnknown {
			t.Errorf("register with %s credential: %v", name, err)
		}
	}

	// A session belongs to its agent only.
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, a.token, b.session); reasonOf(err) != agents.ReasonSessionOther {
		t.Errorf("another agent's session: %v", err)
	}
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, a.token, uuid.New()); reasonOf(err) != agents.ReasonSessionOther {
		t.Errorf("unknown session: %v", err)
	}
	pa, _, err := svc.Authenticate(ctx, w.paymentsWriter, a.token, a.session)
	if err != nil || pa.AgentID != a.id || pa.SessionID != a.session {
		t.Fatalf("own session: %+v, %v", pa, err)
	}
	if err := svc.EndSession(ctx, pa); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, a.token, a.session); reasonOf(err) != agents.ReasonSessionEnded {
		t.Errorf("ended session: %v", err)
	}

	// A session quiet past the TTL is ended, not revived.
	if _, err := w.db.Admin.Exec(ctx, "UPDATE agent_sessions SET last_seen_at = now() - interval '6 minutes' WHERE id = $1", b.session); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, b.token, b.session); reasonOf(err) != agents.ReasonSessionEnded {
		t.Errorf("stale session: %v", err)
	}
	var ended bool
	if err := w.db.Admin.QueryRow(ctx, "SELECT ended_at IS NOT NULL FROM agent_sessions WHERE id = $1", b.session).Scan(&ended); err != nil || !ended {
		t.Errorf("stale session was not ended: %v", err)
	}

	// Rotation needs the agent credential and invalidates the old one.
	rotated, err := svc.Rotate(ctx, pa)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, a.token, uuid.Nil); reasonOf(err) != agents.ReasonUnknown {
		t.Errorf("old credential after rotation: %v", err)
	}
	if _, err := svc.Rotate(ctx, w.paymentsWriter); reasonOf(err) != agents.ReasonUnknown {
		t.Errorf("rotation without an agent credential: %v", err)
	}

	// Retiring is final; another principal cannot retire it.
	if err := svc.Retire(ctx, w.billingWriter, a.id); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("another principal retiring: %v", err)
	}
	if err := svc.Retire(ctx, w.paymentsReader, a.id); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("a principal who can see the agent retiring it: %v", err)
	}
	if err := svc.Retire(ctx, w.paymentsWriter, a.id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, rotated, uuid.Nil); reasonOf(err) != agents.ReasonRetired {
		t.Errorf("retired agent: %v", err)
	}
	if _, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Credential: rotated}); reasonOf(err) != agents.ReasonRetired {
		t.Errorf("re-registering a retired agent: %v", err)
	}
}

// TestAgentPresenceVisibility: other principals see an agent only through
// its presence in a scope they can read, presence needs reader, and
// listings never reveal agents of unreadable scopes.
func TestAgentPresenceVisibility(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := agents.New(w.db.App)
	a := w.register(w.paymentsWriter, "payments-bot", "acme/platform/payments")

	if _, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Name: "x", Scopes: []string{"acme/platform/billing"}}); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("presence in an unreadable scope: %v", err)
	}
	if _, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Name: "x", Scopes: []string{"acme/platform"}}); !errors.Is(err, memory.ErrInherited) {
		t.Errorf("presence in a scope readable only as inherited: %v", err)
	}

	sees := func(p memory.Principal) int {
		return w.count(p, "SELECT count(*) FROM agents WHERE id = $1", a.id)
	}
	for name, c := range map[string]struct {
		p    memory.Principal
		want int
	}{
		"owner": {w.paymentsWriter, 1}, "payments reader": {w.paymentsReader, 1},
		"billing writer": {w.billingWriter, 0}, "team reader (inherited only)": {w.teamReader, 0},
		"other tenant": {w.globexOwner, 0}, "nobody": {w.nobody, 0},
	} {
		if got := sees(c.p); got != c.want {
			t.Errorf("%s sees %d agents, want %d", name, got, c.want)
		}
	}
	if n := w.count(w.billingWriter, "SELECT count(*) FROM agent_sessions WHERE agent_id = $1", a.id); n != 0 {
		t.Errorf("billing writer sees %d sessions of an invisible agent", n)
	}
	if n := w.count(w.billingWriter, "SELECT count(*) FROM agent_presence WHERE agent_id = $1", a.id); n != 0 {
		t.Errorf("billing writer sees %d presence rows", n)
	}

	list, err := svc.ListInScope(ctx, w.paymentsReader, "acme/platform/payments", false)
	if err != nil || len(list) != 1 || list[0].Handle() != a.handle {
		t.Fatalf("payments reader's listing: %+v, %v", list, err)
	}
	if _, err := svc.ListInScope(ctx, w.billingWriter, "acme/platform/payments", false); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("listing an unreadable scope: %v", err)
	}
	if _, err := svc.ListInScope(ctx, w.teamReader, "acme/platform/payments", false); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("listing a descendant scope through an ancestor: %v", err)
	}
	// Idle agents are hidden by default.
	if _, err := w.db.Admin.Exec(ctx, "UPDATE agents SET last_seen_at = now() - interval '8 days' WHERE id = $1", a.id); err != nil {
		t.Fatal(err)
	}
	if list, _ := svc.ListInScope(ctx, w.paymentsReader, "acme/platform/payments", false); len(list) != 0 {
		t.Errorf("idle agent listed by default: %+v", list)
	}
	if list, _ := svc.ListInScope(ctx, w.paymentsReader, "acme/platform/payments", true); len(list) != 1 {
		t.Errorf("idle agent missing with include_idle: %+v", list)
	}
}

// TestAgentTablesUnderRawSQL: with arbitrary SQL as the app role, a
// principal cannot read credential hashes, forge another principal's agent,
// act as an agent it has not verified, revive what is retired or ended, or
// take or reuse handles.
func TestAgentTablesUnderRawSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	a := w.register(w.paymentsWriter, "laptop", "acme/platform/payments")
	b := w.register(w.billingWriter, "billing", "acme/platform/billing")
	hash := strings.Repeat("ab", 32)

	refused := func(name string, p memory.Principal, agent uuid.UUID, sql string, args ...any) {
		t.Helper()
		err := w.asApp(p, func(tx pgx.Tx) error {
			if agent != uuid.Nil {
				if _, err := tx.Exec(ctx, "SELECT set_config('app.agent_id', $1, true)", agent.String()); err != nil {
					return err
				}
			}
			tag, err := tx.Exec(ctx, sql, args...)
			if err == nil && tag.RowsAffected() == 0 && !strings.HasPrefix(strings.TrimSpace(sql), "INSERT") {
				return errors.New("no rows")
			}
			return err
		})
		if err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}

	refused("read credential hashes", w.paymentsWriter, uuid.Nil, "SELECT credential_hash FROM agents")
	refused("insert an agent for another principal", w.paymentsWriter, uuid.Nil,
		"INSERT INTO agents (principal_id, name, credential_hash) VALUES ($1, 'evil', decode($2, 'hex'))", w.billingWriter.ID, hash)
	refused("insert a retired agent", w.paymentsWriter, uuid.Nil,
		"INSERT INTO agents (principal_id, name, credential_hash, retired_at) VALUES ($1, 'evil', decode($2, 'hex'), now())", w.paymentsWriter.ID, hash)
	refused("replace another principal's agent credential", w.paymentsWriter, uuid.Nil,
		"UPDATE agents SET credential_hash = decode($2, 'hex') WHERE id = $1", b.id, hash)
	refused("change an agent's serial", w.paymentsWriter, uuid.Nil, "UPDATE agents SET serial = 'deadbeef' WHERE id = $1", a.id)
	refused("move an agent to another principal", w.paymentsWriter, uuid.Nil, "UPDATE agents SET principal_id = $2 WHERE id = $1", a.id, w.billingWriter.ID)

	// Sessions and presence need the verified agent (app.agent_id).
	refused("start a session without acting as the agent", w.paymentsWriter, uuid.Nil,
		"INSERT INTO agent_sessions (agent_id, principal_id) VALUES ($1, $2)", a.id, w.paymentsWriter.ID)
	refused("start a session for another principal's agent", w.paymentsWriter, b.id,
		"INSERT INTO agent_sessions (agent_id, principal_id) VALUES ($1, $2)", b.id, w.billingWriter.ID)
	refused("touch another agent's session", w.paymentsWriter, uuid.Nil,
		"UPDATE agent_sessions SET last_seen_at = now() WHERE id = $1", a.session)
	refused("report presence in an unreadable scope", w.paymentsWriter, a.id,
		"INSERT INTO agent_presence (agent_id, principal_id, org_id, scope_id) VALUES ($1, $2, $3, $4)",
		a.id, w.paymentsWriter.ID, w.scopes["acme"].OrgID, w.scopes["acme/platform/billing"].ID)
	refused("report presence for another principal's agent", w.paymentsWriter, b.id,
		"INSERT INTO agent_presence (agent_id, principal_id, org_id, scope_id) VALUES ($1, $2, $3, $4)",
		b.id, w.billingWriter.ID, w.scopes["acme"].OrgID, w.scopes["acme/platform/payments"].ID)

	// Retired and ended are final, even for the owner.
	if _, err := w.db.Admin.Exec(ctx, "UPDATE agent_sessions SET ended_at = now() WHERE id = $1", a.session); err != nil {
		t.Fatal(err)
	}
	refused("revive an ended session", w.paymentsWriter, a.id, "UPDATE agent_sessions SET ended_at = NULL WHERE id = $1", a.session)
	if err := agents.New(w.db.App).Retire(ctx, w.paymentsWriter, a.id); err != nil {
		t.Fatal(err)
	}
	refused("revive a retired agent", w.paymentsWriter, uuid.Nil, "UPDATE agents SET retired_at = NULL WHERE id = $1", a.id)

	// Handles: the app role cannot set them directly, the claim function
	// sets only the caller's, and a set or released handle is final. They
	// belong to the organization (org_members, migration 00048).
	acme := w.scopes["acme"].OrgID
	refused("set a handle directly", w.paymentsWriter, uuid.Nil,
		"UPDATE org_members SET handle = 'ceo' WHERE principal_id = $1", w.paymentsWriter.ID)
	refused("set the old global handle", w.paymentsWriter, uuid.Nil,
		"UPDATE principals SET handle = 'ceo' WHERE id = $1", w.paymentsWriter.ID)
	var handle string
	if err := w.asApp(w.paymentsReader, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT cb_claim_member_handle($1, 'payments-writer')", acme).Scan(&handle)
	}); err != nil || handle != "payments-writer-2" {
		t.Errorf("claiming a taken handle: %q, %v", handle, err)
	}
	refused("claim a handle in an organization of which the caller is not a member", w.paymentsReader, uuid.Nil,
		"SELECT cb_claim_member_handle($1, 'intruder')", w.scopes["globex"].OrgID)
	// Even the owner, a cascading maintainer of the root, cannot change a
	// handle once set; only the operator can, which releases it.
	refused("owner changes a set handle", w.owner, uuid.Nil,
		"UPDATE org_members SET handle = 'renamed' WHERE org_id = $1 AND principal_id = $2", acme, w.paymentsWriter.ID)
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'renamed' WHERE org_id = $1 AND principal_id = $2", acme, w.paymentsWriter.ID); err != nil {
		t.Fatalf("operator release: %v", err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'payments-writer' WHERE org_id = $1 AND principal_id = $2", acme, w.billingWriter.ID); err == nil {
		t.Error("a released handle was reissued")
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'Dan' WHERE org_id = $1 AND principal_id = $2", acme, w.billingWriter.ID); err == nil {
		t.Error("a mixed-case handle was accepted")
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'dаn' WHERE org_id = $1 AND principal_id = $2", acme, w.billingWriter.ID); err == nil {
		t.Error("a non-ASCII handle was accepted")
	}
}

// agentHeaders adds a bearer token and agent headers.
type agentHeaders struct{ token, agent, session string }

func (h agentHeaders) Do(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+h.token)
	if h.agent != "" {
		r.Header.Set(agents.HeaderAgentToken, h.agent)
	}
	if h.session != "" {
		r.Header.Set(agents.HeaderSession, h.session)
	}
	return http.DefaultClient.Do(r)
}

func (h agentHeaders) RoundTrip(r *http.Request) (*http.Response, error) { return h.Do(r) }

// TestAgentHeadersOverHTTP: /rpc and /mcp refuse a stale or foreign agent
// credential with its reason instead of serving the call as
// principal-only, and accept a valid one.
func TestAgentHeadersOverHTTP(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url := w.serve()
	writerPAT, billingPAT := w.token(w.paymentsWriter), w.token(w.billingWriter)
	a := w.register(w.paymentsWriter, "laptop", "acme/platform/payments")

	rpcAgents := func(h agentHeaders) codeboardv1connect.AgentServiceClient {
		return codeboardv1connect.NewAgentServiceClient(connectrpc.NewClient(connecthttp.NewTransport(h, url+"/rpc")))
	}
	reason := func(err error) string {
		var ce *connectrpc.Error
		if !errors.As(err, &ce) || ce.Code() != connectrpc.CodeUnauthenticated {
			return ""
		}
		for _, d := range ce.Details() {
			if m, err := connectproto.UnmarshalErrorDetail(d); err == nil {
				if info, ok := m.(*errdetails.ErrorInfo); ok {
					return info.GetReason()
				}
			}
		}
		return "no reason"
	}
	for name, c := range map[string]struct {
		h    agentHeaders
		want string
	}{
		"no agent credential":     {agentHeaders{token: writerPAT, session: a.session.String()}, agents.ReasonUnknown},
		"no session":              {agentHeaders{token: writerPAT, agent: a.token}, agents.ReasonSessionOther},
		"malformed session":       {agentHeaders{token: writerPAT, agent: a.token, session: "x"}, agents.ReasonSessionOther},
		"another principal's PAT": {agentHeaders{token: billingPAT, agent: a.token, session: a.session.String()}, agents.ReasonUnknown},
		"unknown credential":      {agentHeaders{token: writerPAT, agent: agents.CredentialPrefix + "x", session: a.session.String()}, agents.ReasonUnknown},
	} {
		_, err := rpcAgents(c.h).Heartbeat(ctx, &codeboardv1.HeartbeatRequest{})
		if got := reason(err); got != c.want {
			t.Errorf("heartbeat, %s: reason %q (%v), want %q", name, got, err, c.want)
		}
	}
	if _, err := rpcAgents(agentHeaders{token: writerPAT, agent: a.token, session: a.session.String()}).Heartbeat(ctx, &codeboardv1.HeartbeatRequest{}); err != nil {
		t.Fatalf("valid heartbeat: %v", err)
	}
	// A principal credential alone cannot re-attach, even over RPC.
	res, err := rpcAgents(agentHeaders{token: writerPAT}).Register(ctx, &codeboardv1.RegisterRequest{Name: "laptop"})
	if err != nil || res.GetAgent().GetId() == a.id.String() || res.GetAgentToken() == "" {
		t.Fatalf("register without a credential: %+v, %v", res, err)
	}
	// Ingest with a foreign agent credential is refused, not served as
	// principal-only.
	_, err = codeboardv1connect.NewGraphServiceClient(connectrpc.NewClient(connecthttp.NewTransport(
		agentHeaders{token: billingPAT, agent: a.token}, url+"/rpc"))).Ingest(ctx, validIngest(t, "acme/platform/billing"))
	if reason(err) != agents.ReasonUnknown {
		t.Errorf("ingest with another principal's agent credential: %v", err)
	}

	// MCP: refused with the reason in a header.
	mcpReq := func(h agentHeaders) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, url+"/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		resp, err := h.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}
	if resp := mcpReq(agentHeaders{token: billingPAT, agent: a.token}); resp.StatusCode != http.StatusUnauthorized ||
		resp.Header.Get("Codeboard-Agent-Error") != agents.ReasonUnknown {
		t.Errorf("MCP with another principal's agent credential: %d %q", resp.StatusCode, resp.Header.Get("Codeboard-Agent-Error"))
	}
	if resp := mcpReq(agentHeaders{token: writerPAT, agent: a.token, session: uuid.NewString()}); resp.StatusCode != http.StatusUnauthorized ||
		resp.Header.Get("Codeboard-Agent-Error") != agents.ReasonSessionOther {
		t.Errorf("MCP with an unknown session: %d %q", resp.StatusCode, resp.Header.Get("Codeboard-Agent-Error"))
	}
	if resp := mcpReq(agentHeaders{token: writerPAT, agent: a.token, session: a.session.String()}); resp.StatusCode != http.StatusOK {
		t.Errorf("MCP with a valid agent: %d", resp.StatusCode)
	}
}
