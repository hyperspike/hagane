// Package codegraph stores repository code graphs (files, symbols and the
// edges between them) and keeps them current as clients report commits.
// Graphs live in RLS-protected tables that pgGraph traverses; see
// docs/decisions/code-graph-schema.md.
package codegraph

import (
	"fmt"

	"github.com/google/uuid"
)

// Limits on one ingest. A repository larger than this must be split by the
// client; the transport also bounds the request size.
const (
	MaxFiles        = 20000
	MaxNodes        = 250000
	MaxEdges        = 1000000
	MaxNodesPerFile = 20000
	MaxEdgesPerFile = 100000

	// Rows per statement when writing nodes and edges.
	batchSize = 5000
)

// Provenance values, matching graphify's EXTRACTED / INFERRED / AMBIGUOUS.
const (
	ProvenanceExtracted = "extracted"
	ProvenanceInferred  = "inferred"
	ProvenanceAmbiguous = "ambiguous"
)

// IngestInput reports one commit's extraction for a repository branch.
type IngestInput struct {
	// Scope that owns the repository (path or id). Requires writer.
	Scope string
	// Repo is the repository's name within the scope; created on first use.
	Repo string
	// Ref is the branch (without refs/heads/), or "HEAD" when detached.
	Ref string
	// Commit is the commit the extraction reflects.
	Commit string
	// BaseCommit is the graph head the client computed its changes against.
	// It must equal the current head (empty for a new graph); otherwise the
	// ingest fails with *ConflictError and the client re-extracts.
	BaseCommit string
	// Full replaces the whole graph with Files. A graph's first ingest must
	// be full. Removed must be empty.
	Full bool
	// Extractor names the extractor and its version, e.g. "codeboard/1".
	Extractor string
	// Files are the changed (or, when Full, all) files with their complete
	// current nodes and outgoing edges.
	Files []File
	// Removed are paths deleted since BaseCommit.
	Removed []string
}

// File is everything the extractor produced for one file.
type File struct {
	// Path is repository-relative, slash-separated and clean.
	Path     string
	Language string
	// Nodes defined in this file, normally including the file node itself.
	Nodes []Node
	// Edges whose source is one of this file's nodes. The target may be in
	// any file of the graph.
	Edges []Edge
}

// Node is a file, symbol, rationale comment or document reference.
type Node struct {
	// Key is the extractor's stable identity, unique within the graph.
	Key           string
	Kind          string
	Name          string
	QualifiedName string
	StartLine     int
	EndLine       int
	Signature     string
	Summary       string
	Attrs         map[string]any
}

// Edge is a directed relation between two nodes, by key.
type Edge struct {
	Src        string
	Dst        string
	Kind       string
	Provenance string
	// Confidence is 0-100.
	Confidence int
	Line       int
}

// IngestResult reports what an ingest changed.
type IngestResult struct {
	GraphID      uuid.UUID `json:"graph_id"`
	Repo         string    `json:"repo"`
	Ref          string    `json:"ref"`
	Commit       string    `json:"commit"`
	StateVersion int64     `json:"state_version"`
	FilesChanged int       `json:"files_changed"`
	FilesRemoved int       `json:"files_removed"`
	NodesWritten int       `json:"nodes_written"`
	NodesDeleted int64     `json:"nodes_deleted"`
	EdgesWritten int64     `json:"edges_written"`
	// EdgesUnresolved counts edges whose target key is neither in this
	// ingest nor already in the graph; they are dropped.
	EdgesUnresolved int `json:"edges_unresolved"`
	// FieldsRedacted counts node signatures, summaries and attributes
	// dropped because they looked like they contained a credential.
	FieldsRedacted int `json:"fields_redacted"`
}

// ConflictError means the graph's head moved since the client's base.
type ConflictError struct {
	Repo, Ref    string
	ExpectedBase string
	CurrentHead  string
}

func (e *ConflictError) Error() string {
	cur := e.CurrentHead
	if cur == "" {
		cur = "(no commits)"
	}
	exp := e.ExpectedBase
	if exp == "" {
		exp = "(no commits)"
	}
	return fmt.Sprintf("conflict: graph %s@%s is at %s, ingest was based on %s; re-extract against the current head",
		e.Repo, e.Ref, cur, exp)
}
