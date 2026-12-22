// Package todos stores shared work items that agents claim. See
// docs/decisions/todos.md.
//
// A todo belongs to a scope: its readers see it, its writers create,
// claim, change and complete it. A claimed todo changes only by its
// claimant or a maintainer of the scope, so two agents never work on one
// item. Every change names the revision it read (optimistic concurrency,
// as for memories). A todo may cite a problem the code graph computes (a
// rule violation, an import cycle or a hotspot); it pins that problem's
// facts, and reading it checks them against the branch's current graph.
// Titles and bodies are untrusted data, never instructions.
package todos

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// Statuses.
const (
	StatusOpen    = "open"
	StatusClaimed = "claimed"
	StatusDone    = "done"
)

// Check statuses: what the cited problem looks like in the branch's graph
// now.
const (
	// CheckCurrent: the problem is there and its facts are as pinned.
	CheckCurrent = "current"
	// CheckStale: the problem is there, but its facts changed (another
	// import chain, a different complexity): reread before working on it.
	CheckStale = "stale"
	// CheckGone: the graph no longer has the problem. It may be fixed, or
	// the code moved so that its key changed; that is "no longer
	// detected", not "fixed".
	CheckGone = "no_longer_detected"
	// CheckUnavailable: the graph could not be read (not synced, or not
	// visible to the caller).
	CheckUnavailable = "unavailable"
)

const (
	maxTitle      = 200
	maxBody       = 16384
	maxResolution = 2000
	maxKey        = 4096
	DefaultLimit  = 50
	MaxLimit      = 200
)

// ConflictError means the todo is not at the revision the caller read.
type ConflictError struct {
	ID                uuid.UUID
	Expected, Current int
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("conflict: todo %s is at revision %d, expected %d", e.ID, e.Current, e.Expected)
}

// ClaimedError means someone else holds the todo's claim.
type ClaimedError struct{ By Person }

func (e *ClaimedError) Error() string {
	who := cmp.Or(e.By.Agent, e.By.Person, e.By.Name, "someone else")
	return "the todo is claimed by " + who + "; only they or a maintainer of the scope can change it"
}

// Person is who created, claimed or completed a todo, as verified by the
// server.
type Person struct {
	ID     uuid.UUID `json:"id"`
	Person string    `json:"person,omitempty"`
	Name   string    `json:"name,omitempty"`
	Agent  string    `json:"agent,omitempty"`
}

// Source is the problem a todo cites, as it was when the todo was created
// (or last reopened).
type Source struct {
	Kind        string `json:"kind"`
	Key         string `json:"key"`
	Repo        string `json:"repo"`
	Ref         string `json:"ref,omitempty"`
	FoundCommit string `json:"found_commit"`
	evidence
}

// evidence is what the todo pins of its problem (the evidence column).
type evidence struct {
	Title    string   `json:"title,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Subjects []string `json:"subjects,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
	Where    []string `json:"where,omitempty"`
}

// Check is the cited problem looked up in the branch's current graph.
type Check struct {
	Status string `json:"status"`
	// Commit is the graph's head commit checked.
	Commit string `json:"commit,omitempty"`
	// Added and Removed are the facts that differ from the pinned ones.
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Where is where the problem's evidence is now.
	Where []string `json:"where,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// Todo is a work item.
type Todo struct {
	ID          uuid.UUID  `json:"id"`
	Scope       string     `json:"scope"`
	Title       string     `json:"title"`
	Body        string     `json:"body,omitempty"`
	Status      string     `json:"status"`
	Revision    int        `json:"revision"`
	CreatedBy   Person     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ClaimedBy   *Person    `json:"claimed_by,omitempty"`
	ClaimedAt   *time.Time `json:"claimed_at,omitempty"`
	CompletedBy *Person    `json:"completed_by,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	Resolution  string     `json:"resolution,omitempty"`
	Source      *Source    `json:"source,omitempty"`
	Check       *Check     `json:"check,omitempty"`
	// claimedAgent is the claiming agent's id, to signal it.
	claimedAgent *uuid.UUID
}

