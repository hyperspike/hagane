// Package resolve links the declarations of a whole corpus by name and
// emits them as code-graph files. Language front ends (Python, TypeScript,
// Rust) parse files into Modules; resolve binds imports across modules,
// resolves calls, references and base types through those bindings, and
// falls back to unique-name matching where source alone cannot say, as
// graphify does.
//
// Provenance follows from how a target was found:
//
//   - extracted: through a binding the source states (a local declaration,
//     an import, a self/this member, a stated base type);
//   - inferred: a member found on a base type, a base type found by unique
//     name, or a method found by unique name on an unknown receiver;
//   - ambiguous: one of a few same-named methods on an unknown receiver.
package resolve

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Self and Super start a Use or Ref path that names a member of the
// enclosing type (self, this, Self, cls) or of its base types (super()).
const (
	Self  = "\x00self"
	Super = "\x00super"
	// Call in a path is the result of calling what precedes it, typed by
	// its Def.Type: make().get() is ["make", Call, "get"].
	Call = "()"
)

// Extern, as a Ref's or Use's From, marks a path into a module outside the
// corpus (a dependency): it is bound, so no name fallback applies.
const Extern = "\x00extern"

// Member kinds. A field (a struct field, class property or instance
// attribute) is looked up apart from methods, so a field and a method of
// the same name stay two nodes: self.len() calls the method, self.len
// reads the field. Enum members are ordinary members (Color.Red).
const (
	FieldKind      = "field"
	EnumMemberKind = "enum_member"
	// FieldKeySuffix is appended to a field's key when a method of the
	// same module has the same key (a Rust getter beside its field).
	FieldKeySuffix = "#field"
)

// Confidence by provenance.
const (
	certain        = 100
	inheritedConf  = 80
	uniqueBaseConf = 60
	uniqueCallConf = 50
	ambiguousConf  = 25
	maxAmbiguous   = 3
	maxSignature   = 400
	maxSummary     = 2000
	maxName        = 200
	maxDepth       = 8
)

// Module is one source file.
type Module struct {
	Path     string
	Language string
	Lines    int
	Test     bool
	// Generated marks a file a tool wrote (extract.IsGenerated).
	Generated bool
	// Summary is the module's documentation (docstring, //! comments).
	Summary string
	// Defs are every declaration in the file, enclosing ones before the
	// ones they contain.
	Defs    []*Def
	Imports []*Import
	// MissingImports are the lines of relative imports (naming a path in
	// the repository) that matched no file in the corpus
	// (codegraph.AttrUnresolvedImports).
	MissingImports []int
	// StdImports are the file's imports of its language's standard
	// library (codegraph.AttrStdImports), on the file node only.
	StdImports []string
	Comments   []Comment
	// Uses at module level (outside any declaration), attributed to the
	// file node.
	Uses []Use
	// Env are the environment variables the file reads or sets, each
	// attributed to the innermost declaration spanning its line.
	Env []Env
	// Package, when set, groups modules whose top-level declarations are
	// visible to one another without imports (a Swift module).
	Package string
	// ImplicitSelf means a bare name inside a type's member may name a
	// member of that type or of an enclosing type (Swift).
	ImplicitSelf bool
	// Extensions state conformances of a type declared elsewhere (Swift
	// `extension T: P`).
	Extensions []Extension
	// IncludeScope (C, C++): names resolve by qualified name ("::"
	// separated) among the declarations of this file and of every file it
	// includes, transitively, nearest first; Includes are the files it
	// includes directly. Imports and stars are not used.
	IncludeScope bool
	Includes     []string
	// Using are namespaces whose members are visible unqualified (C++
	// `using namespace`), qualified with "::".
	Using []string
	// NameFallback: a call to a bare name that resolves to nothing matches
	// the corpus's only function of that name outside test code (inferred),
	// as for C. Shell scripts call functions of scripts that source them.
	NameFallback bool
	// FileType marks a module that is itself a type (a Zig file is a
	// struct): a path naming the module, through an import of it, is that
	// type, whose members and fields are the module's top-level
	// declarations, so values of it carry calls (self.cart.add()).
	FileType bool

	seen map[useKey]bool
}

// Extension adds stated supertypes to the type Of names. A Bases entry
// with an empty Kind is "implements" when it names an interface or
// protocol and "inherits" otherwise.
type Extension struct {
	Of    Ref
	Bases []Ref
}

// Env is a read or write of an environment variable named by a literal:
// os.environ["X"], process.env.X, std::env::var("X").
type Env struct {
	Name string
	Line int
	Sets bool
}

// AddEnv records an environment access if name can be a variable.
func (m *Module) AddEnv(name string, line int, sets bool) {
	if extract.EnvName(name) {
		m.Env = append(m.Env, Env{name, line, sets})
	}
}

// useKey identifies a use for de-duplication: one per path, start module
// and call-ness, at its first line.
type useKey struct {
	from, path  string
	call, field bool
}

func keyOf(u Use) useKey {
	return useKey{u.From, strings.Join(u.Path, "\x00"), u.Call, u.Field}
}

// AddUse records a module-level use once per distinct path.
func (m *Module) AddUse(u Use) {
	if m.seen == nil {
		m.seen = map[useKey]bool{}
	}
	if k := keyOf(u); !m.seen[k] {
		m.seen[k] = true
		m.Uses = append(m.Uses, u)
	}
}

// AddUse records a use in d once per distinct path; uses are added in
// source order, so the first line is kept.
func (d *Def) AddUse(u Use) {
	if d.seen == nil {
		d.seen = map[useKey]bool{}
	}
	if k := keyOf(u); !d.seen[k] {
		d.seen[k] = true
		d.Uses = append(d.Uses, u)
	}
}

// Compact drops the bookkeeping AddUse keeps; call it once a module is
// complete.
func (m *Module) Compact() {
	m.seen = nil
	for _, d := range m.Defs {
		d.seen = nil
		d.Uses = slices.Clip(d.Uses)
	}
	m.Uses = slices.Clip(m.Uses)
}

