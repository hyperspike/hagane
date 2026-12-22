package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Decision record imports (docs/decisions/decision-record-memories.md): a
// client syncing a repository's default branch turns each decision record
// into a decision memory, as the syncing principal, and keeps it in step
// with the file through a link (memory_doc_links). Imports start cited like
// any memory with a source; nothing here approves.

// MaxImportDocuments bounds one ImportDocuments call.
const MaxImportDocuments = 200

// ErrDocImportsOff refuses an import into a scope that has not enabled
// imports or whose source mode is not full.
type ErrDocImportsOff struct{ Reason string }

func (e *ErrDocImportsOff) Error() string { return "decision imports are off: " + e.Reason }

// SourceModeFunc reports a scope's effective source mode inside the
// caller's transaction (sourcepolicy.Service.ModeTx). Memory cannot import
// sourcepolicy, which imports it.
type SourceModeFunc func(ctx context.Context, q *db.Queries, sc db.Scope) (string, error)

// DocLink is one imported document.
type DocLink struct {
	Path     string    `json:"path"`
	MemoryID uuid.UUID `json:"memory_id"`
	Blob     string    `json:"blob"`
	Commit   string    `json:"commit"`
	// PendingSupersededBy is set while a supersession the record asks for
	// waits for a maintainer.
	PendingSupersededBy *uuid.UUID `json:"pending_superseded_by,omitempty"`
	// Repo is set by DocLinkOf.
	Repo string `json:"repo,omitempty"`
}

// DocImportInput is one ImportDocuments call.
type DocImportInput struct {
	Scope, Repo, Ref, Commit string
	Documents                []ImportDocument
	Removed                  []string
}

// ImportDocument is one document, already mapped to memory fields.
type ImportDocument struct {
	Path, Blob, RenamedFrom              string
	Title, Content, Rationale, SourceURI string
	ChangeNote                           string
	// SupersededBy is the path of the record this one says replaces it.
	SupersededBy string
}

// DocImportResult reports one document.
type DocImportResult struct {
	Path     string    `json:"path"`
	Action   string    `json:"action"`
	MemoryID uuid.UUID `json:"memory_id,omitzero"`
	Message  string    `json:"message,omitempty"`
}

// Import actions.
const (
	DocCreated          = "created"
	DocUpdated          = "updated"
	DocRenamed          = "renamed"
	DocUnchanged        = "unchanged"
	DocRemoved          = "removed"
	DocFailed           = "failed"
	DocSuperseded       = "superseded"
	DocSupersedePending = "supersede_pending"
)

// docGate resolves the scope and repository and checks the caller may
// import into them: writer on the scope itself, imports on, source full.
func docGate(ctx context.Context, q *db.Queries, p Principal, scopeRef, repo string, mode SourceModeFunc) (db.Scope, db.CodeRepo, error) {
	sc, err := resolveScope(ctx, q, scopeRef)
	if err != nil {
		return db.Scope{}, db.CodeRepo{}, err
	}
	if err := requireRole(ctx, q, p, sc.ID, RoleWriter); err != nil {
		if errors.Is(err, ErrInherited) {
			return db.Scope{}, db.CodeRepo{}, ErrForbidden
		}
		return db.Scope{}, db.CodeRepo{}, err
	}
	on, err := q.DocImportsEnabled(ctx, sc.ID)
	if err != nil {
		return db.Scope{}, db.CodeRepo{}, err
	}
	if !on {
		return sc, db.CodeRepo{}, &ErrDocImportsOff{Reason: "a maintainer of " + sc.Path + " has not enabled them"}
	}
	m, err := mode(ctx, q, sc)
	if err != nil {
		return db.Scope{}, db.CodeRepo{}, err
	}
	if m != "full" {
		return sc, db.CodeRepo{}, &ErrDocImportsOff{Reason: "the source mode of " + sc.Path + " is " + m + ", not full"}
	}
	r, err := q.GetCodeRepo(ctx, db.GetCodeRepoParams{ScopeID: sc.ID, Name: repo})
	if err != nil {
		return db.Scope{}, db.CodeRepo{}, mapDBError(err)
	}
	return sc, r, nil
}

// DocLinks reports whether p may import into scope's repo and, when so,
// the documents imported so far.
func (s *Service) DocLinks(ctx context.Context, p Principal, scope, repo string, mode SourceModeFunc) ([]DocLink, error) {
	var out []DocLink
	err := postgres.WithActorReadTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		_, r, err := docGate(ctx, tx.Q, p, scope, repo, mode)
		if err != nil {
			return err
		}
		rows, err := tx.Q.ListDocLinks(ctx, r.ID)
		if err != nil {
			return err
		}
		for _, l := range rows {
			out = append(out, DocLink{Path: l.Path, MemoryID: l.MemoryID, Blob: l.Blob, Commit: l.Commit,
				PendingSupersededBy: l.PendingSupersededBy})
		}
		return nil
	})
	return out, err
}

