// Package xmldoc extracts XML files into the code graph: every `.xml`
// gets a file node, so links into it resolve, and recognised files get
// more.
//
//   - Maven pom.xml: `<modules>` entries import the child pom.xml; a
//     `project` node imports its dependencies (maven.go).
//   - MSBuild (.csproj, .fsproj, .vbproj, .props, .targets):
//     ProjectReference and Import are imports; PackageReference imports
//     the package's dependency node (msbuild.go).
//   - XSD and XSLT: include, import and redefine with a relative location,
//     and XInclude `href` in any XML, are imports.
//   - SVG (svg.go): size, `<title>` and links; an SVG carrying a draw.io
//     diagram is read as one.
//   - draw.io (drawio.go): `.drawio`, `.drawio.svg` and `.drawio.png`
//     diagrams, as `diagram` and `shape` nodes with `connects` edges.
//
// encoding/xml resolves no external entities. See
// docs/decisions/extraction-coverage.md.
package xmldoc

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the XML extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "xml" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

var xmlExts = map[string]bool{".xml": true, ".xsd": true, ".xsl": true, ".xslt": true, ".csproj": true,
	".fsproj": true, ".vbproj": true, ".props": true, ".targets": true, ".svg": true, ".drawio": true}

// handles reports the files this extractor reads.
func handles(name string) bool {
	low := strings.ToLower(name)
	return xmlExts[path.Ext(low)] || strings.HasSuffix(low, ".drawio.png")
}

// maxFile bounds what is read beyond a file node.
const maxFile = 32 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, handles, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	mvn, msb := readMaven(fsys, paths), readMSBuild(fsys, paths)
	var (
		files    []codegraph.File
		refs     []extract.Ref
		warnings []string
	)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		var src []byte
		if st, err := fs.Stat(fsys, p); err == nil && st.Size() <= maxFile {
			src, _ = fs.ReadFile(fsys, p)
		}
		d := newDoc(p, src)
		low := strings.ToLower(p)
		switch {
		case src == nil:
		case strings.HasSuffix(low, ".drawio.png"):
			d.png(src)
		case strings.HasSuffix(low, ".drawio"):
			d.drawio(src)
		case strings.HasSuffix(low, ".svg"):
			d.svg(src)
		case isSAMLMetadata(src):
			d.saml(src)
		case isDiagram(src):
			// A draw.io diagram saved as .xml.
			d.drawio(src)
		default:
			d.xml(src)
			if path.Base(p) == "pom.xml" {
				d.maven(mvn)
			} else if msbuildFile(p) {
				d.msbuild(msb, src)
			}
		}
		files = append(files, d.finish())
		refs = append(refs, d.refs...)
		warnings = append(warnings, d.warnings...)
	}
	return files, refs, warnings, nil
}

type doc struct {
	rel, dir string
	language string
	nodes    []codegraph.Node
	edges    map[[3]string]codegraph.Edge
	refs     []extract.Ref
	warnings []string
	keys     map[string]bool
}

func newDoc(rel string, src []byte) *doc {
	lines := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	lang := "xml"
	switch low := strings.ToLower(rel); {
	case strings.HasSuffix(low, ".drawio"), strings.HasSuffix(low, ".drawio.svg"), strings.HasSuffix(low, ".drawio.png"):
		lang = "drawio"
	case strings.HasSuffix(low, ".svg"):
		lang = "svg"
	}
	if strings.HasSuffix(strings.ToLower(rel), ".png") {
		lines = 0
	}
	d := &doc{rel: rel, dir: path.Dir(rel), language: lang, edges: map[[3]string]codegraph.Edge{}, keys: map[string]bool{rel: true}}
	d.nodes = []codegraph.Node{{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(lines, 1)}}
	return d
}

func (d *doc) lang(l string) { d.language = l }

func nodeOf(key, kind, name string, line int) codegraph.Node {
	return codegraph.Node{Key: key, Kind: kind, Name: name, StartLine: max(line, 0), EndLine: max(line, 0)}
}

func setAttr(m map[string]any, k string, v any) map[string]any {
	if m == nil {
		m = map[string]any{}
	}
	m[k] = v
	return m
}

