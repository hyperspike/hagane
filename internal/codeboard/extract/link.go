package extract

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Ref is a reference an extractor cannot resolve on its own, because its
// target may be another extractor's node: a document linking to code, or a
// page loading a stylesheet. Extract resolves refs once every extractor has
// run. See docs/decisions/extraction-coverage.md.
type Ref struct {
	// Src is the key of the referring node.
	Src string
	// Kind is the edge kind, e.g. "references" or "imports".
	Kind string
	// Line is where the reference is, in Src's file.
	Line int
	// Path is a clean repository-relative target, a file or directory.
	// Fragment, optional, is a GitHub line anchor ("L40", "L40-L52") or a
	// key suffix: Path "docs/a.md" with Fragment "usage" names the node
	// "docs/a.md::usage".
	Path, Fragment string
	// Span, instead of Path, is code text that may name a symbol
	// ("extract.Extractor", "net::Conn") or a repository path. With
	// NodeKind, only nodes of that kind match (an rpc named by convention:
	// "PetService.GetPet").
	Span string
	// Prose, with Span, marks a span a person wrote (a document's code
	// span, a comment) rather than one code builds: it may also be a bare
	// file name ("mixedpath.go") or a single identifier shaped like code
	// ("ShortestPath", "graph_path"), which resolve only to the one node
	// they can mean (docs/decisions/extraction-coverage.md, "Bare names in
	// prose"). Hint is text around it: a directory it names picks
	// among files of that name ("the Go `inspect` package's scan.go").
	Prose bool
	Hint  string
	// Env, instead of Path or Span, is a mention of an environment
	// variable. It resolves only to a variable some extractor linked (see
	// EnvKey).
	Env string
	// Command, instead of a path, is a shell command line ("voucher admin
	// rotate --dry-run"): it resolves to the deepest program command
	// (CommandKind) its words reach, from a command whose name is the
	// program, through subcommand names, skipping flags and arguments.
	// One match is inferred, more ambiguous.
	Command string
	// ConfigKey, instead of Path or Span, is a configuration key ("a.b")
	// a configuration file sets or a document mentions. It resolves only
	// to a key some extractor linked (see ConfigKey), inferred.
	ConfigKey string
	// NodeKind and Name, instead of the above, name every node of that
	// kind with that name, in any file: a Kconfig symbol (kind "config")
	// defined once per architecture. Each is an extracted edge (inferred
	// with Inferred). NodeKind may list kinds separated by "|".
	NodeKind, Name string
	// Unique, with NodeKind and Name, links by name alone: the only match
	// is inferred, two or three are ambiguous, more are no edge (a class
	// diagram's class, an ER entity).
	Unique bool
	// Sole, with Unique, links only a single match: more are no edge (a
	// diagram label that is one word).
	Sole bool
	// Context, with Path a Dockerfile and no Kind, declares a directory the
	// Dockerfile is built with (a Make, Just or Bash `docker build`, a
	// Compose `build.context`). It adds no edge.
	Context string
	// Image, with Path a Dockerfile and no Kind, declares an image the
	// Dockerfile builds (`docker build -t`, a Compose service with build
	// and image, docker/build-push-action tags). With Kind and no Path,
	// it is an image a container runs: it references the Dockerfiles
	// that build that repository (ImageRepo), inferred.
	Image string
	// APIType, with no Kind, declares Src as the Go type of a Kubernetes
	// API type, "group/version/Kind" (a struct in a package with a
	// +groupName marker). With Kind, Src is that API type's schema (a
	// CustomResourceDefinition version): it links to the declared types,
	// nearest first, extracted.
	APIType string
	// CSymbol, instead of a path, is a linker symbol an assembly file
	// defines or calls: with Kind "defines", it links to the C and C++
	// prototypes of that name (attrs.declaration); with "calls", to the
	// function definitions. A leading underscore is also tried without
	// it (32-bit Windows and macOS decorate C names). One match is
	// inferred, two or three ambiguous; of several, those nearest Src.
	CSymbol string
	// Metric, instead of a path, is a Prometheus metric: Kind "defines"
	// where code defines it, "references" where PromQL selects it (see
	// metrics.go).
	Metric string
	// Table, instead of a path, makes Src an ORM model mapped to that
	// table, "schema.name" or "name": it references the table or view
	// the corpus defines, and stands in for it when none does (see
	// orm.go).
	Table string
	// Exact: a Fragment that names no node drops the ref rather than
	// falling back to Path's own node.
	Exact bool
	// Dockerfile, with Path, makes Path relative to that Dockerfile's
	// build context (a COPY source): resolved against each declared
	// context, extracted, else against the Dockerfile's directory and then
	// the repository root, inferred.
	Dockerfile string
	// Inferred, with Path or NodeKind and Name, makes the edge inferred
	// rather than extracted:
	// the path was reached by a convention, not stated (a go:embed of a
	// Vite project's build output, which links to the project).
	Inferred bool
	// Route, instead of a path, span or name, is an HTTP request a client
	// makes: "GET /api/users/*", with * for a segment computed at run time.
	// It resolves to the route node (a Go handler registration, kind
	// "route") or OpenAPI operation (kind "operation") whose method and
	// path pattern it matches: the best match inferred, two or three
	// equally good ones ambiguous.
	Route string
	// Qualified, instead of a path, span or name, names every node with
	// that qualified name (and of NodeKind, when set): a protobuf rpc by
	// its full name, "codeboard.v1.GraphService.Ingest", from the code
	// generated for it. Each is an extracted edge (inferred with
	// Inferred). NodeKind may list kinds separated by "|".
	Qualified string
	// Nearest, with Qualified, keeps only the matches nearest Src: in its
	// file, else its directory, else the nearest ancestor's subtree (a
	// Rego package copied into every policy bundle). Matches in one
	// directory are extracted; two or three directories ambiguous; more
	// are no edge.
	Nearest bool
	// Latest, with Qualified or NodeKind and Name, takes matches that share
	// a qualified name for one object defined again (a view a later
	// migration re-creates) and keeps only the one in the lexically last
	// file, as the SQL extractor resolves its own names.
	Latest bool
	// Fixture, instead of a path, is a test fixture a test names: a file
	// or directory under a testdata directory, which extraction otherwise
	// skips. A file links to a bare file node for it, extracted; a
	// directory to each of its files, inferred, unless it holds more than
	// maxFixtureFiles. So graph_affected on a fixture finds its tests.
	Fixture string
	// Dep is a dependency fact (dependencies.go). With Src a manifest's
	// node and Kind, the manifest declares it: Src imports the dependency
	// node. With Dep.From and Kind, a lockfile says one dependency depends
	// on another. Either may carry a locked version; every Dep makes its
	// node.
	Dep *Dependency
	// Dependency, instead of a path, is a package outside the corpus that
	// code imports, "ecosystem:name" ("go:github.com/spf13/cobra/doc",
	// "cargo:serde"): it links to that dependency's node or, for Go, to
	// the dependency whose module path is the longest prefix, extracted.
	// "jvm:<package>" is a Java or Kotlin package, linked to the Maven
	// artifact providing it (jvmdeps.go), and "dotnet:<namespace>" a C#
	// namespace, linked to the NuGet package (nugetdeps.go). Without a
	// declared dependency, no edge.
	Dependency string
	// Symbol, with Dependency, makes an external reference instead of an
	// edge: a use of Symbol ("Command", "Command.RunE") in that package,
	// recorded on Src's file (codegraph.ExternalRef) for the dependency's
	// own graph to resolve.
	Symbol string
	// Bound, with Symbol and Kind "binds", is the corpus function handed
	// to the dependency there (codegraph.ExternalRef.Bound).
	Bound string
	// Manifests, with Dependency, are the manifests whose dependencies reach
	// Src, when the extractor knows them better than directories do (a C#
	// file's project and the MSBuild files it reads).
	Manifests []string
}