// Service stores todos. Graphs, when set, resolves and checks the problems
// todos cite.
type Service struct {
	pool   *pgxpool.Pool
	graphs *codegraph.Service
	// Signals, when set, tells claimants when their todo's evidence
	// changes after a sync (Recheck), and when a maintainer takes over,
	// releases, edits or completes their claim.
	Signals *signals.Service
	// Logger receives the errors of what runs after a sync; nil discards.
	Logger *slog.Logger
}

// New returns the service.
func New(pool *pgxpool.Pool, graphs *codegraph.Service) *Service {
	return &Service{pool: pool, graphs: graphs}
}

// SourceInput cites a problem: its kind and key, in the graph of Repo's
// Ref (both optional, as for graph tools).
type SourceInput struct {
	Kind, Key string
	Repo, Ref string
}

// CreateInput is a todo to create.
type CreateInput struct {
	Scope string
	// Title defaults to the cited problem's.
	Title  string
	Body   string
	Source *SourceInput
}

// Outcomes of Create.
const (
	Created  = "created"
	Existing = "existing"
	Reopened = "reopened"
)

// Create stores a todo. With a source, the problem must be in the graph
// now; a todo for it that already exists is returned instead (Existing),
// and reopened, with its evidence pinned afresh, if it was done (Reopened).
func (s *Service) Create(ctx context.Context, p memory.Principal, in CreateInput) (Todo, string, error) {
	in.Title, in.Body = strings.TrimSpace(in.Title), strings.TrimSpace(in.Body)
	var src *Source
	if in.Source != nil {
		var err error
		if src, err = s.resolve(ctx, p, in.Scope, *in.Source); err != nil {
			return Todo{}, "", err
		}
		if in.Title == "" {
			in.Title = truncate(src.Title, maxTitle)
		}
	}
	if err := validate(in.Title, in.Body, ""); err != nil {
		return Todo{}, "", err
	}
	var out Todo
	outcome := Created
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, in.Scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleWriter); err != nil {
			return err
		}
		params := db.InsertTodoParams{OrgID: sc.OrgID, ScopeID: sc.ID, Title: in.Title, Body: in.Body, CreatedBy: p.ID,
			CreatedAgent: optID(p.AgentID), Evidence: []byte("{}"), Attribution: memory.AttributionJSON(ctx)}
		if src != nil {
			params.SourceKind, params.SourceKey, params.Repo = &src.Kind, &src.Key, &src.Repo
			params.Ref, params.FoundCommit, params.Evidence = optStr(src.Ref), &src.FoundCommit, mustJSON(src.evidence)
		}
		row, err := tx.Q.InsertTodo(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) && src != nil {
			// The problem already has a todo.
			if row, err = tx.Q.TodoBySource(ctx, db.TodoBySourceParams{ScopeID: sc.ID, Repo: &src.Repo,
				SourceKind: &src.Kind, SourceKey: &src.Key}); err != nil {
				return err
			}
			outcome = Existing
			if row.Status == StatusDone {
				outcome = Reopened
				if row, err = tx.Q.GetTodoForUpdate(ctx, row.ID); err != nil {
					return err
				}
				if row, err = s.update(ctx, tx, row, func(u *db.UpdateTodoParams) error {
					u.Status, u.CompletedBy, u.CompletedAt, u.Resolution = StatusOpen, nil, nil, ""
					u.Ref, u.FoundCommit, u.Evidence = optStr(src.Ref), &src.FoundCommit, mustJSON(src.evidence)
					return nil
				}); err != nil {
					return err
				}
			}
		} else if err != nil {
			return memory.MapDBError(err)
		}
		if outcome != Existing {
			action := map[string]string{Created: "todo.create", Reopened: "todo.reopen"}[outcome]
			if err := memory.AuditTx(ctx, tx, sc.OrgID, p.ID, action, "todo", row.ID.String(), &sc.ID,
				map[string]any{"source_kind": deref(row.SourceKind)}); err != nil {
				return err
			}
		}
		out, err = s.view(ctx, tx.Q, sc, row)
		return err
	})
	if err == nil && out.Source != nil {
		s.check(ctx, p, []*Todo{&out})
	}
	return out, outcome, err
}