// Def is a declaration.
type Def struct {
	Key, Kind, Name, Qualified string
	StartLine, EndLine         int
	Signature, Summary         string
	// Parent is the declaration this one is a member of (a class, an
	// interface, a namespace or an inline module); nil at module level.
	Parent *Def
	// Scope marks a namespace or inline module: its members are visible
	// unqualified to the declarations inside it.
	Scope bool
	// Partial marks one part of a type declared in several (C# partial):
	// each part is a node, the package's first part is the type the others
	// define (an edge) and that every part's members (declared with ImplOf
	// naming the type) belong to.
	Partial bool
	// FilePrivate keeps a top-level declaration out of its package's shared
	// scope (Swift private and fileprivate), or marks internal linkage (C
	// static, C++ anonymous namespaces), which name fallbacks skip.
	FilePrivate bool
	// Decl marks a declaration without a definition: a C prototype, an
	// extern variable, a C++ member declared in its class. In IncludeScope
	// modules, a definition with the same qualified name, in a file that
	// sees the declaration, gets a defines edge to it.
	Decl bool
	// Lookup are qualified prefixes searched first for names inside the
	// declaration, innermost first (IncludeScope): the class and namespaces
	// of a C++ member defined out of line.
	Lookup []string
	// Type is the type a value's declaration states: a field's or
	// variable's type, a function's return type. Paths through the value
	// continue in that type's members; Call in a path takes a function's
	// result.
	Type *Ref
	// SpanStart and SpanEnd are the byte range, leading documentation
	// included, that rationale comments attach to.
	SpanStart, SpanEnd int
	// Bases are stated supertypes (Kind "inherits" or "implements"; empty
	// to decide by the target, as for Extension).
	Bases []Ref
	// Uses are the calls and references in the declaration's body.
	Uses []Use
	// ImplOf, for a method in a Rust impl block or a member of a Swift
	// extension, is the type it belongs to; ImplTrait is the trait, if any.
	// The resolver attaches the member to the type and links the type to
	// the trait.
	ImplOf, ImplTrait *Ref

	seen    map[useKey]bool
	module  *Module
	members map[string]*Def
	// traitMembers are the members of each trait's impl for this type
	// (Rust impl Trait for T), which a call through the trait runs even
	// where an inherent method of the same name is the member.
	traitMembers map[*Def]map[string]*Def
	fields       map[string]*Def
	bases        []*Def
	owner        *Def // type whose members Self names
	// definition marks the out-of-line definition of a declared member:
	// name fallbacks match the declaration instead.
	definition bool
	// Attrs are extra node attributes (test_kind, test_framework, test_id),
	// merged over the module's.
	Attrs map[string]any
}

// Ref is a path naming a declaration, as written.
type Ref struct {
	// From, when set, is the module the lookup starts in (a front end's
	// resolution of crate::, super:: and the like); otherwise lookup starts
	// in the scope where the path appears.
	From string
	Path []string
	Line int
	Kind string
}

// Use is a call or reference.
type Use struct {
	From string
	Path []string
	Line int
	Call bool
	// Field means the path's last name is a field of the type the rest
	// names, as in a struct literal's field names.
	Field bool
	// Strict: no name fallback when the path does not resolve.
	Strict bool
	// Method: the last name is a method called on a receiver the rest of
	// the path names through fields and calls. When the receiver's type is
	// not known, the method is matched by name, as for an unknown receiver.
	Method bool
}

// Import binds a local name to a module or to a declaration in one.
type Import struct {
	Line int
	// Local is the bound name; dotted for Python's `import a.b`. Empty for
	// side-effect and glob imports.
	Local string
	// File is the target module's path, or "" when it is outside the corpus.
	File string
	// Names is the path inside the target module; empty for the module.
	Names []string
	// Star makes every name of the target module visible.
	Star bool
	// Deferred marks an import that does not run when the module is
	// imported (Python's if TYPE_CHECKING: and __main__ blocks): its edge
	// is imports_deferred, which import cycles do not follow.
	Deferred bool
	// Package, when set instead of File, is an imported package (see
	// Module.Package): Star makes its top-level names visible, and Local
	// binds a name to it.
	Package string
}

// Comment is a source comment, for rationale.
type Comment struct {
	Line, Pos int
	Text      string
}

type edgeID struct{ src, dst, kind string }

// Corpus resolves and emits a set of modules.
type Corpus struct {
	mods     map[string]*Module
	order    []*Module
	binds    map[*Module]map[string]*Import
	stars    map[*Module][]*Import
	top      map[*Module]map[string]*Def
	pkgTop   map[string]map[string]*Def
	qual     map[string][]*Def          // IncludeScope declarations by qualified name
	closures map[*Module]map[string]int // include closures: file -> distance order
	keys     map[string]*Def
	keyFile  map[string]string
	byName   map[string][]*Def // fallback index: methods and types by name
	edges    map[edgeID]codegraph.Edge
	recs     map[string]*codegraph.File
	// fileTypes are the types of FileType modules, keyed like the file.
	fileTypes map[*Module]*Def
	// typing are the declarations whose types are being looked up.
	typing map[*Def]bool
	// unlinked counts, per declaration key, the calls naming it that were
	// dropped because too many declarations share the name; unresolved
	// counts those calls per file (codegraph.AttrUnlinkedCalls).
	unlinked   map[string]int
	unresolved map[string]int
	warnings   []string
}

// Resolve links modules and returns their files, sorted, plus warnings.
func Resolve(modules []*Module) ([]codegraph.File, []string) {
	c := &Corpus{mods: map[string]*Module{}, binds: map[*Module]map[string]*Import{}, stars: map[*Module][]*Import{},
		top: map[*Module]map[string]*Def{}, pkgTop: map[string]map[string]*Def{}, qual: map[string][]*Def{}, keys: map[string]*Def{}, keyFile: map[string]string{}, byName: map[string][]*Def{},
		edges: map[edgeID]codegraph.Edge{}, recs: map[string]*codegraph.File{}, fileTypes: map[*Module]*Def{},
		unlinked: map[string]int{}, unresolved: map[string]int{}}
	c.order = slices.Clone(modules)
	slices.SortFunc(c.order, func(a, b *Module) int { return strings.Compare(a.Path, b.Path) })
	for _, m := range c.order {
		c.mods[m.Path] = m
	}
	for _, m := range c.order {
		c.declare(m)
	}
	for _, m := range c.order {
		c.attachImpls(m)
	}
	for _, m := range c.order {
		for _, d := range m.Defs {
			if c.keys[d.Key] == d {
				c.resolveBases(m, d)
			}
		}
		c.defines(m)
	}
	for _, m := range c.order {
		c.dispatch(m)
	}
	for _, m := range c.order {
		c.resolveUses(m)
		c.rationale(m)
		c.env(m)
	}
	return c.files(), c.warnings
}

