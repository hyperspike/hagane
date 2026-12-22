package codegraph

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Files that change together (docs/decisions/co-change.md). Clients put a
// ChangePairKind node for two files their history shows changing together
// in the synthetic file HistoryPath, with a ChangesWithKind edge to each;
// a codeboard:mirrors mark is a ChangesWithKind edge between two file
// nodes. A partner is not a dependent: ChangesWithKind is not in
// DependencyKinds, and degree, communities, surprising connections and
// graph diffs leave it out.
const (
	ChangesWithKind = "changes_with"
	ChangePairKind  = "change_pair"
	HistoryPath     = ".codeboard/history"
	maxPartners     = 100
)

// ChurnKind is a file's change frequency, in HistoryPath
// (docs/decisions/code-complexity.md): attrs.file is the file's path and
// attrs.commits how many of the history's counted commits changed it,
// rounded down to a power of two. It has no edges; hotspots join it to the
// file's declarations by ChurnKey.
const ChurnKind = "churn"

// ChurnKey is the key of file p's ChurnKind node.
func ChurnKey(p string) string { return "churn:" + p }

// ChangePartner is a file that usually changes with File.
type ChangePartner struct {
	File    string `json:"file"`
	Partner string `json:"partner"`
	// Provenance is extracted for a codeboard:mirrors mark, inferred for
	// history; Confidence is the share of the less often changed file's
	// commits that touched both, in steps of 10.
	Provenance string `json:"provenance"`
	Confidence int    `json:"confidence"`
}

// changePartners lists the partners of files, leaving out those in
// skip (the change's own files), strongest first per file.
func changePartners(ctx context.Context, q *db.Queries, graph uuid.UUID, files []string, skip map[string]bool) ([]ChangePartner, error) {
	if len(files) == 0 {
		return []ChangePartner{}, nil
	}
	rows, err := q.CodeChangePartners(ctx, db.CodeChangePartnersParams{GraphID: graph, Paths: files})
	if err != nil {
		return nil, err
	}
	out := []ChangePartner{}
	for _, r := range rows {
		if skip[r.Partner] || r.Partner == r.Path {
			continue
		}
		p := ChangePartner{File: r.Path, Partner: r.Partner, Provenance: r.Provenance, Confidence: int(r.Confidence)}
		// A mark and a history pair for the same files: keep the mark.
		if i := slices.IndexFunc(out, func(o ChangePartner) bool { return o.File == p.File && o.Partner == p.Partner }); i >= 0 {
			if p.Provenance == "extracted" {
				out[i] = p
			}
			continue
		}
		if len(out) == maxPartners {
			break
		}
		out = append(out, p)
	}
	return out, nil
}
