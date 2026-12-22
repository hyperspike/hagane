// Package agents manages agents and sessions: the identities below a
// principal that signals address and attribution records. See
// docs/decisions/client-identity.md.
//
// A principal's PAT or OAuth token carries its scope permissions. An agent
// adds its own credential (CredentialPrefix...), which the server checks on
// every agent call together with the principal credential. Agent
// credentials isolate agent-private data; they never add permissions.
package agents

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// CredentialPrefix starts every agent credential.
const CredentialPrefix = "cba_"

// Headers that carry an agent call's identity next to the principal's
// Authorization header, on /rpc and /mcp alike.
const (
	HeaderAgentToken = "Codeboard-Agent-Token"
	HeaderSession    = "Codeboard-Session"
)

const (
	// SessionTTL is how long a session stays live after its last call.
	SessionTTL = 5 * time.Minute
	// IdleHidden is how long an agent can be idle before agent_list hides
	// it by default.
	IdleHidden = 7 * 24 * time.Hour
	// touchEvery limits liveness writes: a call within this long of the
	// last recorded one does not write again.
	touchEvery = 30 * time.Second
	maxScopes  = 16
	maxList    = 200
)

// Reasons an agent credential or session is refused. They are reported to
// the caller, which re-registers, so they must not reveal anything about
// other principals' agents: a credential of another principal's agent reads
// as unknown, exactly like a credential that never existed.
const (
	ReasonUnknown      = "agent_unknown"
	ReasonRetired      = "agent_retired"
	ReasonSessionEnded = "session_ended"
	ReasonSessionOther = "session_unknown"
)

// Error is a refused agent credential or session.
type Error struct{ Reason string }

func (e *Error) Error() string { return "agent credential refused: " + e.Reason }

// Agent is an agent as its own principal, or another principal who can see
// it, sees it.
type Agent struct {
	ID              uuid.UUID
	Name            string
	Serial          string
	PrincipalHandle string
	PrincipalName   string
	Repo            string
	Branch          string
	Ephemeral       bool
	CreatedAt       time.Time
	LastSeenAt      time.Time
	RetiredAt       *time.Time
	LiveSessions    int64

	principalID uuid.UUID
}

// OwnedBy reports whether the agent belongs to principal.
func (a Agent) OwnedBy(principal uuid.UUID) bool { return a.principalID == principal }

// Handle is the agent's address, @person/agent-serial.
func (a Agent) Handle() string {
	return Handle(a.PrincipalHandle, a.Name, a.Serial)
}

// Handle formats @person/agent-serial.
func Handle(person, name, serial string) string {
	return "@" + person + "/" + name + "-" + serial
}

// RegisterInput is a client's registration.
type RegisterInput struct {
	// Credential is the agent credential from an earlier registration, or
	// empty to create an agent.
	Credential string
	// Name is the wanted agent name for a new agent (normalized; default
	// the repository name). Ignored for an existing agent.
	Name   string
	Repo   string
	Branch string
	// Scopes the agent works in; presence needs reader on each.
	Scopes []string
	// Ephemeral agents are retired when their last session ends.
	Ephemeral bool
	// NoSession registers without starting a session (CI enrolment).
	NoSession bool
}

// Registration is the result of Register.
type Registration struct {
	Agent Agent
	// SessionID is the new session, or uuid.Nil with NoSession.
	SessionID uuid.UUID
	// Credential is set only when a new agent was created: it is shown
	// once and stored only as a hash.
	Credential string
	Created    bool
}

// Service manages agents.
type Service struct {
	pool *pgxpool.Pool
	// Observer, when set, receives the retirement review measurements.
	Observer Observer
}