// declare records nodes, containment, bindings and the fallback index.
// Repeated keys (overloads, property setters, platform variants) merge into
// the first declaration.
func (c *Corpus) declare(m *Module) {
	var attrs map[string]any
	if m.Test || m.Generated {
		attrs = map[string]any{}
	}
	if m.Test {
		attrs["test"] = true
	}
	if m.Generated {
		attrs["generated"] = true
	}
	// attrs is shared with the module's declarations; the standard
	// library imports are the file's alone.
	fattrs := attrs
	if len(m.StdImports) > 0 {
		fattrs = maps.Clone(attrs)
		if fattrs == nil {
			fattrs = map[string]any{}
		}
		fattrs[codegraph.AttrStdImports] = slices.Clone(m.StdImports)
	}
	c.node(m.Path, codegraph.Node{Key: m.Path, Kind: "file", Name: lastSegment(m.Path), StartLine: 1, EndLine: max(m.Lines, 1),
		Summary: m.Summary, Attrs: fattrs})
	top := map[string]*Def{}
	c.top[m] = top
	other := map[string]bool{}
	for _, d := range m.Defs {
		if d.Kind != FieldKind {
			other[d.Key] = true
		}
	}
	for _, d := range m.Defs {
		if d.Kind == FieldKind && other[d.Key] {
			d.Key += FieldKeySuffix
		}
	}
	for _, d := range m.Defs {
		d.module = m
		if first, dup := c.keys[d.Key]; dup {
			first.Uses = append(first.Uses, d.Uses...)
			first.Bases = append(first.Bases, d.Bases...)
			// Members declared under the duplicate belong to the first.
			for _, o := range m.Defs {
				if o.Parent == d {
					o.Parent = first
				}
			}
			continue
		}
		c.keys[d.Key] = d
		if m.IncludeScope {
			c.qual[d.Qualified] = append(c.qual[d.Qualified], d)
		}
		nattrs := attrs
		if len(d.Attrs) > 0 {
			nattrs = maps.Clone(attrs)
			if nattrs == nil {
				nattrs = map[string]any{}
			}
			maps.Copy(nattrs, d.Attrs)
		}
		if m.IncludeScope && d.Decl && d.Kind == "function" {
			// A C or C++ prototype: what an assembly or other definition
			// elsewhere implements.
			nattrs = maps.Clone(nattrs)
			if nattrs == nil {
				nattrs = map[string]any{}
			}
			nattrs["declaration"] = true
		}
		if !c.node(m.Path, codegraph.Node{Key: d.Key, Kind: d.Kind, Name: clip(d.Name, maxName), QualifiedName: d.Qualified,
			StartLine: d.StartLine, EndLine: d.EndLine, Signature: d.Signature, Summary: d.Summary, Attrs: nattrs}) {
			continue
		}
		c.extracted(m.Path, d.Key, "contains", d.StartLine)
		if p := d.Parent; p != nil && d.Kind == FieldKind {
			if p.fields == nil {
				p.fields = map[string]*Def{}
			}
			if _, ok := p.fields[d.Name]; !ok {
				p.fields[d.Name] = d
			}
			c.extracted(p.Key, d.Key, "contains", d.StartLine)
		} else if p != nil {
			if p.members == nil {
				p.members = map[string]*Def{}
			}
			if _, ok := p.members[d.Name]; !ok {
				p.members[d.Name] = d
			}
			kind := "contains"
			if d.Kind == "method" {
				kind = "method"
				d.owner = p
			}
			c.extracted(p.Key, d.Key, kind, d.StartLine)
			// A C# namespace's types are top-level names of that namespace.
			if p.Kind == "namespace" && m.Package != "" {
				c.addTop(top, d, p.Qualified)
			}
		} else if (d.ImplOf == nil || d.Partial) && d.Kind != "test" {
			// A test block's title is no name code can use.
			c.addTop(top, d, m.Package)
		}
		switch d.Kind {
		case "method", "function", "class", "struct", "union", "interface", "trait", "protocol", "enum", "record":
			c.byName[d.Name] = append(c.byName[d.Name], d)
		}
	}
	if m.FileType {
		t := &Def{Key: m.Path, Kind: "struct", Name: lastSegment(m.Path), module: m, members: map[string]*Def{}, fields: map[string]*Def{}}
		for name, d := range top {
			if d.Kind == FieldKind {
				t.fields[name] = d
			} else {
				t.members[name] = d
			}
		}
		c.fileTypes[m] = t
	}
	binds := map[string]*Import{}
	for _, imp := range m.Imports {
		if imp.File != "" && imp.File != m.Path {
			if _, ok := c.mods[imp.File]; ok {
				kind := "imports"
				if imp.Deferred {
					kind = "imports_deferred"
				}
				c.extracted(m.Path, imp.File, kind, imp.Line)
			}
		}
		if imp.Star {
			if imp.File != "" || imp.Package != "" {
				c.stars[m] = append(c.stars[m], imp)
			}
			continue
		}
		if imp.Local != "" {
			if _, ok := binds[imp.Local]; !ok {
				binds[imp.Local] = imp
			}
		}
	}
	c.binds[m] = binds
}

// addTop makes d a top-level name of its module and, outside internal
// linkage, of package pkg. The first declaration of a name wins.
func (c *Corpus) addTop(top map[string]*Def, d *Def, pkg string) {
	if _, ok := top[d.Name]; !ok {
		top[d.Name] = d
	}
	if pkg == "" || d.FilePrivate {
		return
	}
	pt := c.pkgTop[pkg]
	if pt == nil {
		pt = map[string]*Def{}
		c.pkgTop[pkg] = pt
	}
	if prev, ok := pt[d.Name]; !ok || prev.Partial && d.Partial && !namedFile(prev) && namedFile(d) {
		// The canonical part of a partial type is the one in the file
		// named after it (Cart.cs), else the first.
		pt[d.Name] = d
	}
}

