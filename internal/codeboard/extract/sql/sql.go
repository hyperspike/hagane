// Package sql extracts SQL files (PostgreSQL first) into the code graph
// with a statement-level scanner, not a full parser: there is no pure-Go
// PostgreSQL parser, and the client is built without cgo.
//
// DDL gives table, view, function, procedure, type, index, trigger, policy
// and sequence nodes, keyed by schema-qualified name inside the file
// (`migrations/0001_init.sql::public.memories`; unqualified names are in
// `public`, PostgreSQL's default search_path). Columns are `field` nodes
// contained by their table (`::public.memories.scope_id`), enum labels are
// `enum_member` nodes of their type, and policies and triggers are keyed
// under their table (`::public.memories.app_select`). sqlc's
// `-- name: GetMemory :one` blocks are `query` nodes, linked to the Go
// method sqlc generates for them.
//
// Edges: views, functions, queries, policies, triggers, indexes and ALTER
// statements reference the tables they name and call the functions they
// use; foreign keys reference the column (else the primary key, else the
// table). Names resolve against every SQL file's definitions; see
// docs/decisions/extraction-coverage.md. No statement text leaves the
// client: only names, short signatures and leading comments.
package sql

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const (
	// MaxSource is the largest file parsed; larger ones (dumps) are
	// skipped with a warning.
	MaxSource    = 4 << 20
	maxSignature = 300
	maxSummary   = 1000
	maxName      = 1024
	maxQual      = 2048
	confCertain  = 100
	confUnique   = 60
	confAmbig    = 25
	maxAmbiguous = 3
)

// Extractor is the SQL extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "sql" }

// Extract implements extract.Extractor. Run alone, sqlc queries do not
// link to Go; extract.Extract resolves them against the Go extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, warnings, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), warnings, nil
}

func isSQL(name string) bool { return strings.EqualFold(path.Ext(name), ".sql") }

