// Package terraform extracts Terraform configuration (.tf files) into the
// code graph. A Terraform module is a directory, so nodes are keyed by the
// directory and the block's Terraform address: "infra::aws_s3_bucket.logs",
// "infra::var.region", "infra::module.vpc"; the root directory is ".". Each
// directory also gets a terraform_module node, "infra::module".
//
// Edges come from expression traversals, never text matching: a block
// references the variables, locals, resources, data sources, module calls
// and providers its expressions name, and a module call with a local source
// imports the callee directory's module node. Attribute values never leave
// the client; only block headers, type constraints, descriptions and
// comments do. See docs/decisions/extraction-coverage.md.
package terraform

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const (
	// MaxSource is the largest file parsed; larger ones are skipped with a
	// warning.
	MaxSource    = 4 << 20
	maxSignature = 300
	maxSummary   = 1000
	language     = "terraform"
	confidence   = 100
)

// Extractor is the Terraform extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "terraform" }

// Extract implements extract.Extractor. Run alone, file references (file(),
// templatefile(), local Helm charts) resolve to bare file nodes;
// extract.Extract resolves them against every extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, warnings, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), warnings, nil
}

// ExtractRefs implements extract.Linker. Block references resolve among
// Terraform's own nodes; only references to other files are refs.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, isTerraform, func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	// Override files merge into blocks declared elsewhere, so the
	// declaration, not the override, owns the node.
	slices.SortStableFunc(paths, func(a, b string) int {
		ao, bo := isOverride(a), isOverride(b)
		switch {
		case ao == bo:
			return 0
		case ao:
			return 1
		}
		return -1
	})
	x := &extraction{keys: map[string]bool{}, modules: map[string]bool{}, sources: map[string]string{}}
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			x.warnings = append(x.warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if len(src) > MaxSource {
			x.warnings = append(x.warnings, fmt.Sprintf("%s: skipped, larger than %d bytes", rel, MaxSource))
			continue
		}
		if !utf8.Valid(src) {
			x.warnings = append(x.warnings, fmt.Sprintf("%s: skipped, not UTF-8", rel))
			continue
		}
		x.parse(rel, src)
	}
	slices.SortFunc(x.files, func(a, b *file) int { return strings.Compare(a.rel, b.rel) })
	x.moduleNodes()
	files := make([]codegraph.File, 0, len(x.files))
	for _, f := range x.files {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		files = append(files, x.edges(f))
	}
	return files, x.refs, x.warnings, nil
}

func isTerraform(name string) bool { return strings.HasSuffix(name, ".tf") }

func isOverride(rel string) bool {
	base := path.Base(rel)
	return base == "override.tf" || strings.HasSuffix(base, "_override.tf")
}

// extraction is the whole corpus: files are parsed first, so references can
// resolve to blocks in any file of a module directory.
type extraction struct {
	files    []*file
	keys     map[string]bool   // every emitted key
	modules  map[string]bool   // directories with a terraform_module node
	sources  map[string]string // module call key -> local callee directory
	refs     []extract.Ref
	warnings []string
}

type file struct {
	rel, dir string
	out      codegraph.File
	blocks   []block
	edgeSeen map[[3]string]int // index in out.Edges
}

// block is an emitted node and the body its references come from.
type block struct {
	key  string
	kind string
	// body is walked for references; attr, for a local, is its one
	// expression instead.
	body *hclsyntax.Body
	attr *hclsyntax.Attribute
	// source is a module call's local callee directory, if any.
	source string
	// chart is a helm_release's chart argument.
	chart *hclsyntax.Attribute
}