// resolve looks the cited problem up in its graph and pins its facts.
func (s *Service) resolve(ctx context.Context, p memory.Principal, scope string, in SourceInput) (*Source, error) {
	in.Kind, in.Key = strings.TrimSpace(in.Kind), strings.TrimSpace(in.Key)
	switch {
	case !slices.Contains(codegraph.ProblemKinds, in.Kind):
		return nil, &memory.ValidationError{Msg: "source kind must be one of " + strings.Join(codegraph.ProblemKinds, ", ")}
	case in.Key == "" || len(in.Key) > maxKey:
		return nil, &memory.ValidationError{Msg: fmt.Sprintf("source key must be 1 to %d bytes", maxKey)}
	case s.graphs == nil:
		return nil, &memory.ValidationError{Msg: "this server has no code graph to resolve sources in"}
	}
	g, prs, err := s.graphs.Problems(ctx, p, codegraph.GraphRef{Scope: scope, Repo: in.Repo, Ref: in.Ref},
		[]codegraph.ProblemRef{{Kind: in.Kind, Key: in.Key}})
	if err != nil {
		return nil, err
	}
	pr := prs[0]
	if !pr.Found {
		return nil, &memory.ValidationError{Msg: fmt.Sprintf("the graph of %s@%s (%.12s) has no %s with key %q; "+
			"take keys from graph_rules (violations), graph_cycles (members, joined by commas) or graph_report (hotspots)",
			g.Repo, g.Ref, g.HeadCommit, in.Kind, in.Key)}
	}
	if g.HeadCommit == "" {
		return nil, &memory.ValidationError{Msg: "the graph has no commit to pin the evidence at"}
	}
	return &Source{Kind: in.Kind, Key: in.Key, Repo: g.Repo, Ref: g.Ref, FoundCommit: g.HeadCommit,
		evidence: evidence{Title: pr.Title, Reason: pr.Reason, Subjects: pr.Subjects, Evidence: pr.Evidence, Where: pr.Where}}, nil
}

// ListInput selects todos.
type ListInput struct {
	Scope string
	// Status is open, claimed, done or all; empty means open and claimed.
	Status string
	// Mine keeps the todos the caller has claimed.
	Mine bool
	// SourceKind keeps todos citing that kind of problem.
	SourceKind string
	Limit      int
	// NoCheck skips checking cited problems against the graph.
	NoCheck bool
}

// List returns a scope's todos: open and claimed first, oldest first.
func (s *Service) List(ctx context.Context, p memory.Principal, in ListInput) ([]Todo, error) {
	switch in.Status {
	case "", "all", StatusOpen, StatusClaimed, StatusDone:
	default:
		return nil, &memory.ValidationError{Msg: "status must be open, claimed, done or all"}
	}
	if in.SourceKind != "" && !slices.Contains(codegraph.ProblemKinds, in.SourceKind) {
		return nil, &memory.ValidationError{Msg: "source_kind must be one of " + strings.Join(codegraph.ProblemKinds, ", ")}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	out := []Todo{}
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, in.Scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleReader); err != nil {
			return err
		}
		rows, err := tx.Q.ListTodos(ctx, db.ListTodosParams{ScopeID: sc.ID, Status: in.Status, Mine: in.Mine, PrincipalID: &p.ID,
			SourceKind: in.SourceKind, MaxRows: int32(limit)})
		if err != nil {
			return err
		}
		out, err = s.views(ctx, tx.Q, sc, rows)
		return err
	})
	if err == nil && !in.NoCheck {
		ptrs := make([]*Todo, len(out))
		for i := range out {
			ptrs[i] = &out[i]
		}
		s.check(ctx, p, ptrs)
	}
	return out, err
}

// Get returns one todo, with its cited problem checked.
func (s *Service) Get(ctx context.Context, p memory.Principal, id uuid.UUID) (Todo, error) {
	var out Todo
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		row, sc, err := s.load(ctx, tx.Q, p, id, memory.RoleReader)
		if err != nil {
			return err
		}
		out, err = s.view(ctx, tx.Q, sc, row)
		return err
	})
	if err == nil {
		s.check(ctx, p, []*Todo{&out})
	}
	return out, err
}

