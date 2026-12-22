// Package dockerfile extracts Dockerfiles (and Containerfiles) into the
// code graph with BuildKit's parser: a `stage` node per FROM, keyed by its
// AS name (`Dockerfile::builder`) or index (`Dockerfile::stage0`), with
// imports between stages, references to the files COPY and ADD take from
// the build context and to the scripts and Go packages RUN, CMD and
// ENTRYPOINT run, and configures for ENV. Context paths resolve against
// the build contexts other extractors declare (extract.Ref.Context). See
// docs/decisions/extraction-coverage.md.
package dockerfile

import (
	"bytes"
	"context"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/parser"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the Dockerfile extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "dockerfile" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// IsDockerfile reports Dockerfile, Dockerfile.*, *.Dockerfile,
// Containerfile and Containerfile.*.
func IsDockerfile(name string) bool {
	for _, base := range []string{"Dockerfile", "Containerfile"} {
		if name == base || strings.HasPrefix(name, base+".") {
			return true
		}
	}
	return strings.HasSuffix(name, ".Dockerfile") || strings.HasSuffix(name, ".dockerfile")
}

const maxFile = 1 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, IsDockerfile, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	var (
		files    []codegraph.File
		refs     []extract.Ref
		warnings []string
	)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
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
		f, r, err := parse(p, src)
		if err != nil {
			warnings = append(warnings, p+": "+err.Error())
		}
		files = append(files, f)
		refs = append(refs, r...)
	}
	return files, refs, warnings, nil
}

type stage struct {
	key, name string
	idx       int
}

type file struct {
	rel    string
	f      codegraph.File
	refs   []extract.Ref
	stages []stage
	edges  map[[3]string]bool
}

func parse(rel string, src []byte) (codegraph.File, []extract.Ref, error) {
	lines := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	f := &file{rel: rel, edges: map[[3]string]bool{}, f: codegraph.File{Path: rel, Language: "dockerfile",
		Nodes: []codegraph.Node{{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(lines, 1)}}}}
	res, err := parser.Parse(bytes.NewReader(src))
	if err != nil {
		return f.f, nil, err
	}
	cur := rel // the current stage, or the file before the first FROM
	for _, n := range res.AST.Children {
		args := words(n)
		switch strings.ToLower(n.Value) {
		case "from":
			cur = f.from(n, args)
		case "copy", "add":
			f.copy(cur, n, args)
		case "run":
			f.mounts(cur, n)
			f.commands(cur, n, args)
		case "cmd", "entrypoint":
			f.commands(cur, n, args)
		case "healthcheck":
			if len(args) > 1 && strings.EqualFold(args[0], "CMD") {
				f.commands(cur, n, args[1:])
			}
		case "env":
			// BuildKit gives each pair as key, value and separator.
			for i := 0; i+1 < len(args); i += 3 {
				f.edge(cur, extract.EnvKey(args[i]), "configures", n.StartLine, extract.EnvName(args[i]))
			}
		}
		if cur != rel {
			// The stage spans to its last instruction.
			for i := range f.f.Nodes {
				if f.f.Nodes[i].Key == cur {
					f.f.Nodes[i].EndLine = max(f.f.Nodes[i].EndLine, n.EndLine)
				}
			}
		}
	}
	slices.SortFunc(f.f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(f.f.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return f.f, f.refs, nil
}

// words are an instruction's arguments.
func words(n *parser.Node) []string {
	var out []string
	for x := n.Next; x != nil; x = x.Next {
		out = append(out, x.Value)
	}
	return out
}

func (f *file) edge(src, dst, kind string, line int, ok bool) {
	if !ok || src == dst || f.edges[[3]string{src, dst, kind}] {
		return
	}
	f.edges[[3]string{src, dst, kind}] = true
	f.f.Edges = append(f.f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind,
		Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: line})
}

// stageRef finds an earlier stage by name or index.
func (f *file) stageRef(s string) (string, bool) {
	for _, st := range f.stages {
		if strings.EqualFold(st.name, s) && st.name != "" || strconv.Itoa(st.idx) == s {
			return st.key, true
		}
	}
	return "", false
}

// from starts a stage; FROM an earlier stage imports it.
func (f *file) from(n *parser.Node, args []string) string {
	if len(args) == 0 {
		return f.rel
	}
	image := args[0]
	idx := len(f.stages)
	name := ""
	if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
		name = args[2]
	}
	key := f.rel + "::stage" + strconv.Itoa(idx)
	if name != "" {
		key = f.rel + "::" + name
	}
	nd := codegraph.Node{Key: key, Kind: "stage", Name: name, StartLine: n.StartLine, EndLine: n.EndLine,
		Signature: image, Summary: comment(n.PrevComment)}
	if nd.Name == "" {
		nd.Name = "stage" + strconv.Itoa(idx)
	}
	if prev, ok := f.stageRef(image); ok {
		f.edge(key, prev, "imports", n.StartLine, true)
	}
	f.stages = append(f.stages, stage{key: key, name: name, idx: idx})
	f.f.Nodes = append(f.f.Nodes, nd)
	f.edge(f.rel, key, "contains", n.StartLine, true)
	return key
}