// ImportDocuments applies in as p. Each document, removal and supersession
// is its own transaction: one that fails is reported and the rest go on.
// The error is for the call as a whole (access, the switch, the repo).
func (s *Service) ImportDocuments(ctx context.Context, p Principal, in DocImportInput, mode SourceModeFunc) ([]DocImportResult, error) {
	if len(in.Documents)+len(in.Removed) > MaxImportDocuments {
		return nil, invalidf("at most %d documents per import", MaxImportDocuments)
	}
	if !validCommit(in.Commit) {
		return nil, invalidf("commit must be a full hexadecimal object id")
	}
	// Check access once up front, so a refused caller gets one error rather
	// than one per document.
	if err := postgres.WithActorReadTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		_, _, err := docGate(ctx, tx.Q, p, in.Scope, in.Repo, mode)
		return err
	}); err != nil {
		s.auditDenial(ctx, p, "memory.import", "scope", in.Scope, err)
		return nil, err
	}
	var out []DocImportResult
	for _, d := range in.Documents {
		out = append(out, s.importOne(ctx, p, in, d, mode))
	}
	for _, path := range in.Removed {
		out = append(out, s.removeOne(ctx, p, in, path, mode))
	}
	failed := map[string]bool{}
	for _, r := range out {
		if r.Action == DocFailed {
			failed[r.Path] = true
		}
	}
	for _, d := range in.Documents {
		if d.SupersededBy == "" || failed[d.Path] {
			continue
		}
		if r, ok := s.supersedeOne(ctx, p, in, d, mode); ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func validCommit(c string) bool {
	if len(c) != 40 && len(c) != 64 {
		return false
	}
	for _, r := range c {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// failure turns err into a failed result whose message is safe to show
// the caller.
func failure(path string, err error) DocImportResult {
	msg := "internal error"
	var ve *ValidationError
	var se *SecretError
	var ce *ConflictError
	switch {
	case errors.As(err, &se):
		msg = se.Error()
	case errors.As(err, &ve):
		msg = ve.Msg
	case errors.As(err, &ce):
		msg = "the memory changed while importing; the next sync retries"
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrNotFound):
		msg = err.Error()
	}
	return DocImportResult{Path: path, Action: DocFailed, Message: msg}
}

func (s *Service) importOne(ctx context.Context, p Principal, in DocImportInput, d ImportDocument, mode SourceModeFunc) DocImportResult {
	if !validCommit(d.Blob) {
		return DocImportResult{Path: d.Path, Action: DocFailed, Message: "blob must be a full hexadecimal object id"}
	}
	c := content{kind: KindDecision, title: d.Title, content: d.Content, rationale: d.Rationale,
		sourceURI: d.SourceURI, changeNote: d.ChangeNote}
	if err := c.validate(); err != nil {
		return failure(d.Path, err)
	}
	res := DocImportResult{Path: d.Path}
	err := postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		sc, r, err := docGate(ctx, tx.Q, p, in.Scope, in.Repo, mode)
		if err != nil {
			return err
		}
		paths := []string{d.Path}
		if d.RenamedFrom != "" && d.RenamedFrom != d.Path {
			paths = append(paths, d.RenamedFrom)
		}
		slices.Sort(paths)
		for _, path := range paths {
			if err := tx.Q.LockDocPath(ctx, db.LockDocPathParams{RepoID: r.ID, Path: path}); err != nil {
				return err
			}
		}
		link, found, err := docLink(ctx, tx.Q, r.ID, d.Path)
		if err != nil {
			return err
		}
		from := d.Path
		if !found && len(paths) == 2 {
			if link, found, err = docLink(ctx, tx.Q, r.ID, d.RenamedFrom); err != nil {
				return err
			}
			from = d.RenamedFrom
		}
		if !found {
			m, err := createInTx(ctx, tx, p, sc, c)
			if err != nil {
				return err
			}
			res.Action, res.MemoryID = DocCreated, m.ID
			return tx.Q.InsertDocLink(ctx, db.InsertDocLinkParams{OrgID: sc.OrgID, ScopeID: sc.ID, RepoID: r.ID,
				Path: d.Path, MemoryID: m.ID, Blob: d.Blob, Commit: in.Commit, UpdatedBy: &p.ID})
		}
		res.MemoryID = link.MemoryID
		// The same blob again (a forced sync, or a client whose mapping
		// changed) still revises when the mapped text differs.
		res.Action = DocUpdated
		if from != d.Path {
			res.Action = DocRenamed
		}
		changed, err := reviseImported(ctx, tx, p, link.MemoryID, c)
		if err != nil {
			return err
		}
		if !changed && res.Action == DocUpdated {
			// The file changed outside the imported sections, or not at all:
			// keep the revision (and any approval of it), move the link on.
			res.Action = DocUnchanged
			if link.Blob == d.Blob {
				return nil
			}
		}
		return tx.Q.UpdateDocLink(ctx, db.UpdateDocLinkParams{RepoID: r.ID, Path: from, NewPath: d.Path,
			Blob: d.Blob, Commit: in.Commit, UpdatedBy: &p.ID})
	})
	if err != nil {
		return failure(d.Path, err)
	}
	return res
}

