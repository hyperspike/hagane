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
	// RepoID is the Hagane repo, and OrgID its org; its graph is created on
	// first use. Requires write on the repo.
	RepoID uuid.UUID `json:"repo_id"`
	OrgID  uuid.UUID `json:"org_id"`
	// Repo is the repo's name, for display (a dependency's, in the
	// reference tier, which keys the repo by it).
	Repo string `json:"repo"`
	// Ref is the branch (without refs/heads/), or "HEAD" when detached.
	Ref string `json:"ref"`
	// Commit is the commit the extraction reflects.
	Commit string `json:"commit"`
	// BaseCommit is the graph head the client computed its changes against.
	// It must equal the current head (empty for a new graph); otherwise the
	// ingest fails with *ConflictError and the client re-extracts.
	BaseCommit string `json:"base_commit,omitempty"`
	// Full replaces the whole graph with Files. A graph's first ingest must
	// be full. Removed must be empty.
	Full bool `json:"full,omitempty"`
	// Extractor names the extractor and its version, e.g. "codeboard/1".
	Extractor string `json:"extractor"`
	// Files are the changed (or, when Full, all) files with their complete
	// current nodes and outgoing edges.
	Files []File `json:"files,omitempty"`
	// Removed are paths deleted since BaseCommit.
	Removed []string `json:"removed,omitempty"`
}

// Resolution attributes (docs/roadmap/archify-gaps.md, section 6): what an
// extractor could not resolve, so that "no callers" can say when callers
// may exist that the graph does not show.
const (
	// AttrUnlinkedCalls, on a declaration, counts calls naming it that the
	// extractor left without an edge because too many declarations share
	// the name: they may call it.
	AttrUnlinkedCalls = "unlinked_calls"
	// AttrUnresolvedCalls, on a file node, counts the calls in the file
	// whose target the extractor could not determine: dropped as too
	// ambiguous, or (Go) made through a function value.
	AttrUnresolvedCalls = "unresolved_calls"
	// AttrUnresolvedImports, on a file node, counts the import statements
	// in the file that name a path in the repository (a relative import)
	// that matches no file: broken, generated at build time, or outside
	// what was extracted. Imports of dependencies are not counted, since a
	// front end cannot tell a missing dependency from one it does not see.
	AttrUnresolvedImports = "unresolved_imports"
)

// Complexity attributes (docs/decisions/code-complexity.md), on functions
// and methods whose code is not straight-line: absent means complexity 1
// and nesting 0.
const (
	// AttrComplexity is the cyclomatic complexity.
	AttrComplexity = "complexity"
	// AttrNesting is the deepest nesting of control structures.
	AttrNesting = "nesting"
)

// AttrStdImports, on a file node, lists the file's imports of its
// language's standard library as "path:line" strings ("os/exec:12"). They
// are not edges: they would more than double the import edges and make
// strings or context the graph's largest hubs, for the sake of rules alone
// (docs/decisions/code-graph-rules.md, "Standard library imports").
const AttrStdImports = "std_imports"

// File is everything the extractor produced for one file.
type File struct {
	// Path is repository-relative, slash-separated and clean.
	Path     string `json:"path"`
	Language string `json:"language,omitempty"`
	// Nodes defined in this file, normally including the file node itself.
	Nodes []Node `json:"nodes,omitempty"`
	// Edges whose source is one of this file's nodes. The target may be in
	// any file of the graph.
	Edges []Edge `json:"edges,omitempty"`
	// ExternalRefs are uses, by this file's nodes, of symbols in
	// dependencies outside the corpus (docs/decisions/reference-graphs.md).
	ExternalRefs []ExternalRef `json:"external_refs,omitempty"`
}

// Node is a file, symbol, rationale comment or document reference.
type Node struct {
	// Key is the extractor's stable identity, unique within the graph.
	Key           string         `json:"key"`
	Kind          string         `json:"kind"`
	Name          string         `json:"name"`
	QualifiedName string         `json:"qualified_name,omitempty"`
	StartLine     int            `json:"start_line,omitempty"`
	EndLine       int            `json:"end_line,omitempty"`
	Signature     string         `json:"signature,omitempty"`
	Summary       string         `json:"summary,omitempty"`
	Attrs         map[string]any `json:"attrs,omitempty"`
}

// Edge is a directed relation between two nodes, by key.
type Edge struct {
	Src        string `json:"src"`
	Dst        string `json:"dst"`
	Kind       string `json:"kind"`
	Provenance string `json:"provenance"`
	// Confidence is 0-100.
	Confidence int `json:"confidence"`
	Line       int `json:"line,omitempty"`
}

// ExternalRef is a use of a symbol in a dependency outside the corpus:
// edges never cross graphs, so it names its target in the dependency
// version's own graph by key, resolved once that graph exists.
type ExternalRef struct {
	// Src is the using node, one of the file's.
	Src string `json:"src"`
	// Kind is "calls" or "references", as an edge's would be.
	Kind string `json:"kind"`
	// Ecosystem and Package name the dependency as its dependency node
	// does: "go" and the module path, "cargo" and the crate.
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	// Version is the version the using file's manifest requires, or empty
	// when no manifest says.
	Version string `json:"version,omitempty"`
	// Target is the symbol's key in the dependency version's graph:
	// "pkg/builder::Builder.Complete", ".::Command.RunE" for a module's
	// root package.
	Target string `json:"target"`
	// Bound, with Kind "binds", is the key of this graph's function handed
	// to the dependency at Target: a callback field (".::Command.RunE") or
	// argument (".::NewUnaryHandler#1", the second, from 0).
	Bound string `json:"bound,omitempty"`
	Line  int    `json:"line,omitempty"`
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
	// ExternalRefsWritten counts the external references stored.
	ExternalRefsWritten int64 `json:"external_refs_written,omitempty"`
	// RulesIntroduced are the architecture rule violations this ingest
	// introduced: the graph's rules (as they are after it) fail in ways
	// they did not on the previous ingest (code-graph-rules.md, "A signal
	// on introduction"). A graph's first ingest introduces none.
	RulesIntroduced []DiffViolation `json:"rules_introduced,omitempty"`
}

// ConflictError means the graph's head moved since the client's base.
type ConflictError struct {
	Repo, Ref    string
	ExpectedBase string
	CurrentHead  string
	// CurrentExtractor is the extractor that built the graph at
	// CurrentHead. When the head matched, the graph was built by a
	// different extractor, whose output cannot be patched incrementally;
	// the client sends a full ingest.
	CurrentExtractor string
}

func (e *ConflictError) Error() string {
	if e.CurrentExtractor != "" && e.CurrentHead == e.ExpectedBase {
		return fmt.Sprintf("conflict: graph %s@%s was built by extractor %s; send a full ingest", e.Repo, e.Ref, e.CurrentExtractor)
	}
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
