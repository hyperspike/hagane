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
const Version = "codeboard/6"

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
func Extract(ctx context.Context, opts Options, extractors ...Extractor) (*Result, error) {
	res := &Result{}
	seen := map[string]string{}
	var refs []Ref
	for _, x := range extractors {
		var (
			files    []codegraph.File
			warnings []string
			err      error
		)
		if lx, ok := x.(Linker); ok {
			var r []Ref
			files, r, warnings, err = lx.ExtractRefs(ctx, opts)
			refs = append(refs, r...)
		} else {
			files, warnings, err = x.Extract(ctx, opts)
		}
		if err != nil {
			return nil, fmt.Errorf("%s extractor: %w", x.Name(), err)
		}
		for _, f := range files {
			if prev, dup := seen[f.Path]; dup {
				return nil, fmt.Errorf("%s and %s extractors both produced %s", prev, x.Name(), f.Path)
			}
			seen[f.Path] = x.Name()
			res.Files = append(res.Files, f)
		}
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