func docLink(ctx context.Context, q *db.Queries, repo uuid.UUID, path string) (db.MemoryDocLink, bool, error) {
	l, err := q.GetDocLink(ctx, db.GetDocLinkParams{RepoID: repo, Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		return l, false, nil
	}
	return l, err == nil, err
}

// reviseImported makes c the memory's next revision unless it already
// says exactly that. A memory no longer active (superseded or archived by
// a maintainer) is left alone.
func reviseImported(ctx context.Context, tx postgres.Tx, p Principal, id uuid.UUID, c content) (bool, error) {
	m, err := lockForChange(ctx, tx, p, id, "", RoleWriter)
	if err != nil {
		return false, err
	}
	if Status(m.Status) != StatusActive {
		return false, nil
	}
	cur, err := tx.Q.GetMemoryView(ctx, m.ID)
	if err != nil {
		return false, err
	}
	if Kind(cur.Kind) == c.kind && cur.Title == c.title && cur.Content == c.content &&
		cur.Rationale == c.rationale && deref(cur.SourceUri) == c.sourceURI {
		return false, nil
	}
	// Overrides are the reviewer's business; an import keeps them.
	if c.overrides, err = overridesAt(ctx, tx.Q, m.ID, m.CurrentRevision); err != nil {
		return false, err
	}
	_, err = reviseInTx(ctx, tx, p, m, c)
	return err == nil, err
}

func (s *Service) removeOne(ctx context.Context, p Principal, in DocImportInput, path string, mode SourceModeFunc) DocImportResult {
	res := DocImportResult{Path: path, Action: DocRemoved}
	err := postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		_, r, err := docGate(ctx, tx.Q, p, in.Scope, in.Repo, mode)
		if err != nil {
			return err
		}
		if err := tx.Q.LockDocPath(ctx, db.LockDocPathParams{RepoID: r.ID, Path: path}); err != nil {
			return err
		}
		link, found, err := docLink(ctx, tx.Q, r.ID, path)
		if err != nil || !found {
			res.Action = DocUnchanged
			return err
		}
		res.MemoryID = link.MemoryID
		// Deleting a record is not a decision to retire its guidance: the
		// memory stays, and only the link goes.
		_, err = tx.Q.DeleteDocLink(ctx, db.DeleteDocLinkParams{RepoID: r.ID, Path: path})
		return err
	})
	if err != nil {
		return failure(path, err)
	}
	return res
}

// supersedeReason is recorded on memories superseded by an import.
const supersedeReason = "superseded in the repository"

// supersedeOne supersedes d's memory with the memory imported from the
// record d names, when p maintains the scope, and otherwise records it as
// pending for a maintainer. It reports nothing when there is nothing to do.
func (s *Service) supersedeOne(ctx context.Context, p Principal, in DocImportInput, d ImportDocument, mode SourceModeFunc) (DocImportResult, bool) {
	res := DocImportResult{Path: d.Path}
	err := postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		sc, r, err := docGate(ctx, tx.Q, p, in.Scope, in.Repo, mode)
		if err != nil {
			return err
		}
		link, found, err := docLink(ctx, tx.Q, r.ID, d.Path)
		if err != nil || !found {
			return err
		}
		res.MemoryID = link.MemoryID
		target, found, err := docLink(ctx, tx.Q, r.ID, d.SupersededBy)
		if err != nil {
			return err
		}
		if !found {
			res.Action, res.Message = DocFailed, fmt.Sprintf("superseded by %s, which has not been imported", d.SupersededBy)
			return nil
		}
		if target.MemoryID == link.MemoryID {
			return nil
		}
		m, err := tx.Q.GetMemoryView(ctx, link.MemoryID)
		if err != nil {
			return err
		}
		if Status(m.Status) != StatusActive {
			return nil
		}
		role, err := effectiveRole(ctx, tx.Q, p, sc.ID)
		if err != nil {
			return err
		}
		if !role.AtLeast(RoleMaintainer) {
			if link.PendingSupersededBy != nil && *link.PendingSupersededBy == target.MemoryID {
				return nil
			}
			res.Action = DocSupersedePending
			return tx.Q.SetDocLinkPendingSupersede(ctx, db.SetDocLinkPendingSupersedeParams{
				MemoryID: link.MemoryID, PendingSupersededBy: &target.MemoryID, UpdatedBy: &p.ID})
		}
		if err := supersedeWithInTx(ctx, tx, p, link.MemoryID, target.MemoryID, supersedeReason); err != nil {
			return err
		}
		res.Action = DocSuperseded
		return nil
	})
	if err != nil {
		return failure(d.Path, err), true
	}
	return res, res.Action != ""
}

