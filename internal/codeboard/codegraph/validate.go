package codegraph

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
)

// These mirror the CHECK constraints in migrations/00010_code_graph.sql, so
// callers get a validation error naming the field instead of a database error.
var (
	repoNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	identRe     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	languageRe  = regexp.MustCompile(`^[a-z][a-z0-9_+#-]{0,31}$`)
	commitRe    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	extractorRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+-]{0,99}$`)
)

const (
	maxRefLen       = 255
	maxKeyLen       = 2048
	maxNameLen      = 1024
	maxQualifiedLen = 2048
	maxPathLen      = 4096
	maxSignatureLen = 4096
	maxSummaryLen   = 16384
	maxAttrsLen     = 16384
)

func invalidf(format string, args ...any) error {
	return &access.ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// validated is an IngestInput whose fields have been checked and whose
// attributes are encoded.
type validated struct {
	IngestInput
	attrs map[string]string // node key -> JSON attrs
	nodes int
	edges int
	// externals counts external references, which share the edge limits.
	externals int
	redacted  int
}

// Validate checks an ingest as the server does, without a database: limits,
// keys, kinds, provenance and confidence. Extractors' tests use it.
func Validate(in IngestInput) error {
	_, err := validate(in)
	return err
}

func validate(in IngestInput) (*validated, error) { return validateRepo(in, repoNameRe.MatchString) }

// DependencyRepoName reports whether s names a dependency version's graph
// in the reference tier: "<ecosystem>:<name>" (go:github.com/spf13/cobra),
// as code_repos' CHECK allows (migration 00030).
func DependencyRepoName(s string) bool { return len(s) <= 530 && dependencyRepoRe.MatchString(s) }

var dependencyRepoRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}:[!-~]+$`)

// validateRepo is validate with repoOK deciding the repository name.
func validateRepo(in IngestInput, repoOK func(string) bool) (*validated, error) {
	v := &validated{IngestInput: in, attrs: map[string]string{}}
	// Validation truncates and redacts node text; work on copies so the
	// caller's input is never modified.
	v.Files = slices.Clone(in.Files)
	for i := range v.Files {
		v.Files[i].Nodes = slices.Clone(v.Files[i].Nodes)
	}
	if !repoOK(in.Repo) {
		return nil, invalidf("repo must be 1-100 letters, digits, '.', '_' or '-'")
	}
	if err := validRef(in.Ref); err != nil {
		return nil, err
	}
	if !commitRe.MatchString(in.Commit) {
		return nil, invalidf("commit must be a full lowercase hex commit id")
	}
	if in.BaseCommit != "" && !commitRe.MatchString(in.BaseCommit) {
		return nil, invalidf("base_commit must be a full lowercase hex commit id")
	}
	if !extractorRe.MatchString(in.Extractor) {
		return nil, invalidf("extractor must name the extractor and version, e.g. codeboard/1")
	}
	if in.Full && len(in.Removed) > 0 {
		return nil, invalidf("a full ingest replaces every file; removed must be empty")
	}
	if len(in.Files)+len(in.Removed) > MaxFiles {
		return nil, invalidf("at most %d files per ingest", MaxFiles)
	}

	paths := map[string]bool{}
	keys := map[string]string{} // key -> defining path
	for _, p := range in.Removed {
		if err := validPath("removed", p); err != nil {
			return nil, err
		}
		if paths[p] {
			return nil, invalidf("path %q is listed more than once", p)
		}
		paths[p] = true
	}
	for i := range v.Files {
		f := &v.Files[i]
		if err := validPath("file path", f.Path); err != nil {
			return nil, err
		}
		if paths[f.Path] {
			return nil, invalidf("path %q is listed more than once", f.Path)
		}
		paths[f.Path] = true
		if f.Language != "" && !languageRe.MatchString(f.Language) {
			return nil, invalidf("file %q: invalid language %q", f.Path, f.Language)
		}
		if len(f.Nodes) > MaxNodesPerFile || len(f.Edges)+len(f.ExternalRefs) > MaxEdgesPerFile {
			return nil, invalidf("file %q: at most %d nodes and %d edges and external references per file", f.Path, MaxNodesPerFile, MaxEdgesPerFile)
		}
		v.nodes += len(f.Nodes)
		v.edges += len(f.Edges)
		v.externals += len(f.ExternalRefs)
		if v.nodes > MaxNodes || v.edges+v.externals > MaxEdges {
			return nil, invalidf("at most %d nodes and %d edges per ingest", MaxNodes, MaxEdges)
		}
		own := map[string]bool{}
		for j := range f.Nodes {
			n := &f.Nodes[j]
			if err := v.validNode(f.Path, n); err != nil {
				return nil, err
			}
			if prev, dup := keys[n.Key]; dup {
				return nil, invalidf("node key %q is defined in both %q and %q", n.Key, prev, f.Path)
			}
			keys[n.Key] = f.Path
			own[n.Key] = true
		}
		for j := range f.Edges {
			if err := validEdge(f.Path, &f.Edges[j], own); err != nil {
				return nil, err
			}
		}
		for j := range f.ExternalRefs {
			if err := validExternal(f.Path, &f.ExternalRefs[j], own); err != nil {
				return nil, err
			}
		}
		v.inheritMarks(f)
	}
	return v, nil
}

