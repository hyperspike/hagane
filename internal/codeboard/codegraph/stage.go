package codegraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Staged ingests (docs/decisions/client.md, "Large repositories"): an
// extraction too large for one request is sent as parts with Stage, then
// applied by IngestUpload with the last part, in one transaction that reads
// the staged parts back one at a time.

const (
	// MaxStagedBytes bounds one upload's staged parts.
	MaxStagedBytes = 1 << 30
	// MaxStagedParts bounds one upload's part count.
	MaxStagedParts = 1000
	// UploadTTL is how long an unfinished upload is kept.
	UploadTTL = time.Hour
)

// ErrUploadNotFound means the upload does not exist, has expired, or is not
// the caller's.
var ErrUploadNotFound = errors.New("upload not found or expired; start again")

// stagedPart is how a part is stored: the client's files and removed paths,
// before validation (which truncates and redacts, and runs again at commit).
type stagedPart struct {
	Files   []File   `json:"files"`
	Removed []string `json:"removed,omitempty"`
}

// Stage stores one part of an ingest. upload is uuid.Nil for the first
// part, which starts an upload and returns its id; later parts must repeat
// the first part's scope, repo, ref, commits, extractor and Full exactly.
// It returns the upload id and how many parts are staged.
func (s *Service) Stage(ctx context.Context, p access.Caller, upload uuid.UUID, part IngestInput) (uuid.UUID, int, error) {
	v, err := validate(part)
	if err != nil {
		return uuid.Nil, 0, err
	}
	payload, err := json.Marshal(stagedPart{Files: part.Files, Removed: part.Removed})
	if err != nil {
		return uuid.Nil, 0, err
	}
	var staged int
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		q := tx.Q
		var (
			sc    db.Scope
			up    db.LockIngestUploadRow
			isNew = upload == uuid.Nil
		)
		if isNew {
			if sc, err = memory.ResolveScopeTx(ctx, q, part.Scope); err != nil {
				return err
			}
			if err := memory.RequireRoleTx(ctx, q, p, sc.ID, memory.RoleWriter); err != nil {
				if errors.Is(err, memory.ErrInherited) {
					return access.ErrForbidden
				}
				return err
			}
			var base *string
			if part.BaseCommit != "" {
				b := part.BaseCommit
				base = &b
			}
			if upload, err = q.InsertIngestUpload(ctx, db.InsertIngestUploadParams{OrgID: sc.OrgID, ScopeID: sc.ID,
				PrincipalID: p.ID, Repo: part.Repo, Ref: part.Ref, CommitSha: part.Commit, BaseCommit: base,
				FullExtract: part.Full, Extractor: part.Extractor}); err != nil {
				return access.MapDBError(err)
			}
		}
		if up, err = lockUpload(ctx, q, upload); err != nil {
			return err
		}
		if !isNew {
			if err := sameHeader(ctx, q, up, part); err != nil {
				return err
			}
		}
		switch {
		case int(up.Parts)+1 > MaxStagedParts:
			return invalidf("at most %d parts per upload", MaxStagedParts)
		case up.Bytes+int64(len(payload)) > MaxStagedBytes:
			return invalidf("an upload holds at most %d bytes", MaxStagedBytes)
		case int(up.Files)+len(part.Files)+len(part.Removed) > MaxFiles:
			return invalidf("at most %d files per ingest", MaxFiles)
		case int(up.Nodes)+v.nodes > MaxNodes || int(up.Edges)+v.edges+v.externals > MaxEdges:
			return invalidf("at most %d nodes and %d edges per ingest", MaxNodes, MaxEdges)
		}
		if err := q.InsertIngestPart(ctx, db.InsertIngestPartParams{UploadID: upload, N: up.Parts + 1,
			PrincipalID: p.ID, ScopeID: up.ScopeID, Payload: payload}); err != nil {
			return access.MapDBError(err)
		}
		staged = int(up.Parts) + 1
		return q.AddIngestUploadTotals(ctx, db.AddIngestUploadTotalsParams{ID: upload,
			Files: int32(len(part.Files) + len(part.Removed)), Nodes: int32(v.nodes), Edges: int32(v.edges + v.externals),
			Bytes: int64(len(payload))})
	})
	return upload, staged, err
}

