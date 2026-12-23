package codegraph

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// Extraction is what the builder last ingested into a branch graph: the
// commit, the extractor, and a hash of each file's extraction (migration
// 00065). An incremental build ingests only the files whose hash changed.
type Extraction struct {
	Commit    string
	Extractor string
	Files     map[string]string
}

// FileHashes hashes each file's extraction. Extraction is deterministic, so
// equal hashes mean the graph has that file's records already.
func FileHashes(files []File) map[string]string {
	out := make(map[string]string, len(files))
	for _, f := range files {
		b, _ := json.Marshal(f)
		sum := sha256.Sum256(b)
		out[f.Path] = hex.EncodeToString(sum[:16])
	}
	return out
}

// LastExtraction is the extraction stored with repo's graph of ref, or
// false when there is none, or it no longer matches the graph's head (the
// graph was dropped, or written by someone else). It requires write on
// the repo.
func (s *Service) LastExtraction(ctx context.Context, p access.Caller, repo uuid.UUID, ref string) (Extraction, bool, error) {
	if err := requireWrite(p, repo); err != nil {
		return Extraction{}, false, err
	}
	var e Extraction
	var files []byte
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		return tx.QueryRow(ctx, `SELECT x.commit_id, x.extractor, x.files FROM code_graph_extractions x
			JOIN code_graphs g ON g.id = x.graph_id
			WHERE g.repo_id = $1 AND g.ref = $2 AND g.head_commit = x.commit_id`, repo, ref).Scan(&e.Commit, &e.Extractor, &files)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Extraction{}, false, nil
	}
	if err != nil {
		return Extraction{}, false, access.MapDBError(err)
	}
	if err := json.Unmarshal(files, &e.Files); err != nil {
		return Extraction{}, false, err
	}
	return e, true, nil
}

// SaveExtraction stores e with repo's graph of ref, after an ingest of
// e.Commit. It requires write on the repo.
func (s *Service) SaveExtraction(ctx context.Context, p access.Caller, repo uuid.UUID, ref string, e Extraction) error {
	if err := requireWrite(p, repo); err != nil {
		return err
	}
	files, err := json.Marshal(e.Files)
	if err != nil {
		return err
	}
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO code_graph_extractions (graph_id, repo_id, org_id, commit_id, extractor, files)
			SELECT g.id, g.repo_id, g.org_id, $3, $4, $5 FROM code_graphs g WHERE g.repo_id = $1 AND g.ref = $2
			ON CONFLICT (graph_id) DO UPDATE SET commit_id = excluded.commit_id, extractor = excluded.extractor,
				files = excluded.files, updated_at = now()`, repo, ref, e.Commit, e.Extractor, files)
		return access.MapDBError(err)
	})
}
