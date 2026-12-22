// Package rules records the repository's architecture rules
// (codegraph.RulesPath) in its graph: the file, and one rule node per
// rule line holding the line as written. The server and the client parse
// and check them (codegraph.CheckRules), so a rule is versioned with the
// commit it governs. See docs/decisions/code-graph-rules.md.
package rules

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// maxRulesFile bounds the file read; rules are few.
const maxRulesFile = 256 << 10

// Extractor reads codegraph.RulesPath. Hidden directories are not walked,
// so it opens the one path.
type Extractor struct{}

func (Extractor) Name() string { return "rules" }

func (Extractor) Extract(_ context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	rel := codegraph.RulesPath
	if opts.Include != nil && !opts.Include(rel) {
		return nil, nil, nil
	}
	fsys := extract.FSOf(opts)
	st, err := fs.Stat(fsys, rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil, nil
	case err != nil:
		return nil, []string{fmt.Sprintf("%s: %v", rel, err)}, nil
	case !st.Mode().IsRegular():
		return nil, []string{rel + ": not a regular file"}, nil
	case st.Size() > maxRulesFile:
		return nil, []string{fmt.Sprintf("%s: larger than %d bytes; left out", rel, maxRulesFile)}, nil
	}
	b, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s: %v", rel, err)}, nil
	}
	if !utf8.Valid(b) {
		return nil, []string{rel + ": not UTF-8; left out"}, nil
	}
	return []codegraph.File{File(string(b))}, nil, nil
}

// File is the graph file for a rules file's text.
func File(text string) codegraph.File {
	rel := codegraph.RulesPath
	lines := strings.Split(text, "\n")
	f := codegraph.File{Path: rel, Language: codegraph.RulesLanguage,
		Nodes: []codegraph.Node{{Key: rel, Kind: "file", Name: "rules", StartLine: 1, EndLine: len(lines)}}}
	for i, line := range lines {
		r, ok := codegraph.ParseRule(i+1, line)
		if !ok {
			continue
		}
		key := fmt.Sprintf("%s::L%d", rel, r.Line)
		f.Nodes = append(f.Nodes, codegraph.Node{Key: key, Kind: codegraph.RuleKind, Name: truncate(r.Text, 1024),
			StartLine: r.Line, EndLine: r.Line, Signature: strings.TrimRight(line, "\r"), Summary: r.Reason})
		f.Edges = append(f.Edges, codegraph.Edge{Src: rel, Dst: key, Kind: "contains", Provenance: codegraph.ProvenanceExtracted,
			Confidence: 100, Line: r.Line})
	}
	// Keys sort as text (L10 before L2), as every file's nodes do.
	slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(f.Edges, func(a, b codegraph.Edge) int { return strings.Compare(a.Dst, b.Dst) })
	return f
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