// IngestUpload applies an upload's staged parts plus last (the final part,
// which may be empty) as one ingest, exactly like Ingest, and removes the
// upload. On any refusal, including a conflict, the upload is removed too:
// the client starts again from its new base.
func (s *Service) IngestUpload(ctx context.Context, p access.Caller, upload uuid.UUID, last IngestInput) (IngestResult, error) {
	lastV, err := validate(last)
	if err != nil {
		return IngestResult{}, err
	}
	var res IngestResult
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		up, err := lockUpload(ctx, tx.Q, upload)
		if err != nil {
			return err
		}
		if err := sameHeader(ctx, tx.Q, up, last); err != nil {
			return err
		}
		staged := int(up.Parts)
		src := parts{n: staged + 1, get: func(ctx context.Context, i int) (*validated, error) {
			if i == staged {
				return lastV, nil
			}
			raw, err := tx.Q.GetIngestPart(ctx, db.GetIngestPartParams{UploadID: upload, N: int32(i + 1)})
			if err != nil {
				return nil, access.MapDBError(err)
			}
			var sp stagedPart
			if err := json.Unmarshal(raw, &sp); err != nil {
				return nil, fmt.Errorf("staged part %d: %w", i+1, err)
			}
			in := last
			in.Files, in.Removed = sp.Files, sp.Removed
			return validate(in)
		}}
		if res, err = ingest(ctx, tx, p, last, src, writerOf(p)); err != nil {
			return err
		}
		return tx.Q.DeleteIngestUpload(ctx, upload)
	})
	if err != nil {
		if !errors.Is(err, ErrUploadNotFound) {
			s.dropUpload(context.WithoutCancel(ctx), p, upload)
		}
		if s.mem != nil {
			s.mem.AuditDenial(ctx, p, "code_graph.ingest", "scope", last.Scope, err)
		}
		return IngestResult{}, err
	}
	s.afterIngest(ctx, p, last.Scope, res)
	return res, nil
}

// PurgeUploads removes every principal's expired uploads.
func (s *Service) PurgeUploads(ctx context.Context) (int64, error) {
	var n int64
	err := postgres.WithTx(ctx, s.pool, uuid.Nil, func(tx postgres.Tx) error {
		var err error
		n, err = tx.Q.PurgeIngestUploads(ctx)
		return err
	})
	return n, err
}

// RunPurges purges expired uploads every interval until ctx ends.
func (s *Service) RunPurges(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = s.PurgeUploads(ctx)
		}
	}
}

func (s *Service) dropUpload(ctx context.Context, p access.Caller, upload uuid.UUID) {
	_ = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		return tx.Q.DeleteIngestUpload(ctx, upload)
	})
}

// lockUpload returns the caller's live upload. Another principal's upload,
// or one in a scope the caller can no longer write, is invisible under RLS
// and reads as not found, like an expired one.
func lockUpload(ctx context.Context, q *db.Queries, id uuid.UUID) (db.LockIngestUploadRow, error) {
	up, err := q.LockIngestUpload(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return up, ErrUploadNotFound
	}
	if err != nil {
		return up, access.MapDBError(err)
	}
	if time.Now().After(up.ExpiresAt) {
		return up, ErrUploadNotFound
	}
	return up, nil
}

// sameHeader requires in to name the upload's ingest, including the same
// scope (by path or id), so staged parts can never be applied to another
// scope's graph.
func sameHeader(ctx context.Context, q *db.Queries, up db.LockIngestUploadRow, in IngestInput) error {
	sc, err := memory.ResolveScopeTx(ctx, q, in.Scope)
	if err != nil {
		return err
	}
	base := ""
	if up.BaseCommit != nil {
		base = *up.BaseCommit
	}
	if sc.ID != up.ScopeID || up.Repo != in.Repo || up.Ref != in.Ref || up.CommitSha != in.Commit || base != in.BaseCommit ||
		up.FullExtract != in.Full || up.Extractor != in.Extractor {
		return invalidf("every part of an upload must name the same scope, repo, ref, commit, base_commit, full and extractor")
	}
	return nil
}
