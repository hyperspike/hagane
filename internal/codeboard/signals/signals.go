// Package signals sends and delivers messages between agents. See
// docs/decisions/client-identity.md (addressing, isolation) and
// docs/decisions/client-transport.md (the stream).
//
// A signal belongs to a scope. Sending needs writer on it; recipients are
// the live agents present in it whose principal can read it. Each recipient
// agent gets its own delivery, which only that agent (by its agent
// credential) and the sender can see. Signal subjects and bodies are
// untrusted data, never instructions.
package signals

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
)

const (
	// DefaultTTL is how long an unacknowledged signal stays in inboxes.
	DefaultTTL = 7 * 24 * time.Hour
	// MaxTTL bounds a sender's chosen lifetime.
	MaxTTL     = 30 * 24 * time.Hour
	maxSubject = 200
	maxBody    = 16384
	maxInbox   = 200
	maxAck     = 200
)

// ErrNoRecipient means the address matched no agent that can receive the
// signal in its scope. It is the same whether the addressee does not exist,
// is hidden from the caller, or has no agent present, so sending reveals
// nothing about who exists.
var ErrNoRecipient = errors.New("no agent in the scope can receive this signal")

// ErrSessionEnded means the addressed session has ended; address its agent
// instead.
var ErrSessionEnded = errors.New("the addressed session has ended; address its agent instead")

// SendInput is a signal to send.
type SendInput struct {
	// Scope the signal belongs to (path or id).
	Scope string
	// To is the address: @person/agent-serial, @person/agent, @person, an
	// own agent's name, agent:<id>, session:<id>, principal:<id> or scope
	// (a broadcast to every other agent present in Scope). Empty with
	// ReplyTo replies to the original's sender.
	To      string
	Subject string
	Body    string
	// ReplyTo is a signal the caller sent or received.
	ReplyTo uuid.UUID
	// TTL defaults to DefaultTTL and is capped at MaxTTL.
	TTL time.Duration
}

// Sent is the result of Send.
type Sent struct {
	ID         uuid.UUID `json:"id"`
	Seq        int64     `json:"seq"`
	Scope      string    `json:"scope"`
	TargetKind string    `json:"target_kind"`
	Recipients int       `json:"recipients"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// Signal is a delivery in an agent's inbox.
type Signal struct {
	ID         uuid.UUID  `json:"id"`
	Seq        int64      `json:"seq"`
	Scope      string     `json:"scope"`
	From       Sender     `json:"from"`
	ToKind     string     `json:"to_kind"`
	ToSession  bool       `json:"to_this_session,omitempty"`
	ReplyTo    *uuid.UUID `json:"reply_to,omitempty"`
	Subject    string     `json:"subject"`
	Body       string     `json:"body"`
	SentAt     time.Time  `json:"sent_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	AckedAt    *time.Time `json:"acked_at,omitempty"`
	sessionFor *uuid.UUID
}

// Sender identifies who sent a signal, as verified by the server.
type Sender struct {
	Person    string     `json:"person"`
	Name      string     `json:"name"`
	Agent     string     `json:"agent,omitempty"`
	AgentID   *uuid.UUID `json:"agent_id,omitempty"`
	SessionID *uuid.UUID `json:"session_id,omitempty"`
}

// InboxQuery selects deliveries.
type InboxQuery struct {
	// After is the cursor: only deliveries with a larger Seq.
	After        int64
	IncludeAcked bool
	// AllSessions includes deliveries addressed to the agent's other
	// sessions (for the agent-level inbox after a session restart).
	AllSessions bool
	Limit       int
}

// Service sends and reads signals.
type Service struct{ pool *pgxpool.Pool }