// namedFile reports a declaration in the file named after it.
func namedFile(d *Def) bool {
	b := lastSegment(d.module.Path)
	if i := strings.LastIndexByte(b, '.'); i >= 0 {
		b = b[:i]
	}
	return b == d.Name
}

// canonical is the part of a partial type that its other parts and all
// their members attach to: the package's first declaration of the name.
func (c *Corpus) canonical(t *Def) *Def {
	if !t.Partial {
		return t
	}
	pkg := t.module.Package
	if t.Parent != nil && t.Parent.Kind == "namespace" {
		pkg = t.Parent.Qualified
	}
	if x := c.pkgTop[pkg][t.Name]; x != nil {
		return x
	}
	return t
}

// attachImpls makes Rust impl methods and Swift extension members members
// of their type, and links the type to the extension's supertypes.
func (c *Corpus) attachImpls(m *Module) {
	for _, d := range m.Defs {
		if d.ImplOf == nil || c.keys[d.Key] != d {
			continue
		}
		if d.Partial {
			// A part of a partial type (C#) defines the canonical part.
			if t := c.canonical(d); t != d {
				c.extracted(d.Key, t.Key, "defines", d.StartLine)
			}
			continue
		}
		t, _ := c.lookupRef(m, scopeOf(d), *d.ImplOf)
		if t == nil || t.Kind == "namespace" {
			continue
		}
		t = c.canonical(t)
		// A definition of a member its type declares (C++ out of line):
		// the declaration stays the member, joined by defines.
		if mem := t.members[d.Name]; mem != nil && mem != d && mem.Decl {
			d.owner, d.definition = t, true
			continue
		}
		if f := t.fields[d.Name]; f != nil && f != d && f.Decl {
			d.owner, d.definition = t, true
			continue
		}
		kind := "contains"
		switch d.Kind {
		case FieldKind:
			if t.fields == nil {
				t.fields = map[string]*Def{}
			}
			if _, ok := t.fields[d.Name]; !ok {
				t.fields[d.Name] = d
			}
		default:
			if t.members == nil {
				t.members = map[string]*Def{}
			}
			if _, ok := t.members[d.Name]; !ok {
				t.members[d.Name] = d
			}
			if d.Kind == "method" {
				kind = "method"
			}
		}
		// A nested type is its own Self; any other member's is t.
		if !typeKinds[d.Kind] {
			d.owner = t
		}
		c.extracted(t.Key, d.Key, kind, d.StartLine)
		if d.ImplTrait != nil {
			if tr, _ := c.lookupRef(m, nil, *d.ImplTrait); tr != nil {
				c.extracted(t.Key, tr.Key, "implements", d.ImplTrait.Line)
				t.bases = appendUnique(t.bases, tr)
				if t.traitMembers == nil {
					t.traitMembers = map[*Def]map[string]*Def{}
				}
				if t.traitMembers[tr] == nil {
					t.traitMembers[tr] = map[string]*Def{}
				}
				t.traitMembers[tr][d.Name] = d
			}
		}
	}
	for _, x := range m.Extensions {
		t, _ := c.lookupRef(m, nil, x.Of)
		if t == nil {
			continue
		}
		for _, r := range x.Bases {
			c.base(m, t, nil, r)
		}
	}
}

// baseKind is r's edge kind to t.
func baseKind(r Ref, t *Def) string {
	switch {
	case r.Kind != "":
		return r.Kind
	case t.Kind == "interface" || t.Kind == "protocol" || t.Kind == "trait":
		return "implements"
	}
	return "inherits"
}

func (c *Corpus) resolveBases(m *Module, d *Def) {
	for _, r := range d.Bases {
		c.base(m, d, d.Parent, r)
	}
}

// base links d to the supertype r names, looked up from scope.
func (c *Corpus) base(m *Module, d, scope *Def, r Ref) {
	t, bound := c.lookupRef(m, scope, r)
	switch {
	case t == d:
	case t != nil:
		c.extracted(d.Key, t.Key, baseKind(r, t), r.Line)
		// Every part of a partial type contributes the type's bases.
		ct := c.canonical(d)
		ct.bases = appendUnique(ct.bases, t)
	case !bound && len(r.Path) > 0:
		if cands := c.candidates(r.Path[len(r.Path)-1], typeKinds); len(cands) == 1 && cands[0] != d {
			c.edge(d.Key, cands[0].Key, baseKind(r, cands[0]), r.Line, codegraph.ProvenanceInferred, uniqueBaseConf)
			ct := c.canonical(d)
			ct.bases = appendUnique(ct.bases, cands[0])
		}
	}
}

func (c *Corpus) resolveUses(m *Module) {
	for _, u := range m.Uses {
		c.use(m, nil, m.Path, u)
	}
	for _, d := range m.Defs {
		if c.keys[d.Key] != d {
			continue
		}
		for _, u := range d.Uses {
			c.use(m, d, d.Key, u)
		}
	}
}

var (
	typeKinds     = map[string]bool{"class": true, "struct": true, "union": true, "interface": true, "trait": true, "protocol": true, "enum": true, "record": true}
	methodKinds   = map[string]bool{"method": true}
	functionKinds = map[string]bool{"function": true}
	callable      = map[string]bool{"function": true, "method": true, "class": true, "struct": true, "macro": true}
)

