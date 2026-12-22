// Package sourcestore keeps the redacted source files clients upload in
// scopes whose source mode is full (docs/decisions/source-on-server.md,
// step 3), content-addressed by SHA-256 per scope.
package sourcestore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// Limits.
const (
	// MaxBlobBytes is the largest file stored (the table enforces it too).
	MaxBlobBytes = 1 << 20
	// MaxPutBytes bounds one upload request.
	MaxPutBytes = 16 << 20
	// MaxHashes bounds one missing-hashes request.
	MaxHashes = 10000
)

// ErrNotFull means the scope's effective mode is not full, so it stores no
// source.
var ErrNotFull = errors.New("this scope does not store source (its source mode is not full)")

// Store reads and writes blobs as the app role, under RLS.
type Store struct {
	pool   *pgxpool.Pool
	policy *sourcepolicy.Service
}

// New returns a store on the app pool.
func New(pool *pgxpool.Pool, policy *sourcepolicy.Service) *Store {
	return &Store{pool: pool, policy: policy}
}

// writable resolves scope for an upload by p: writer on the scope itself,
// and an effective mode of full.
func (s *Store) writable(ctx context.Context, tx postgres.Tx, p memory.Principal, scope string) (db.Scope, error) {
	sc, err := memory.ResolveScopeTx(ctx, tx.Q, scope)
	if err != nil {
		return db.Scope{}, err
	}
	if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleWriter); err != nil {
		if errors.Is(err, memory.ErrInherited) {
			return db.Scope{}, memory.ErrForbidden
		}
		return db.Scope{}, err
	}
	mode, err := s.policy.ModeTx(ctx, tx.Q, sc)
	if err != nil {
		return db.Scope{}, err
	}
	if mode != sourcepolicy.Full {
		return db.Scope{}, ErrNotFull
	}
	return sc, nil
}

// Missing returns the hashes among hashes that the scope does not hold.
func (s *Store) Missing(ctx context.Context, p memory.Principal, scope string, hashes [][]byte) ([][]byte, error) {
	if len(hashes) > MaxHashes {
		return nil, &memory.ValidationError{Msg: fmt.Sprintf("at most %d hashes per request", MaxHashes)}
	}
	for _, h := range hashes {
		if len(h) != sha256.Size {
			return nil, &memory.ValidationError{Msg: "hashes must be SHA-256 (32 bytes)"}
		}
	}
	var missing [][]byte
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := s.writable(ctx, tx, p, scope)
		if err != nil {
			return err
		}
		have, err := tx.Q.PresentCodeBlobs(ctx, db.PresentCodeBlobsParams{ScopeID: sc.ID, Hashes: hashes})
		if err != nil {
			return err
		}
		present := make(map[string]bool, len(have))
		for _, h := range have {
			present[string(h)] = true
		}
		for _, h := range hashes {
			if !present[string(h)] {
				missing = append(missing, h)
				present[string(h)] = true // once each
			}
		}
		return nil
	})
	return missing, err
}

// Put stores files and returns their SHA-256 hashes, in order. Each must
// be UTF-8 text without NUL bytes, of at most MaxBlobBytes, with no
// credential the scanner finds: clients redact before uploading
// (secrets.Redact), and a file that still scans is refused rather than
// stored. Files already held are skipped. It reports how many were new.
func (s *Store) Put(ctx context.Context, p memory.Principal, scope string, files [][]byte) ([][]byte, int, error) {
	total := 0
	for i, f := range files {
		total += len(f)
		switch {
		case len(f) > MaxBlobBytes:
			return nil, 0, &memory.ValidationError{Msg: fmt.Sprintf("file %d is larger than %d bytes", i, MaxBlobBytes)}
		case !utf8.Valid(f):
			return nil, 0, &memory.ValidationError{Msg: fmt.Sprintf("file %d is not UTF-8 text", i)}
		case bytes.IndexByte(f, 0) >= 0:
			// Valid UTF-8, but PostgreSQL text cannot hold U+0000, so the
			// file could not be searched (migration 00029).
			return nil, 0, &memory.ValidationError{Msg: fmt.Sprintf("file %d contains a NUL byte; it is binary, not text", i)}
		}
		if found := secrets.Scan(map[string]string{"file": string(f)}); len(found) > 0 {
			rules := make([]string, len(found))
			for j, x := range found {
				rules[j] = x.Rule
			}
			return nil, 0, &memory.ValidationError{Msg: fmt.Sprintf("file %d contains what looks like a credential (%s); "+
				"redact it before uploading", i, strings.Join(rules, ", "))}
		}
	}
	if total > MaxPutBytes {
		return nil, 0, &memory.ValidationError{Msg: fmt.Sprintf("at most %d bytes per request", MaxPutBytes)}
	}
	hashes := make([][]byte, len(files))
	stored := 0
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := s.writable(ctx, tx, p, scope)
		if err != nil {
			return err
		}
		for i, f := range files {
			sum := sha256.Sum256(f)
			hashes[i] = sum[:]
			n, err := tx.Q.InsertCodeBlob(ctx, db.InsertCodeBlobParams{ScopeID: sc.ID, OrgID: sc.OrgID, Content: f, CreatedBy: p.ID})
			if err != nil {
				return memory.MapDBError(err)
			}
			stored += int(n)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return hashes, stored, nil
}