// New returns the service.
func New(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// Register creates or re-attaches the caller's agent and starts a session.
// p must be authenticated by its principal credential only.
func (s *Service) Register(ctx context.Context, p memory.Principal, in RegisterInput) (Registration, error) {
	if len(in.Scopes) > maxScopes {
		return Registration{}, &memory.ValidationError{Msg: fmt.Sprintf("at most %d scopes", maxScopes)}
	}
	if in.Ephemeral && in.Credential != "" {
		return Registration{}, &memory.ValidationError{Msg: "an ephemeral agent cannot be re-attached"}
	}
	repo, branch := optional(in.Repo), optional(in.Branch)
	var out Registration
	// Retirement review measurements, reported only once committed.
	var reattachedIdle, replacedRetired time.Duration
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		var agentID uuid.UUID
		if in.Credential != "" {
			id, err := lookup(ctx, tx.Q, in.Credential)
			if err != nil {
				return err
			}
			agentID = id
			if before, err := tx.Q.GetAgent(ctx, id); err == nil {
				reattachedIdle = time.Since(before.LastSeenAt)
			}
		} else {
			org, err := agentOrg(ctx, tx.Q, p, in.Scopes)
			if err != nil {
				return err
			}
			// A first agent in an organization gives the principal a
			// handle there if it has none.
			if _, err := tx.Q.ClaimMemberHandle(ctx, db.ClaimMemberHandleParams{OrgID: org,
				Base: NormalizeName(p.DisplayName)}); err != nil {
				return memory.MapDBError(err)
			}
			name, err := freeName(ctx, tx.Q, p.ID, firstNonEmpty(in.Name, in.Repo, "agent"))
			if err != nil {
				return err
			}
			if at, err := tx.Q.LastRetiredWithName(ctx, name); err == nil && at.After(time.Unix(0, 0)) {
				replacedRetired = time.Since(at)
			}
			secret, hash, err := newCredential()
			if err != nil {
				return err
			}
			row, err := tx.Q.InsertAgent(ctx, db.InsertAgentParams{PrincipalID: p.ID, OrgID: &org, Name: name, CredentialHash: hash,
				Ephemeral: in.Ephemeral, Repo: repo, Branch: branch})
			if err != nil {
				return mapError(err)
			}
			agentID, out.Credential, out.Created = row.ID, secret, true
		}
		if err := actAsAgent(ctx, tx, agentID); err != nil {
			return err
		}
		if !out.Created {
			if err := tx.Q.TouchAgent(ctx, db.TouchAgentParams{ID: agentID, Repo: repo, Branch: branch}); err != nil {
				return err
			}
		}
		org, err := tx.Q.GetAgent(ctx, agentID)
		if err != nil {
			return err
		}
		for _, ref := range in.Scopes {
			if err := presence(ctx, tx.Q, p, agentID, org.OrgID, ref); err != nil {
				return err
			}
		}
		if !in.NoSession {
			sess, err := tx.Q.StartAgentSession(ctx, db.StartAgentSessionParams{AgentID: agentID, PrincipalID: p.ID})
			if err != nil {
				return err
			}
			out.SessionID = sess.ID
		}
		a, err := get(ctx, tx.Q, agentID)
		if err != nil {
			return err
		}
		out.Agent = a
		if out.Created {
			return memory.InsertAudit(ctx, tx.Q, memory.AuditEvent{ActorID: &p.ID, Action: "agent.registered",
				TargetType: "agent", TargetID: agentID.String(),
				Details: map[string]any{"handle": a.Handle(), "ephemeral": in.Ephemeral, "enrolled": in.NoSession}})
		}
		return nil
	})
	if err == nil && s.Observer != nil {
		if reattachedIdle > 0 {
			s.Observer.AgentReattached(reattachedIdle)
		}
		if replacedRetired > 0 {
			s.Observer.AgentReplacedRetired(replacedRetired)
		}
	}
	return out, err
}