// Linker is an Extractor whose output includes refs for Extract to resolve.
type Linker interface {
	Extractor
	ExtractRefs(ctx context.Context, opts Options) ([]codegraph.File, []Ref, []string, error)
}

// Confidence of resolved refs, matching the code extractors' tiers.
const (
	linkCertain   = 100
	linkUnique    = 60
	linkAmbiguous = 25
	// maxSpanCandidates is the most symbols a code span may match and still
	// give (ambiguous) edges.
	maxSpanCandidates = 3
	// maxCopies is the most copies of one declaration (the same qualified
	// name and kind, as copies of a proto in example trees declare) a code
	// span of that kind may match and still give (ambiguous) edges.
	maxCopies = 8
)

// helmKinds are the node kinds of Helm values keys and templates, which
// code spans resolve to nearest first.
var helmKinds = map[string]bool{"value": true, "template": true}

var (
	lineFragment = regexp.MustCompile(`^L([0-9]+)(?:-L?[0-9]+)?$`)
	cueDefSpan   = regexp.MustCompile(`^#[A-Za-z_][A-Za-z0-9_]*$`)
	kconfigSpan  = regexp.MustCompile(`^CONFIG_[A-Z0-9_]+$`)
	identPath    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:(?:\.|::)[A-Za-z_][A-Za-z0-9_]*)+$`)
	// fileNameSpan is a bare file name: no directory, an extension.
	fileNameSpan = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*\.[A-Za-z0-9]{1,10}$`)
	// bareIdent is one identifier of at least four characters; codeShape
	// is what sets it apart from a word: a case change inside it
	// (ShortestPath, memoryCreate) or an underscore between letters
	// (graph_path, max_chars).
	bareIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{3,}$`)
	codeShape = regexp.MustCompile(`[a-z0-9][A-Z]|[A-Za-z0-9]_[A-Za-z0-9]`)
)

// bareKinds are the declarations a bare identifier in prose may name:
// code and the schema-like things documents discuss by name. Fields,
// parameters, values and sections are left out: their names repeat.
var bareKinds = map[string]bool{"function": true, "method": true, "struct": true, "interface": true, "class": true,
	"type": true, "type_alias": true, "typedef": true, "constant": true, "variable": true, "macro": true,
	"query": true, "rpc": true, "message": true, "service": true, "operation": true, "schema": true, "table": true,
	"component": true, "test": true, "alert": true, "module": true, ToolKind: true}

// Link resolves refs against files and returns files with the resolved
// edges added, each under the file of its source. A ref to a corpus file
// that no extractor handled adds a bare file node for it, so the edge is
// kept. Unresolvable refs are dropped. Environment variables that edges
// target get their nodes in EnvPath, configuration keys in ConfigPath.
// Output is sorted.
func Link(opts Options, files []codegraph.File, refs []Ref) []codegraph.File {
	for _, synth := range []func([]codegraph.File) (codegraph.File, bool){envFile, configFile} {
		if sf, ok := synth(files); ok {
			files = append(files, sf)
			slices.SortFunc(files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
		}
	}
	if len(refs) == 0 && !hasServerRoutes(files) {
		return files
	}
	l := &linker{opts: opts, fsys: FSOf(opts), files: files, keyFile: map[string]int{},
		spans: map[string][]lineSpan{}, edges: map[[3]string]int{}}
	for i, f := range files {
		for _, n := range f.Nodes {
			l.keyFile[n.Key] = i
			if n.Kind != "file" && n.StartLine > 0 {
				l.spans[f.Path] = append(l.spans[f.Path], lineSpan{n.Key, n.StartLine, n.EndLine})
			}
		}
		for j, e := range f.Edges {
			l.edges[[3]string{e.Src, e.Dst, e.Kind}] = -1 - j // already present
		}
	}
	l.contexts = map[string][]string{}
	for _, r := range refs {
		if r.Context != "" && r.Kind == "" {
			if c := path.Clean(r.Context); !slices.Contains(l.contexts[r.Path], c) {
				l.contexts[r.Path] = append(l.contexts[r.Path], c)
			}
		}
	}
	l.images = map[string][]string{}
	for _, r := range refs {
		if r.Image != "" && r.Kind == "" && r.Path != "" {
			if repo := ImageRepo(r.Image); repo != "" && !slices.Contains(l.images[repo], r.Path) {
				l.images[repo] = append(l.images[repo], r.Path)
			}
		}
	}
	l.apiTypes = map[string][]string{}
	for _, r := range refs {
		if r.APIType != "" && r.Kind == "" && !slices.Contains(l.apiTypes[r.APIType], r.Src) {
			l.apiTypes[r.APIType] = append(l.apiTypes[r.APIType], r.Src)
		}
	}
	l.metricLinks(refs)
	l.tableLinks(refs)
	l.dependencyLinks(refs)
	for _, r := range refs {
		l.resolve(r)
	}
	l.routeOperations()
	l.asmCalls()
	out := l.files
	for _, i := range l.extTouched {
		slices.SortFunc(out[i].ExternalRefs, compareExternalRefs)
	}
	for _, i := range l.touched {
		e := out[i].Edges
		slices.SortFunc(e, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
	}
	slices.SortFunc(out, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

type lineSpan struct {
	key        string
	start, end int
}

type linker struct {
	opts    Options
	fsys    fs.FS
	files   []codegraph.File
	keyFile map[string]int // key -> index in files
	spans   map[string][]lineSpan
	// edges maps (src, dst, kind) to its index in its file's Edges; existing
	// edges are negative and never replaced.
	edges   map[[3]string]int
	touched []int
	// ext maps an external reference's identity to its index in its
	// file's ExternalRefs; extTouched are the files given one.
	ext        map[externalID]int
	extTouched []int
	bare       map[string]bool // bare file nodes tried, and whether added
	// suffixes maps dotted qualified-name suffixes of two or more segments
	// to the keys that end with them; built on the first span.
	suffixes map[string][]string
	// named maps (kind, name) to node keys; built on the first NodeKind ref.
	named map[[2]string][]string
	// byBase maps file base names to paths, and bareNames identifiers to
	// the keys of bareKinds declarations with that name (generated ones
	// in generatedKeys); built on the first prose span.
	byBase        map[string][]string
	bareNames     map[string][]string
	generatedKeys map[string]bool
	// kinds and quals map node keys to kinds and qualified names, built
	// with suffixes.
	kinds, quals map[string]string
	// qualified maps qualified names to nodes; built on the first
	// Qualified ref.
	qualified map[string][]codegraph.Node
	// routes are the route and operation nodes; built on the first Route
	// ref.
	routes []routeNode
	// contexts maps a Dockerfile to the build contexts declared for it.
	contexts map[string][]string
	// images maps an image repository to the Dockerfiles that build it.
	images map[string][]string
	// apiTypes maps a Kubernetes API type to the Go types declaring it.
	apiTypes map[string][]string
	// cFuncs maps C and C++ top-level function names to their prototypes
	// ([0]) and definitions ([1]); built on the first CSymbol ref.
	cFuncs map[string][2][]string
	// asmDefs maps a C prototype to the assembly functions defining it.
	asmDefs map[string][]string
	// tables indexes table and view nodes by case-folded name, and
	// standIns the ORM models of tables no SQL defines (orm.go).
	tables, standIns map[string][]string
	// roots caches project roots by directory (orm.go).
	roots map[string]string
	// commands indexes program commands by their path, and children
	// their subcommands by name; built on the first Command ref.
	commands *commandIndex
	// depCanon maps lower-cased NuGet ids to their node's spelling.
	depCanon map[string]string
	// jvm lists the Maven dependencies as JVM package providers, built
	// on the first "jvm:" ref (jvmdeps.go).
	jvm *[]jvmArtifact
	// nuget lists the NuGet dependencies as namespace providers
	// (nugetdeps.go).
	nuget *[]nugetPackage
}

func (l *linker) resolve(r Ref) {
	if _, ok := l.keyFile[r.Src]; !ok || r.Kind == "" || r.Dep != nil {
		return // Dep: dependencyLinks
	}
	if r.Dependency != "" {
		l.dependency(r)
		return
	}
	if r.Image != "" {
		l.image(r)
		return
	}
	if r.Metric != "" || r.Table != "" {
		return // metricLinks, tableLinks
	}
	if r.APIType != "" {
		l.apiType(r)
		return
	}
	if r.Fixture != "" {
		l.fixture(r)
		return
	}
	if r.CSymbol != "" {
		l.cSymbol(r)
		return
	}
	if r.Dockerfile != "" {
		l.contextPath(r)
		return
	}
	if r.Span != "" {
		l.span(r)
		return
	}
	if r.Route != "" {
		l.route(r)
		return
	}
	if r.Qualified != "" {
		if l.qualified == nil {
			l.qualified = map[string][]codegraph.Node{}
			for i := range l.files {
				for _, n := range l.files[i].Nodes {
					if n.QualifiedName != "" {
						l.qualified[n.QualifiedName] = append(l.qualified[n.QualifiedName], n)
					}
				}
			}
		}
		if r.Nearest {
			var keys []string
			for _, n := range l.qualified[r.Qualified] {
				if r.NodeKind == "" || slices.Contains(strings.Split(r.NodeKind, "|"), n.Kind) {
					keys = append(keys, n.Key)
				}
			}
			keys, sameDir := l.nearest(r.Src, keys)
			switch {
			case len(keys) == 0:
			case (sameDir || len(keys) == 1) && r.Inferred:
				for _, k := range keys {
					l.edge(r, k, codegraph.ProvenanceInferred, linkUnique)
				}
			case sameDir || len(keys) == 1:
				for _, k := range keys {
					l.edge(r, k, codegraph.ProvenanceExtracted, linkCertain)
				}
			case len(keys) <= maxSpanCandidates:
				for _, k := range keys {
					l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
				}
			}
			return
		}
		var keys []string
		for _, n := range l.qualified[r.Qualified] {
			if r.NodeKind == "" || slices.Contains(strings.Split(r.NodeKind, "|"), n.Kind) {
				keys = append(keys, n.Key)
			}
		}
		if r.Latest {
			keys = l.latest(keys)
		}
		for _, k := range keys {
			if r.Inferred {
				l.edge(r, k, codegraph.ProvenanceInferred, linkUnique)
			} else {
				l.edge(r, k, codegraph.ProvenanceExtracted, linkCertain)
			}
		}
		return
	}
	if r.NodeKind != "" {
		if l.named == nil {
			l.named = map[[2]string][]string{}
			for i := range l.files {
				for _, n := range l.files[i].Nodes {
					k := [2]string{n.Kind, n.Name}
					l.named[k] = append(l.named[k], n.Key)
				}
			}
		}
		var keys []string
		for _, kind := range strings.Split(r.NodeKind, "|") {
			keys = append(keys, l.named[[2]string{kind, r.Name}]...)
		}
		if r.Latest {
			keys = l.latest(keys)
		}
		if r.NodeKind == "table|view" {
			// SQL in code names tables of its own project, else the
			// models standing in for them.
			keys = slices.DeleteFunc(keys, func(k string) bool { return !l.inProject(r.Src, k) })
			if len(keys) == 0 {
				keys = slices.DeleteFunc(slices.Clone(l.standIns[strings.ToLower(r.Name)]),
					func(k string) bool { return !l.inProject(r.Src, k) })
			}
		}
		if r.Unique {
			// By name alone (a class diagram's class, an ER entity): the
			// only match inferred, two or three ambiguous.
			switch {
			case len(keys) == 1:
				l.edge(r, keys[0], codegraph.ProvenanceInferred, linkUnique)
			case len(keys) > 1 && len(keys) <= maxSpanCandidates && !r.Sole:
				for _, k := range keys {
					l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
				}
			}
			return
		}
		for _, k := range keys {
			if r.Inferred {
				l.edge(r, k, codegraph.ProvenanceInferred, linkUnique)
			} else {
				l.edge(r, k, codegraph.ProvenanceExtracted, linkCertain)
			}
		}
		return
	}
	if r.Command != "" {
		l.commandLink(r)
		return
	}
	if r.ConfigKey != "" {
		if k := ConfigKey(r.ConfigKey); ConfigName(r.ConfigKey) {
			if _, ok := l.keyFile[k]; ok {
				l.edge(r, k, codegraph.ProvenanceInferred, linkUnique)
			}
		}
		return
	}
	if r.Env != "" {
		if k := EnvKey(r.Env); EnvName(r.Env) {
			if _, ok := l.keyFile[k]; ok {
				l.edge(r, k, codegraph.ProvenanceInferred, linkUnique)
			}
		}
		return
	}
	dst := l.target(r.Path, r.Fragment)
	if r.Exact && r.Fragment != "" && dst == r.Path {
		return
	}
	switch {
	case dst != "" && r.Inferred:
		l.edge(r, dst, codegraph.ProvenanceInferred, linkUnique)
	case dst != "":
		l.edge(r, dst, codegraph.ProvenanceExtracted, linkCertain)
	}
}

// contextPath resolves a path relative to a Dockerfile's build context.
func (l *linker) contextPath(r Ref) {
	join := func(dir string) string {
		p := path.Join(dir, r.Path)
		if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(p) {
			return ""
		}
		return p
	}
	if ctxs := l.contexts[r.Dockerfile]; len(ctxs) > 0 {
		for _, c := range ctxs {
			if p := join(c); p != "" {
				if dst := l.target(p, r.Fragment); dst != "" {
					l.edge(r, dst, codegraph.ProvenanceExtracted, linkCertain)
				}
			}
		}
		return
	}
	for _, dir := range []string{path.Dir(r.Dockerfile), "."} {
		if p := join(dir); p != "" {
			if dst := l.target(p, r.Fragment); dst != "" {
				l.edge(r, dst, codegraph.ProvenanceInferred, linkUnique)
				return
			}
		}
	}
}

// target finds the node a path and fragment name.
func (l *linker) target(p, frag string) string {
	if _, ok := l.keyFile[p]; !ok && !l.bareFile(p) {
		return ""
	}
	if frag == "" {
		return p
	}
	if m := lineFragment.FindStringSubmatch(frag); m != nil {
		line, _ := strconv.Atoi(m[1])
		if k := l.innermost(p, line); k != "" {
			return k
		}
		return p
	}
	// Markdown sections are "path::slug", HTML anchors "path::#id".
	for _, k := range []string{p + "::" + frag, p + "::#" + frag} {
		if _, ok := l.keyFile[k]; ok {
			return k
		}
	}
	return p
}

// innermost is the narrowest non-file node of file p that spans line.
func (l *linker) innermost(p string, line int) string {
	best, span := "", 0
	for _, n := range l.spans[p] {
		if n.start > line || max(n.end, n.start) < line {
			continue
		}
		s := n.end - n.start
		if best == "" || s < span || s == span && n.key < best {
			best, span = n.key, s
		}
	}
	return best
}

// maxFixtureFiles bounds the files a fixture directory links to: a test
// that names a larger tree (a whole repository copy) gets no edges, rather
// than thousands of bare nodes.
const maxFixtureFiles = 200

// fixture links a test to the fixture file, or the files of the fixture
// directory, it names (Ref.Fixture).
func (l *linker) fixture(r Ref) {
	p := r.Fixture
	if !slices.Contains(strings.Split(p, "/"), "testdata") {
		return
	}
	st, err := fs.Stat(l.fsys, p)
	switch {
	case err != nil:
		return
	case st.Mode().IsRegular():
		if l.bareFileIn(p, true) {
			l.edge(r, p, codegraph.ProvenanceExtracted, linkCertain)
		}
		return
	case !st.IsDir():
		return
	}
	var files []string
	tooMany := errors.New("too many fixture files")
	err = fs.WalkDir(l.fsys, p, func(f string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if f != p && d.Name() != "testdata" && SkipDir(f) {
				return fs.SkipDir
			}
		case d.Type().IsRegular():
			if len(files) == maxFixtureFiles {
				return tooMany
			}
			files = append(files, f)
		}
		return nil
	})
	if err != nil {
		return
	}
	for _, f := range files {
		if l.bareFileIn(f, true) {
			l.edge(r, f, codegraph.ProvenanceInferred, linkUnique)
		}
	}
}

// bareFile adds a file node for a corpus file no extractor produced.
func (l *linker) bareFile(p string) bool { return l.bareFileIn(p, false) }

// bareFileIn is bareFile, admitting files under testdata directories when
// fixtures is set.
func (l *linker) bareFileIn(p string, fixtures bool) bool {
	if _, ok := l.keyFile[p]; ok {
		return true
	}
	if l.bare == nil {
		l.bare = map[string]bool{}
	}
	// Refusals are remembered per mode: a path refused as a plain link
	// target may still be a fixture.
	tried := p
	if fixtures {
		tried = "fixture:" + p
	}
	if ok, done := l.bare[tried]; done {
		return ok
	}
	l.bare[tried] = false
	if p == "." || p == "" || strings.HasPrefix(p, "../") || path.IsAbs(p) {
		return false
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		if SkipDir(d) && (!fixtures || path.Base(d) != "testdata") {
			return false
		}
	}
	if l.opts.Include != nil && !l.opts.Include(p) {
		return false
	}
	st, err := fs.Stat(l.fsys, p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	l.files = append(l.files, codegraph.File{Path: p, Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: path.Base(p)}}})
	l.keyFile[p] = len(l.files) - 1
	l.bare[tried] = true
	return true
}

// span resolves a code span: a repository path, else a symbol whose
// qualified name ends with the span's segments.
func (l *linker) span(r Ref) {
	s := strings.TrimSuffix(strings.TrimSpace(r.Span), "()")
	if p := path.Clean(strings.TrimPrefix(s, "./")); strings.Contains(s, "/") && !strings.HasPrefix(p, "../") && !path.IsAbs(p) {
		if _, ok := l.keyFile[p]; ok {
			l.edge(r, p, codegraph.ProvenanceExtracted, linkCertain)
		}
		return
	}
	// Names in the forms of policy and configuration languages.
	switch {
	case cueDefSpan.MatchString(s): // CUE #Service
		l.resolve(Ref{Src: r.Src, Kind: r.Kind, Line: r.Line, NodeKind: "definition", Name: s, Unique: true})
		return
	case kconfigSpan.MatchString(s): // Kconfig CONFIG_FOO
		l.resolve(Ref{Src: r.Src, Kind: r.Kind, Line: r.Line, NodeKind: "config", Name: strings.TrimPrefix(s, "CONFIG_"),
			Unique: true})
		return
	case cedarActRe.MatchString(s): // Cedar App::Action::"view"
		l.resolve(Ref{Src: r.Src, Kind: r.Kind, Line: r.Line, Qualified: s, NodeKind: "action", Inferred: true, Nearest: true})
		return
	}
	if r.Prose && r.NodeKind == "" {
		if l.byBase == nil {
			l.buildBareNames()
		}
		// mixedpath.go: a file of that name, when it picks out one. A
		// dotted symbol (os.path) has no such file and falls through.
		if fileNameSpan.MatchString(s) && l.fileName(r, s) {
			return
		}
		if !strings.ContainsAny(s, ".:") {
			if bareIdent.MatchString(s) && codeShape.MatchString(s) {
				l.bareName(r, s)
			}
			return
		}
	}
	if !identPath.MatchString(s) {
		return
	}
	if l.suffixes == nil {
		l.buildSuffixes()
	}
	cands := l.suffixes[strings.ReplaceAll(s, "::", ".")]
	if r.NodeKind != "" {
		// Only nodes of that kind: an rpc named by convention
		// (PetService.GetPet) is not a class of the same name.
		cands = slices.DeleteFunc(slices.Clone(cands), func(k string) bool { return l.kinds[k] != r.NodeKind })
		// Of several, the nearest when it is the only one: example and
		// monorepo trees copy one proto into many directories. Otherwise
		// all stay, ambiguous: the nearest subtree can miss the copy a
		// build uses.
		if near, _ := l.nearest(r.Src, cands); len(near) == 1 {
			cands = near
		}
	}
	if len(cands) > 1 && !slices.ContainsFunc(cands, func(k string) bool { return !helmKinds[l.kinds[k]] }) {
		// Helm values keys and templates: a README's parameter table
		// names its own chart's keys in full (`image.repository`, not
		// `metrics.image.repository`), and charts of a monorepo share
		// key names.
		q := strings.ReplaceAll(s, "::", ".")
		if exact := slices.DeleteFunc(slices.Clone(cands), func(k string) bool { return l.quals[k] != q }); len(exact) > 0 {
			cands = exact
		}
		if near, _ := l.nearest(r.Src, cands); len(near) == 1 {
			cands = near
		}
	}
	limit := maxSpanCandidates
	if r.NodeKind != "" && len(cands) > limit && !slices.ContainsFunc(cands, func(k string) bool { return l.quals[k] != l.quals[cands[0]] }) {
		limit = maxCopies // copies of one declaration
	}
	switch {
	case len(cands) == 1:
		l.edge(r, cands[0], codegraph.ProvenanceInferred, linkUnique)
	case len(cands) > 1 && len(cands) <= limit:
		for _, c := range cands {
			l.edge(r, c, codegraph.ProvenanceAmbiguous, linkAmbiguous)
		}
	}
}

func (l *linker) buildSuffixes() {
	l.suffixes = map[string][]string{}
	l.kinds = map[string]string{}
	l.quals = map[string]string{}
	for i := range l.files {
		for _, n := range l.files[i].Nodes {
			l.kinds[n.Key], l.quals[n.Key] = n.Kind, n.QualifiedName
			q := n.QualifiedName
			// A dependency's name (Microsoft.Extensions.Http) is not a
			// symbol of the corpus.
			if n.Kind == "file" || n.Kind == DependencyKind || !identPath.MatchString(q) {
				continue
			}
			segs := strings.Split(strings.ReplaceAll(q, "::", "."), ".")
			for j := 0; j+2 <= len(segs); j++ {
				k := strings.Join(segs[j:], ".")
				if c := l.suffixes[k]; !slices.Contains(c, n.Key) {
					l.suffixes[k] = append(c, n.Key)
				}
			}
		}
	}
	for _, c := range l.suffixes {
		slices.Sort(c)
	}
}

// inFixtures reports whether p is under a testdata or fixtures directory.
func inFixtures(p string) bool {
	segs := strings.Split(path.Dir(p), "/")
	return slices.Contains(segs, "testdata") || slices.Contains(segs, "fixtures")
}

// testSource reports whether p is a test file by its name or directory,
// the files whose prose may name their fixtures.
func testSource(p string) bool {
	b := path.Base(p)
	if strings.Contains(b, "_test.") || strings.Contains(b, ".test.") || strings.Contains(b, ".spec.") ||
		strings.HasPrefix(b, "test_") || strings.HasSuffix(strings.TrimSuffix(b, path.Ext(b)), "_test") {
		return true
	}
	segs := strings.Split(path.Dir(p), "/")
	return slices.Contains(segs, "tests") || slices.Contains(segs, "test") || slices.Contains(segs, "e2e")
}

// proseFixture reports whether prose in src may not name fixture target:
// example code in a comment or a document (`@import("item.zig")`) is not
// the fixture of that name, but a test or another fixture naming one is.
func (l *linker) proseFixture(src, target string) bool {
	from := ""
	if i, ok := l.keyFile[src]; ok {
		from = l.files[i].Path
	}
	return inFixtures(target) && !testSource(from) && !inFixtures(from)
}

func (l *linker) buildBareNames() {
	l.byBase, l.bareNames, l.generatedKeys = map[string][]string{}, map[string][]string{}, map[string]bool{}
	for i := range l.files {
		f := &l.files[i]
		l.byBase[path.Base(f.Path)] = append(l.byBase[path.Base(f.Path)], f.Path)
		for _, n := range f.Nodes {
			if !bareKinds[n.Kind] || n.Name == "" {
				continue
			}
			if !slices.Contains(l.bareNames[n.Name], n.Key) {
				l.bareNames[n.Name] = append(l.bareNames[n.Name], n.Key)
			}
			if g, _ := n.Attrs["generated"].(bool); g {
				l.generatedKeys[n.Key] = true
			}
		}
	}
	for _, c := range l.byBase {
		slices.Sort(c)
	}
	for _, c := range l.bareNames {
		slices.Sort(c)
	}
}

// fileName links a bare file name to the one file it can mean: the only
// file of that name, else the one in a directory the hint names, else the
// nearest. It reports whether it linked.
func (l *linker) fileName(r Ref, name string) bool {
	from := ""
	if i, ok := l.keyFile[r.Src]; ok {
		from = l.files[i].Path
	}
	cands := slices.DeleteFunc(slices.Clone(l.byBase[name]), func(p string) bool {
		return p == from || l.proseFixture(r.Src, p)
	})
	if len(cands) > 1 && r.Hint != "" {
		words := strings.FieldsFunc(r.Hint, func(c rune) bool {
			return c != '_' && c != '-' && !unicode.IsLetter(c) && !unicode.IsDigit(c)
		})
		hinted := slices.DeleteFunc(slices.Clone(cands), func(p string) bool {
			return !slices.Contains(words, path.Base(path.Dir(p)))
		})
		if len(hinted) > 0 {
			cands = hinted
		}
	}
	if len(cands) > 1 {
		if near, sameDir := l.nearest(r.Src, cands); sameDir && len(near) == 1 {
			cands = near
		}
	}
	if len(cands) != 1 {
		return false
	}
	l.edge(r, cands[0], codegraph.ProvenanceInferred, linkUnique)
	return true
}

// bareName links a code-shaped identifier to the declaration of that name:
// hand-written ones before generated ones (a sqlc query, not its
// generated method), then the nearest; two or three are ambiguous.
func (l *linker) bareName(r Ref, name string) {
	cands := slices.DeleteFunc(slices.Clone(l.bareNames[name]), func(k string) bool {
		return l.proseFixture(r.Src, l.files[l.keyFile[k]].Path)
	})
	if len(cands) > 1 {
		if own := slices.DeleteFunc(slices.Clone(cands), func(k string) bool { return l.generatedKeys[k] }); len(own) > 0 {
			cands = own
		}
	}
	if len(cands) > 1 {
		if near, sameDir := l.nearest(r.Src, cands); sameDir && len(near) == 1 {
			cands = near
		}
	}
	switch {
	case len(cands) == 1:
		l.edge(r, cands[0], codegraph.ProvenanceInferred, linkUnique)
	case len(cands) > 1 && len(cands) <= maxSpanCandidates:
		for _, c := range cands {
			l.edge(r, c, codegraph.ProvenanceAmbiguous, linkAmbiguous)
		}
	}
}

// edge adds src -> dst under src's file, keeping the strongest duplicate.
func (l *linker) edge(r Ref, dst, provenance string, confidence int) {
	if dst == r.Src {
		return
	}
	fi := l.keyFile[r.Src]
	id := [3]string{r.Src, dst, r.Kind}
	e := codegraph.Edge{Src: r.Src, Dst: dst, Kind: r.Kind, Provenance: provenance, Confidence: confidence, Line: r.Line}
	if j, ok := l.edges[id]; ok {
		if j < 0 {
			return
		}
		prev := l.files[fi].Edges[j]
		if prev.Confidence > confidence || prev.Confidence == confidence && prev.Line <= r.Line {
			return
		}
		l.files[fi].Edges[j] = e
		return
	}
	l.edges[id] = len(l.files[fi].Edges)
	l.files[fi].Edges = append(l.files[fi].Edges, e)
	if !slices.Contains(l.touched, fi) {
		l.touched = append(l.touched, fi)
	}
}

// routeNode is a server route or API operation, parsed for matching.
type routeNode struct {
	key, method string
	segs        []string
	prefix      bool // a Go pattern ending in "/" or "{x...}" matches a subtree
	operation   bool // an OpenAPI operation, not a server route
	// based is a Go route registered under a computed base
	// (base+"/login"): it may sit below segments it does not name.
	based bool
	line  int
	// fileRoute: a SvelteKit or Astro route, named by its file's path.
	fileRoute bool
}

// isServerRoute reports whether a node is a server route or an API
// operation: a Go route registration (`pkg::route:GET /x`) or an OpenAPI
// operation. Client-side routes (vue-router) are kind "route" too but
// are not endpoints.
func isServerRoute(n codegraph.Node) bool {
	return n.Kind == "operation" || n.Kind == "route" && strings.Contains(n.Key, "::route:")
}

func hasServerRoutes(files []codegraph.File) bool {
	routes, ops := false, false
	for _, f := range files {
		for _, n := range f.Nodes {
			if isServerRoute(n) {
				routes = routes || n.Kind == "route"
				ops = ops || n.Kind == "operation"
			}
		}
	}
	return routes && ops
}

// serverRoutes is every server route and operation, parsed; built once.
func (l *linker) serverRoutes() []routeNode {
	if l.routes == nil {
		l.routes = []routeNode{}
		for i := range l.files {
			for _, n := range l.files[i].Nodes {
				if !isServerRoute(n) {
					continue
				}
				if rn, ok := parseRoute(n.QualifiedName); ok {
					rn.key, rn.operation, rn.line = n.Key, n.Kind == "operation", n.StartLine
					rn.based = n.Attrs["computed_base"] == true
					rn.fileRoute = n.Attrs["file_route"] == true
					l.routes = append(l.routes, rn)
				}
			}
		}
	}
	return l.routes
}

// routeOperations links each Go route to the OpenAPI operation it serves:
// the same method and path, with parameters matching parameters whatever
// their names. A route may also carry a base path the spec leaves to its
// servers (/api/v1/pets for /pets). Exact matches win over base-path ones;
// one best match is inferred, two or three ambiguous.
func (l *linker) routeOperations() {
	routes := l.serverRoutes()
	var ops []routeNode
	for _, r := range routes {
		if r.operation {
			ops = append(ops, r)
		}
	}
	if len(ops) == 0 {
		return
	}
	for _, r := range routes {
		if r.operation || r.method == "" {
			continue
		}
		var best []string
		bestSkip := -1
		for _, op := range ops {
			if op.method != r.method || len(op.segs) > len(r.segs) {
				continue
			}
			skip := len(r.segs) - len(op.segs)
			if !samePattern(r.segs[skip:], op.segs) {
				continue
			}
			switch {
			case bestSkip < 0 || skip < bestSkip:
				best, bestSkip = []string{op.key}, skip
			case skip == bestSkip:
				best = append(best, op.key)
			}
		}
		ref := Ref{Src: r.key, Kind: "implements", Line: r.line}
		switch {
		case len(best) == 1:
			l.edge(ref, best[0], codegraph.ProvenanceInferred, linkUnique)
		case len(best) > 1 && len(best) <= maxSpanCandidates:
			for _, k := range best {
				l.edge(ref, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
			}
		}
	}
}

// samePattern compares two route patterns segment by segment; a
// parameter ({id}, :id) matches any parameter.
func samePattern(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		pa, pb := isParam(a[i]), isParam(b[i])
		if pa != pb || !pa && !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func isParam(s string) bool { return strings.HasPrefix(s, "{") || strings.HasPrefix(s, ":") }

// route resolves a Route ref (see Ref.Route).
func (l *linker) route(r Ref) {
	method, p, _ := strings.Cut(r.Route, " ")
	want := splitPath(p)
	// The best Go route and the best operation are found apart: they are
	// one endpoint at two layers, not alternatives.
	best := map[bool][]string{}
	score := map[bool]int{}
	for _, rn := range l.serverRoutes() {
		// A GET route also serves HEAD.
		if rn.method != "" && rn.method != method && (rn.method != "GET" || method != "HEAD") {
			continue
		}
		// A file-based catch-all at the root (src/pages/[...slug].astro)
		// fits any path, and the requests only it fits are mostly to other
		// hosts (absolute URLs, computed bases).
		if rn.fileRoute && rn.prefix && len(rn.segs) == 0 {
			continue
		}
		// A route that agrees on no literal segment (/{owner}/{repo} for
		// /api/nowhere) is too weak a match.
		s, ok := matchRoute(rn, want)
		if !ok && (rn.operation || rn.based) {
			// An operation's path is relative to its document's servers:
			// /api/owners/1 is /owners/{ownerId} under /api, and a route
			// under a computed base is relative to that base. Each skipped
			// leading segment costs a little.
			for skip := 1; skip < len(want) && !ok; skip++ {
				if want[0] == "**" {
					break
				}
				if s, ok = matchRoute(rn, want[skip:]); ok {
					s -= skip
				}
			}
		}
		k := rn.operation
		switch {
		case !ok || len(best[k]) > 0 && s < score[k]:
		case len(best[k]) == 0 || s > score[k]:
			best[k], score[k] = []string{rn.key}, s
		default:
			best[k] = append(best[k], rn.key)
		}
	}
	for _, k := range []bool{false, true} {
		b := best[k]
		if len(b) > 1 {
			// Equally good routes of several apps in one repository (a
			// monorepo's examples): those nearest the request.
			b, _ = l.nearest(r.Src, b)
		}
		switch {
		case len(b) == 1:
			l.edge(r, b[0], codegraph.ProvenanceInferred, linkUnique)
		case len(b) > 1 && len(b) <= maxSpanCandidates:
			for _, key := range b {
				l.edge(r, key, codegraph.ProvenanceAmbiguous, linkAmbiguous)
			}
		}
	}
}

// parseRoute reads a route's qualified name: "GET /users/{id}" (Go 1.22,
// OpenAPI), "/static/" or a host-qualified "GET example.com/x" (the host
// is dropped).
func parseRoute(q string) (routeNode, bool) {
	var rn routeNode
	if m, rest, ok := strings.Cut(q, " "); ok {
		rn.method, q = strings.ToUpper(m), strings.TrimSpace(rest)
	}
	if i := strings.IndexByte(q, '/'); i > 0 {
		q = q[i:] // a host
	}
	if !strings.HasPrefix(q, "/") {
		return rn, false
	}
	rn.prefix = strings.HasSuffix(q, "/") && q != "/"
	rn.segs = splitPath(q)
	if n := len(rn.segs); n > 0 && rn.segs[n-1] == "{$}" {
		// Go's {$}: exactly the path before it, no subtree.
		rn.segs, rn.prefix = rn.segs[:n-1], false
		return rn, true
	}
	if n := len(rn.segs); n > 0 && (strings.HasSuffix(rn.segs[n-1], "...}") || rn.segs[n-1] == "*" || strings.HasPrefix(rn.segs[n-1], "*")) {
		rn.segs, rn.prefix = rn.segs[:n-1], true
	}
	return rn, true
}

func splitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
}

// matchRoute reports whether a request path matches a route, and how
// many literal segments agree (more is a better match). A request whose
// first segment is "**" (a computed prefix, `${repoLink}/issues`) may
// start anywhere in the route.
func matchRoute(rn routeNode, want []string) (int, bool) {
	if len(want) > 0 && want[0] == "**" {
		rest := want[1:]
		best, found := 0, false
		for k := 0; k <= len(rn.segs); k++ {
			sub := routeNode{segs: rn.segs[k:], prefix: rn.prefix}
			if s, ok := matchSegments(sub, rest); ok && (!found || s > best) {
				best, found = s, true
			}
		}
		return best, found
	}
	return matchSegments(rn, want)
}

func matchSegments(rn routeNode, want []string) (int, bool) {
	if len(want) < len(rn.segs) || len(want) > len(rn.segs) && !rn.prefix {
		return 0, false
	}
	// A literal agreement weighs most. A computed request segment ("*")
	// fits a parameter better than a fixed segment: /pets/* is more likely
	// /pets/{id} than /pets/files. At least one literal must agree; a
	// route of parameters alone (/{owner}/{repo}) would match anything.
	score, literal := 0, len(rn.segs) == 0
	for i, s := range rn.segs {
		param := isParam(s)
		switch {
		case !param && strings.EqualFold(s, want[i]):
			// Case-insensitive: ASP.NET Core and others route that way, and
			// [controller] gives /api/Pets for clients calling /api/pets.
			score += 4
			literal = true
		case param:
			score += 2
		case want[i] == "*":
			score++
		default:
			return 0, false
		}
	}
	return score, literal
}

// nearest keeps the keys nearest src's file: in the same file, else the
// same directory, else under the deepest ancestor directory holding any.
// sameDir reports that those kept share one directory.
func (l *linker) nearest(src string, keys []string) (kept []string, sameDir bool) {
	if len(keys) <= 1 {
		return keys, true
	}
	i, ok := l.keyFile[src]
	if !ok {
		return keys, false
	}
	from := l.files[i].Path
	fileOf := func(k string) string { return l.files[l.keyFile[k]].Path }
	var same []string
	for _, k := range keys {
		if fileOf(k) == from {
			same = append(same, k)
		}
	}
	if len(same) > 0 {
		return same, true
	}
	for dir := path.Dir(from); ; dir = path.Dir(dir) {
		var in []string
		for _, k := range keys {
			if d := path.Dir(fileOf(k)); dir == "." || d == dir || strings.HasPrefix(d, dir+"/") {
				in = append(in, k)
			}
		}
		if len(in) > 0 {
			d0 := path.Dir(fileOf(in[0]))
			one := true
			for _, k := range in[1:] {
				one = one && path.Dir(fileOf(k)) == d0
			}
			return in, one
		}
		if dir == "." || dir == "/" {
			return nil, false
		}
	}
}

// image links a container image to the Dockerfiles that build its
// repository; failing that, those building an image whose last path
// segment matches (a local tag, "codeboard", for "ghcr.io/org/codeboard").
func (l *linker) image(r Ref) {
	repo := ImageRepo(r.Image)
	if repo == "" {
		return
	}
	cands := l.images[repo]
	if len(cands) == 0 {
		base := path.Base(repo)
		for other, ds := range l.images {
			if path.Base(other) == base && (other == base || repo == base) {
				for _, d := range ds {
					if !slices.Contains(cands, d) {
						cands = append(cands, d)
					}
				}
			}
		}
	}
	var keep []string
	for _, c := range cands {
		if _, ok := l.keyFile[c]; ok || l.bareFile(c) {
			keep = append(keep, c)
		}
	}
	slices.Sort(keep)
	switch {
	case len(keep) == 1:
		l.edge(r, keep[0], codegraph.ProvenanceInferred, linkUnique)
	case len(keep) > 1 && len(keep) <= maxSpanCandidates:
		for _, k := range keep {
			l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
		}
	}
}

// ImageRepo is an image reference's repository without registry, tag or
// digest, lower-cased: "ghcr.io/org/app:1.2@sha256:..." is "org/app",
// "docker.io/library/redis" "redis". References with variables or
// template expressions have none.
func ImageRepo(img string) string {
	img = strings.ToLower(strings.TrimSpace(strings.Trim(img, `"'`)))
	if img == "" || strings.ContainsAny(img, "${}<> ") || strings.Contains(img, "://") {
		return ""
	}
	img, _, _ = strings.Cut(img, "@")
	if i := strings.LastIndexByte(img, ':'); i > strings.LastIndexByte(img, '/') {
		img = img[:i]
	}
	if first, rest, ok := strings.Cut(img, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		img = rest
	}
	img = strings.TrimPrefix(img, "library/")
	if !imageRepoRe.MatchString(img) {
		return ""
	}
	return img
}