// parse adds a file's nodes. Malformed HCL keeps what parsed, with one
// warning.
func (x *extraction) parse(rel string, src []byte) {
	f := &file{rel: rel, dir: path.Dir(rel), edgeSeen: map[[3]string]int{}}
	f.out = codegraph.File{Path: rel, Language: language}
	f.out.Nodes = append(f.out.Nodes, codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: lineCount(src)})
	x.files = append(x.files, f)

	hf, diags := parseConfig(src, rel)
	if diags.HasErrors() {
		x.warnings = append(x.warnings, fmt.Sprintf("%s: %s", rel, firstError(diags)))
	}
	if hf == nil {
		return
	}
	body, ok := hf.Body.(*hclsyntax.Body)
	if !ok || body == nil {
		return
	}
	comments := lexComments(src, rel)
	for _, b := range body.Blocks {
		x.block(f, b, src, comments)
	}
}

// parseConfig is hclsyntax.ParseConfig, which must not stop the extraction
// even if it panics on hostile input.
func parseConfig(src []byte, rel string) (hf *hcl.File, diags hcl.Diagnostics) {
	defer func() {
		if r := recover(); r != nil {
			hf, diags = nil, hcl.Diagnostics{{Severity: hcl.DiagError, Summary: "parser failed"}}
		}
	}()
	return hclsyntax.ParseConfig(src, rel, hcl.InitialPos)
}

func firstError(diags hcl.Diagnostics) string {
	for _, d := range diags {
		if d.Severity == hcl.DiagError {
			if d.Subject != nil {
				return fmt.Sprintf("line %d: %s", d.Subject.Start.Line, d.Summary)
			}
			return d.Summary
		}
	}
	return "parse error"
}

// block adds the node or nodes a top-level block declares.
func (x *extraction) block(f *file, b *hclsyntax.Block, src []byte, comments []comment) {
	var (
		kind, addr, name string
		sig              = header(b)
	)
	switch {
	case b.Type == "resource" && len(b.Labels) == 2:
		kind, addr, name = "resource", b.Labels[0]+"."+b.Labels[1], b.Labels[0]+"."+b.Labels[1]
	case b.Type == "data" && len(b.Labels) == 2:
		kind, addr, name = "data", "data."+b.Labels[0]+"."+b.Labels[1], b.Labels[0]+"."+b.Labels[1]
	case b.Type == "module" && len(b.Labels) == 1:
		kind, addr, name = "module_call", "module."+b.Labels[0], b.Labels[0]
	case b.Type == "variable" && len(b.Labels) == 1:
		kind, addr, name = "variable", "var."+b.Labels[0], b.Labels[0]
		if t, ok := b.Body.Attributes["type"]; ok {
			sig += " { type = " + exprText(src, t.Expr) + " }"
		}
	case b.Type == "output" && len(b.Labels) == 1:
		kind, addr, name = "output", "output."+b.Labels[0], b.Labels[0]
	case b.Type == "provider" && len(b.Labels) == 1:
		name = b.Labels[0]
		if alias := literalString(b.Body.Attributes["alias"]); alias != "" {
			name += "." + alias
		}
		kind, addr = "provider", "provider."+name
	case b.Type == "locals" && len(b.Labels) == 0:
		attrs := sortedAttrs(b.Body)
		for _, a := range attrs {
			key := f.dir + "::local." + a.Name
			n := codegraph.Node{Key: key, Kind: "local", Name: a.Name, QualifiedName: "local." + a.Name,
				StartLine: a.SrcRange.Start.Line, EndLine: a.SrcRange.End.Line,
				Signature: clip("local."+a.Name, maxSignature),
				Summary:   commentAbove(comments, a.SrcRange.Start.Line)}
			if x.node(f, n) {
				f.blocks = append(f.blocks, block{key: key, kind: "local", attr: a})
			}
		}
		return
	default:
		return // terraform, moved, import, check, removed and unknown blocks
	}
	key := f.dir + "::" + addr
	n := codegraph.Node{Key: key, Kind: kind, Name: name, QualifiedName: addr,
		StartLine: b.TypeRange.Start.Line, EndLine: b.CloseBraceRange.End.Line,
		Signature: clip(flatten(sig), maxSignature)}
	if kind == "variable" || kind == "output" || kind == "module_call" {
		n.Summary = clip(flatten(literalString(b.Body.Attributes["description"])), maxSummary)
	}
	if n.Summary == "" {
		n.Summary = commentAbove(comments, b.TypeRange.Start.Line)
	}
	bl := block{key: key, kind: kind, body: b.Body}
	if kind == "resource" && b.Labels[0] == "helm_release" {
		bl.chart = b.Body.Attributes["chart"]
	}
	if kind == "module_call" {
		s := literalString(b.Body.Attributes["source"])
		if dir, ok := localSource(f.dir, s); ok {
			bl.source = dir
			n.Attrs = map[string]any{"source": s}
		} else if registrySource.MatchString(s) {
			n.Attrs = map[string]any{"source": s}
		}
	}
	if x.node(f, n) {
		f.blocks = append(f.blocks, bl)
		if bl.source != "" {
			x.sources[key] = bl.source
		}
	}
}