// inheritMarks copies a test or generated file's mark to the declarations
// in it. Extractors mark the file node; hubs, surprising connections and
// cycles leave out test and generated code by each node's own attrs.
// Packages and namespaces span files, so they are left alone.
func (v *validated) inheritMarks(f *File) {
	var marks map[string]any
	for _, n := range f.Nodes {
		if n.Kind == "file" && n.Key == f.Path {
			for _, m := range []string{"test", "generated"} {
				if t, _ := n.Attrs[m].(bool); t {
					if marks == nil {
						marks = map[string]any{}
					}
					marks[m] = true
				}
			}
		}
	}
	if marks == nil {
		return
	}
	for _, n := range f.Nodes {
		switch n.Kind {
		case "file", "package", "namespace", "module":
			continue
		}
		a := map[string]any{}
		if json.Unmarshal([]byte(v.attrs[n.Key]), &a) != nil {
			continue
		}
		changed := false
		for m := range marks {
			if _, ok := a[m]; !ok {
				a[m], changed = true, true
			}
		}
		if b, err := json.Marshal(a); changed && err == nil && len(b) <= maxAttrsLen {
			v.attrs[n.Key] = string(b)
		}
	}
}

func validRef(ref string) error {
	if ref == "" || len(ref) > maxRefLen || !utf8.ValidString(ref) || hasControl(ref) {
		return invalidf("ref must be 1-%d printable characters", maxRefLen)
	}
	if strings.HasPrefix(ref, "refs/") {
		return invalidf("ref must be a branch name without refs/heads/")
	}
	return nil
}

