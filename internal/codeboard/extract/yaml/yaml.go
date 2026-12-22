// Package yaml extracts YAML files, and OpenAPI documents in YAML or JSON,
// into the code graph. Every YAML file gets a file node, so links into it
// resolve; recognised documents get more:
//
//   - OpenAPI (a top-level `openapi` 3.x or `swagger` 2.0 key): operation
//     and component nodes keyed by JSON Pointer
//     (`api/openapi.yaml::/components/schemas/User`), with `$ref`s as
//     references. JSON files are claimed only when they are OpenAPI.
//   - GitHub Actions workflows (`.github/workflows/*`) and actions
//     (`action.yml`): job and step nodes, `needs`, local `uses:` and
//     repository scripts that steps run.
//   - Docker Compose files: service nodes, `depends_on`, `extends`, and the
//     Dockerfiles, env files and bind mounts they name.
//   - Kubernetes manifests: a node per object, linked by name to the
//     ConfigMaps, Secrets, claims, service accounts, roles and services it
//     uses; kustomization.yaml resources and patches are imports.
//     CustomResourceDefinitions' version schemas and properties are schema
//     and field nodes, linked to the Go types they were generated from;
//     custom resources reference their CRD.
//   - Helm charts: a Chart.yaml chart node and its `file://` dependencies;
//     values.yaml keys as value nodes; templates' {{define}} blocks, the
//     templates they include and the values keys they read.
//
// Only names, kinds, keys, signatures and documentation (descriptions,
// summaries) leave the client: never values, which in YAML are often
// configuration or secrets. Files that do not parse, such as Jinja
// templates, get a file node only. See
// docs/decisions/extraction-coverage.md.
package yaml

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const (
	// MaxSource is the largest file parsed; larger ones are skipped with a
	// warning.
	MaxSource    = 4 << 20
	maxSummary   = 1000
	maxSignature = 300
	maxName      = 1024
	maxQual      = 2048
	confCertain  = 100
	confUnique   = 60
	confAmbig    = 25
	maxAmbiguous = 3
	// maxDepth bounds recursion into nested YAML.
	maxDepth = 256
)

// Extractor is the YAML and OpenAPI extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "yaml" }

// Extract implements extract.Extractor. Run alone, path references resolve
// only to this extractor's files and bare file nodes; extract.Extract
// resolves them against every extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, warnings, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), warnings, nil
}

func isYAML(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".yaml" || ext == ".yml"
}

func isJSON(name string) bool { return strings.ToLower(path.Ext(name)) == ".json" }

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool { return isYAML(n) || isJSON(n) || isTemplateName(path.Base(n)) },
		func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	var charts []string // directories holding a Chart.yaml
	for _, p := range paths {
		if path.Base(p) == "Chart.yaml" {
			charts = append(charts, path.Dir(p))
		}
	}
	c := &corpus{fsys: fsys, byPath: map[string]*doc{}, k8sIndex: map[string][]*k8sObj{},
		templates: map[string][]*k8sObj{}, crds: map[string][]*k8sObj{}, deps: map[string][]string{},
		depNames: map[string][]string{}, charts: map[string][]string{}}
	var warnings []string
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		chart := chartOf(rel, charts)
		if chart == "" && !isYAML(rel) && !isJSON(rel) {
			continue // a .tpl or NOTES.txt outside a chart
		}
		jsonFile := isJSON(rel)
		if len(src) > MaxSource {
			// Large JSON is mostly data or lock files; warn only for what
			// looks like an OpenAPI document.
			if !jsonFile || sniffOpenAPI(src[:4096]) {
				warnings = append(warnings, fmt.Sprintf("%s: skipped, larger than %d bytes", rel, MaxSource))
			}
			continue
		}
		if jsonFile {
			if !sniffOpenAPI(src) {
				continue
			}
			// JSON strings cannot hold raw tabs, so tabs are only
			// whitespace, which YAML does not always accept.
			src = bytes.ReplaceAll(src, []byte{'\t'}, []byte{' '})
		}
		var docs []*goyaml.Node
		ok := utf8.Valid(src) && chart == ""
		if ok {
			docs, ok = parse(src)
		}
		if jsonFile && (!ok || len(docs) == 0 || !isOpenAPI(docs[0])) {
			continue // other JSON is left to a JSON extractor
		}
		d := newDoc(rel, src)
		c.docs = append(c.docs, d)
		c.byPath[rel] = d
		if ok {
			c.classify(d, docs)
		}
		if chart != "" && utf8.Valid(src) {
			d.helmTemplate(chart, src)
		}
	}
	c.resolve()
	files := make([]codegraph.File, 0, len(c.docs))
	var refs []extract.Ref
	for _, d := range c.docs {
		files = append(files, d.finish())
		refs = append(refs, d.refs...)
		if d.capped {
			warnings = append(warnings, fmt.Sprintf("%s: more than %d nodes, the rest dropped", d.rel, codegraph.MaxNodesPerFile))
		}
		if d.cut {
			warnings = append(warnings, fmt.Sprintf("%s: CRD properties nested deeper than %d levels dropped", d.rel, maxSchemaDepth))
		}
	}
	return files, refs, warnings, nil
}

