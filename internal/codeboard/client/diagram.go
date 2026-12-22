package client

import (
	"context"
	"fmt"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// DiagramOptions say which change to draw at module level.
type DiagramOptions struct {
	// Base is the revision the change merges into (required).
	Base string
	// Rev, when set, draws that commit instead of the working tree.
	Rev string
	// Modules bounds the modules drawn (codegraph.DefaultDiagramModules
	// when zero).
	Modules int
	// Extractors replace languages.All (tests).
	Extractors []extract.Extractor
}

// ModuleDiff extracts the tree (or Rev) and Base locally and computes the
// module diff between them, as graph_diff with diagram does on the server
// for two synced branches (docs/roadmap/archify-gaps.md, section 5). The
// rules are the tree's. The result's graphs carry only Repo, Ref and
// HeadCommit.
func (r *Repo) ModuleDiff(ctx context.Context, o DiagramOptions) (codegraph.ModuleDiff, []string, error) {
	var d codegraph.ModuleDiff
	if o.Base == "" {
		return d, nil, fmt.Errorf("a base revision is required")
	}
	bc, err := r.ResolveCommit(o.Base)
	if err != nil {
		return d, nil, fmt.Errorf("base: %w", err)
	}
	bfs, err := r.TreeFS(bc)
	if err != nil {
		return d, nil, err
	}
	base, _, err := r.extractFor(ctx, extract.Options{Root: r.Root, FS: bfs}, o.Extractors)
	if err != nil {
		return d, nil, fmt.Errorf("base: %w", err)
	}
	head := codegraph.Graph{Ref: "working tree"}
	var opts extract.Options
	if o.Rev != "" {
		c, err := r.ResolveCommit(o.Rev)
		if err != nil {
			return d, nil, err
		}
		fsys, err := r.TreeFS(c)
		if err != nil {
			return d, nil, err
		}
		head.Ref, head.HeadCommit, opts = o.Rev, c, extract.Options{Root: r.Root, FS: fsys}
	} else {
		ignored, err := r.Ignored(r.Root)
		if err != nil {
			return d, nil, err
		}
		opts = extract.Options{Root: r.Root, Include: func(rel string) bool { return !ignored(rel) }}
	}
	files, warnings, err := r.extractFor(ctx, opts, o.Extractors)
	if err != nil {
		return d, nil, err
	}
	d = codegraph.DiffModuleGraphs(codegraph.ModuleGraphFromFiles(base), codegraph.ModuleGraphFromFiles(files),
		codegraph.FileDiffs(base, files), codegraph.RulesFromFiles(files), o.Modules)
	d.Base = codegraph.Graph{Ref: o.Base, HeadCommit: bc}
	d.Head = head
	return d, warnings, nil
}
