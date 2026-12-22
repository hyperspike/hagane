package graphql

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"unicode"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// gqlgenConfig is what the links need from a gqlgen.yml: its schema
// globs, where gqlgen writes resolvers and models, and models bound to
// existing Go types. Paths are relative to the file's directory.
type gqlgenConfig struct {
	dir      string
	schema   []*regexp.Regexp
	resolver string   // directory of the resolver package
	models   []string // directories searched for a type's model
	bound    map[string][]string
	goMods   map[string]string // module path -> directory
}

type gqlgenYAML struct {
	Schema   any `yaml:"schema"`
	Exec     struct{ Filename, Dir string }
	Model    struct{ Filename string }
	Resolver struct {
		Filename string
		Dir      string
	}
	Autobind []string `yaml:"autobind"`
	Models   map[string]struct {
		Model any `yaml:"model"`
	} `yaml:"models"`
}

var goModRe = regexp.MustCompile(`(?m)^module\s+(\S+)`)

func (s *state) loadGqlgen(fsys fs.FS, configs, goMods []string) {
	mods := map[string]string{}
	for _, g := range goMods {
		if src, err := fs.ReadFile(fsys, g); err == nil {
			if m := goModRe.FindSubmatch(src); m != nil {
				mods[string(m[1])] = path.Dir(g)
			}
		}
	}
	for _, p := range configs {
		src, err := fs.ReadFile(fsys, p)
		if err != nil || len(src) > 1<<20 {
			continue
		}
		var y gqlgenYAML
		if err := goyaml.Unmarshal(src, &y); err != nil {
			s.warnings = append(s.warnings, p+": "+firstLine(err.Error()))
			continue
		}
		dir := path.Dir(p)
		c := &gqlgenConfig{dir: dir, bound: map[string][]string{}, goMods: mods}
		globs := []string{"schema.graphql"} // gqlgen's default
		switch v := y.Schema.(type) {
		case string:
			globs = []string{v}
		case []any:
			globs = nil
			for _, g := range v {
				if gs, ok := g.(string); ok {
					globs = append(globs, gs)
				}
			}
		}
		for _, g := range globs {
			if re := globRe(path.Join(dir, g)); re != nil {
				c.schema = append(c.schema, re)
			}
		}
		join := func(p string) string { return path.Clean(path.Join(dir, p)) }
		// Without a resolver section gqlgen generates no resolvers: they are
		// wherever the project wrote them, found by name.
		switch {
		case y.Resolver.Dir != "":
			c.resolver = join(y.Resolver.Dir)
		case y.Resolver.Filename != "":
			c.resolver = path.Dir(join(y.Resolver.Filename))
		}
		// Models default to models_gen.go beside the configuration.
		if y.Model.Filename != "" {
			c.models = append(c.models, path.Dir(join(y.Model.Filename)))
		} else {
			c.models = append(c.models, dir)
		}
		for _, ip := range y.Autobind {
			if d := c.importDir(ip); d != "" {
				c.models = append(c.models, d)
			}
		}
		for name, m := range y.Models {
			var refs []string
			switch v := m.Model.(type) {
			case string:
				refs = []string{v}
			case []any:
				for _, r := range v {
					if rs, ok := r.(string); ok {
						refs = append(refs, rs)
					}
				}
			}
			c.bound[name] = refs
		}
		s.gqlgen = append(s.gqlgen, c)
	}
}

// importDir maps a Go import path to its corpus directory.
func (c *gqlgenConfig) importDir(ip string) string {
	best, dir := "", ""
	for mod, d := range c.goMods {
		if (ip == mod || strings.HasPrefix(ip, mod+"/")) && len(mod) > len(best) {
			best, dir = mod, path.Join(d, strings.TrimPrefix(ip, mod))
		}
	}
	return dir
}