func (d *doc) finish() codegraph.File {
	f := codegraph.File{Path: d.rel, Language: d.language, Nodes: d.nodes}
	for _, e := range d.edges {
		f.Edges = append(f.Edges, e)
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
	return f
}

func (d *doc) node(n codegraph.Node, parent string) bool {
	if d.keys[n.Key] {
		return false
	}
	d.keys[n.Key] = true
	d.nodes = append(d.nodes, n)
	d.edge(parent, n.Key, "contains", n.StartLine)
	return true
}

func (d *doc) edge(src, dst, kind string, line int) {
	if src == dst {
		return
	}
	id := [3]string{src, dst, kind}
	if _, ok := d.edges[id]; !ok {
		d.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: codegraph.ProvenanceExtracted,
			Confidence: 100, Line: line}
	}
}

// isDiagram reports XML whose root is a draw.io mxfile or mxGraphModel.
func isDiagram(src []byte) bool {
	dec := newDecoder(src)
	for range 16 {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local == "mxfile" || se.Name.Local == "mxGraphModel"
		}
	}
	return false
}

// local joins a relative path (with \ separators, as MSBuild writes) to the
// file's directory; ok is false for URLs, absolute paths, variables and
// paths leaving the repository.
func (d *doc) local(p string) (string, bool) {
	p = strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
	if p == "" || strings.Contains(p, "://") || strings.HasPrefix(p, "#") || strings.HasPrefix(p, "data:") ||
		path.IsAbs(p) || strings.ContainsAny(p, "$*?%") {
		return "", false
	}
	p, _, _ = strings.Cut(p, "#")
	t := path.Join(d.dir, p)
	if t == ".." || strings.HasPrefix(t, "../") || t == "." {
		return "", false
	}
	return t, true
}

func (d *doc) ref(src, kind, p string, line int) {
	if t, ok := d.local(p); ok {
		d.refs = append(d.refs, extract.Ref{Src: src, Kind: kind, Line: line, Path: t})
	}
}

func attr(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func newDecoder(src []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(src))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return dec
}

const (
	nsXInclude = "http://www.w3.org/2001/XInclude"
	nsXSD      = "http://www.w3.org/2001/XMLSchema"
	nsXSLT     = "http://www.w3.org/1999/XSL/Transform"
)

// xml reads recognised XML: Maven modules, MSBuild references and
// imports, XSD and XSLT includes, and XInclude.
func (d *doc) xml(src []byte) {
	dec := newDecoder(src)
	base := strings.ToLower(path.Base(d.rel))
	ext := path.Ext(base)
	msbuild := ext == ".csproj" || ext == ".fsproj" || ext == ".vbproj" || ext == ".props" || ext == ".targets"
	pom := base == "pom.xml"
	var stack []string
	var text strings.Builder
	for {
		line, _ := dec.InputPos()
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			text.Reset()
			switch {
			case t.Name.Space == nsXInclude && t.Name.Local == "include":
				d.ref(d.rel, "imports", attr(t, "href"), line)
			case (t.Name.Space == nsXSD || strings.HasSuffix(ext, ".xsd")) &&
				(t.Name.Local == "include" || t.Name.Local == "import" || t.Name.Local == "redefine"):
				d.ref(d.rel, "imports", attr(t, "schemaLocation"), line)
			case (t.Name.Space == nsXSLT || ext == ".xsl" || ext == ".xslt") &&
				(t.Name.Local == "include" || t.Name.Local == "import"):
				d.ref(d.rel, "imports", attr(t, "href"), line)
			case msbuild && t.Name.Local == "ProjectReference":
				d.ref(d.rel, "imports", attr(t, "Include"), line)
			case msbuild && t.Name.Local == "Import":
				d.ref(d.rel, "imports", attr(t, "Project"), line)
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			if pom && t.Name.Local == "module" && len(stack) >= 2 && stack[len(stack)-2] == "modules" {
				if m := strings.TrimSpace(text.String()); m != "" {
					p := m
					if !strings.HasSuffix(strings.ToLower(m), ".xml") {
						p = path.Join(m, "pom.xml")
					}
					d.ref(d.rel, "imports", p, line)
				}
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			text.Reset()
		}
	}
}