func (c *Corpus) use(m *Module, d *Def, src string, u Use) {
	if len(u.Path) == 0 {
		return
	}
	if u.Field {
		if len(u.Path) < 2 {
			return
		}
		var owner *Def
		if len(u.Path) == 2 && u.Path[0] == Self {
			owner = ownerOf(d)
		} else {
			owner, _ = c.lookupRef(m, scopeOf(d), Ref{From: u.From, Path: u.Path[:len(u.Path)-1]})
		}
		if owner != nil {
			if f, inherited := c.fieldOf(owner, u.Path[len(u.Path)-1]); f != nil && !inherited {
				c.extracted(src, f.Key, "references", u.Line)
			} else if f != nil {
				c.edge(src, f.Key, "references", u.Line, codegraph.ProvenanceInferred, inheritedConf)
			}
		}
		return
	}
	if m.ImplicitSelf && u.From == "" && u.Path[0] != Self && u.Path[0] != Super && u.Path[0] != "" {
		if c.implicitSelf(m, d, src, &u) {
			return
		}
	}
	var t *Def
	// fallback: the receiver's type is unknown, so a method call may be
	// matched by name.
	fallback := false
	conf, prov := certain, codegraph.ProvenanceExtracted
	switch u.Path[0] {
	case Self:
		owner := ownerOf(d)
		if owner == nil || len(u.Path) < 2 {
			return
		}
		// A field read or written, or used as a receiver (self.items.add()).
		fld, inherited := c.fieldOf(owner, u.Path[1])
		fieldEdge := func() {
			if inherited {
				c.edge(src, fld.Key, "references", u.Line, codegraph.ProvenanceInferred, inheritedConf)
			} else {
				c.extracted(src, fld.Key, "references", u.Line)
			}
		}
		if fld != nil && (!u.Call || len(u.Path) > 2) {
			fieldEdge()
			if len(u.Path) == 2 {
				return
			}
		}
		var typed *Def // through the field's stated type: this->conn.open()
		if fld != nil && len(u.Path) > 2 {
			typed = c.walk(fld, u.Path[2:], 0)
		}
		if typed != nil {
			t = typed
		} else if mem := owner.members[u.Path[1]]; mem != nil {
			t = c.walk(mem, u.Path[2:], 0)
		} else if mem := c.inherited(owner, u.Path[1], 0, map[*Def]bool{}); mem != nil {
			t, conf, prov = c.walk(mem, u.Path[2:], 0), inheritedConf, codegraph.ProvenanceInferred
		} else if fld != nil && len(u.Path) == 2 {
			// self.callback(): a call through a field.
			fieldEdge()
			return
		} else {
			// self.attr.m(): attr's type is unknown. self.m() with no such
			// member is probably inherited from outside the corpus.
			fallback = len(u.Path) > 2
		}
	case Super:
		if owner := ownerOf(d); owner != nil && len(u.Path) >= 2 {
			if mem := c.inherited(owner, u.Path[1], 0, map[*Def]bool{}); mem != nil {
				t = c.walk(mem, u.Path[2:], 0)
			}
		}
	default:
		var bound bool
		t, bound = c.lookupRef(m, scopeOf(d), Ref{From: u.From, Path: u.Path})
		fallback = !bound
	}
	if t == nil {
		if u.Method {
			fallback = true
		}
		if fallback && u.Call && len(u.Path) == 1 && m.IncludeScope {
			// C: a function no visible declaration names, by its unique
			// external definition.
			if f := c.uniqueFunction(u.Path[0]); f != nil {
				c.edge(src, f.Key, "calls", u.Line, codegraph.ProvenanceInferred, uniqueBaseConf)
			}
			return
		}
		if fallback && u.Call && len(u.Path) == 1 && m.NameFallback && !u.Strict {
			var named []*Def
			for _, x := range c.candidates(u.Path[0], functionKinds) {
				if !x.FilePrivate && !x.module.Test {
					named = append(named, x)
				}
			}
			switch {
			case len(named) == 1:
				c.edge(src, named[0].Key, "calls", u.Line, codegraph.ProvenanceInferred, uniqueBaseConf)
			case len(named) > 1:
				c.dropped(m, named)
			}
			return
		}
		if !fallback || !u.Call || len(u.Path) < 2 || u.Strict {
			return
		}
		// A file-private method (C++ internal linkage, Swift fileprivate,
		// a Vue component's options member) is no candidate from another
		// file.
		cands := slices.DeleteFunc(c.candidates(u.Path[len(u.Path)-1], methodKinds), func(x *Def) bool {
			return x.FilePrivate && x.module != m
		})
		switch {
		case len(cands) == 1:
			c.edge(src, cands[0].Key, "calls", u.Line, codegraph.ProvenanceInferred, uniqueCallConf)
		case len(cands) > 1 && len(cands) <= maxAmbiguous:
			for _, x := range cands {
				c.edge(src, x.Key, "calls", u.Line, codegraph.ProvenanceAmbiguous, ambiguousConf)
			}
		case len(cands) > maxAmbiguous:
			c.dropped(m, cands)
		}
		return
	}
	kind := "references"
	if u.Call && callable[t.Kind] {
		kind = "calls"
	}
	c.edge(src, t.Key, kind, u.Line, prov, conf)
	// Calling a type (Cart(), new Cart()) runs its constructor.
	if u.Call && typeKinds[t.Kind] {
		if ctor := constructorOf(t); ctor != nil {
			c.edge(src, ctor.Key, "calls", u.Line, prov, conf)
		}
	}
}

// dropped records a call left without an edge although the corpus
// declares its name: any of cands may be its target, so their callers in
// the graph are incomplete.
func (c *Corpus) dropped(m *Module, cands []*Def) {
	c.unresolved[m.Path]++
	for _, x := range cands {
		c.unlinked[x.Key]++
	}
}

// constructorNames are the member names front ends give constructors:
// Swift, TypeScript, Java (the JVM's), C# (the CLR's) and Python.
var constructorNames = []string{"init", "constructor", "<init>", ".ctor", "__init__"}

func constructorOf(t *Def) *Def {
	for _, n := range constructorNames {
		if m := t.members[n]; m != nil && methodKinds[m.Kind] {
			return m
		}
	}
	return nil
}

