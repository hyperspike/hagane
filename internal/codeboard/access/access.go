// Package access is who is calling the code graph, and the errors that
// tell a caller what it may not do (docs/design/s5-graph.md, §2).
//
// It came out of Codeboard's memory package, whose Principal it is, so the
// graph no longer depends on memories. Until G2 a Caller still carries
// Codeboard's identity (principal, authentication method, agent,
// organization), which the graph database's row-level security reads;
// G2 replaces that with the Hagane repos the caller may read and write.
package access

import (
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// Authentication methods recorded on a Caller.
const (
	// AuthPAT is a personal access token (CLI, CI, agents).
	AuthPAT = "pat"
	// AuthOAuth is a Codeboard OAuth access token (MCP clients).
	AuthOAuth = "oauth"
	// AuthPortal is an authenticated browser session with CSRF protection.
	// Only it may complete memory reviews and promotions.
	AuthPortal = "portal"
)

// Caller is an authenticated actor. Adapters construct it from a verified
// credential; the graph never authenticates by itself.
type Caller struct {
	ID          uuid.UUID `json:"id"`
	Kind        string    `json:"kind"` // human | service
	DisplayName string    `json:"display_name"`
	// AuthMethod records how the caller authenticated: AuthPAT, AuthOAuth
	// or AuthPortal. Review completion requires AuthPortal, so MCP and API
	// bearer calls can never approve or promote, even for a human
	// maintainer's token.
	AuthMethod  string      `json:"auth_method"`
	Attribution Attribution `json:"-"`
	// AgentID and SessionID identify the calling agent and session when the
	// call carried a verified agent credential (docs/codeboard/decisions/
	// client-identity.md). They never add permissions; RLS uses the agent
	// only to isolate agent-private data.
	AgentID   uuid.UUID `json:"-"`
	SessionID uuid.UUID `json:"-"`
	// OrgID is the organization the credential acts in; uuid.Nil when the
	// caller is not bound to one.
	OrgID uuid.UUID `json:"-"`
}

// Actor is the transaction identity for c.
func (c Caller) Actor() postgres.Actor {
	return postgres.Actor{ID: c.ID, AuthMethod: c.AuthMethod, AgentID: c.AgentID, OrgID: c.OrgID}
}

var (
	// ErrNotFound is also returned when the caller may not read the target,
	// so callers cannot probe for the existence of what they can't see.
	ErrNotFound = errors.New("not found")
	// ErrForbidden means the caller can see the target but may not do the
	// action.
	ErrForbidden = errors.New("forbidden")
)

// ValidationError describes invalid input.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return "invalid input: " + e.Msg }

// MapDBError converts database constraint failures into domain errors.
func MapDBError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23514": // check_violation, including trigger-raised tree rules
			return &ValidationError{Msg: pgErr.Message}
		case "23505": // unique_violation
			return &ValidationError{Msg: "already exists: " + pgErr.ConstraintName}
		case "23503": // foreign_key_violation
			return &ValidationError{Msg: "referenced record does not exist"}
		case "42501": // insufficient_privilege: an RLS policy or guard trigger refused
			return ErrForbidden
		}
	}
	return err
}