// globRe compiles a schema glob (`*`, `**`, `?`) to a path regexp.
func globRe(g string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

// gqlgenLinks links a schema file's types and fields to what gqlgen
// generates for them: Query.cart to queryResolver.Cart, Cart.items to
// cartResolver.Items when the field has a resolver, and each type to its
// model. Each is a ref that names the Go declaration exactly, so names
// gqlgen did not generate give no edge.
func (s *state) gqlgenLinks(f *file) {
	for _, c := range s.gqlgen {
		in := false
		for _, re := range c.schema {
			in = in || re.MatchString(f.rel)
		}
		if !in {
			continue
		}
		for _, n := range f.out.Nodes {
			switch n.Kind {
			case "type", "interface", "input", "enum", "union", "scalar":
				if bs := c.bound[n.Name]; len(bs) > 0 {
					for _, b := range bs {
						i := strings.LastIndexByte(b, '.')
						if i < 0 {
							continue
						}
						if d := c.importDir(b[:i]); d != "" {
							f.refs = append(f.refs, extract.Ref{Src: n.Key, Kind: "references", Line: n.StartLine, Path: d,
								Fragment: b[i+1:], Exact: true})
						}
					}
					continue
				}
				if n.Kind == "scalar" || s.isRoot(n.Name) {
					continue
				}
				for _, d := range c.models {
					f.refs = append(f.refs, extract.Ref{Src: n.Key, Kind: "references", Line: n.StartLine, Path: d,
						Fragment: GoName(n.Name), Exact: true})
				}
			case "field":
				typ, field, ok := strings.Cut(n.QualifiedName, ".")
				if !ok {
					continue
				}
				method := lowerFirst(GoName(typ)) + "Resolver." + GoName(field)
				if c.resolver != "" {
					f.refs = append(f.refs, extract.Ref{Src: n.Key, Kind: "references", Line: n.StartLine, Path: c.resolver,
						Fragment: method, Exact: true})
				} else {
					f.refs = append(f.refs, extract.Ref{Src: n.Key, Kind: "references", Line: n.StartLine, Span: method,
						NodeKind: "method"})
				}
			}
		}
	}
}

func (s *state) isRoot(name string) bool {
	for _, r := range s.roots {
		if r == name {
			return true
		}
	}
	return false
}

// initialisms gqlgen writes in capitals (its templates.ToGo list).
var initialisms = map[string]bool{"ACL": true, "API": true, "ASCII": true, "CPU": true, "CSS": true, "DNS": true,
	"EOF": true, "GUID": true, "HTML": true, "HTTP": true, "HTTPS": true, "ID": true, "IP": true, "JSON": true,
	"LHS": true, "QPS": true, "RAM": true, "RHS": true, "RPC": true, "SLA": true, "SMTP": true, "SQL": true,
	"SSH": true, "TCP": true, "TLS": true, "TTL": true, "UDP": true, "UI": true, "UID": true, "UUID": true,
	"URI": true, "URL": true, "UTF8": true, "VM": true, "XML": true, "XMPP": true, "XSRF": true, "XSS": true}

// GoName is the Go identifier gqlgen gives a GraphQL name: words (split
// at underscores and case changes) capitalised, initialisms in capitals.
func GoName(name string) string {
	var words []string
	var cur []rune
	rs := []rune(name)
	for i, r := range rs {
		switch {
		case r == '_' || r == '-' || r == ' ':
			if len(cur) > 0 {
				words = append(words, string(cur))
			}
			cur = nil
			continue
		case unicode.IsUpper(r) && len(cur) > 0 &&
			(!unicode.IsUpper(cur[len(cur)-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])):
			words = append(words, string(cur))
			cur = nil
		}
		cur = append(cur, r)
	}
	if len(cur) > 0 {
		words = append(words, string(cur))
	}
	var b strings.Builder
	for _, w := range words {
		if up := strings.ToUpper(w); initialisms[up] {
			b.WriteString(up)
			continue
		}
		r := []rune(w)
		b.WriteString(strings.ToUpper(string(r[0])) + string(r[1:]))
	}
	return b.String()
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	// templates.LcFirst lower-cases the first rune only.
	return strings.ToLower(string(r[0])) + string(r[1:])
}