// dispatch links each method of a type's supertypes to the type's own
// method of the same name, which a call through the supertype may run: an
// interface, protocol or trait method to its implementations, a base
// method to its overrides. An indirect_call, inferred, as for Go's
// interfaces: graph_affected on an implementation then reaches what calls
// it through the interface. Constructors are left out: constructing the
// base does not run a subtype's.
func (c *Corpus) dispatch(m *Module) {
	for _, d := range m.Defs {
		if c.keys[d.Key] != d || !typeKinds[d.Kind] || len(d.members) == 0 {
			continue
		}
		seen := map[*Def]bool{d: true}
		var up func(t *Def, depth int)
		up = func(t *Def, depth int) {
			if depth > maxDepth {
				return
			}
			for _, b := range t.bases {
				if seen[b] {
					continue
				}
				seen[b] = true
				for name, bm := range b.members {
					impl := d.traitMembers[b][name]
					if impl == nil {
						impl = d.members[name]
					}
					if impl == nil || impl == bm || !methodKinds[bm.Kind] || !methodKinds[impl.Kind] || slices.Contains(constructorNames, name) {
						continue
					}
					c.edge(bm.Key, impl.Key, "indirect_call", 0, codegraph.ProvenanceInferred, inheritedConf)
				}
				up(b, depth+1)
			}
		}
		up(d, 0)
	}
}

// implicitSelf handles a bare name that names a member of the type the use
// is in (rewriting u to a Self path), or of an enclosing type: a nested
// type or static member, linked here. It reports whether the use is done.
func (c *Corpus) implicitSelf(m *Module, d *Def, src string, u *Use) bool {
	owner := ownerOf(d)
	if owner == nil {
		return false
	}
	name := u.Path[0]
	if f, _ := c.fieldOf(owner, name); f != nil || owner.members[name] != nil || c.inherited(owner, name, 0, map[*Def]bool{}) != nil {
		u.Path = append([]string{Self}, u.Path...)
		return false
	}
	for o := ownerOf(owner.Parent); o != nil; o = ownerOf(o.Parent) {
		var t *Def
		if mem := o.members[name]; mem != nil {
			t = c.walk(mem, u.Path[1:], 0)
		} else if f := o.fields[name]; f != nil {
			t = f // a static property; what follows it has an unknown type
		} else {
			continue
		}
		if t != nil {
			kind := "references"
			if u.Call && callable[t.Kind] {
				kind = "calls"
			}
			c.extracted(src, t.Key, kind, u.Line)
		}
		return true
	}
	return false
}

// ownerOf is the type whose members Self names inside d.
func ownerOf(d *Def) *Def {
	for x := d; x != nil; x = x.Parent {
		if x.owner != nil {
			return x.owner
		}
		if typeKinds[x.Kind] {
			return x
		}
	}
	return nil
}

// scopeOf is the innermost namespace or inline module enclosing d, or a
// declaration with Lookup prefixes.
func scopeOf(d *Def) *Def {
	for x := d; x != nil; x = x.Parent {
		if x.Scope || len(x.Lookup) > 0 {
			return x
		}
	}
	return nil
}

// lookupRef resolves r where it appears: inside scope (a namespace or
// inline module) and its enclosing scopes, then module m. bound reports
// that the path's head is bound (to something outside the corpus, or to a
// declaration without the named member), so no fallback applies.
func (c *Corpus) lookupRef(m *Module, scope *Def, r Ref) (*Def, bool) {
	if len(r.Path) == 0 {
		return nil, true
	}
	if r.From != "" {
		if r.From == Extern {
			return nil, true
		}
		return c.lookupIn(r.From, r.Path, 0)
	}
	if m.IncludeScope {
		return c.includeRef(m, scope, r.Path)
	}
	for s := scope; s != nil; s = s.Parent {
		if !s.Scope {
			continue
		}
		if mem := s.members[r.Path[0]]; mem != nil {
			return c.walk(mem, r.Path[1:], 0), true
		}
	}
	return c.lookupIn(m.Path, r.Path, 0)
}

// includeRef resolves a path in an IncludeScope module: under each
// enclosing namespace (and Lookup prefix) of scope, innermost first, then
// the file's using namespaces, then the global scope. The longest prefix
// of the path with a visible declaration wins; the rest are members.
func (c *Corpus) includeRef(m *Module, scope *Def, path []string) (*Def, bool) {
	var prefixes []string
	for s := scope; s != nil; s = s.Parent {
		if s.Scope && s.Qualified != "" {
			prefixes = append(prefixes, s.Qualified)
		}
		prefixes = append(prefixes, s.Lookup...)
	}
	prefixes = append(append(prefixes, m.Using...), "")
	for _, p := range prefixes {
		for k := len(path); k >= 1; k-- {
			q := strings.Join(path[:k], "::")
			if p != "" {
				q = p + "::" + q
			}
			if d := c.visible(m, q); d != nil {
				return c.walk(d, path[k:], 0), true
			}
		}
	}
	return nil, false
}

// visible is the declaration with qualified name q nearest m in m's
// include closure.
func (c *Corpus) visible(m *Module, q string) *Def {
	cands := c.qual[q]
	if len(cands) == 0 {
		return nil
	}
	cl := c.closureOf(m)
	var best *Def
	bi := 0
	for _, d := range cands {
		if c.keys[d.Key] != d {
			continue
		}
		if i, ok := cl[d.module.Path]; ok && (best == nil || i < bi) {
			best, bi = d, i
		}
	}
	return best
}

// maxClosures bounds the include closures kept at once.
const maxClosures = 64

// closureOf is m's transitive include closure, breadth first, m itself 0.
func (c *Corpus) closureOf(m *Module) map[string]int {
	if cl, ok := c.closures[m]; ok {
		return cl
	}
	// Resolution works module by module, with lookups into a few others
	// (through stated types), so a small cache is enough.
	if c.closures == nil || len(c.closures) >= maxClosures {
		c.closures = map[*Module]map[string]int{}
	}
	cl := map[string]int{m.Path: 0}
	queue := []*Module{m}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, inc := range x.Includes {
			if _, seen := cl[inc]; seen {
				continue
			}
			if y := c.mods[inc]; y != nil {
				cl[inc] = len(cl)
				queue = append(queue, y)
			}
		}
	}
	c.closures[m] = cl
	return cl
}

