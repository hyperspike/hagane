// Package diagram extracts diagrams written as code: Graphviz DOT (`.dot`,
// `.gv`) and Mermaid (`.mmd`, `.mermaid`), as files and as fenced blocks
// in Markdown (which the Markdown extractor passes here). They follow
// draw.io's model: a `diagram` node, a `shape` per node with a label,
// `section`s for clusters and subgraphs, `connects` edges for arrows, and
// references for links, labels that name corpus paths or symbols, class
// diagram classes that name corpus types and ER entities that name SQL
// tables. See docs/decisions/extraction-coverage.md.
package diagram

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Diagram is a parsed diagram.
type Diagram struct {
	Kind     string // "graphviz" or the Mermaid diagram type (flowchart, classDiagram, ...)
	Name     string
	Title    string
	Line     int // first line, relative to the diagram source (1-based)
	EndLine  int
	Shapes   []*Shape
	Sections []*Section
	Connects []Connect
	// Types are names a class diagram declares as classes, linked to
	// corpus types; Tables are ER entities, linked to SQL tables.
	Types, Tables bool
}

// Shape is a node of the diagram.
type Shape struct {
	ID, Label, Signature, Link string
	Section                    string // enclosing section id, or ""
	Line                       int
}

// Section is a cluster or subgraph.
type Section struct {
	ID, Label, Parent string
	Line              int
}

// Connect is an arrow from one shape to another.
type Connect struct {
	From, To string
	Line     int
}

func (d *Diagram) shape(id string, line int) *Shape {
	for _, s := range d.Shapes {
		if s.ID == id {
			return s
		}
	}
	s := &Shape{ID: id, Line: line}
	d.Shapes = append(d.Shapes, s)
	return s
}

// Extractor extracts .dot, .gv, .mmd and .mermaid files.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "diagram" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// Lang is a diagram file's language, or "".
func Lang(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".dot", ".gv":
		return "dot"
	case ".mmd", ".mermaid":
		return "mermaid"
	}
	return ""
}

const maxFile = 4 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool { return Lang(n) != "" }, func(rel string) error {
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
			warnings = append(warnings, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		lines := strings.Count(string(src), "\n")
		if len(src) > 0 && src[len(src)-1] != '\n' {
			lines++
		}
		f := codegraph.File{Path: p, Language: Lang(p), Nodes: []codegraph.Node{{Key: p, Kind: "file",
			Name: path.Base(p), StartLine: 1, EndLine: max(lines, 1)}}}
		if len(src) <= maxFile {
			var ds []*Diagram
			if Lang(p) == "dot" {
				ds = ParseDOT(string(src))
			} else {
				ds = ParseMermaid(string(src))
			}
			e := NewEmitter(p)
			for i, d := range ds {
				name := d.Name
				if name == "" {
					name = "diagram" + strconv.Itoa(i+1)
				}
				e.Emit(d, p+"::"+name, p, 0)
			}
			f.Nodes = append(f.Nodes, e.Nodes...)
			f.Edges = e.Edges
			refs = append(refs, e.Refs...)
		}
		slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
		slices.SortFunc(f.Edges, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
		files = append(files, f)
	}
	return files, refs, warnings, nil
}

// Emitter turns diagrams into the nodes, edges and refs of one file.
type Emitter struct {
	rel, dir string
	Nodes    []codegraph.Node
	Edges    []codegraph.Edge
	Refs     []extract.Ref
	keys     map[string]bool
	edges    map[[3]string]bool
}

// NewEmitter emits into the file rel.
func NewEmitter(rel string) *Emitter {
	return &Emitter{rel: rel, dir: path.Dir(rel), keys: map[string]bool{rel: true}, edges: map[[3]string]bool{}}
}

func (e *Emitter) node(n codegraph.Node, parent string) bool {
	if e.keys[n.Key] {
		return false
	}
	e.keys[n.Key] = true
	e.Nodes = append(e.Nodes, n)
	e.edge(parent, n.Key, "contains", n.StartLine)
	return true
}

func (e *Emitter) edge(src, dst, kind string, line int) {
	if src == dst || e.edges[[3]string{src, dst, kind}] {
		return
	}
	e.edges[[3]string{src, dst, kind}] = true
	e.Edges = append(e.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: codegraph.ProvenanceExtracted,
		Confidence: 100, Line: line})
}

