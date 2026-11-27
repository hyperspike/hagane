// Package extract builds a repository's code graph on the client: files,
// declarations and the edges between them, in the form the server ingests
// (codegraph.File). Extraction is local, deterministic and needs no network:
// the same tree produces byte-identical output on every machine, so clients
// can diff extractions to send only changed files.
//
// Languages plug in as Extractors. Go uses the standard library's parser and
// type checker (internal/extract/golang); other code languages use
// tree-sitter (internal/extract/treesitter). Documents such as Markdown are
// Linkers: their references to other languages' nodes are resolved after
// every extractor has run (Link). See docs/decisions/code-extraction.md and
// docs/decisions/extraction-coverage.md.
package extract

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
)

// Version identifies the extractor in ingests. Bump it whenever output for
// unchanged source changes, so clients send a full extraction.
const Version = "codeboard/12"

// Options configures an extraction.
type Options struct {
	// Root is the repository's working tree. It is read through FS when FS
	// is set, and otherwise from disk.
	Root string
	// FS, when set, is the corpus (for example a git commit's tree), with
	// slash-separated paths relative to the repository root.
	FS fs.FS
	// Include, when set, decides whether a repository-relative file path is
	// part of the corpus (for example, tracked by git and not ignored).
	// Directories are always pruned by SkipDir.
	Include func(rel string) bool
}

// Result is a whole-repository extraction.
type Result struct {
	// Files are sorted by path; nodes and edges within each are sorted.
	Files []codegraph.File
	// Warnings describe what could not be extracted (unparsable files,
	// conflicting packages). They never stop the extraction.
	Warnings []string
}

// Extractor handles one language over the whole corpus, because resolving
// references needs every file at once.
type Extractor interface {
	Name() string
	Extract(ctx context.Context, opts Options) ([]codegraph.File, []string, error)
}

// Extract runs every extractor, merges their files, then resolves the refs
// Linkers returned against all of them.
//
// Keys must be unique across the graph, and extractors key independently
// (a Terraform directory's `dir::module`, a Go declaration `module` in the
// same directory), so a key an earlier extractor already produced is
// dropped from the later one's output, with the edges into and out of it
// and its refs, and a
// warning, rather than letting the server reject the whole ingest.
func Extract(ctx context.Context, opts Options, extractors ...Extractor) (*Result, error) {
	res := &Result{}
	seen := map[string]string{}
	keys := map[string]string{}
	var refs []Ref
	for _, x := range extractors {
		var (
			files    []codegraph.File
			warnings []string
			err      error
			xrefs    []Ref
		)
		if lx, ok := x.(Linker); ok {
			files, xrefs, warnings, err = lx.ExtractRefs(ctx, opts)
		} else {
			files, warnings, err = x.Extract(ctx, opts)
		}
		if err != nil {
			return nil, fmt.Errorf("%s extractor: %w", x.Name(), err)
		}
		dropped := map[string]bool{}
		for _, f := range files {
			if prev, dup := seen[f.Path]; dup {
				return nil, fmt.Errorf("%s and %s extractors both produced %s", prev, x.Name(), f.Path)
			}
			seen[f.Path] = x.Name()
			f.Nodes = slices.DeleteFunc(f.Nodes, func(n codegraph.Node) bool {
				if prev, dup := keys[n.Key]; dup && prev != x.Name() {
					warnings = append(warnings, fmt.Sprintf("%s: key %s is also the %s extractor's; dropped", f.Path, n.Key, prev))
					dropped[n.Key] = true
					return true
				}
				keys[n.Key] = x.Name()
				return false
			})
			res.Files = append(res.Files, f)
		}
		if len(dropped) > 0 {
			for i := len(res.Files) - len(files); i < len(res.Files); i++ {
				res.Files[i].Edges = slices.DeleteFunc(res.Files[i].Edges, func(e codegraph.Edge) bool { return dropped[e.Src] || dropped[e.Dst] })
			}
			xrefs = slices.DeleteFunc(xrefs, func(r Ref) bool { return dropped[r.Src] })
		}
		refs = append(refs, xrefs...)
		for _, w := range warnings {
			res.Warnings = append(res.Warnings, x.Name()+": "+w)
		}
	}
	slices.SortFunc(res.Files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	res.Files = Link(opts, res.Files, refs)
	return res, nil
}

// SkipDir reports whether a directory (repository-relative, slash-separated)
// is never part of the corpus: hidden and underscore directories, vendored
// code, test fixtures and dependency trees. The repository's own .github
// directory (workflows, actions, templates) is part of it.
func SkipDir(rel string) bool {
	base := path.Base(rel)
	if rel == "." || rel == ".github" {
		return false
	}
	if strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
		return true
	}
	switch base {
	case "vendor", "testdata", "node_modules", "third_party":
		return true
	}
	return false
}

// FSOf is the file system an extraction reads.
func FSOf(opts Options) fs.FS {
	if opts.FS != nil {
		return opts.FS
	}
	return os.DirFS(opts.Root)
}

// WalkFiles calls fn for every corpus file under root whose name passes
// match, in lexical order, as a clean slash-separated relative path.
func WalkFiles(fsys fs.FS, opts Options, match func(name string) bool, fn func(rel string) error) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if SkipDir(p) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !match(d.Name()) {
			return nil
		}
		if opts.Include != nil && !opts.Include(p) {
			return nil
		}
		return fn(p)
	})
}
