// Package taint keeps what an agent's run has read, for the trust boundary
// (security-signals.md §6): whether it read untrusted content, whose
// non-public data it read, and which repos it has called. It lives in
// Postgres (00189), for a day from a run's last change: it is a security
// control, so it holds what must stay true (caching.md, rule 1), and an
// error refuses the call rather than letting it through unchecked.
package taint

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/store/db"
)

// TTL is how long a run's state lasts from its last change.
const TTL = 24 * time.Hour

// State is a run's: Untrusted is what made it untrusted ("" for nothing),
// Private the owners (org ids) whose non-public data it read, each with
// the first thing of theirs it read, and Repos how many distinct repos it
// has called.
type State struct {
	Untrusted string
	Private   map[string]string
	Repos     int
}

// Store keeps runs' state through the worker's functions, apart from any
// request's transaction: a refused call rolls back, and what led to the
// refusal must stay.
type Store struct {
	q   *db.Queries
	now func() time.Time
}

// New is a store using q, the worker's queries; now is the server's clock.
func New(q *db.Queries, now func() time.Time) *Store {
	return &Store{q: q, now: now}
}

var ttl = pgtype.Interval{Microseconds: TTL.Microseconds(), Valid: true}

// Enter is run's (of agent principal) state as a call on repo (uuid.Nil
// for none) begins, counting repo among its repos unless that would make
// more than limit (0: no limit), when refused is true.
func (s *Store) Enter(ctx context.Context, run string, principal, repo uuid.UUID, limit int) (State, bool, error) {
	arg := db.TaintEnterParams{Run: run, Principal: principal, Lim: int32(limit), At: s.now(), Ttl: ttl} // #nosec G115 -- a fan-out threshold, at most 1,000,000 (security_rules_api.go)
	if repo != uuid.Nil {
		arg.Repo = &repo
	}
	row, err := s.q.TaintEnter(ctx, arg)
	if err != nil {
		return State{}, false, err
	}
	st := State{Untrusted: row.Untrusted, Private: map[string]string{}, Repos: int(row.Repos)}
	if err := json.Unmarshal(row.Private, &st.Private); err != nil {
		return State{}, false, err
	}
	return st, row.Refused, nil
}

// Mark records that run read untrusted content (why, when not "") or an
// owner's non-public data (what of theirs, when owner isn't uuid.Nil).
func (s *Store) Mark(ctx context.Context, run string, principal uuid.UUID, why string, owner uuid.UUID, what string) error {
	if why == "" && owner == uuid.Nil {
		return nil
	}
	arg := db.TaintMarkParams{Run: run, Principal: principal, Why: why, What: what, At: s.now()}
	if owner != uuid.Nil {
		arg.Owner = &owner
	}
	return s.q.TaintMark(ctx, arg)
}

// Sweep drops runs unchanged for TTL, returning how many.
func (s *Store) Sweep(ctx context.Context) (int64, error) {
	return s.q.TaintSweep(ctx, s.now().Add(-TTL))
}
