// Package dotenv extracts environment files (.env, .env.example,
// .env.production, app.env) into the code graph: each variable a file
// assigns is a `configures` edge to that variable, like a Compose
// `environment` entry. Only names leave the client, never values. Compose
// reads a project's .env for interpolation, and `env_file` entries name
// such files. See docs/decisions/extraction-coverage.md.
package dotenv

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the environment file extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "dotenv" }

// IsEnvFile reports .env, .env.<anything> and <name>.env.
func IsEnvFile(name string) bool {
	return name == ".env" || strings.HasPrefix(name, ".env.") || strings.HasSuffix(name, ".env") && len(name) > len(".env")
}

const maxFile = 1 << 20

// assign is NAME=..., optionally after `export`.
var assign = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=`)

// Extract implements extract.Extractor.
func (Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, IsEnvFile, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, err
	}
	var (
		files    []codegraph.File
		warnings []string
	)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			warnings = append(warnings, p+": "+err.Error())
			continue
		}
		if len(src) > maxFile {
			warnings = append(warnings, p+": skipped: too large")
			continue
		}
		files = append(files, parse(p, string(src)))
	}
	return files, warnings, nil
}

func parse(rel, src string) codegraph.File {
	lines := strings.Split(strings.TrimRight(src, "\n"), "\n")
	f := codegraph.File{Path: rel, Language: "dotenv", Nodes: []codegraph.Node{{Key: rel, Kind: "file",
		Name: path.Base(rel), StartLine: 1, EndLine: max(len(lines), 1)}}}
	seen := map[string]bool{}
	for i, l := range lines {
		m := assign.FindStringSubmatch(l)
		if m == nil || seen[m[1]] || !extract.EnvName(m[1]) {
			continue
		}
		seen[m[1]] = true
		f.Edges = append(f.Edges, codegraph.Edge{Src: rel, Dst: extract.EnvKey(m[1]), Kind: extract.EnvSets,
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: i + 1})
	}
	return f
}