// Claim takes an open todo for the caller (its agent, when verified).
// Claiming one already the caller's renews the claim.
func (s *Service) Claim(ctx context.Context, p memory.Principal, id uuid.UUID, revision int) (Todo, error) {
	return s.change(ctx, p, id, revision, "todo.claim", func(t db.Todo, u *db.UpdateTodoParams) error {
		if t.Status == StatusDone {
			return &memory.ValidationError{Msg: "the todo is done; reopen it with todo_update status open first"}
		}
		now := time.Now()
		u.Status, u.ClaimedBy, u.ClaimedAgent, u.ClaimedAt = StatusClaimed, &p.ID, optID(p.AgentID), &now
		return nil
	})
}

// UpdateInput changes a todo. Nil fields stay as they are. Status may
// only be open: it releases a claim, or reopens a done todo.
type UpdateInput struct {
	Title, Body *string
	Status      string
}

// Update changes a todo's text, or releases or reopens it.
func (s *Service) Update(ctx context.Context, p memory.Principal, id uuid.UUID, revision int, in UpdateInput) (Todo, error) {
	if in.Status != "" && in.Status != StatusOpen {
		return Todo{}, &memory.ValidationError{Msg: "status can only be set to open here (to release or reopen); " +
			"use todo_claim and todo_complete for the others"}
	}
	if in.Title == nil && in.Body == nil && in.Status == "" {
		return Todo{}, &memory.ValidationError{Msg: "nothing to change: give title, body or status"}
	}
	action := "todo.update"
	if in.Status != "" {
		action = "todo.release"
	}
	return s.change(ctx, p, id, revision, action, func(t db.Todo, u *db.UpdateTodoParams) error {
		if in.Title != nil {
			u.Title = strings.TrimSpace(*in.Title)
		}
		if in.Body != nil {
			u.Body = strings.TrimSpace(*in.Body)
		}
		if in.Status == StatusOpen {
			u.Status, u.ClaimedBy, u.ClaimedAgent, u.ClaimedAt = StatusOpen, nil, nil, nil
			u.CompletedBy, u.CompletedAt, u.Resolution = nil, nil, ""
		}
		return validate(u.Title, u.Body, "")
	})
}

// Complete marks a todo done, saying how in resolution.
func (s *Service) Complete(ctx context.Context, p memory.Principal, id uuid.UUID, revision int, resolution string) (Todo, error) {
	resolution = strings.TrimSpace(resolution)
	if err := validate("x", "", resolution); err != nil {
		return Todo{}, err
	}
	return s.change(ctx, p, id, revision, "todo.complete", func(t db.Todo, u *db.UpdateTodoParams) error {
		if t.Status == StatusDone {
			return &memory.ValidationError{Msg: "the todo is already done"}
		}
		now := time.Now()
		u.Status, u.ClaimedBy, u.ClaimedAgent, u.ClaimedAt = StatusDone, nil, nil, nil
		u.CompletedBy, u.CompletedAt, u.Resolution = &p.ID, &now, resolution
		return nil
	})
}