// node adds n to f unless its key is taken: Terraform rejects duplicate
// blocks, except in override files, which merge into the first.
func (x *extraction) node(f *file, n codegraph.Node) bool {
	if x.keys[n.Key] {
		return false
	}
	x.keys[n.Key] = true
	f.out.Nodes = append(f.out.Nodes, n)
	f.out.Edges = append(f.out.Edges, codegraph.Edge{Src: f.rel, Dst: n.Key, Kind: "contains",
		Provenance: codegraph.ProvenanceExtracted, Confidence: confidence, Line: n.StartLine})
	return true
}

// moduleNodes adds a terraform_module node per directory, in its lexically
// first file, containing every file of the directory.
func (x *extraction) moduleNodes() {
	first := map[string]*file{}
	for _, f := range x.files {
		if first[f.dir] == nil {
			first[f.dir] = f
		}
	}
	for _, f := range x.files {
		owner := first[f.dir]
		key := f.dir + "::module"
		if !x.modules[f.dir] {
			name := path.Base(f.dir)
			if f.dir == "." {
				name = "root"
			}
			x.keys[key], x.modules[f.dir] = true, true
			owner.out.Nodes = append(owner.out.Nodes, codegraph.Node{Key: key, Kind: "terraform_module", Name: name, QualifiedName: f.dir})
		}
		owner.out.Edges = append(owner.out.Edges, codegraph.Edge{Src: key, Dst: f.rel, Kind: "contains",
			Provenance: codegraph.ProvenanceExtracted, Confidence: confidence})
	}
}