// Authenticate verifies an agent credential, and a session when sessionID
// is set, for the principal p already authenticated. It returns p with
// AgentID and SessionID filled in, and the agent. Liveness is recorded at
// most every 30 seconds.
func (s *Service) Authenticate(ctx context.Context, p memory.Principal, credential string, sessionID uuid.UUID) (memory.Principal, Agent, error) {
	var a Agent
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		id, err := lookup(ctx, tx.Q, credential)
		if err != nil {
			return err
		}
		if err := actAsAgent(ctx, tx, id); err != nil {
			return err
		}
		if a, err = get(ctx, tx.Q, id); err != nil {
			return err
		}
		if time.Since(a.LastSeenAt) > touchEvery {
			if err := tx.Q.TouchAgent(ctx, db.TouchAgentParams{ID: id}); err != nil {
				return err
			}
		}
		if sessionID == uuid.Nil {
			return nil
		}
		sess, err := tx.Q.GetAgentSession(ctx, sessionID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && sess.AgentID != id) {
			return &Error{Reason: ReasonSessionOther}
		}
		if err != nil {
			return err
		}
		if sess.EndedAt != nil {
			return &Error{Reason: ReasonSessionEnded}
		}
		if time.Since(sess.LastSeenAt) > SessionTTL {
			// Quiet too long: end it now, so it is never revived.
			if err := endSession(ctx, tx.Q, a, sessionID); err != nil {
				return err
			}
			return &Error{Reason: ReasonSessionEnded}
		}
		if time.Since(sess.LastSeenAt) > touchEvery {
			if _, err := tx.Q.TouchAgentSession(ctx, db.TouchAgentSessionParams{ID: sessionID, AgentID: id,
				SessionTtlSeconds: SessionTTL.Seconds()}); err != nil {
				return err
			}
		}
		return nil
	})
	var ae *Error
	if errors.As(err, &ae) && ae.Reason == ReasonSessionEnded {
		// The ending above must be kept even though the call is refused.
		_ = s.commitEnd(ctx, p, credential, sessionID)
	}
	if err != nil {
		return p, Agent{}, err
	}
	p.AgentID, p.SessionID = a.ID, sessionID
	p.Attribution.Agent = a.Handle()
	p.Attribution.AgentID = a.ID.String()
	if sessionID != uuid.Nil {
		p.Attribution.SessionID = sessionID.String()
	}
	return p, a, nil
}

// commitEnd ends a stale session in its own transaction (the refusing
// transaction above rolled back).
func (s *Service) commitEnd(ctx context.Context, p memory.Principal, credential string, sessionID uuid.UUID) error {
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		id, err := lookup(ctx, tx.Q, credential)
		if err != nil {
			return err
		}
		if err := actAsAgent(ctx, tx, id); err != nil {
			return err
		}
		a, err := get(ctx, tx.Q, id)
		if err != nil {
			return err
		}
		return endSession(ctx, tx.Q, a, sessionID)
	})
}

// EndSession ends the caller's session (p.AgentID and p.SessionID from
// Authenticate). An ephemeral agent with no live session left is retired.
func (s *Service) EndSession(ctx context.Context, p memory.Principal) error {
	if p.AgentID == uuid.Nil || p.SessionID == uuid.Nil {
		return &Error{Reason: ReasonSessionOther}
	}
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		a, err := get(ctx, tx.Q, p.AgentID)
		if err != nil {
			return err
		}
		return endSession(ctx, tx.Q, a, p.SessionID)
	})
}

// TouchSession keeps the caller's session live (p.AgentID and p.SessionID
// from Authenticate), for long-lived calls such as the signal stream. It
// fails with ReasonSessionEnded once the session has ended or lapsed.
func (s *Service) TouchSession(ctx context.Context, p memory.Principal) error {
	if p.AgentID == uuid.Nil || p.SessionID == uuid.Nil {
		return &Error{Reason: ReasonSessionOther}
	}
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		n, err := tx.Q.TouchAgentSession(ctx, db.TouchAgentSessionParams{ID: p.SessionID, AgentID: p.AgentID,
			SessionTtlSeconds: SessionTTL.Seconds()})
		if err != nil {
			return err
		}
		if n == 0 {
			return &Error{Reason: ReasonSessionEnded}
		}
		return tx.Q.TouchAgent(ctx, db.TouchAgentParams{ID: p.AgentID})
	})
}

// Rotate replaces the calling agent's credential and returns the new one.
// It needs the current agent credential (p.AgentID from Authenticate): a
// principal credential alone can never obtain an existing agent's
// credential.
func (s *Service) Rotate(ctx context.Context, p memory.Principal) (string, error) {
	if p.AgentID == uuid.Nil {
		return "", &Error{Reason: ReasonUnknown}
	}
	secret, hash, err := newCredential()
	if err != nil {
		return "", err
	}
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		n, err := tx.Q.RotateAgentCredential(ctx, db.RotateAgentCredentialParams{ID: p.AgentID, CredentialHash: hash})
		if err != nil {
			return err
		}
		if n == 0 {
			return &Error{Reason: ReasonRetired}
		}
		return memory.InsertAudit(ctx, tx.Q, memory.AuditEvent{ActorID: &p.ID, Action: "agent.credential_rotated",
			TargetType: "agent", TargetID: p.AgentID.String()})
	})
	return secret, err
}