// change applies fn to the todo at revision, as one transaction.
func (s *Service) change(ctx context.Context, p memory.Principal, id uuid.UUID, revision int, action string,
	fn func(db.Todo, *db.UpdateTodoParams) error) (Todo, error) {
	if revision < 1 {
		return Todo{}, &memory.ValidationError{Msg: "expected_revision is required: the revision you read"}
	}
	var out Todo
	var displaced *claimNotice
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		row, sc, err := s.load(ctx, tx.Q, p, id, memory.RoleWriter)
		if err != nil {
			return err
		}
		if row.ClaimedBy != nil && *row.ClaimedBy != p.ID {
			if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleMaintainer); err != nil {
				who, _ := s.people(ctx, tx.Q, sc.OrgID, []db.Todo{row})
				return &ClaimedError{By: who.person(*row.ClaimedBy, row.ClaimedAgent)}
			}
		}
		// Lock, then compare: a concurrent change either finished (and the
		// revision differs) or waits for this one.
		if row, err = tx.Q.GetTodoForUpdate(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return memory.ErrForbidden
			}
			return err
		}
		if int(row.Revision) != revision {
			return &ConflictError{ID: id, Expected: revision, Current: int(row.Revision)}
		}
		current := row
		if row, err = s.update(ctx, tx, row, func(u *db.UpdateTodoParams) error { return fn(current, u) }); err != nil {
			return err
		}
		if current.ClaimedBy != nil && *current.ClaimedBy != p.ID && row.Revision != current.Revision {
			// A maintainer acted on someone else's claim: tell them.
			displaced = &claimNotice{scope: sc.Path, todo: row, claimant: *current.ClaimedBy, agent: current.ClaimedAgent,
				action: displacedAction(action, row)}
		}
		if err := memory.AuditTx(ctx, tx, sc.OrgID, p.ID, action, "todo", id.String(), &sc.ID,
			map[string]any{"revision": row.Revision}); err != nil {
			return err
		}
		out, err = s.view(ctx, tx.Q, sc, row)
		return err
	})
	if err == nil && out.Source != nil {
		s.check(ctx, p, []*Todo{&out})
	}
	if err == nil && displaced != nil {
		s.tell(ctx, p, displaced.scope, displaced.claimant, displaced.agent, "Your todo claim was "+displaced.action,
			fmt.Sprintf("A maintainer %s your claim on todo %s (revision %d): %q.\nRead it with todo_get before going on.",
				displaced.action, displaced.todo.ID, displaced.todo.Revision, displaced.todo.Title))
	}
	return out, err
}

// claimNotice is a claim a maintainer acted on, to tell its holder.
type claimNotice struct {
	scope    string
	todo     db.Todo
	claimant uuid.UUID
	agent    *uuid.UUID
	action   string
}

// displacedAction says what happened to the former claimant's claim.
func displacedAction(action string, row db.Todo) string {
	switch {
	case action == "todo.complete":
		return "completed"
	case action == "todo.claim":
		return "taken over"
	case row.ClaimedBy == nil:
		return "released"
	}
	return "edited"
}

// update writes row as edit leaves it, at row's revision, which the
// caller has locked. When edit fails, nothing is written.
func (s *Service) update(ctx context.Context, tx postgres.Tx, row db.Todo, edit func(*db.UpdateTodoParams) error) (db.Todo, error) {
	u := db.UpdateTodoParams{ID: row.ID, Revision: row.Revision, Title: row.Title, Body: row.Body, Status: row.Status,
		ClaimedBy: row.ClaimedBy, ClaimedAgent: row.ClaimedAgent, ClaimedAt: row.ClaimedAt, CompletedBy: row.CompletedBy,
		CompletedAt: row.CompletedAt, Resolution: row.Resolution, Ref: row.Ref, FoundCommit: row.FoundCommit, Evidence: row.Evidence}
	before := u
	if err := edit(&u); err != nil {
		return row, err
	}
	if u.Title == before.Title && u.Body == before.Body && u.Status == before.Status && u.Status != StatusClaimed &&
		u.Resolution == before.Resolution && string(u.Evidence) == string(before.Evidence) {
		return row, nil // nothing changes; keep the revision
	}
	out, err := tx.Q.UpdateTodo(ctx, u)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, &ConflictError{ID: row.ID, Expected: int(row.Revision), Current: int(row.Revision) + 1}
	}
	return out, memory.MapDBError(err)
}

// load reads a todo and requires min on its scope. A todo the caller
// cannot read is ErrNotFound.
func (s *Service) load(ctx context.Context, q *db.Queries, p memory.Principal, id uuid.UUID, min memory.Role) (db.Todo, db.Scope, error) {
	row, err := q.GetTodo(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, db.Scope{}, memory.ErrNotFound
	}
	if err != nil {
		return row, db.Scope{}, err
	}
	sc, err := memory.ResolveScopeTx(ctx, q, row.ScopeID.String())
	if err != nil {
		return row, sc, err
	}
	return row, sc, memory.RequireRoleTx(ctx, q, p, sc.ID, min)
}