var imageRepoRe = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)

// latest keeps, of keys whose nodes share a qualified name, the one in the
// lexically last file (Ref.Latest); keys without one are kept.
func (l *linker) latest(keys []string) []string {
	if len(keys) < 2 {
		return keys
	}
	best := map[string]string{} // qualified name -> key
	var out []string
	for _, k := range keys {
		q := l.qualifiedOf(k)
		if q == "" {
			out = append(out, k)
			continue
		}
		if b, ok := best[q]; !ok || l.files[l.keyFile[k]].Path > l.files[l.keyFile[b]].Path {
			best[q] = k
		}
	}
	for _, k := range keys {
		if q := l.qualifiedOf(k); q != "" && best[q] == k {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func (l *linker) qualifiedOf(key string) string {
	i, ok := l.keyFile[key]
	if !ok {
		return ""
	}
	for _, n := range l.files[i].Nodes {
		if n.Key == key {
			return n.QualifiedName
		}
	}
	return ""
}

// apiType links a CustomResourceDefinition version's schema to the Go
// types declaring its API type: those nearest it, extracted when they are
// in one directory, else two or three ambiguous.
func (l *linker) apiType(r Ref) {
	keys := slices.Clone(l.apiTypes[r.APIType])
	slices.Sort(keys)
	keys, sameDir := l.nearest(r.Src, keys)
	switch {
	case len(keys) == 0:
	case sameDir:
		for _, k := range keys {
			l.edge(r, k, codegraph.ProvenanceExtracted, linkCertain)
		}
	case len(keys) <= maxSpanCandidates:
		for _, k := range keys {
			l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
		}
	}
}

// cSymbol links an assembly symbol to the C functions of its name.
func (l *linker) cSymbol(r Ref) {
	if l.cFuncs == nil {
		l.cFuncs = map[string][2][]string{}
		for i := range l.files {
			f := &l.files[i]
			if f.Language != "c" && f.Language != "cpp" {
				continue
			}
			for _, n := range f.Nodes {
				if n.Kind != "function" || n.QualifiedName != n.Name {
					continue
				}
				e := l.cFuncs[n.Name]
				j := 1
				if n.Attrs["declaration"] == true {
					j = 0
				}
				e[j] = append(e[j], n.Key)
				l.cFuncs[n.Name] = e
			}
		}
	}
	j := 1
	if r.Kind == "defines" {
		j = 0
	}
	keys := l.cFuncs[r.CSymbol][j]
	if t, ok := strings.CutPrefix(r.CSymbol, "_"); ok && len(keys) == 0 && t != "" {
		keys = l.cFuncs[t][j]
	}
	keys = slices.Sorted(slices.Values(keys))
	if len(keys) > 1 {
		// The copy nearest the assembly: each chapter of a tutorial has
		// its own kernel.c.
		keys, _ = l.nearest(r.Src, keys)
	}
	switch {
	case len(keys) == 1:
		l.edge(r, keys[0], codegraph.ProvenanceInferred, linkUnique)
	case len(keys) > 1 && len(keys) <= maxSpanCandidates:
		for _, k := range keys {
			l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
		}
	}
	if r.Kind == "defines" && len(keys) == 1 {
		if l.asmDefs == nil {
			l.asmDefs = map[string][]string{}
		}
		l.asmDefs[keys[0]] = append(l.asmDefs[keys[0]], r.Src)
	}
}

// asmCalls adds, for each C or C++ call to (or reference of, as an
// interrupt handler's address) a prototype that assembly defines and no C
// definition does, the same edge to the assembly function: inferred, or
// ambiguous when two or three define it.
func (l *linker) asmCalls() {
	if len(l.asmDefs) == 0 {
		return
	}
	type call struct {
		r Ref
		n int // assembly functions defining the prototype
	}
	var add []call
	for i := range l.files {
		f := &l.files[i]
		if f.Language != "c" && f.Language != "cpp" {
			continue
		}
		for _, e := range f.Edges {
			if (e.Kind == "calls" || e.Kind == "references") && len(l.asmDefs[e.Dst]) > 0 && !l.cDefined(e.Dst) {
				for _, a := range l.asmDefs[e.Dst] {
					add = append(add, call{Ref{Src: e.Src, Kind: e.Kind, Line: e.Line, Path: a}, len(l.asmDefs[e.Dst])})
				}
			}
		}
	}
	for _, c := range add {
		prov, conf := codegraph.ProvenanceInferred, linkUnique
		if c.n > 1 {
			prov, conf = codegraph.ProvenanceAmbiguous, linkAmbiguous
		}
		l.edge(c.r, c.r.Path, prov, conf)
	}
}

// cDefined reports whether a C function definition shares the name of
// the prototype proto, so calls go to it rather than to assembly.
func (l *linker) cDefined(proto string) bool {
	i, ok := l.keyFile[proto]
	if !ok {
		return false
	}
	for _, n := range l.files[i].Nodes {
		if n.Key == proto {
			return len(l.cFuncs[n.Name][1]) > 0
		}
	}
	return false
}
