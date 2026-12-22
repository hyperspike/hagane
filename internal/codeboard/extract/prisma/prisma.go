// Package prisma extracts Prisma schemas (*.prisma) into the code graph:
// `model` nodes for models and views (`prisma/schema.prisma::User`),
// `enum` and `type` (composite type) nodes, their fields
// (`::User.email`, signature `email String @unique`) and enum values;
// fields reference the models, enums and types they are, across the files
// of a schema folder; and each model references the table or view it maps
// (`@@map`, `@@schema`, else its name), through extract.Ref.Table. `///`
// comments are summaries. See docs/decisions/orm-table-links.md.
package prisma

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the Prisma schema extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "prisma" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

const maxFile = 4 << 20

var (
	blockRe = regexp.MustCompile(`^(model|view|enum|type)\s+([A-Za-z_][A-Za-z0-9_]*)\s*\{`)
	fieldRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s+([A-Za-z_][A-Za-z0-9_]*(?:\([^)]*\))?)(\[\])?(\?)?(.*)$`)
	valueRe = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\b(.*)$`)
	mapRe   = regexp.MustCompile(`^@@map\(\s*(?:name\s*:\s*)?"([^"]*)"`)
	schemRe = regexp.MustCompile(`^@@schema\(\s*"([^"]*)"`)
)

type field struct {
	node codegraph.Node
	typ  string
	line int
}

type block struct {
	node          codegraph.Node
	kind          string // model, view, enum, type
	fields        []field
	table, schema string
	mapped        bool
}

type parsed struct {
	file   codegraph.File
	blocks []*block
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return strings.HasSuffix(name, ".prisma") },
		func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	var (
		ps       []*parsed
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
		ps = append(ps, parse(p, string(src)))
	}
	// A schema folder's files share their names.
	names := map[string]map[string]string{} // dir -> name -> key
	for _, p := range ps {
		d := path.Dir(p.file.Path)
		if names[d] == nil {
			names[d] = map[string]string{}
		}
		for _, b := range p.blocks {
			names[d][b.node.Name] = b.node.Key
		}
	}
	var (
		files []codegraph.File
		refs  []extract.Ref
	)
	for _, p := range ps {
		scope := names[path.Dir(p.file.Path)]
		for _, b := range p.blocks {
			for _, fl := range b.fields {
				if dst, ok := scope[fl.typ]; ok {
					p.file.Edges = append(p.file.Edges, codegraph.Edge{Src: fl.node.Key, Dst: dst, Kind: "references",
						Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: fl.line})
				}
			}
			if b.kind == "model" || b.kind == "view" {
				refs = append(refs, extract.TableRef(b.node.Key, b.schema, b.table, b.node.StartLine, b.mapped))
			}
		}
		files = append(files, p.file)
	}
	return files, refs, warnings, nil
}

func parse(rel, src string) *parsed {
	lines := strings.Split(src, "\n")
	p := &parsed{file: codegraph.File{Path: rel, Language: "prisma"}}
	fileNode := codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(len(lines), 1)}
	var (
		cur *block
		doc []string
	)
	contain := func(src, dst string, line int) {
		p.file.Edges = append(p.file.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: "contains",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: line})
	}
	for i, raw := range lines {
		ln := i + 1
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, "///") {
			doc = append(doc, strings.TrimSpace(strings.TrimPrefix(t, "///")))
			continue
		}
		t = strings.TrimSpace(stripComment(t))
		if t == "" {
			continue
		}
		summary := strings.Join(doc, " ")
		doc = nil
		if cur == nil {
			m := blockRe.FindStringSubmatch(t)
			if m == nil {
				continue
			}
			kind := m[1]
			nodeKind := map[string]string{"model": "model", "view": "model", "enum": "enum", "type": "type"}[kind]
			cur = &block{kind: kind, table: m[2], node: codegraph.Node{Key: rel + "::" + m[2], Kind: nodeKind, Name: m[2],
				QualifiedName: m[2], StartLine: ln, EndLine: ln, Signature: kind + " " + m[2], Summary: summary}}
			if kind == "view" {
				cur.node.Attrs = map[string]any{"view": true}
			}
			continue
		}
		if strings.HasPrefix(t, "}") {
			cur.node.EndLine = ln
			if cur.kind == "model" || cur.kind == "view" {
				if cur.node.Attrs == nil {
					cur.node.Attrs = map[string]any{}
				}
				for k, v := range extract.ModelAttrs("prisma", cur.schema, cur.table) {
					cur.node.Attrs[k] = v
				}
			}
			p.file.Nodes = append(p.file.Nodes, cur.node)
			contain(rel, cur.node.Key, cur.node.StartLine)
			for _, f := range cur.fields {
				p.file.Nodes = append(p.file.Nodes, f.node)
				contain(cur.node.Key, f.node.Key, f.line)
			}
			p.blocks = append(p.blocks, cur)
			cur = nil
			continue
		}
		if strings.HasPrefix(t, "@@") {
			if m := mapRe.FindStringSubmatch(t); m != nil {
				cur.table, cur.mapped = m[1], true
			}
			if m := schemRe.FindStringSubmatch(t); m != nil {
				cur.schema = m[1]
			}
			continue
		}
		name, typ, kind := "", "", "field"
		if cur.kind == "enum" {
			m := valueRe.FindStringSubmatch(t)
			if m == nil {
				continue
			}
			name, kind = m[1], "enum_member"
		} else {
			m := fieldRe.FindStringSubmatch(t)
			if m == nil {
				continue
			}
			name, typ = m[1], m[2]
		}
		cur.fields = append(cur.fields, field{typ: typ, line: ln, node: codegraph.Node{
			Key: cur.node.Key + "." + name, Kind: kind, Name: name, QualifiedName: cur.node.Name + "." + name,
			StartLine: ln, EndLine: ln, Signature: strings.Join(strings.Fields(t), " "), Summary: summary}})
	}
	p.file.Nodes = append([]codegraph.Node{fileNode}, p.file.Nodes...)
	return p
}

// stripComment drops a // comment outside strings.
func stripComment(s string) string {
	in := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"' && (i == 0 || s[i-1] != '\\'):
			in = !in
		case !in && s[i] == '/' && i+1 < len(s) && s[i+1] == '/':
			return s[:i]
		}
	}
	return s
}