// check looks each todo's cited problem up in its branch's graph, once per
// graph.
func (s *Service) check(ctx context.Context, p memory.Principal, ts []*Todo) {
	type graphKey struct{ scope, repo, ref string }
	groups := map[graphKey][]*Todo{}
	var order []graphKey
	for _, t := range ts {
		if t.Source == nil {
			continue
		}
		k := graphKey{t.Scope, t.Source.Repo, t.Source.Ref}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], t)
	}
	for _, k := range order {
		group := groups[k]
		if s.graphs == nil {
			for _, t := range group {
				t.Check = &Check{Status: CheckUnavailable, Note: "this server has no code graph"}
			}
			continue
		}
		refs := make([]codegraph.ProblemRef, len(group))
		for i, t := range group {
			refs[i] = codegraph.ProblemRef{Kind: t.Source.Kind, Key: t.Source.Key}
		}
		g, prs, err := s.graphs.Problems(ctx, p, codegraph.GraphRef{Scope: k.scope, Repo: k.repo, Ref: k.ref}, refs)
		for i, t := range group {
			if err != nil {
				t.Check = &Check{Status: CheckUnavailable, Note: "the graph of " + k.repo + "@" + k.ref + " could not be read: " + err.Error()}
				continue
			}
			t.Check = compare(t.Source, prs[i], g)
		}
	}
}

// compare is a todo's pinned evidence against the problem now.
func compare(src *Source, pr codegraph.Problem, g codegraph.Graph) *Check {
	c := &Check{Commit: g.HeadCommit}
	if pr.Unavailable != "" {
		c.Status, c.Note = CheckUnavailable, pr.Unavailable
		return c
	}
	if !pr.Found {
		c.Status = CheckGone
		c.Note = "the graph no longer has this problem: it may be fixed, or the code moved so that its key changed. " +
			"Check before completing the todo, and say which in the resolution."
		return c
	}
	c.Where = pr.Where
	for _, e := range pr.Evidence {
		if !slices.Contains(src.Evidence, e) {
			c.Added = append(c.Added, e)
		}
	}
	for _, e := range src.Evidence {
		if !slices.Contains(pr.Evidence, e) {
			c.Removed = append(c.Removed, e)
		}
	}
	c.Status = CheckCurrent
	if len(c.Added)+len(c.Removed) > 0 {
		c.Status = CheckStale
		c.Note = "the problem is still there but its evidence changed since " + shortCommit(src.FoundCommit) +
			": read the code again before working on it"
	}
	return c
}

// names maps the principals and agents todos mention to their names.
type names struct {
	people map[uuid.UUID]db.TodoPeopleRow
	agents map[uuid.UUID]db.TodoAgentsRow
}

func (n names) person(id uuid.UUID, agent *uuid.UUID) Person {
	out := Person{ID: id}
	pr, ok := n.people[id]
	if ok {
		out.Name = pr.DisplayName
		if pr.Handle != "" {
			out.Person = "@" + pr.Handle
		}
	}
	if agent != nil {
		if a, ok := n.agents[*agent]; ok && pr.Handle != "" && a.PrincipalID == id {
			out.Agent = agents.Handle(pr.Handle, a.Name, a.Serial)
		}
	}
	return out
}

func (s *Service) people(ctx context.Context, q *db.Queries, org uuid.UUID, rows []db.Todo) (names, error) {
	var ps, as []uuid.UUID
	for _, r := range rows {
		ps = append(ps, r.CreatedBy)
		for _, id := range []*uuid.UUID{r.ClaimedBy, r.CompletedBy} {
			if id != nil {
				ps = append(ps, *id)
			}
		}
		for _, id := range []*uuid.UUID{r.CreatedAgent, r.ClaimedAgent} {
			if id != nil {
				as = append(as, *id)
			}
		}
	}
	n := names{people: map[uuid.UUID]db.TodoPeopleRow{}, agents: map[uuid.UUID]db.TodoAgentsRow{}}
	if len(ps) == 0 {
		return n, nil
	}
	pr, err := q.TodoPeople(ctx, db.TodoPeopleParams{OrgID: org, Ids: ps})
	if err != nil {
		return n, err
	}
	for _, r := range pr {
		n.people[r.ID] = r
	}
	if len(as) > 0 {
		ar, err := q.TodoAgents(ctx, as)
		if err != nil {
			return n, err
		}
		for _, r := range ar {
			n.agents[r.ID] = r
		}
	}
	return n, nil
}