func isSqlcConfig(name string) bool {
	switch name {
	case "sqlc.yaml", "sqlc.yml", "sqlc.json":
		return true
	}
	return false
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths, configs []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool { return isSQL(n) || isSqlcConfig(n) }, func(rel string) error {
		if isSQL(rel) {
			paths = append(paths, rel)
		} else {
			configs = append(configs, rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	var (
		warnings []string
		parsed   []*fileParse
	)
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if len(src) > MaxSource {
			warnings = append(warnings, fmt.Sprintf("%s: skipped, larger than %d bytes", rel, MaxSource))
			continue
		}
		parsed = append(parsed, parseFile(rel, string(src)))
	}
	gens, w := sqlcPackages(fsys, configs)
	warnings = append(warnings, w...)
	c := newCorpus(parsed)
	files := c.emit()
	var refs []extract.Ref
	for _, f := range parsed {
		pkg := gens.packageOf(f.path)
		for _, i := range f.queries {
			d := f.defs[i]
			r := extract.Ref{Src: d.key, Kind: "references", Line: d.start}
			if pkg != "" {
				r.Path, r.Fragment = pkg, "Queries."+d.name
			} else {
				r.Span = "Queries." + d.name
			}
			refs = append(refs, r)
		}
	}
	return files, refs, warnings, nil
}

// sqlcGen maps query paths (files or directories) to the Go package
// directory sqlc generates them into.
type sqlcGen []struct{ queries, pkg string }

func (g sqlcGen) packageOf(rel string) string {
	for _, e := range g {
		if rel == e.queries || strings.HasPrefix(rel, e.queries+"/") || e.queries == "." {
			return e.pkg
		}
	}
	return ""
}

// stringList is a YAML string or list of strings.
type stringList []string

func (s *stringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*s = stringList{n.Value}
		return nil
	}
	var l []string
	if err := n.Decode(&l); err != nil {
		return err
	}
	*s = l
	return nil
}

// sqlcConfig is the part of sqlc.yaml (versions 1 and 2) that says where
// queries generate Go code.
type sqlcConfig struct {
	Packages []struct {
		Path    string     `yaml:"path"`
		Queries stringList `yaml:"queries"`
	} `yaml:"packages"`
	SQL []struct {
		Queries stringList `yaml:"queries"`
		Gen     struct {
			Go struct {
				Out string `yaml:"out"`
			} `yaml:"go"`
		} `yaml:"gen"`
	} `yaml:"sql"`
}

// sqlcPackages reads sqlc configurations (JSON is YAML). Paths in a
// configuration are relative to its directory.
func sqlcPackages(fsys fs.FS, configs []string) (sqlcGen, []string) {
	var (
		g        sqlcGen
		warnings []string
	)
	for _, rel := range configs {
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		var c sqlcConfig
		if err := yaml.Unmarshal(src, &c); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		dir := path.Dir(rel)
		add := func(queries []string, out string) {
			if out == "" {
				return
			}
			pkg := path.Join(dir, out)
			for _, q := range queries {
				if q = path.Join(dir, q); !strings.HasPrefix(q, "../") && !strings.HasPrefix(pkg, "../") {
					g = append(g, struct{ queries, pkg string }{q, pkg})
				}
			}
		}
		for _, p := range c.Packages {
			add(p.Queries, p.Path)
		}
		for _, s := range c.SQL {
			add(s.Queries, s.Gen.Go.Out)
		}
	}
	return g, warnings
}

// loc is a definition in the corpus.
type loc struct{ file, def int }

type corpus struct {
	files []*fileParse
	// rels, fns and fields index definitions by unqualified name (fields
	// by "table.column").
	rels, tables, fns, types, fields map[string][]loc
	pk                               map[string]string // table qual -> primary key column
}

func newCorpus(files []*fileParse) *corpus {
	c := &corpus{files: files, rels: map[string][]loc{}, tables: map[string][]loc{}, fns: map[string][]loc{}, types: map[string][]loc{},
		fields: map[string][]loc{}, pk: map[string]string{}}
	for fi, f := range files {
		for di, d := range f.defs {
			l := loc{fi, di}
			switch d.kind {
			case "table":
				c.tables[d.name] = append(c.tables[d.name], l)
				c.rels[d.name] = append(c.rels[d.name], l)
			case "view":
				c.rels[d.name] = append(c.rels[d.name], l)
			case "type":
				c.types[d.name] = append(c.types[d.name], l)
			case "function", "procedure":
				c.fns[d.name] = append(c.fns[d.name], l)
			case "field":
				k := d.parent.name + "." + d.name
				c.fields[k] = append(c.fields[k], l)
			}
		}
		for _, p := range f.pks {
			if _, ok := c.pk[p.table.qual()]; !ok {
				c.pk[p.table.qual()] = p.col
			}
		}
	}
	return c
}

func (c *corpus) def(l loc) *def { return &c.files[l.file].defs[l.def] }

// target is a resolved name.
type target struct {
	l          loc
	provenance string
	confidence int
}

// lookup resolves q among cands from file `from`. A schema-qualified name
// needs that schema. An unqualified one is public's when public defines
// it (the default search_path); otherwise a single other schema is
// inferred and two or three are ambiguous. Within a schema, a name defined
// in several files (re-created across migrations) resolves to the same
// file's definition, else to the lexically last file's, since migrations
// are ordered by name.
func (c *corpus) lookup(cands []loc, q qname, from int) []target {
	bySchema := map[string][]loc{}
	for _, l := range cands {
		s := c.def(l).schema
		if q.schema != "" && s != q.schema {
			continue
		}
		bySchema[s] = append(bySchema[s], l)
	}
	if q.schema == "" {
		if pub, ok := bySchema["public"]; ok {
			bySchema = map[string][]loc{"public": pub}
		}
	}
	schemas := make([]string, 0, len(bySchema))
	for s := range bySchema {
		schemas = append(schemas, s)
	}
	slices.Sort(schemas)
	prov, conf := codegraph.ProvenanceExtracted, confCertain
	switch {
	case len(schemas) == 0 || len(schemas) > maxAmbiguous:
		return nil
	case len(schemas) > 1:
		prov, conf = codegraph.ProvenanceAmbiguous, confAmbig
	case q.schema == "" && schemas[0] != "public":
		prov, conf = codegraph.ProvenanceInferred, confUnique
	}
	out := make([]target, 0, len(schemas))
	for _, s := range schemas {
		out = append(out, target{pick(bySchema[s], from), prov, conf})
	}
	return out
}

// pick prefers a definition in file from, else the last file's (files are
// in path order), else the first in that file.
func pick(ls []loc, from int) loc {
	best := ls[0]
	for _, l := range ls {
		switch {
		case l.file == from && best.file != from:
			best = l
		case best.file != from && l.file > best.file:
			best = l
		}
	}
	return best
}

// column resolves table.col: the table first, then its column, preferring
// the same file, else the table's file, else the last.
func (c *corpus) column(table qname, col string, from int) []target {
	var out []target
	for _, t := range c.lookup(c.tables[table.name], table, from) {
		td := c.def(t.l)
		var cands []loc
		for _, l := range c.fields[td.name+"."+col] {
			if c.def(l).schema == td.schema {
				cands = append(cands, l)
			}
		}
		if len(cands) == 0 {
			continue
		}
		l := pick(cands, from)
		if l.file != from {
			for _, x := range cands {
				if x.file == t.l.file {
					l = x
				}
			}
		}
		out = append(out, target{l, t.provenance, t.confidence})
	}
	return out
}

type edgeID struct{ src, dst, kind string }

// emitter collects each file's nodes and edges.
type emitter struct {
	c     *corpus
	edges []map[edgeID]codegraph.Edge
}

func (e *emitter) edge(file int, src, dst, kind string, line int, prov string, conf int) {
	if src == dst || src == "" || dst == "" {
		return
	}
	id := edgeID{src, dst, kind}
	m := e.edges[file]
	if prev, ok := m[id]; ok && (prev.Confidence > conf || prev.Confidence == conf && prev.Line <= line) {
		return
	}
	m[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line}
}

// emit builds every file's record.
func (c *corpus) emit() []codegraph.File {
	e := &emitter{c: c, edges: make([]map[edgeID]codegraph.Edge, len(c.files))}
	out := make([]codegraph.File, len(c.files))
	for fi, f := range c.files {
		e.edges[fi] = map[edgeID]codegraph.Edge{}
		out[fi] = codegraph.File{Path: f.path, Language: "sql"}
		out[fi].Nodes = append(out[fi].Nodes, codegraph.Node{Key: f.path, Kind: "file", Name: path.Base(f.path),
			StartLine: 1, EndLine: f.lines, Summary: clip(f.summary, maxSummary)})
		taken := map[string]bool{f.path: true}
		for di := range f.defs {
			d := &f.defs[di]
			key := f.path + "::" + d.qual
			if taken[key] {
				key += "#" + d.kind
			}
			taken[key] = true
			d.key = key
			qual := d.qual
			if d.kind == "query" {
				qual = ""
			}
			out[fi].Nodes = append(out[fi].Nodes, codegraph.Node{Key: key, Kind: d.kind, Name: clip(valid(d.name), maxName),
				QualifiedName: clip(valid(qual), maxQual), StartLine: d.start, EndLine: max(d.end, d.start),
				Signature: clip(valid(flat(d.sig)), maxSignature), Summary: clip(valid(d.sum), maxSummary), Attrs: d.attrs})
		}
	}
	for fi, f := range c.files {
		for _, d := range f.defs {
			e.edge(fi, f.path, d.key, "contains", d.start, codegraph.ProvenanceExtracted, confCertain)
			switch d.kind {
			case "field":
				// The table may be defined in another file (ALTER TABLE ...
				// ADD COLUMN); the edge is listed under the table's file.
				for _, t := range c.lookup(c.tables[d.parent.name], d.parent, fi) {
					e.edge(t.l.file, c.def(t.l).key, d.key, "contains", lineIn(t.l.file, fi, d.start), t.provenance, t.confidence)
				}
			case "enum_member":
				if ti, ok := findDef(f, "type", d.parent.qual()); ok {
					e.edge(fi, f.defs[ti].key, d.key, "contains", d.start, codegraph.ProvenanceExtracted, confCertain)
				}
			}
		}
		for _, u := range f.uses {
			c.resolveUse(e, fi, u)
		}
	}
	for fi := range out {
		slices.SortFunc(out[fi].Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
		for _, ed := range e.edges[fi] {
			out[fi].Edges = append(out[fi].Edges, ed)
		}
		slices.SortFunc(out[fi].Edges, func(a, b codegraph.Edge) int {
			return cmp.Or(strings.Compare(a.Src, b.Src), strings.Compare(a.Dst, b.Dst), strings.Compare(a.Kind, b.Kind))
		})
	}
	return out
}

func findDef(f *fileParse, kind, qual string) (int, bool) {
	for i, d := range f.defs {
		if d.kind == kind && d.qual == qual {
			return i, true
		}
	}
	return 0, false
}

func (c *corpus) resolveUse(e *emitter, fi int, u use) {
	f := c.files[fi]
	srcFile, src := fi, f.path
	if u.owner >= 0 {
		src = f.defs[u.owner].key
	}
	if u.ownerCol != nil {
		if ts := c.column(u.ownerCol.table, u.ownerCol.col, fi); len(ts) == 1 {
			srcFile, src = ts[0].l.file, c.def(ts[0].l).key
		}
	}
	line := lineIn(srcFile, fi, u.line)
	add := func(ts []target) {
		for _, t := range ts {
			e.edge(srcFile, src, c.def(t.l).key, u.kind, line, t.provenance, t.confidence)
		}
	}
	switch u.target {
	case tRel, tShape:
		add(c.lookup(c.rels[u.q.name], u.q, fi))
	case tFn:
		add(c.lookup(c.fns[u.q.name], u.q, fi))
	case tType:
		add(c.lookup(c.types[u.q.name], u.q, fi))
	case tCol:
		add(c.column(u.q, u.col, fi))
	case tFK:
		tables := c.lookup(c.tables[u.q.name], u.q, fi)
		for _, t := range tables {
			td := c.def(t.l)
			col := u.col
			if col == "" {
				col = c.pk[td.qual]
			}
			if col != "" {
				if cs := c.column(qname{schema: td.schema, name: td.name}, col, fi); len(cs) > 0 {
					for _, x := range cs {
						e.edge(srcFile, src, c.def(x.l).key, u.kind, line, t.provenance, t.confidence)
					}
					continue
				}
			}
			e.edge(srcFile, src, td.key, u.kind, line, t.provenance, t.confidence)
		}
	}
}

// lineIn is line, a line of file `from`, for an edge listed under file:
// none when the edge's source is in another file.
func lineIn(file, from, line int) int {
	if file != from {
		return 0
	}
	return line
}

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

func valid(s string) string { return strings.ToValidUTF8(s, "�") }

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