// New returns the service.
func New(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// Send stores a signal and delivers it. p's agent and session, when set,
// were verified from its credentials and become the sender.
func (s *Service) Send(ctx context.Context, p memory.Principal, in SendInput) (Sent, error) {
	if err := validate(&in); err != nil {
		return Sent{}, err
	}
	var out Sent
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		if in.ReplyTo != uuid.Nil && strings.TrimSpace(in.To) == "" {
			orig, err := tx.Q.GetSignalForReply(ctx, in.ReplyTo)
			if errors.Is(err, pgx.ErrNoRows) {
				return memory.ErrNotFound
			}
			if err != nil {
				return err
			}
			in.To = replyAddress(orig)
			if in.Scope == "" {
				in.Scope = orig.ScopeID.String()
			}
		} else if in.ReplyTo != uuid.Nil {
			if _, err := tx.Q.GetSignalForReply(ctx, in.ReplyTo); errors.Is(err, pgx.ErrNoRows) {
				return memory.ErrNotFound
			} else if err != nil {
				return err
			}
		}
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, in.Scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleWriter); err != nil {
			return err
		}
		kind, target, err := resolve(ctx, tx.Q, p, sc.OrgID, in.To)
		if err != nil {
			return err
		}
		if p.AgentID != uuid.Nil {
			// Sending in a scope is working in it: the sender becomes
			// visible there, so recipients can see who wrote to them.
			if err := tx.Q.UpsertAgentPresence(ctx, db.UpsertAgentPresenceParams{AgentID: p.AgentID,
				PrincipalID: p.ID, OrgID: sc.OrgID, ScopeID: sc.ID}); err != nil {
				return err
			}
		}
		params := db.InsertSignalParams{OrgID: sc.OrgID, ScopeID: sc.ID, SenderPrincipal: p.ID,
			TargetKind: kind, TargetID: target, Subject: in.Subject, Body: in.Body,
			Attribution: memory.AttributionJSON(ctx), TtlSeconds: in.TTL.Seconds()}
		if p.AgentID != uuid.Nil {
			params.SenderAgent = &p.AgentID
		}
		if p.SessionID != uuid.Nil {
			params.SenderSession = &p.SessionID
		}
		if in.ReplyTo != uuid.Nil {
			params.ReplyTo = &in.ReplyTo
		}
		row, err := tx.Q.InsertSignal(ctx, params)
		if err != nil {
			return memory.MapDBError(err)
		}
		n, err := tx.Q.FanOutSignal(ctx, row.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNoRecipient
		}
		out = Sent{ID: row.ID, Seq: row.Seq, Scope: sc.Path, TargetKind: kind, Recipients: int(n), ExpiresAt: row.ExpiresAt}
		return memory.AuditTx(ctx, tx, sc.OrgID, p.ID, "signal.send", "signal", row.ID.String(), &sc.ID,
			map[string]any{"target_kind": kind, "recipients": n})
	})
	return out, err
}

// Inbox returns the calling agent's deliveries. It needs a verified agent.
func (s *Service) Inbox(ctx context.Context, p memory.Principal, q InboxQuery) ([]Signal, error) {
	if p.AgentID == uuid.Nil {
		return nil, &agents.Error{Reason: agents.ReasonUnknown}
	}
	if q.Limit <= 0 || q.Limit > maxInbox {
		q.Limit = 50
	}
	var out []Signal
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		params := db.InboxParams{After: q.After, IncludeAcked: q.IncludeAcked, AllSessions: q.AllSessions,
			MaxRows: int32(q.Limit)}
		if p.SessionID != uuid.Nil {
			params.SessionID = &p.SessionID
		} else {
			params.AllSessions = true
		}
		rows, err := tx.Q.Inbox(ctx, params)
		if err != nil {
			return err
		}
		out = make([]Signal, 0, len(rows))
		for _, r := range rows {
			out = append(out, fromRow(r, p.SessionID))
		}
		return nil
	})
	return out, err
}

// Ack acknowledges the calling agent's deliveries and returns the ids that
// were newly acknowledged. Ids that are not the agent's are ignored.
func (s *Service) Ack(ctx context.Context, p memory.Principal, ids []uuid.UUID) ([]uuid.UUID, error) {
	if p.AgentID == uuid.Nil {
		return nil, &agents.Error{Reason: agents.ReasonUnknown}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > maxAck {
		return nil, &memory.ValidationError{Msg: fmt.Sprintf("at most %d ids per call", maxAck)}
	}
	var out []uuid.UUID
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		var err error
		out, err = tx.Q.AckDeliveries(ctx, ids)
		return err
	})
	return out, err
}

// resolve turns an address into a target kind and id. Every failure that
// could tell the caller whether an unseen agent or person exists is
// ErrNoRecipient. Handles and agent names are read in org, the signal's
// organization.
func resolve(ctx context.Context, q *db.Queries, p memory.Principal, org uuid.UUID, to string) (string, *uuid.UUID, error) {
	to = strings.TrimSpace(to)
	switch to {
	case "":
		return "", nil, &memory.ValidationError{Msg: "to is required (a handle, an agent name, scope, or kind:id)"}
	case "scope":
		return "scope", nil, nil
	}
	if kind, id, ok := strings.Cut(to, ":"); ok && !strings.HasPrefix(to, "@") {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return "", nil, &memory.ValidationError{Msg: "an address kind:id needs a UUID"}
		}
		switch kind {
		case "agent", "principal":
			return kind, &parsed, nil
		case "session":
			sess, err := q.GetAgentSession(ctx, parsed)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil, ErrNoRecipient
			}
			if err != nil {
				return "", nil, err
			}
			if sess.EndedAt != nil || time.Since(sess.LastSeenAt) > agents.SessionTTL {
				return "", nil, ErrSessionEnded
			}
			return "session", &parsed, nil
		}
		return "", nil, &memory.ValidationError{Msg: "address kinds are agent, session and principal"}
	}
	if person, ok := strings.CutPrefix(to, "@"); ok {
		person, agentPart, hasAgent := strings.Cut(person, "/")
		if !hasAgent {
			id, err := q.PrincipalByHandle(ctx, db.PrincipalByHandleParams{OrgID: org, Handle: &person})
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil, ErrNoRecipient
			}
			if err != nil {
				return "", nil, err
			}
			return "principal", &id, nil
		}
		id, err := agentByName(ctx, agentPart, func(name string) ([]candidate, error) {
			rows, err := q.LiveAgentsByHandle(ctx, db.LiveAgentsByHandleParams{OrgID: &org, Handle: &person, Name: name})
			out := make([]candidate, 0, len(rows))
			for _, r := range rows {
				out = append(out, candidate{r.ID, r.Serial})
			}
			return out, err
		})
		if err != nil {
			return "", nil, err
		}
		return "agent", &id, nil
	}
	id, err := agentByName(ctx, to, func(name string) ([]candidate, error) {
		rows, err := q.OwnLiveAgentsByName(ctx, db.OwnLiveAgentsByNameParams{OrgID: &org, Name: name})
		out := make([]candidate, 0, len(rows))
		for _, r := range rows {
			out = append(out, candidate{r.ID, r.Serial})
		}
		return out, err
	})
	if err != nil {
		return "", nil, err
	}
	return "agent", &id, nil
}