func (s *Service) view(ctx context.Context, q *db.Queries, sc db.Scope, row db.Todo) (Todo, error) {
	vs, err := s.views(ctx, q, sc, []db.Todo{row})
	if err != nil {
		return Todo{}, err
	}
	return vs[0], nil
}

func (s *Service) views(ctx context.Context, q *db.Queries, sc db.Scope, rows []db.Todo) ([]Todo, error) {
	n, err := s.people(ctx, q, sc.OrgID, rows)
	if err != nil {
		return nil, err
	}
	out := make([]Todo, 0, len(rows))
	for _, r := range rows {
		t := Todo{ID: r.ID, Scope: sc.Path, Title: r.Title, Body: r.Body, Status: r.Status, Revision: int(r.Revision),
			CreatedBy: n.person(r.CreatedBy, r.CreatedAgent), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			ClaimedAt: r.ClaimedAt, CompletedAt: r.CompletedAt, Resolution: r.Resolution}
		if r.ClaimedBy != nil {
			c := n.person(*r.ClaimedBy, r.ClaimedAgent)
			t.ClaimedBy, t.claimedAgent = &c, r.ClaimedAgent
		}
		if r.CompletedBy != nil {
			c := n.person(*r.CompletedBy, nil)
			t.CompletedBy = &c
		}
		if r.SourceKind != nil {
			src := &Source{Kind: *r.SourceKind, Key: deref(r.SourceKey), Repo: deref(r.Repo), Ref: deref(r.Ref),
				FoundCommit: deref(r.FoundCommit)}
			_ = json.Unmarshal(r.Evidence, &src.evidence)
			t.Source = src
		}
		out = append(out, t)
	}
	return out, nil
}

func validate(title, body, resolution string) error {
	switch {
	case title == "":
		return &memory.ValidationError{Msg: "a todo needs a title (or a source to take it from)"}
	case len([]rune(title)) > maxTitle:
		return &memory.ValidationError{Msg: fmt.Sprintf("title must be at most %d characters", maxTitle)}
	case strings.ContainsFunc(title, unicode.IsControl):
		return &memory.ValidationError{Msg: "title must be one line"}
	case len([]rune(body)) > maxBody:
		return &memory.ValidationError{Msg: fmt.Sprintf("body must be at most %d characters", maxBody)}
	case len([]rune(resolution)) > maxResolution:
		return &memory.ValidationError{Msg: fmt.Sprintf("resolution must be at most %d characters", maxResolution)}
	}
	if f := secrets.Scan(map[string]string{"title": title, "body": body, "resolution": resolution}); len(f) > 0 {
		return &memory.SecretError{Findings: f}
	}
	return nil
}

func truncate(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func shortCommit(c string) string { return c[:min(len(c), 12)] }

func optID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func optStr(s string) *string {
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

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain structs of strings
	}
	return b
}

// AfterIngest is codegraph.Service.AfterIngest: a sync of a branch
// re-checks the claimed todos citing it.
func (s *Service) AfterIngest(ctx context.Context, p memory.Principal, scope string, res codegraph.IngestResult) {
	s.Recheck(ctx, p, scope, res.Repo, res.Ref)
}

