package codegraph

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Documents linked to code (docs/decisions/doc-history-links.md). Clients
// put a DocLinkKind node in the synthetic file HistoryPath for a document
// its history shows describing a file, with a DocumentsKind edge to the
// file and a DocumentedInKind edge to the document. Neither is in
// DependencyKinds. A document whose text references a node of the file
// (a references edge from a document's node) describes it too.
const (
	DocLinkKind      = "doc_link"
	DocumentsKind    = "documents"
	DocumentedInKind = "documented_in"
	maxDocLinks      = 100
)

// DocLink is a document that describes File.
type DocLink struct {
	File     string `json:"file"`
	Document string `json:"document"`
	// Rule is created (written in the change that added the file),
	// edited (kept up to date with it), or named (the document's text
	// references the file).
	Rule       string `json:"rule"`
	Provenance string `json:"provenance"`
	Confidence int    `json:"confidence"`
}

// docLinks lists the documents describing files and, with both, for
// files that are documents, the files they describe, leaving out the
// other side when it is in skip (the change's own files). A named link
// wins over a history link for the same pair; otherwise the stronger one
// is kept. Strongest first per file.
func docLinks(ctx context.Context, q *db.Queries, graph uuid.UUID, files []string, skip map[string]bool, both bool) ([]DocLink, error) {
	if len(files) == 0 {
		return []DocLink{}, nil
	}
	rows, err := q.CodeDocLinks(ctx, db.CodeDocLinksParams{GraphID: graph, Paths: files})
	if err != nil {
		return nil, err
	}
	out := []DocLink{}
	for _, r := range rows {
		if r.File == r.Document {
			continue
		}
		l := DocLink{File: r.File, Document: r.Document, Rule: r.Rule, Provenance: r.Provenance, Confidence: int(r.Confidence)}
		if r.Asked == "document" {
			// A document asked about: the file is the other side.
			if !both || skip[r.File] {
				continue
			}
		} else if skip[r.Document] {
			continue
		}
		if i := slices.IndexFunc(out, func(o DocLink) bool { return o.File == l.File && o.Document == l.Document }); i >= 0 {
			if l.Rule == "named" && out[i].Rule != "named" || l.Rule == out[i].Rule && l.Confidence > out[i].Confidence {
				out[i] = l
			}
			continue
		}
		if len(out) == maxDocLinks {
			break
		}
		out = append(out, l)
	}
	return out, nil
}

// countDocuments counts the distinct documents in links.
func countDocuments(links []DocLink) int {
	seen := map[string]bool{}
	for _, l := range links {
		seen[l.Document] = true
	}
	return len(seen)
}