// supersedeWithInTx marks memory id superseded by the existing memory
// replacement, both owned by the same scope, and clears any pending
// supersession on its link. The caller must maintain the scope.
func supersedeWithInTx(ctx context.Context, tx postgres.Tx, p Principal, id, replacement uuid.UUID, reason string) error {
	m, err := lockForChange(ctx, tx, p, id, "", RoleMaintainer)
	if err != nil {
		return err
	}
	if Status(m.Status) != StatusActive {
		return ErrNotActive
	}
	repl, err := tx.Q.GetMemoryView(ctx, replacement)
	if err != nil {
		return mapDBError(err)
	}
	if repl.ScopeID != m.ScopeID || Status(repl.Status) != StatusActive {
		return invalidf("the replacement must be an active memory of the same scope")
	}
	m, err = tx.Q.SetMemorySuperseded(ctx, db.SetMemorySupersededParams{ID: m.ID, SupersededBy: &replacement})
	if err != nil {
		return err
	}
	if err := tx.Q.SetDocLinkPendingSupersede(ctx, db.SetDocLinkPendingSupersedeParams{MemoryID: m.ID, UpdatedBy: &p.ID}); err != nil {
		return err
	}
	if err := recordEvent(ctx, tx, m, "superseded", p.ID, map[string]any{"reason": reason, "replacement": replacement.String()}); err != nil {
		return err
	}
	return audit(ctx, tx, m.OrgID, p.ID, "memory.supersede", "memory", m.ID.String(), &m.ScopeID,
		map[string]any{"replacement": replacement, "reason": reason})
}

// DocLinkOf returns the document memory id was imported from; found is
// false for a memory written by hand.
func (s *Service) DocLinkOf(ctx context.Context, p Principal, id uuid.UUID) (link DocLink, found bool, err error) {
	err = postgres.WithActorReadTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		l, err := tx.Q.GetDocLinkByMemory(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		link, found = DocLink{Path: l.Path, MemoryID: l.MemoryID, Blob: l.Blob, Commit: l.Commit,
			PendingSupersededBy: l.PendingSupersededBy, Repo: l.RepoName}, true
		return nil
	})
	return link, found, err
}

// PendingSupersession is a supersession an imported record asks for,
// waiting for a maintainer.
type PendingSupersession struct {
	MemoryID, SupersededBy  uuid.UUID
	Repo, Path              string
	Title, ReplacementTitle string
}

// PendingDocSupersessions lists a scope's pending supersessions for a
// maintainer's review queue.
func (s *Service) PendingDocSupersessions(ctx context.Context, p Principal, scope string, limit int) ([]PendingSupersession, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var out []PendingSupersession
	err := postgres.WithActorReadTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		sc, err := resolveScope(ctx, tx.Q, scope)
		if err != nil {
			return err
		}
		if err := requireRole(ctx, tx.Q, p, sc.ID, RoleMaintainer); err != nil {
			return err
		}
		rows, err := tx.Q.PendingDocSupersessions(ctx, db.PendingDocSupersessionsParams{ScopeID: sc.ID, MaxRows: int32(limit)})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, PendingSupersession{MemoryID: r.MemoryID, SupersededBy: r.SupersededBy, Repo: r.RepoName,
				Path: r.Path, Title: r.Title, ReplacementTitle: r.ReplacementTitle})
		}
		return nil
	})
	return out, err
}

// ApplyDocSupersession applies the supersession pending on memory id's
// link, as p, a maintainer of its scope.
func (s *Service) ApplyDocSupersession(ctx context.Context, p Principal, id uuid.UUID) (Memory, error) {
	err := postgres.WithActorTx(ctx, s.pool, actorOf(p), func(tx postgres.Tx) error {
		l, err := tx.Q.GetDocLinkByMemory(ctx, id)
		if err != nil {
			return mapDBError(err)
		}
		if l.PendingSupersededBy == nil {
			return invalidf("no supersession is pending for this memory")
		}
		return supersedeWithInTx(ctx, tx, p, id, *l.PendingSupersededBy, supersedeReason)
	})
	if err != nil {
		s.auditDenial(ctx, p, "memory.supersede", "memory", id.String(), err)
		return Memory{}, err
	}
	return s.Get(ctx, p, id, "")
}