// Retire ends one of the principal's own agents. Its credential stops
// working; its row is kept for audit and history. A principal credential is
// enough, because retiring takes nothing over.
func (s *Service) Retire(ctx context.Context, p memory.Principal, agentID uuid.UUID) error {
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		// RLS shows other principals' agents through presence, so
		// visibility alone is not ownership.
		a, err := get(ctx, tx.Q, agentID)
		if errors.Is(err, memory.ErrNotFound) || (err == nil && a.principalID != p.ID) {
			return memory.ErrNotFound
		}
		if err != nil {
			return err
		}
		n, err := tx.Q.RetireAgent(ctx, agentID)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil // already retired
		}
		return memory.InsertAudit(ctx, tx.Q, memory.AuditEvent{ActorID: &p.ID, Action: "agent.retired",
			TargetType: "agent", TargetID: agentID.String()})
	})
}

// ListOwn lists the principal's agents.
func (s *Service) ListOwn(ctx context.Context, p memory.Principal, includeRetired bool) ([]Agent, error) {
	var out []Agent
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Q.ListOwnAgents(ctx, db.ListOwnAgentsParams{SessionTtlSeconds: SessionTTL.Seconds(),
			IncludeRetired: includeRetired, MaxRows: maxList})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, Agent{ID: r.ID, Name: r.Name, Serial: r.Serial, PrincipalHandle: deref(r.PrincipalHandle),
				PrincipalName: p.DisplayName, Repo: deref(r.Repo), Branch: deref(r.Branch), Ephemeral: r.Ephemeral,
				CreatedAt: r.CreatedAt, LastSeenAt: r.LastSeenAt, RetiredAt: r.RetiredAt, LiveSessions: r.LiveSessions,
				principalID: p.ID})
		}
		return nil
	})
	return out, err
}

// ListInScope lists the agents present in a scope the caller can read,
// hiding agents idle longer than IdleHidden unless includeIdle.
func (s *Service) ListInScope(ctx context.Context, p memory.Principal, scopeRef string, includeIdle bool) ([]Agent, error) {
	var out []Agent
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, scopeRef)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleReader); err != nil {
			return err
		}
		rows, err := tx.Q.ListAgentsInScope(ctx, db.ListAgentsInScopeParams{ScopeID: sc.ID,
			SessionTtlSeconds: SessionTTL.Seconds(), IncludeIdle: includeIdle, IdleSeconds: IdleHidden.Seconds(),
			MaxRows: maxList})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, Agent{ID: r.ID, Name: r.Name, Serial: r.Serial, PrincipalHandle: deref(r.PrincipalHandle),
				PrincipalName: r.PrincipalName, Repo: deref(r.Repo), Branch: deref(r.Branch), LastSeenAt: r.LastSeenAt,
				LiveSessions: r.LiveSessions, principalID: r.PrincipalID})
		}
		return nil
	})
	return out, err
}

// NormalizeName turns s into a valid agent name or handle base: lowercase
// ASCII letters, digits and single dashes, at most 32 characters. It
// returns "" when nothing usable is left.
func NormalizeName(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.TrimRight(out[:32], "-")
	}
	return out
}

func lookup(ctx context.Context, q *db.Queries, credential string) (uuid.UUID, error) {
	if !strings.HasPrefix(credential, CredentialPrefix) || len(credential) > 200 {
		return uuid.Nil, &Error{Reason: ReasonUnknown}
	}
	id, err := q.AgentByCredential(ctx, hashCredential(credential))
	if err != nil {
		return uuid.Nil, err
	}
	if id == uuid.Nil {
		return uuid.Nil, &Error{Reason: ReasonUnknown}
	}
	a, err := q.GetAgent(ctx, id)
	if err != nil {
		return uuid.Nil, err
	}
	if a.RetiredAt != nil {
		return uuid.Nil, &Error{Reason: ReasonRetired}
	}
	return id, nil
}

func get(ctx context.Context, q *db.Queries, id uuid.UUID) (Agent, error) {
	r, err := q.GetAgent(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, memory.ErrNotFound
	}
	if err != nil {
		return Agent{}, err
	}
	return Agent{ID: r.ID, Name: r.Name, Serial: r.Serial, PrincipalHandle: deref(r.PrincipalHandle),
		PrincipalName: r.PrincipalName, Repo: deref(r.Repo), Branch: deref(r.Branch), Ephemeral: r.Ephemeral,
		CreatedAt: r.CreatedAt, LastSeenAt: r.LastSeenAt, RetiredAt: r.RetiredAt, principalID: r.PrincipalID}, nil
}