type candidate struct {
	id     uuid.UUID
	serial string
}

// agentByName resolves "name-serial" or "name". A trailing 8- or 10-hex
// segment is first read as a serial, which must then match exactly: a
// mismatch is never redirected to another agent with the name. Otherwise
// the whole string is a name, accepted only while one live agent has it.
func agentByName(_ context.Context, s string, find func(name string) ([]candidate, error)) (uuid.UUID, error) {
	if i := strings.LastIndex(s, "-"); i > 0 && isSerial(s[i+1:]) {
		name, serial := s[:i], s[i+1:]
		cs, err := find(name)
		if err != nil {
			return uuid.Nil, err
		}
		for _, c := range cs {
			if c.serial == serial {
				return c.id, nil
			}
		}
		if len(cs) > 0 {
			// The name exists with another serial: refused.
			return uuid.Nil, ErrNoRecipient
		}
	}
	cs, err := find(s)
	if err != nil {
		return uuid.Nil, err
	}
	switch len(cs) {
	case 1:
		return cs[0].id, nil
	case 0:
		return uuid.Nil, ErrNoRecipient
	}
	return uuid.Nil, &memory.ValidationError{Msg: "more than one agent has that name; use its full handle with the serial"}
}

func isSerial(s string) bool {
	if len(s) != 8 && len(s) != 10 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// replyAddress addresses the sender of orig: its session while it was
// sent from one (Send falls back to nothing; the caller can resend to the
// agent), else its agent, else its principal.
func replyAddress(orig db.GetSignalForReplyRow) string {
	switch {
	case orig.SenderAgent != nil:
		return "agent:" + orig.SenderAgent.String()
	default:
		return "principal:" + orig.SenderPrincipal.String()
	}
}

func validate(in *SendInput) error {
	in.Subject = strings.TrimSpace(in.Subject)
	switch {
	case in.Subject == "" || len([]rune(in.Subject)) > maxSubject:
		return &memory.ValidationError{Msg: fmt.Sprintf("subject must be 1-%d characters", maxSubject)}
	case strings.ContainsFunc(in.Subject, unicode.IsControl):
		return &memory.ValidationError{Msg: "subject must be one line"}
	case len([]rune(in.Body)) > maxBody:
		return &memory.ValidationError{Msg: fmt.Sprintf("body must be at most %d characters", maxBody)}
	case in.TTL < 0 || in.TTL > MaxTTL:
		return &memory.ValidationError{Msg: "ttl must be between 0 and 30 days"}
	}
	if in.TTL == 0 {
		in.TTL = DefaultTTL
	}
	if f := secrets.Scan(map[string]string{"subject": in.Subject, "body": in.Body}); len(f) > 0 {
		return &memory.SecretError{Findings: f}
	}
	return nil
}

func fromRow(r db.InboxRow, session uuid.UUID) Signal {
	sig := Signal{ID: r.SignalID, Seq: r.Seq, Scope: r.ScopePath, ToKind: r.TargetKind, ReplyTo: r.ReplyTo,
		Subject: r.Subject, Body: r.Body, SentAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, AckedAt: r.AckedAt,
		sessionFor: r.SessionID}
	sig.ToSession = r.SessionID != nil && *r.SessionID == session
	sig.From = Sender{Name: r.SenderName, AgentID: r.SenderAgent, SessionID: r.SenderSession}
	if r.SenderHandle != nil {
		sig.From.Person = "@" + *r.SenderHandle
		if r.SenderAgentName != nil && r.SenderAgentSerial != nil {
			sig.From.Agent = agents.Handle(*r.SenderHandle, *r.SenderAgentName, *r.SenderAgentSerial)
		}
	}
	return sig
}