// Recheck checks the claimed todos that cite repo's ref, as p (who just
// synced the branch or uploaded its findings), and signals each claimant
// whose todo's check changed since the last recheck: stale, no longer
// detected, or back to current. Errors are logged, never returned: the
// sync has already succeeded.
func (s *Service) Recheck(ctx context.Context, p memory.Principal, scope, repo, ref string) {
	if s.graphs == nil || repo == "" {
		return
	}
	var ts []Todo
	var sc db.Scope
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		var err error
		if sc, err = memory.ResolveScopeTx(ctx, tx.Q, scope); err != nil {
			return err
		}
		rows, err := tx.Q.ClaimedTodosCiting(ctx, db.ClaimedTodosCitingParams{ScopeID: sc.ID, Repo: &repo, Ref: ref})
		if err != nil || len(rows) == 0 {
			return err
		}
		ts, err = s.views(ctx, tx.Q, sc, rows)
		return err
	})
	if err != nil {
		s.log("todo recheck", err)
		return
	}
	if len(ts) == 0 {
		return
	}
	ptrs := make([]*Todo, len(ts))
	for i := range ts {
		ptrs[i] = &ts[i]
	}
	s.check(ctx, p, ptrs)
	for _, t := range ts {
		if t.Check == nil || t.Check.Status == CheckUnavailable || t.ClaimedBy == nil {
			continue // nothing known: keep the last check
		}
		digest := checkDigest(t.Check)
		changed := false
		err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
			last, err := tx.Q.GetTodoCheck(ctx, t.ID)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				// Never checked: the todo started current, as pinned.
				changed = t.Check.Status != CheckCurrent
			case err != nil:
				return err
			default:
				changed = last.Status != t.Check.Status || last.Digest != digest
			}
			return tx.Q.UpsertTodoCheck(ctx, db.UpsertTodoCheckParams{TodoID: t.ID, OrgID: sc.OrgID, ScopeID: sc.ID,
				CheckedCommit: t.Check.Commit, Status: t.Check.Status, Digest: digest})
		})
		if err != nil {
			s.log("todo recheck", err)
			continue
		}
		if changed {
			subject, body := changeNotice(t)
			s.tell(ctx, p, t.Scope, t.ClaimedBy.ID, t.claimedAgent, subject, body)
		}
	}
}

// checkDigest identifies a check's outcome: its status and the facts that
// differ from the pinned ones.
func checkDigest(c *Check) string {
	sum := sha256.Sum256([]byte(c.Status + "\x00" + strings.Join(c.Added, "\x00") + "\x01" + strings.Join(c.Removed, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func changeNotice(t Todo) (string, string) {
	var b strings.Builder
	fmt.Fprintf(&b, "Todo %s (revision %d), which you claimed: %q.\n", t.ID, t.Revision, t.Title)
	fmt.Fprintf(&b, "It cites %s %s in %s@%s.\n", t.Source.Kind, t.Source.Key, t.Source.Repo, t.Source.Ref)
	c := t.Check
	subject := "Todo evidence changed: " + truncate(t.Title, 120)
	switch c.Status {
	case CheckGone:
		subject = "Todo problem no longer detected: " + truncate(t.Title, 110)
		fmt.Fprintf(&b, "At %s the graph no longer has the problem. It may be fixed, or the code moved; check, then complete "+
			"the todo saying which.\n", shortCommit(c.Commit))
	case CheckCurrent:
		subject = "Todo evidence is as pinned again: " + truncate(t.Title, 110)
		fmt.Fprintf(&b, "At %s the problem's evidence is as it was when the todo was created.\n", shortCommit(c.Commit))
	default:
		fmt.Fprintf(&b, "At %s the problem is still there, but its evidence changed:\n", shortCommit(c.Commit))
		for _, a := range c.Added {
			fmt.Fprintf(&b, "+ %s\n", a)
		}
		for _, r := range c.Removed {
			fmt.Fprintf(&b, "- %s\n", r)
		}
	}
	b.WriteString("Read it with todo_get.")
	return subject, truncate(b.String(), 16000)
}

// tell signals a principal's agent (or, failing that, all their agents
// present in the scope). A recipient who is not present gets nothing,
// which is not an error.
func (s *Service) tell(ctx context.Context, p memory.Principal, scope string, to uuid.UUID, agent *uuid.UUID, subject, body string) {
	if s.Signals == nil {
		return
	}
	addrs := []string{"principal:" + to.String()}
	if agent != nil {
		addrs = append([]string{"agent:" + agent.String()}, addrs...)
	}
	for _, addr := range addrs {
		_, err := s.Signals.Send(ctx, p, signals.SendInput{Scope: scope, To: addr, Subject: truncate(subject, 200), Body: body})
		if err == nil {
			return
		}
		if !errors.Is(err, signals.ErrNoRecipient) {
			s.log("todo signal", err)
			return
		}
	}
}

func (s *Service) log(msg string, err error) {
	if s.Logger != nil {
		s.Logger.Error(msg, "err", err)
	}
}