// agentOrg chooses a new agent's organization: the credential's, else
// the one organization of the scopes it registers in, else the
// principal's only active membership.
func agentOrg(ctx context.Context, q *db.Queries, p memory.Principal, scopes []string) (uuid.UUID, error) {
	if p.OrgID != uuid.Nil {
		return p.OrgID, nil
	}
	org := uuid.Nil
	for _, ref := range scopes {
		sc, err := memory.ResolveScopeTx(ctx, q, ref)
		if err != nil {
			return uuid.Nil, err
		}
		if org != uuid.Nil && sc.OrgID != org {
			return uuid.Nil, &memory.ValidationError{Msg: "an agent works in one organization; its scopes span several"}
		}
		org = sc.OrgID
	}
	if org != uuid.Nil {
		return org, nil
	}
	rows, err := q.ListOwnOrgMemberships(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	for _, r := range rows {
		if r.Status != "active" {
			continue
		}
		if org != uuid.Nil {
			return uuid.Nil, &memory.ValidationError{Msg: "you belong to several organizations; register with a scope to choose one"}
		}
		org = r.OrgID
	}
	if org == uuid.Nil {
		return uuid.Nil, memory.ErrForbidden
	}
	return org, nil
}

// actAsAgent sets app.agent_id for the rest of the transaction, once the
// agent credential has been verified.
func actAsAgent(ctx context.Context, tx postgres.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, "SELECT set_config('app.agent_id', $1, true)", id.String())
	return err
}

func presence(ctx context.Context, q *db.Queries, p memory.Principal, agentID uuid.UUID, org *uuid.UUID, ref string) error {
	sc, err := memory.ResolveScopeTx(ctx, q, ref)
	if err != nil {
		return err
	}
	// An agent works in one organization; its handle is read there.
	if org == nil || sc.OrgID != *org {
		return &memory.ValidationError{Msg: fmt.Sprintf("scope %s is not in the agent's organization", ref)}
	}
	if err := memory.RequireRoleTx(ctx, q, p, sc.ID, memory.RoleReader); err != nil {
		return err
	}
	return q.UpsertAgentPresence(ctx, db.UpsertAgentPresenceParams{AgentID: agentID, PrincipalID: p.ID,
		OrgID: sc.OrgID, ScopeID: sc.ID})
}

func endSession(ctx context.Context, q *db.Queries, a Agent, sessionID uuid.UUID) error {
	if _, err := q.EndAgentSession(ctx, db.EndAgentSessionParams{ID: sessionID, AgentID: a.ID}); err != nil {
		return err
	}
	if !a.Ephemeral {
		return nil
	}
	live, err := q.CountLiveAgentSessions(ctx, db.CountLiveAgentSessionsParams{AgentID: a.ID,
		SessionTtlSeconds: SessionTTL.Seconds()})
	if err != nil {
		return err
	}
	if live == 0 {
		_, err = q.RetireAgent(ctx, a.ID)
	}
	return err
}

// freeName returns want, normalized, or the first of want-2, want-3, ...
// that none of the principal's live agents uses.
func freeName(ctx context.Context, q *db.Queries, principal uuid.UUID, want string) (string, error) {
	base := NormalizeName(want)
	if base == "" {
		base = "agent"
	}
	for n := 1; n <= 1000; n++ {
		name := base
		if n > 1 {
			suffix := "-" + strconv.Itoa(n)
			name = strings.TrimRight(base[:min(len(base), 32-len(suffix))], "-") + suffix
		}
		taken, err := q.LiveAgentNameTaken(ctx, db.LiveAgentNameTakenParams{PrincipalID: principal, Name: name})
		if err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return "", &memory.ValidationError{Msg: "too many agents with this name; retire some or choose another name"}
}

func newCredential() (secret string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	secret = CredentialPrefix + base64.RawURLEncoding.EncodeToString(b)
	return secret, hashCredential(secret), nil
}

func hashCredential(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func mapError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return &memory.ValidationError{Msg: "an agent with that name was registered concurrently; retry"}
	}
	return memory.MapDBError(err)
}

func optional(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