var (
	spanRe  = regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`)
	identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// typeKinds are the node kinds a class diagram's class may name.
const typeKinds = "class|struct|interface|record|protocol|trait|enum"

// Emit emits d as key (a diagram node) contained by parent; lineBase is
// added to the diagram's lines (a fenced block's offset in its file).
func (e *Emitter) Emit(d *Diagram, key, parent string, lineBase int) {
	line := func(l int) int {
		if l <= 0 {
			return 0
		}
		return l + lineBase
	}
	name := d.Name
	if name == "" {
		name = key[strings.LastIndex(key, "::")+2:]
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
	}
	dn := codegraph.Node{Key: key, Kind: "diagram", Name: clip(name, 200), Signature: d.Kind, Summary: clip(d.Title, 2000),
		StartLine: line(d.Line), EndLine: max(line(d.EndLine), line(d.Line))}
	if !e.node(dn, parent) {
		return
	}
	secKey := func(id string) string { return key + "/" + id }
	for _, s := range d.Sections {
		p := key
		if s.Parent != "" {
			p = secKey(s.Parent)
		}
		label := s.Label
		if label == "" {
			label = s.ID
		}
		e.node(codegraph.Node{Key: secKey(s.ID), Kind: "section", Name: clip(label, 200), StartLine: line(s.Line),
			EndLine: line(s.Line)}, p)
	}
	shapes := map[string]string{}
	for _, s := range d.Shapes {
		label := s.Label
		if label == "" {
			label = s.ID
		}
		if label == "" || s.ID == "" {
			continue
		}
		k := key + "/" + s.ID
		p := key
		if s.Section != "" {
			p = secKey(s.Section)
		}
		n := codegraph.Node{Key: k, Kind: "shape", Name: clip(label, 200), Signature: clip(s.Signature, 400),
			StartLine: line(s.Line), EndLine: line(s.Line)}
		if len(label) > 200 {
			n.Summary = clip(label, 2000)
		}
		if !e.node(n, p) {
			continue
		}
		shapes[s.ID] = k
		if s.Link != "" {
			if t, frag, ok := extract.LocalLink(e.rel, s.Link); ok {
				e.Refs = append(e.Refs, extract.Ref{Src: k, Kind: "references", Line: line(s.Line), Path: t, Fragment: frag})
			}
		}
		switch {
		case d.Types && identRe.MatchString(s.ID):
			e.Refs = append(e.Refs, extract.Ref{Src: k, Kind: "references", Line: line(s.Line), NodeKind: typeKinds,
				Name: s.ID, Unique: true})
		case d.Tables && identRe.MatchString(s.ID):
			for _, nm := range dedupe(s.ID, strings.ToLower(s.ID)) {
				e.Refs = append(e.Refs, extract.Ref{Src: k, Kind: "references", Line: line(s.Line), NodeKind: "table",
					Name: nm, Unique: true})
			}
		case spanRe.MatchString(label) && strings.ContainsAny(label, "/."):
			e.Refs = append(e.Refs, extract.Ref{Src: k, Kind: "references", Line: line(s.Line), Span: label})
		default:
			e.Refs = append(e.Refs, extract.LabelRefs(k, label, line(s.Line))...)
		}
	}
	// An arrow to a section (a Mermaid subgraph, a composite state) lands
	// on the section.
	for _, s := range d.Sections {
		if _, ok := shapes[s.ID]; !ok && e.keys[secKey(s.ID)] {
			shapes[s.ID] = secKey(s.ID)
		}
	}
	for _, c := range d.Connects {
		if a, ok := shapes[c.From]; ok {
			if b, ok := shapes[c.To]; ok {
				e.edge(a, b, "connects", line(c.Line))
			}
		}
	}
}

func dedupe(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