// ClaimsJSON reports whether this extractor emits a JSON file (an OpenAPI
// or Swagger document), so a JSON extractor leaves it alone.
func ClaimsJSON(src []byte) bool {
	if len(src) > MaxSource || !sniffOpenAPI(src) || !utf8.Valid(src) {
		return false
	}
	docs, ok := parse(bytes.ReplaceAll(src, []byte{'\t'}, []byte{' '}))
	return ok && len(docs) > 0 && isOpenAPI(docs[0])
}

func sniffOpenAPI(b []byte) bool {
	return bytes.Contains(b, []byte(`"openapi"`)) || bytes.Contains(b, []byte(`"swagger"`))
}

// parse decodes every document of a stream; ok is false if any fails.
func parse(src []byte) (docs []*goyaml.Node, ok bool) {
	defer func() {
		if recover() != nil {
			docs, ok = nil, false
		}
	}()
	dec := goyaml.NewDecoder(bytes.NewReader(src))
	for {
		var n goyaml.Node
		err := dec.Decode(&n)
		if err != nil {
			return docs, errors.Is(err, io.EOF)
		}
		if n.Kind == goyaml.DocumentNode && len(n.Content) == 1 {
			docs = append(docs, n.Content[0])
		}
	}
}

// corpus is every file being extracted, for resolution across files.
type corpus struct {
	fsys     fs.FS
	docs     []*doc
	byPath   map[string]*doc
	k8s      []*k8sObj
	k8sIndex map[string][]*k8sObj // "Kind/name"
	// templates are Gatekeeper ConstraintTemplates by the constraint
	// kind they declare.
	templates map[string][]*k8sObj
	// crds are CustomResourceDefinitions by "group/Kind".
	crds map[string][]*k8sObj
	// deps are each chart directory's file:// dependency directories.
	deps map[string][]string
	// depNames are each chart directory's other dependencies' names, and
	// charts the chart directories by name, to find a dependency fetched
	// from a repository that the corpus also holds (a chart monorepo).
	depNames, charts map[string][]string
	kusts            []*kust
}

// helmValuesName are a chart's values files (values.yaml,
// values-prod.yaml).
var helmValuesName = regexp.MustCompile(`^values(?:[.-][A-Za-z0-9_.-]+)?\.ya?ml$`)

// classify extracts each recognised document of d.
func (c *corpus) classify(d *doc, docs []*goyaml.Node) {
	d.c = c
	base := path.Base(d.rel)
	for _, root := range docs {
		if root.Kind != goyaml.MappingNode {
			continue
		}
		switch {
		case isOpenAPI(root):
			d.openAPI(root)
		case path.Dir(d.rel) == ".github/workflows" && get(root, "jobs") != nil:
			d.workflow(root)
		case (base == "action.yml" || base == "action.yaml") && get(root, "runs") != nil:
			d.action(root)
		case isComposeName(base) && get(root, "services") != nil:
			d.compose(root)
		case base == "kustomization.yaml" || base == "kustomization.yml":
			d.kustomization(root)
		case base == "Chart.yaml":
			d.chart(root)
		case isRuleFile(root) && strOf(root, "kind") == "":
			d.promRules(d.rel, d.rel+"::", get(root, "groups"))
		case strings.HasPrefix(strOf(root, "apiVersion"), "skaffold/"):
			d.skaffold(root)
		case helmValuesName.MatchString(base) && d.c.firstFile(path.Dir(d.rel), "Chart.yaml") != "":
			d.helmValues(root)
			d.valueNodes(root)
		case strOf(root, "apiVersion") == "" && strOf(root, "kind") == "":
			d.configKeys(root)
		default:
			c.k8sDoc(d, root, 0)
		}
	}
}

func (c *corpus) resolve() {
	c.resolveOpenAPI()
	c.resolveCompose()
	c.resolveKustomize()
	c.resolveK8s()
	c.resolveHelm()
}

// doc is one file being extracted.
type doc struct {
	c      *corpus
	rel    string
	lang   string
	lines  int
	nodes  []codegraph.Node
	index  map[string]int // key -> nodes index
	edges  map[[3]string]codegraph.Edge
	refs   []extract.Ref
	capped bool
	cut    bool // a CRD schema nested deeper than maxSchemaDepth

	apiRefs  []apiRef
	services map[string]bool
	objects  map[string]bool // Compose top-level objects: "networks.backend"
	deps     []pending
	helm     *helmTmpl // a chart template, until resolveHelm
}

// pending is a name reference resolved once every file is read.
type pending struct {
	src, name string
	line      int
}

func newDoc(rel string, src []byte) *doc {
	lines := bytes.Count(src, []byte{'\n'})
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	d := &doc{rel: rel, lang: "yaml", lines: max(lines, 1), index: map[string]int{}, edges: map[[3]string]codegraph.Edge{}}
	d.node(codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: d.lines})
	return d
}