// validPath accepts clean, relative, slash-separated paths inside the
// repository.
func validPath(field, p string) error {
	if p == "" || len(p) > maxPathLen || !utf8.ValidString(p) || hasControl(p) {
		return invalidf("%s must be 1-%d printable characters", field, maxPathLen)
	}
	if strings.Contains(p, `\`) || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." ||
		p == ".." || strings.HasPrefix(p, "../") {
		return invalidf("%s %q must be a clean repository-relative path", field, p)
	}
	return nil
}

func (v *validated) validNode(file string, n *Node) error {
	if n.Key == "" || len(n.Key) > maxKeyLen || !utf8.ValidString(n.Key) || hasControl(n.Key) {
		return invalidf("file %q: node key must be 1-%d printable characters", file, maxKeyLen)
	}
	if !identRe.MatchString(n.Kind) {
		return invalidf("file %q: node %q has invalid kind %q", file, n.Key, n.Kind)
	}
	if n.Name == "" || len(n.Name) > maxNameLen || !utf8.ValidString(n.Name) {
		return invalidf("file %q: node %q needs a name of 1-%d characters", file, n.Key, maxNameLen)
	}
	if len(n.QualifiedName) > maxQualifiedLen || !utf8.ValidString(n.QualifiedName) {
		return invalidf("file %q: node %q qualified name is too long", file, n.Key)
	}
	if n.StartLine < 0 || n.EndLine < 0 || (n.EndLine > 0 && (n.StartLine == 0 || n.EndLine < n.StartLine)) {
		return invalidf("file %q: node %q has invalid line range %d-%d", file, n.Key, n.StartLine, n.EndLine)
	}
	if !utf8.ValidString(n.Signature) || !utf8.ValidString(n.Summary) {
		return invalidf("file %q: node %q text must be UTF-8", file, n.Key)
	}
	// Over-long free text is truncated rather than rejected: it is
	// descriptive, and one long docstring should not fail a whole ingest.
	n.Signature = truncate(n.Signature, maxSignatureLen)
	n.Summary = truncate(n.Summary, maxSummaryLen)

	attrs := "{}"
	if len(n.Attrs) > 0 {
		b, err := json.Marshal(n.Attrs)
		if err != nil {
			return invalidf("file %q: node %q attrs are not JSON-encodable", file, n.Key)
		}
		if len(b) > maxAttrsLen {
			return invalidf("file %q: node %q attrs exceed %d bytes", file, n.Key, maxAttrsLen)
		}
		attrs = string(b)
	}

	// Code comments and signatures sometimes carry credentials. The graph
	// is shared with every reader of the scope, so drop such fields instead
	// of storing them, and keep the rest of the node.
	for _, f := range secrets.Scan(map[string]string{"signature": n.Signature, "summary": n.Summary, "attrs": attrs}) {
		switch f.Field {
		case "signature":
			if n.Signature != "" {
				n.Signature = ""
				v.redacted++
			}
		case "summary":
			if n.Summary != "" {
				n.Summary = ""
				v.redacted++
			}
		case "attrs":
			if attrs != "{}" {
				attrs = "{}"
				v.redacted++
			}
		}
	}
	v.attrs[n.Key] = attrs
	return nil
}

func validEdge(file string, e *Edge, own map[string]bool) error {
	if !own[e.Src] {
		return invalidf("file %q: edge source %q is not a node of this file", file, e.Src)
	}
	if e.Dst == "" || len(e.Dst) > maxKeyLen {
		return invalidf("file %q: edge from %q has an invalid target key", file, e.Src)
	}
	if !identRe.MatchString(e.Kind) {
		return invalidf("file %q: edge %q -> %q has invalid kind %q", file, e.Src, e.Dst, e.Kind)
	}
	if e.Kind == SimilarKind {
		return invalidf("file %q: %s edges are computed by the server, not extracted", file, SimilarKind)
	}
	switch e.Provenance {
	case ProvenanceExtracted, ProvenanceInferred, ProvenanceAmbiguous:
	default:
		return invalidf("file %q: edge %q -> %q provenance must be extracted, inferred or ambiguous", file, e.Src, e.Dst)
	}
	if e.Confidence < 0 || e.Confidence > 100 {
		return invalidf("file %q: edge %q -> %q confidence must be 0-100", file, e.Src, e.Dst)
	}
	if e.Line < 0 {
		return invalidf("file %q: edge %q -> %q has a negative line", file, e.Src, e.Dst)
	}
	return nil
}

// These mirror code_external_refs' CHECK constraints (migration 00028).
var ecosystemRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

const (
	maxPackageLen = 512
	maxVersionLen = 128
)

func validExternal(file string, x *ExternalRef, own map[string]bool) error {
	if !own[x.Src] {
		return invalidf("file %q: external reference source %q is not a node of this file", file, x.Src)
	}
	if !identRe.MatchString(x.Kind) {
		return invalidf("file %q: external reference from %q has invalid kind %q", file, x.Src, x.Kind)
	}
	if !ecosystemRe.MatchString(x.Ecosystem) {
		return invalidf("file %q: external reference from %q has invalid ecosystem %q", file, x.Src, x.Ecosystem)
	}
	if x.Package == "" || len(x.Package) > maxPackageLen || hasSpaceOrControl(x.Package) || !utf8.ValidString(x.Package) {
		return invalidf("file %q: external reference from %q has an invalid package", file, x.Src)
	}
	if len(x.Version) > maxVersionLen || hasSpaceOrControl(x.Version) || !utf8.ValidString(x.Version) {
		return invalidf("file %q: external reference from %q has an invalid version", file, x.Src)
	}
	if x.Target == "" || len(x.Target) > maxKeyLen || hasControl(x.Target) || !utf8.ValidString(x.Target) {
		return invalidf("file %q: external reference from %q has an invalid target key", file, x.Src)
	}
	if x.Line < 0 {
		return invalidf("file %q: external reference from %q has a negative line", file, x.Src)
	}
	if len(x.Bound) > maxKeyLen || hasControl(x.Bound) || !utf8.ValidString(x.Bound) {
		return invalidf("file %q: external reference from %q has an invalid bound key", file, x.Src)
	}
	return nil
}

func hasSpaceOrControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r <= 0x20 || r == 0x7f })
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