// edges resolves f's references and returns its sorted output.
func (x *extraction) edges(f *file) codegraph.File {
	for _, b := range f.blocks {
		r := resolver{x: x, f: f, b: b}
		if b.attr != nil {
			r.expr(b.attr.Expr, nil)
		} else {
			r.body(b.body, nil, true)
		}
		if b.chart != nil {
			if p, ok := localChart(f.dir, b.chart.Expr); ok {
				r.ref(path.Join(p, "Chart.yaml"), b.chart.SrcRange.Start.Line)
			}
		}
		if b.source != "" && x.modules[b.source] {
			line := 0
			if a := b.body.Attributes["source"]; a != nil {
				line = a.SrcRange.Start.Line
			}
			r.add(b.source+"::module", "imports", line)
		}
	}
	slices.SortFunc(f.out.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(f.out.Edges, func(a, b codegraph.Edge) int {
		if c := strings.Compare(a.Src, b.Src); c != 0 {
			return c
		}
		if c := strings.Compare(a.Dst, b.Dst); c != 0 {
			return c
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return f.out
}

// resolver turns one block's traversals into edges.
type resolver struct {
	x *extraction
	f *file
	b block
}

// metaRoots are traversal roots that never name a module object.
var metaRoots = map[string]bool{"each": true, "count": true, "self": true, "path": true, "terraform": true,
	"ephemeral": true}

// body walks a block body. top is true for the declaring block itself,
// whose meta-arguments get special treatment. iterators are the dynamic
// block iterators in scope.
func (r *resolver) body(b *hclsyntax.Body, iterators []string, top bool) {
	if b == nil {
		return
	}
	for _, a := range sortedAttrs(b) {
		switch {
		case top && a.Name == "provider" && (r.b.kind == "resource" || r.b.kind == "data"):
			for _, t := range a.Expr.Variables() {
				r.provider(t)
			}
		case top && a.Name == "providers" && r.b.kind == "module_call":
			if obj, ok := a.Expr.(*hclsyntax.ObjectConsExpr); ok {
				for _, item := range obj.Items {
					for _, t := range item.ValueExpr.Variables() {
						r.provider(t)
					}
				}
			}
		case top && a.Name == "source" && r.b.kind == "module_call":
		default:
			r.expr(a.Expr, iterators)
		}
	}
	for _, nb := range b.Blocks {
		switch {
		case nb.Type == "lifecycle":
			// ignore_changes names the block's own attributes.
			for _, a := range sortedAttrs(nb.Body) {
				if a.Name != "ignore_changes" {
					r.expr(a.Expr, iterators)
				}
			}
			for _, lb := range nb.Body.Blocks {
				r.body(lb.Body, iterators, false)
			}
		case nb.Type == "dynamic" && len(nb.Labels) == 1:
			it := nb.Labels[0]
			if a := nb.Body.Attributes["iterator"]; a != nil {
				if t, d := hcl.AbsTraversalForExpr(a.Expr); !d.HasErrors() && len(t) == 1 {
					it = t.RootName()
				}
			}
			r.body(nb.Body, append(slices.Clone(iterators), it), false)
		default:
			r.body(nb.Body, iterators, false)
		}
	}
}

func (r *resolver) expr(e hclsyntax.Expression, iterators []string) {
	for _, t := range e.Variables() {
		if !slices.Contains(iterators, t.RootName()) {
			r.traversal(t)
		}
	}
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		if c, ok := n.(*hclsyntax.FunctionCallExpr); ok && fileFuncs[c.Name] && len(c.Args) > 0 {
			if p, _, ok := pathArg(r.f.dir, c.Args[0]); ok {
				r.ref(p, c.NameRange.Start.Line)
			}
		}
		return nil
	})
}

// fileFuncs read a file named by their first argument. fileset takes a
// directory and a pattern, and is not a reference to one file.
var fileFuncs = map[string]bool{"file": true, "templatefile": true, "filebase64": true, "filemd5": true,
	"filesha1": true, "filesha256": true, "filesha512": true, "filebase64sha256": true, "filebase64sha512": true}

// ref records a reference to a repository file for extract.Link.
func (r *resolver) ref(p string, line int) {
	r.x.refs = append(r.x.refs, extract.Ref{Src: r.b.key, Kind: "references", Line: line, Path: p})
}

// pathArg resolves a path expression to a repository path: a literal
// string, relative to the module directory, or literals after a leading
// path.module (the module directory) or path.root (the root module, ".").
// Anything else is not a static path. scoped reports a path.* prefix.
func pathArg(dir string, e hclsyntax.Expression) (p string, scoped, ok bool) {
	var (
		base = dir
		lit  strings.Builder
	)
	parts := []hclsyntax.Expression{e}
	if t, isTemplate := e.(*hclsyntax.TemplateExpr); isTemplate {
		parts = t.Parts
	}
	for i, part := range parts {
		switch v := part.(type) {
		case *hclsyntax.ScopeTraversalExpr:
			names := attrNames(v.Traversal)
			if i != 0 || len(v.Traversal) != 2 || v.Traversal.RootName() != "path" || len(names) != 1 {
				return "", false, false
			}
			switch names[0] {
			case "module":
			case "root":
				base = "."
			default:
				return "", false, false
			}
			scoped = true
		case *hclsyntax.LiteralValueExpr:
			if v.Val.Type() != cty.String || v.Val.IsNull() {
				return "", false, false
			}
			lit.WriteString(v.Val.AsString())
		default:
			return "", false, false
		}
	}
	s := lit.String()
	if scoped {
		s = strings.TrimPrefix(s, "/")
	} else if strings.HasPrefix(s, "/") {
		return "", false, false // absolute
	}
	if s == "" || strings.ContainsAny(s, "\\*?[") {
		return "", false, false
	}
	p = path.Join(base, s)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", false, false
	}
	return p, scoped, true
}

// localChart resolves a helm_release chart that is a local path, rather
// than a repository chart name: path.module- or path.root-relative, or a
// literal "./" or "../" path.
func localChart(dir string, e hclsyntax.Expression) (string, bool) {
	p, scoped, ok := pathArg(dir, e)
	if !ok || scoped {
		return p, ok
	}
	if t, isTemplate := e.(*hclsyntax.TemplateExpr); isTemplate && t.IsStringLiteral() {
		if lv, isLit := t.Parts[0].(*hclsyntax.LiteralValueExpr); isLit {
			s := lv.Val.AsString()
			return p, strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../")
		}
	}
	return "", false
}

// traversal adds the edges one reference gives.
func (r *resolver) traversal(t hcl.Traversal) {
	root := t.RootName()
	if metaRoots[root] {
		return
	}
	names := attrNames(t)
	line := t.SourceRange().Start.Line
	switch root {
	case "var", "local":
		if len(names) >= 1 {
			r.add(r.f.dir+"::"+root+"."+names[0], "references", line)
		}
	case "data":
		if len(names) >= 2 {
			r.add(r.f.dir+"::data."+names[0]+"."+names[1], "references", line)
		}
	case "module":
		if len(names) < 1 {
			return
		}
		call := r.f.dir + "::module." + names[0]
		r.add(call, "references", line)
		if len(names) >= 2 {
			if src := r.x.sources[call]; src != "" {
				r.add(src+"::output."+names[1], "references", line)
			}
		}
	default:
		if len(names) >= 1 {
			r.add(r.f.dir+"::"+root+"."+names[0], "references", line)
		}
	}
}

// provider adds an edge for a provider reference: aws or aws.west.
func (r *resolver) provider(t hcl.Traversal) {
	key := r.f.dir + "::provider." + t.RootName()
	if names := attrNames(t); len(names) >= 1 {
		key += "." + names[0]
	}
	r.add(key, "references", t.SourceRange().Start.Line)
}

// add records an edge to an emitted key, keeping the earliest line.
func (r *resolver) add(dst, kind string, line int) {
	if dst == r.b.key || !r.x.keys[dst] {
		return
	}
	id := [3]string{r.b.key, dst, kind}
	if i, ok := r.f.edgeSeen[id]; ok {
		if e := &r.f.out.Edges[i]; line < e.Line {
			e.Line = line
		}
		return
	}
	r.f.edgeSeen[id] = len(r.f.out.Edges)
	r.f.out.Edges = append(r.f.out.Edges, codegraph.Edge{Src: r.b.key, Dst: dst, Kind: kind,
		Provenance: codegraph.ProvenanceExtracted, Confidence: confidence, Line: line})
}

// attrNames are the attribute steps after a traversal's root, skipping
// index steps (module.vpc[0].id gives vpc, id).
func attrNames(t hcl.Traversal) []string {
	var names []string
	for _, s := range t[1:] {
		switch v := s.(type) {
		case hcl.TraverseAttr:
			names = append(names, v.Name)
		case hcl.TraverseIndex, hcl.TraverseSplat:
		default:
			return names
		}
	}
	return names
}

// localSource resolves a module source that is a local path ("./x",
// "../x") to a repository directory.
func localSource(dir, s string) (string, bool) {
	if !strings.HasPrefix(s, "./") && !strings.HasPrefix(s, "../") {
		return "", false
	}
	p := path.Join(dir, s)
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	return p, true
}

// registrySource matches registry module addresses ("hashicorp/consul/aws",
// "app.terraform.io/org/name/aws", optionally with a //subdir), which carry
// no credentials. Other sources (git, http, s3) can, and are not kept.
var registrySource = regexp.MustCompile(`^(?:[a-z0-9.-]+/)?[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9][A-Za-z0-9_-]*/[a-z0-9]+(?://[A-Za-z0-9_./-]+)?$`)

// header is the block's type and labels.
func header(b *hclsyntax.Block) string {
	var s strings.Builder
	s.WriteString(b.Type)
	for _, l := range b.Labels {
		s.WriteString(` "` + l + `"`)
	}
	return s.String()
}

// literalString is a's value when it is a constant string.
func literalString(a *hclsyntax.Attribute) string {
	if a == nil || len(a.Expr.Variables()) > 0 {
		return ""
	}
	v, diags := a.Expr.Value(nil)
	if diags.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
		return ""
	}
	return v.AsString()
}

