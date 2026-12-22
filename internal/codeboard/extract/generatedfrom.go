package extract

import (
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// GeneratedFrom is the edge kind from a generated file to the file it is
// generated from: change the source and the output must be regenerated.
// It is a dependency, so impact on a .proto, a SQL query file or a BPF C
// program reaches the code generated from it.
//
// generatedPass finds it two ways:
//
//   - A generated file's header names its source (IsGenerated): "//
//     source: shop/v1/cart.proto" (protoc-gen-go, protoc-gen-go-grpc,
//     ts-proto, Python _pb2), "// Source: pets.proto" (Swift, connect),
//     "-- source: query.sql" and "// source: query.sql" (sqlc). The path
//     resolves against the repository, the file's directory, then as the
//     unique file ending with it (protoc paths are relative to an import
//     root): extracted, inferred for a suffix.
//   - A Go //go:generate directive references each corpus file it names
//     (-source=x.go included), extracted. A bpf2go directive's outputs, the
//     files beside it named <ident>_bpfel.go, <ident>_bpfeb.go and the
//     like, are generated from its C source.
const GeneratedFrom = "generated_from"

var (
	sourceLine = regexp.MustCompile(`(?m)^\s*(?://|#|--|\*|/\*)\s*[Ss]ources?:\s*([^\s*]+)`)
	goGenerate = regexp.MustCompile(`(?m)^//go:generate\s+(.+)$`)
)

const maxGeneratedRead = 4096

func generatedPass(opts Options, files []codegraph.File) []Ref {
	fsys := FSOf(opts)
	paths := map[string]bool{}
	for _, f := range files {
		paths[f.Path] = true
	}
	var suffixes map[string][]string // built on first use
	resolve := func(dir, p string) (string, bool, bool) {
		p = strings.Trim(p, `"'`)
		if p == "" || path.IsAbs(p) || strings.ContainsAny(p, "$*?{") {
			return "", false, false
		}
		if c := path.Clean(p); paths[c] && !strings.HasPrefix(c, "../") {
			return c, true, true
		}
		if c := path.Join(dir, p); paths[c] && !strings.HasPrefix(c, "../") {
			return c, true, true
		}
		if suffixes == nil {
			suffixes = map[string][]string{}
			for q := range paths {
				for i := 0; i < len(q); i++ {
					if q[i] == '/' {
						suffixes[q[i+1:]] = append(suffixes[q[i+1:]], q)
					}
				}
			}
		}
		if c := suffixes[path.Clean(p)]; len(c) == 1 {
			return c[0], false, true
		}
		return "", false, false
	}
	var refs []Ref
	for _, f := range files {
		if !slices.ContainsFunc(f.Nodes, func(n codegraph.Node) bool { return n.Key == f.Path }) {
			continue // a synthetic file, or one without its file node
		}
		head := readHead(fsys, f.Path)
		if head == nil {
			continue
		}
		dir := path.Dir(f.Path)
		if IsGenerated(head) {
			for _, m := range sourceLine.FindAllSubmatch(head, 4) {
				if p, exact, ok := resolve(dir, string(m[1])); ok && p != f.Path {
					refs = append(refs, Ref{Src: f.Path, Kind: GeneratedFrom, Line: lineOf(head, m[0]), Path: p, Inferred: !exact})
				}
			}
		}
		if strings.HasSuffix(f.Path, ".go") {
			refs = append(refs, goGenerateRefs(fsys, f.Path, paths, resolve)...)
		}
	}
	return refs
}

func readHead(fsys fs.FS, p string) []byte {
	r, err := fsys.Open(p)
	if err != nil {
		return nil
	}
	defer func() { _ = r.Close() }()
	b := make([]byte, maxGeneratedRead)
	n, _ := io.ReadFull(r, b)
	return b[:n]
}

func lineOf(src, match []byte) int {
	i := strings.Index(string(src), string(match))
	if i < 0 {
		return 1
	}
	return strings.Count(string(src[:i]), "\n") + 1
}

// goGenerateRefs reads a Go file's //go:generate directives.
func goGenerateRefs(fsys fs.FS, rel string, paths map[string]bool, resolve func(dir, p string) (string, bool, bool)) []Ref {
	src, err := fs.ReadFile(fsys, rel)
	if err != nil || len(src) > maxCommentScan || !strings.Contains(string(src), "//go:generate") {
		return nil
	}
	dir := path.Dir(rel)
	var refs []Ref
	for _, m := range goGenerate.FindAllSubmatchIndex(src, -1) {
		line := strings.Count(string(src[:m[0]]), "\n") + 1
		words := strings.Fields(string(src[m[2]:m[3]]))
		var inputs []string
		for _, w := range words {
			if _, v, ok := strings.Cut(w, "="); ok && strings.HasPrefix(w, "-") {
				w = v
			}
			if strings.HasPrefix(w, "-") || !strings.Contains(w, ".") {
				continue
			}
			if p, exact, ok := resolve(dir, w); ok && exact && p != rel {
				inputs = append(inputs, p)
				refs = append(refs, Ref{Src: rel, Kind: "references", Line: line, Path: p})
			}
		}
		ident := bpf2goIdent(words)
		if ident == "" {
			continue
		}
		var cSrc string
		for _, p := range inputs {
			if strings.HasSuffix(p, ".c") {
				cSrc = p
				break
			}
		}
		if cSrc == "" {
			continue
		}
		prefix := path.Join(dir, strings.ToLower(ident)+"_")
		for q := range paths {
			if strings.HasPrefix(q, prefix) && path.Dir(q) == dir && strings.HasSuffix(q, ".go") &&
				(strings.Contains(q, "_bpfel") || strings.Contains(q, "_bpfeb")) {
				refs = append(refs, Ref{Src: q, Kind: GeneratedFrom, Line: 1, Path: cSrc})
			}
		}
	}
	return refs
}

// bpf2goIdent is the identifier a bpf2go directive names its outputs by:
// the first argument after the program that is not a flag or a flag's
// value, or "" when the directive does not run bpf2go.
func bpf2goIdent(words []string) string {
	at := -1
	for i, w := range words {
		if strings.HasSuffix(w, "/bpf2go") || w == "bpf2go" {
			at = i
			break
		}
	}
	if at < 0 {
		return ""
	}
	valued := map[string]bool{"-cc": true, "-cflags": true, "-target": true, "-type": true, "-go-package": true,
		"-output-dir": true, "-output-stem": true, "-tags": true, "-strip": true, "-makebase": true}
	for i := at + 1; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "--":
			return ""
		case valued[w]:
			i++
		case strings.HasPrefix(w, "-"):
		default:
			return w
		}
	}
	return ""
}