// node adds n unless its key exists, and reports whether it did.
func (d *doc) node(n codegraph.Node) bool {
	if _, dup := d.index[n.Key]; dup || n.Name == "" {
		return false
	}
	if len(d.nodes) >= codegraph.MaxNodesPerFile {
		d.capped = true
		return false
	}
	n.Name = clip(n.Name, maxName)
	n.QualifiedName = clip(n.QualifiedName, maxQual)
	n.Signature = clip(n.Signature, maxSignature)
	n.Summary = clip(n.Summary, maxSummary)
	n.StartLine = min(max(n.StartLine, 1), d.lines)
	n.EndLine = min(max(n.EndLine, n.StartLine), d.lines)
	d.index[n.Key] = len(d.nodes)
	d.nodes = append(d.nodes, n)
	return true
}

func (d *doc) has(key string) bool { _, ok := d.index[key]; return ok }

func codegraphNode(key, kind, name, qual, sig, sum string, start, end int) codegraph.Node {
	return codegraph.Node{Key: key, Kind: kind, Name: name, QualifiedName: qual, Signature: sig, Summary: sum,
		StartLine: start, EndLine: end}
}

// child adds a node contained by parent.
func (d *doc) child(parent string, n codegraph.Node) bool {
	if !d.node(n) {
		return false
	}
	d.edge(parent, n.Key, "contains", codegraph.ProvenanceExtracted, confCertain, n.StartLine)
	return true
}

// edge adds src -> dst, keeping the strongest duplicate.
func (d *doc) edge(src, dst, kind, prov string, conf, line int) {
	if src == dst {
		return
	}
	id := [3]string{src, dst, kind}
	if prev, ok := d.edges[id]; ok && (prev.Confidence > conf || prev.Confidence == conf && prev.Line <= line) {
		return
	}
	d.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line}
}

// envSets links src to the environment variables an env: block sets: a
// mapping's keys, or a sequence of NAME=value strings or {name: NAME}
// entries (Kubernetes). Only names are kept, never values.
func (d *doc) envSets(src string, v *goyaml.Node) {
	v = deref(v)
	if v == nil {
		return
	}
	set := func(name string, line int) {
		if extract.EnvName(name) {
			d.edge(src, extract.EnvKey(name), extract.EnvSets, codegraph.ProvenanceExtracted, confCertain, line)
		}
	}
	switch v.Kind {
	case goyaml.MappingNode:
		for _, p := range pairs(v) {
			set(p.k.Value, p.k.Line)
		}
	case goyaml.SequenceNode:
		for _, it := range items(v) {
			switch it.Kind {
			case goyaml.ScalarNode:
				name, _, _ := strings.Cut(it.Value, "=")
				set(name, it.Line)
			case goyaml.MappingNode:
				if n, ok := str(get(it, "name")); ok {
					set(n, it.Line)
				}
			}
		}
	}
}

// ref adds a path reference for the linker.
func (d *doc) ref(src, kind, target, frag string, line int) {
	d.refs = append(d.refs, extract.Ref{Src: src, Kind: kind, Line: line, Path: target, Fragment: frag})
}

func (d *doc) finish() codegraph.File {
	f := codegraph.File{Path: d.rel, Language: d.lang, Nodes: d.nodes}
	slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	for _, e := range d.edges {
		f.Edges = append(f.Edges, e)
	}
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

// fsPath resolves a filesystem path written in the file from, relative to
// its directory, to a repository path. ok is false for absolute and home
// paths, URLs, variables and paths that leave the repository.
func fsPath(from, p string) (string, bool) {
	return joinPath(path.Dir(from), p)
}

// rootPath resolves a GitHub Actions `./` path, relative to the repository
// root.
func rootPath(p string) (string, bool) {
	if !strings.HasPrefix(p, "./") && p != "." {
		return "", false
	}
	return joinPath(".", p)
}

func joinPath(dir, p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.HasPrefix(p, "git@") ||
		strings.ContainsAny(p, "$\n\\") || strings.Contains(p, "://") || strings.Contains(p, "{{") {
		return "", false
	}
	t := path.Join(dir, p)
	if t == "." || t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

// isDir reports whether p is a directory of the corpus.
func (c *corpus) isDir(p string) bool {
	st, err := fs.Stat(c.fsys, p)
	return err == nil && st.IsDir()
}

// firstFile is the first of names in dir that is a file, or "".
func (c *corpus) firstFile(dir string, names ...string) string {
	for _, n := range names {
		p := path.Join(dir, n)
		if st, err := fs.Stat(c.fsys, p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// firstParagraph is s's first paragraph with whitespace collapsed.
func firstParagraph(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i]
	}
	return strings.Join(strings.Fields(s), " ")
}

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

// pick resolves a name among candidate keys: one is the given provenance's
// edge, two or three are ambiguous, more are none.
func pick(d *doc, src string, cands []string, prov string, conf, line int) {
	switch {
	case len(cands) == 1:
		d.edge(src, cands[0], "references", prov, conf, line)
	case len(cands) > 1 && len(cands) <= maxAmbiguous:
		for _, k := range cands {
			d.edge(src, k, "references", codegraph.ProvenanceAmbiguous, confAmbig, line)
		}
	}
}