// defines links each definition in an IncludeScope module to the nearest
// declaration of the same qualified name it sees.
func (c *Corpus) defines(m *Module) {
	if !m.IncludeScope {
		return
	}
	for _, d := range m.Defs {
		if c.keys[d.Key] != d || d.Decl {
			continue
		}
		switch d.Kind {
		case "function", "method", "variable", FieldKind:
		default:
			continue
		}
		cl := c.closureOf(m)
		var best *Def
		bi := 0
		for _, x := range c.qual[d.Qualified] {
			if x == d || !x.Decl || c.keys[x.Key] != x {
				continue
			}
			if i, ok := cl[x.module.Path]; ok && (best == nil || i < bi) {
				best, bi = x, i
			}
		}
		if best != nil {
			c.extracted(d.Key, best.Key, "defines", d.StartLine)
		}
	}
}

// uniqueFunction is the only definition of a function with external
// linkage named name, if there is exactly one.
func (c *Corpus) uniqueFunction(name string) *Def {
	var out *Def
	for _, d := range c.qual[name] {
		if d.Kind != "function" || d.Decl || d.FilePrivate || c.keys[d.Key] != d {
			continue
		}
		if out != nil {
			return nil
		}
		out = d
	}
	return out
}

// lookupIn resolves names at the top level of the module at file.
func (c *Corpus) lookupIn(file string, names []string, depth int) (*Def, bool) {
	m := c.mods[file]
	if m == nil || len(names) == 0 || depth > maxDepth {
		return nil, m == nil
	}
	if d := c.top[m][names[0]]; d != nil {
		return c.walk(d, names[1:], depth), true
	}
	if m.Package != "" {
		if d := c.pkgTop[m.Package][names[0]]; d != nil {
			return c.walk(d, names[1:], depth), true
		}
	}
	// Longest dotted binding first, for Python's `import a.b.c`.
	for k := len(names); k >= 1; k-- {
		imp := c.binds[m][strings.Join(names[:k], ".")]
		if imp == nil {
			continue
		}
		rest := append(slices.Clone(imp.Names), names[k:]...)
		if imp.Package != "" {
			if len(rest) == 0 {
				return nil, true
			}
			if d := c.pkgTop[imp.Package][rest[0]]; d != nil {
				return c.walk(d, rest[1:], depth), true
			}
			return nil, true
		}
		if imp.File == "" {
			return nil, true
		}
		if len(rest) == 0 {
			// The module itself: a type, for a FileType module.
			if t := c.fileTypes[c.mods[imp.File]]; t != nil {
				return t, true
			}
			return nil, true
		}
		if imp.File == file && slices.Equal(rest, names) {
			return nil, true
		}
		d, _ := c.lookupIn(imp.File, rest, depth+1)
		return d, true
	}
	for _, s := range c.stars[m] {
		if s.Package != "" {
			if d := c.pkgTop[s.Package][names[0]]; d != nil && s.Package != m.Package {
				return c.walk(d, names[1:], depth), true
			}
			continue
		}
		if s.File == file {
			continue
		}
		if d, _ := c.lookupIn(s.File, names, depth+1); d != nil {
			return d, true
		}
	}
	return nil, false
}

// walk follows member names from d, through base types where needed. The
// last name may also be a field (Cls.attr, Struct { field }).
func (c *Corpus) walk(d *Def, names []string, depth int) *Def {
	for i, n := range names {
		if d == nil {
			return nil
		}
		if n == Call {
			d = c.typeOf(d, depth)
			continue
		}
		if !typeKinds[d.Kind] && d.Type != nil {
			// A value: its members are its type's.
			d = c.typeOf(d, depth)
			if d == nil {
				return nil
			}
		}
		mem := d.members[n]
		if mem == nil {
			mem = c.inherited(d, n, depth, map[*Def]bool{})
		}
		if mem == nil && (i == len(names)-1 || typeKinds[d.Kind]) {
			// A field: the path's end, or a value whose type the rest of
			// the path continues in (cli.flags.resolve()).
			mem, _ = c.fieldOf(d, n)
		}
		d = mem
	}
	return d
}

// typeOf is the type d's declaration states, if it resolves.
func (c *Corpus) typeOf(d *Def, depth int) *Def {
	if d == nil || d.Type == nil || d.module == nil || depth > maxDepth || c.typing[d] {
		return nil
	}
	// A type stated through calls may lead back to d (Lua's `function
	// M.f() return M.f() end`, or two functions returning each other's
	// results), and lookups restart their depth.
	if c.typing == nil {
		c.typing = map[*Def]bool{}
	}
	c.typing[d] = true
	defer delete(c.typing, d)
	t, _ := c.lookupRef(d.module, scopeOf(d), *d.Type)
	if t == nil || !typeKinds[t.Kind] {
		return nil
	}
	return t
}

// fieldOf finds a field of d by name, on d itself or else on its base
// types (inherited).
func (c *Corpus) fieldOf(d *Def, name string) (f *Def, inherited bool) {
	if f := d.fields[name]; f != nil {
		return f, false
	}
	var find func(x *Def, depth int, seen map[*Def]bool) *Def
	find = func(x *Def, depth int, seen map[*Def]bool) *Def {
		if depth > maxDepth || seen[x] {
			return nil
		}
		seen[x] = true
		for _, b := range x.bases {
			if f := b.fields[name]; f != nil {
				return f
			}
			if f := find(b, depth+1, seen); f != nil {
				return f
			}
		}
		return nil
	}
	if f := find(d, 0, map[*Def]bool{}); f != nil {
		return f, true
	}
	return nil, false
}

func (c *Corpus) inherited(d *Def, name string, depth int, seen map[*Def]bool) *Def {
	if depth > maxDepth || seen[d] {
		return nil
	}
	seen[d] = true
	for _, b := range d.bases {
		if mem := b.members[name]; mem != nil {
			return mem
		}
		if mem := c.inherited(b, name, depth+1, seen); mem != nil {
			return mem
		}
	}
	return nil
}