// comment is a stage's preceding comment block, without linter and parser
// directives (checkov:skip=, hadolint ignore=, syntax=, escape=).
func comment(lines []string) string {
	var out []string
	for _, l := range lines {
		t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#"))
		low := strings.ToLower(t)
		if strings.HasPrefix(low, "checkov:") || strings.HasPrefix(low, "hadolint ") ||
			strings.HasPrefix(low, "syntax=") || strings.HasPrefix(low, "escape=") {
			continue
		}
		out = append(out, t)
	}
	s := strings.TrimSpace(strings.Join(out, "\n"))
	if len(s) > 2000 {
		s = s[:2000]
	}
	return s
}

func flag(n *parser.Node, name string) (string, bool) {
	for _, fl := range n.Flags {
		if v, ok := strings.CutPrefix(fl, "--"+name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// copy links COPY and ADD: --from a stage is an import; sources from the
// build context are references.
func (f *file) copy(cur string, n *parser.Node, args []string) {
	if from, ok := flag(n, "from"); ok {
		if st, ok := f.stageRef(from); ok {
			f.edge(cur, st, "imports", n.StartLine, true)
		}
		return // sources in another stage or image
	}
	if len(n.Heredocs) > 0 || len(args) < 2 {
		return
	}
	for _, s := range args[:len(args)-1] {
		if !literal(s) {
			continue
		}
		p := path.Clean(strings.TrimPrefix(s, "/"))
		if p == "." {
			continue
		}
		f.refs = append(f.refs, extract.Ref{Src: cur, Kind: "references", Line: n.StartLine, Path: p, Dockerfile: f.rel})
	}
}

func literal(s string) bool {
	return s != "" && !strings.ContainsAny(s, "$*?[") && !strings.Contains(s, "://") && !strings.HasPrefix(s, "git@")
}

// mounts links RUN --mount=...,from=<stage>.
func (f *file) mounts(cur string, n *parser.Node) {
	for _, fl := range n.Flags {
		m, ok := strings.CutPrefix(fl, "--mount=")
		if !ok {
			continue
		}
		for _, kv := range strings.Split(m, ",") {
			if v, ok := strings.CutPrefix(kv, "from="); ok {
				if st, ok := f.stageRef(v); ok {
					f.edge(cur, st, "imports", n.StartLine, true)
				}
			}
		}
	}
}

// commands links what RUN, CMD and ENTRYPOINT run: scripts and Go
// packages, relative to the build context (where COPY put them).
func (f *file) commands(cur string, n *parser.Node, args []string) {
	line := strings.Join(args, " ")
	f.refs = append(f.refs, extract.Ref{Src: cur, Kind: "references", Line: n.StartLine, Command: line})
	for _, t := range extract.CommandTargets(line) {
		if t.Kind == extract.CommandDockerfile {
			continue
		}
		p := path.Clean(strings.TrimPrefix(t.Path, "/"))
		f.refs = append(f.refs, extract.Ref{Src: cur, Kind: "references", Line: n.StartLine, Path: p, Dockerfile: f.rel})
	}
}