func exprText(src []byte, e hclsyntax.Expression) string {
	r := e.Range()
	if r.Start.Byte < 0 || r.End.Byte > len(src) || r.Start.Byte > r.End.Byte {
		return ""
	}
	return flatten(string(src[r.Start.Byte:r.End.Byte]))
}

func sortedAttrs(b *hclsyntax.Body) []*hclsyntax.Attribute {
	attrs := make([]*hclsyntax.Attribute, 0, len(b.Attributes))
	for _, a := range b.Attributes {
		attrs = append(attrs, a)
	}
	slices.SortFunc(attrs, func(a, b *hclsyntax.Attribute) int { return a.SrcRange.Start.Byte - b.SrcRange.Start.Byte })
	return attrs
}

// comment is a comment on lines of its own.
type comment struct {
	start, end int
	text       string
}

// lexComments finds the comments that do not trail code on their line.
func lexComments(src []byte, rel string) []comment {
	toks, _ := hclsyntax.LexConfig(src, rel, hcl.InitialPos)
	var (
		out      []comment
		codeLine int // last line holding a non-comment token
	)
	for _, t := range toks {
		switch t.Type {
		case hclsyntax.TokenNewline, hclsyntax.TokenEOF:
			continue
		case hclsyntax.TokenComment:
			start := t.Range.Start.Line
			if start == codeLine {
				continue
			}
			body := strings.TrimRight(string(t.Bytes), "\r\n")
			end := start + strings.Count(body, "\n")
			out = append(out, comment{start: start, end: end, text: commentText(body)})
		default:
			codeLine = t.Range.End.Line
		}
	}
	return out
}

// commentAbove is the comment block ending on the line before line.
func commentAbove(cs []comment, line int) string {
	i := slices.IndexFunc(cs, func(c comment) bool { return c.end == line-1 })
	if i < 0 {
		return ""
	}
	j := i
	for j > 0 && cs[j-1].end == cs[j].start-1 {
		j--
	}
	var parts []string
	for _, c := range cs[j : i+1] {
		parts = append(parts, c.text)
	}
	return clip(flatten(strings.Join(parts, " ")), maxSummary)
}

func commentText(s string) string {
	switch {
	case strings.HasPrefix(s, "#"):
		return strings.TrimPrefix(s, "#")
	case strings.HasPrefix(s, "//"):
		return strings.TrimPrefix(s, "//")
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "/*"), "*/")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(strings.TrimSpace(l), "*")
	}
	return strings.Join(lines, " ")
}

func lineCount(src []byte) int {
	n := 1
	for i, c := range src {
		if c == '\n' && i+1 < len(src) {
			n++
		}
	}
	return n
}

func flatten(s string) string { return strings.Join(strings.Fields(s), " ") }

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