func (c *Corpus) candidates(name string, kinds map[string]bool) []*Def {
	var out []*Def
	for _, d := range c.byName[name] {
		if kinds[d.Kind] && c.keys[d.Key] == d && !d.definition {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b *Def) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// rationaleRe matches graphify's rationale markers at the start of a
// comment line.
var rationaleRe = regexp.MustCompile(`^(NOTE|WHY|HACK|IMPORTANT)(\([^)]*\))?:\s*(.+)`)

// rationale turns NOTE:/WHY:/HACK:/IMPORTANT: comments into rationale nodes
// linked to the innermost declaration they sit in or document. Comments on
// consecutive lines form one group, whose text is the node's summary.
func (c *Corpus) rationale(m *Module) {
	type group struct {
		first, pos, last int
		lines            []string
	}
	var groups []group
	for _, cm := range m.Comments {
		lines := strings.Split(CleanComment(cm.Text), "\n")
		if n := len(groups); n > 0 && groups[n-1].last+1 == cm.Line {
			g := &groups[n-1]
			g.lines = append(g.lines, lines...)
			g.last = cm.Line + len(lines) - 1
			continue
		}
		groups = append(groups, group{cm.Line, cm.Pos, cm.Line + len(lines) - 1, lines})
	}
	for _, g := range groups {
		summary := strings.TrimSpace(strings.Join(g.lines, "\n"))
		for i, ln := range g.lines {
			mt := rationaleRe.FindStringSubmatch(strings.TrimSpace(ln))
			if mt == nil {
				continue
			}
			line := g.first + i
			key := m.Path + "#L" + strconv.Itoa(line)
			target := m.Path
			best := -1
			for _, d := range m.Defs {
				if c.keys[d.Key] != d || g.pos < d.SpanStart || g.pos > d.SpanEnd {
					continue
				}
				if span := d.SpanEnd - d.SpanStart; best < 0 || span < best {
					best, target = span, d.Key
				}
			}
			if c.node(m.Path, codegraph.Node{Key: key, Kind: "rationale", Name: clip(mt[1]+": "+mt[3], 120),
				StartLine: line, EndLine: line, Summary: summary}) {
				c.extracted(key, target, "rationale_for", line)
				c.extracted(m.Path, key, "contains", line)
			}
		}
	}
}

// CleanComment strips comment markers (#, //, ///, //!, /* */, leading *)
// from each line.
func CleanComment(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "/*") {
		s = strings.TrimSuffix(strings.TrimLeft(strings.TrimPrefix(s, "/*"), "*!"), "*/")
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(ln, "//"):
			ln = strings.TrimLeft(ln, "/!")
		case strings.HasPrefix(ln, "#"):
			ln = strings.TrimPrefix(ln, "#")
		case strings.HasPrefix(ln, "*"):
			ln = strings.TrimPrefix(ln, "*")
		}
		lines[i] = strings.TrimSpace(ln)
	}
	return strings.Join(lines, "\n")
}

func (c *Corpus) node(file string, n codegraph.Node) bool {
	if _, dup := c.keyFile[n.Key]; dup {
		return false
	}
	n.Signature = clip(n.Signature, maxSignature)
	n.Summary = clip(n.Summary, maxSummary)
	c.keyFile[n.Key] = file
	r := c.recs[file]
	if r == nil {
		lang := ""
		if m := c.mods[file]; m != nil {
			lang = m.Language
		}
		r = &codegraph.File{Path: file, Language: lang}
		c.recs[file] = r
	}
	r.Nodes = append(r.Nodes, n)
	return true
}

func (c *Corpus) edge(src, dst, kind string, line int, provenance string, confidence int) {
	if src == "" || dst == "" || src == dst {
		return
	}
	id := edgeID{src, dst, kind}
	if prev, ok := c.edges[id]; ok && (prev.Confidence > confidence ||
		prev.Confidence == confidence && (prev.Line == 0 || prev.Line <= line)) {
		return
	}
	c.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: provenance, Confidence: confidence, Line: line}
}

func (c *Corpus) extracted(src, dst, kind string, line int) {
	c.edge(src, dst, kind, line, codegraph.ProvenanceExtracted, certain)
}

// env links a module's environment accesses to their variables, from the
// innermost declaration spanning each line, else the file. extract.Link
// adds the variables' nodes.
func (c *Corpus) env(m *Module) {
	for _, a := range m.Env {
		src, span := m.Path, 0
		for _, d := range m.Defs {
			if c.keys[d.Key] != d || d.StartLine > a.Line || max(d.EndLine, d.StartLine) < a.Line {
				continue
			}
			if s := d.EndLine - d.StartLine; src == m.Path || s < span {
				src, span = d.Key, s
			}
		}
		kind := extract.EnvReads
		if a.Sets {
			kind = extract.EnvSets
		}
		c.extracted(src, extract.EnvKey(a.Name), kind, a.Line)
	}
}

// files assembles the per-file records: each edge goes to the file that
// defines its source node, and edges to keys never emitted are dropped,
// except environment variables, whose nodes extract.Link adds.
func (c *Corpus) files() []codegraph.File {
	for _, ed := range c.edges {
		srcFile, ok := c.keyFile[ed.Src]
		if !ok {
			continue
		}
		if _, ok := c.keyFile[ed.Dst]; !ok && !strings.HasPrefix(ed.Dst, extract.EnvKey("")) {
			continue
		}
		r := c.recs[srcFile]
		r.Edges = append(r.Edges, ed)
	}
	out := make([]codegraph.File, 0, len(c.recs))
	for _, r := range c.recs {
		for i := range r.Nodes {
			n := &r.Nodes[i]
			set := map[string]int{codegraph.AttrUnlinkedCalls: c.unlinked[n.Key]}
			if n.Key == r.Path && n.Kind == "file" {
				set = map[string]int{codegraph.AttrUnresolvedCalls: c.unresolved[r.Path]}
				if m := c.mods[r.Path]; m != nil {
					lines := slices.Clone(m.MissingImports)
					slices.Sort(lines)
					set[codegraph.AttrUnresolvedImports] = len(slices.Compact(lines))
				}
			}
			for k, v := range set {
				if v <= 0 {
					continue
				}
				attrs := maps.Clone(n.Attrs) // module attrs are shared between nodes
				if attrs == nil {
					attrs = map[string]any{}
				}
				attrs[k] = v
				n.Attrs = attrs
			}
		}
		slices.SortFunc(r.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
		slices.SortFunc(r.Edges, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func appendUnique(s []*Def, d *Def) []*Def {
	if slices.Contains(s, d) {
		return s
	}
	return append(s, d)
}

func lastSegment(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// Flatten collapses runs of whitespace, for signatures.
func Flatten(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
