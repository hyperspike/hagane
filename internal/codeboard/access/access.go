// Package access is who is calling the code graph, what Hagane lets them
// reach, and the errors that tell a caller what it may not do
// (docs/design/s5-graph.md, §2).
//
// Hagane decides access. A Caller carries its answer, the repos the caller
// may read, write and administer and the orgs it may read and administer,
// and each graph transaction hands those sets to the graph database, whose
// row-level security reads them (migration 00061). The graph never
// authenticates, and never widens a grant.
package access

import (
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// Caller is an authenticated actor. Adapters construct it from a verified
// Hagane credential.
type Caller struct {
	// ID is the Hagane principal: a user, bot or agent.
	ID          uuid.UUID   `json:"id"`
	Kind        string      `json:"kind"`
	DisplayName string      `json:"display_name"`
	Attribution Attribution `json:"-"`
	Grants      Grants      `json:"-"`
}

// Grants are the repos and orgs a caller may reach. A wider grant implies
// the narrower ones: an admin repo is writable and readable.
//
// PlanningRepos are the repos whose planning file (issues and projects in
// the graph, docs/design/planning.md §6) the caller may read: those whose
// issues it reads. ReadProjects are the projects whose part of it the
// caller may read: Hagane's answer, from hagane_effective_project_perms.
// Without them, nothing of the planning file is read.
type Grants struct {
	ReadRepos, WriteRepos, AdminRepos []uuid.UUID
	ReadOrgs, AdminOrgs               []uuid.UUID
	ReadProjects, PlanningRepos       []uuid.UUID
}

// CanRead says whether the caller may read the repo.
func (c Caller) CanRead(repo uuid.UUID) bool {
	return slices.Contains(c.Grants.ReadRepos, repo) || c.CanWrite(repo)
}

// CanWrite says whether the caller may write the repo's graph.
func (c Caller) CanWrite(repo uuid.UUID) bool {
	return slices.Contains(c.Grants.WriteRepos, repo) || c.CanAdmin(repo)
}

// CanAdmin says whether the caller administers the repo.
func (c Caller) CanAdmin(repo uuid.UUID) bool { return slices.Contains(c.Grants.AdminRepos, repo) }

// CanReadProject says whether the caller may read the project's planning
// nodes and attributes.
func (c Caller) CanReadProject(project uuid.UUID) bool {
	return slices.Contains(c.Grants.ReadProjects, project)
}

// CanAdminOrg says whether the caller administers the org.
func (c Caller) CanAdminOrg(org uuid.UUID) bool { return slices.Contains(c.Grants.AdminOrgs, org) }

// Actor is the transaction identity for c.
func (c Caller) Actor() postgres.Actor {
	g := c.Grants
	return postgres.Actor{ID: c.ID, ReadRepos: g.ReadRepos, WriteRepos: g.WriteRepos, AdminRepos: g.AdminRepos,
		ReadOrgs: g.ReadOrgs, AdminOrgs: g.AdminOrgs, ReadProjects: g.ReadProjects,
		PlanningRepos: g.PlanningRepos}
}

// Repo is a Hagane repo as the graph keys it: its id, its org's, and its
// name for display.
type Repo struct {
	ID    uuid.UUID
	OrgID uuid.UUID
	Name  string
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
