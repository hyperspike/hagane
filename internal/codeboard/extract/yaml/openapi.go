package yaml

import (
	"path"
	"slices"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// OpenAPI documents: nodes are keyed by JSON Pointer, so `$ref`s resolve
// through the linker's key-suffix rule with no special case.

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// componentKinds are the node kinds of OpenAPI 3 components sections.
var componentKinds = map[string]string{
	"schemas":         "schema",
	"parameters":      "parameter",
	"responses":       "response",
	"requestBodies":   "request_body",
	"headers":         "header",
	"securitySchemes": "security_scheme",
	"examples":        "example",
	"links":           "link",
	"callbacks":       "callback",
	"pathItems":       "path_item",
}

// swaggerKinds are Swagger 2.0's top-level component sections.
var swaggerKinds = map[string]string{
	"definitions":         "schema",
	"parameters":          "parameter",
	"responses":           "response",
	"securityDefinitions": "security_scheme",
}

func isOpenAPI(root *goyaml.Node) bool {
	if v, ok := str(get(root, "openapi")); ok && strings.HasPrefix(v, "3") {
		return true
	}
	v, ok := str(get(root, "swagger"))
	return ok && strings.HasPrefix(v, "2")
}

// pointer escapes a JSON Pointer segment (RFC 6901).
func pointer(seg string) string {
	return strings.ReplaceAll(strings.ReplaceAll(seg, "~", "~0"), "/", "~1")
}

// apiRef is a $ref, resolved once every file is read.
type apiRef struct {
	src, ref string
	line     int
}

func (d *doc) openAPI(root *goyaml.Node) {
	d.lang = "openapi"
	info := get(root, "info")
	title := strings.TrimSpace(strOf(info, "title"))
	sum := strings.TrimSpace(strOf(info, "summary"))
	if sum == "" {
		sum = firstParagraph(strOf(info, "description"))
	}
	if title != "" && sum != "" {
		title += ": "
	}
	d.nodes[0].Summary = clip(title+sum, maxSummary)
	if v, ok := str(get(root, "openapi")); ok {
		d.nodes[0].Signature = "openapi " + v
	} else {
		d.nodes[0].Signature = "swagger " + strOf(root, "swagger")
	}

	for _, p := range pairs(root) {
		switch k := p.k.Value; {
		case k == "paths":
			for _, pi := range pairs(p.v) {
				d.pathItem("/paths/"+pointer(pi.k.Value), pi.k.Value, deref(pi.v), root)
			}
		case k == "webhooks":
			for _, pi := range pairs(p.v) {
				d.pathItem("/webhooks/"+pointer(pi.k.Value), pi.k.Value, deref(pi.v), root)
			}
		case k == "components":
			for _, sec := range pairs(p.v) {
				kind, ok := componentKinds[sec.k.Value]
				if !ok {
					d.refsIn(sec.v, d.rel)
					continue
				}
				for _, e := range pairs(sec.v) {
					d.component("/components/"+pointer(sec.k.Value)+"/"+pointer(e.k.Value), kind, e)
				}
			}
		case swaggerKinds[k] != "" && get(root, "swagger") != nil:
			for _, e := range pairs(p.v) {
				d.component("/"+k+"/"+pointer(e.k.Value), swaggerKinds[k], e)
			}
		default:
			d.refsIn(p.v, d.rel)
		}
	}
}

// pathItem adds an operation node per method of a path (or webhook) item.
func (d *doc) pathItem(ptr, route string, item, root *goyaml.Node) {
	if item == nil || item.Kind != goyaml.MappingNode {
		return
	}
	shared := get(item, "parameters")
	var ops []string
	for _, p := range pairs(item) {
		m := p.k.Value
		op := deref(p.v)
		if !slices.Contains(methods, m) || op == nil || op.Kind != goyaml.MappingNode {
			switch m {
			case "parameters":
			case "$ref": // the whole path item is elsewhere
				if s, ok := str(p.v); ok {
					d.apiRefs = append(d.apiRefs, apiRef{d.rel, s, p.v.Line})
				}
			default:
				d.refsIn(p.v, d.rel)
			}
			continue
		}
		key := d.rel + "::" + ptr + "/" + m
		qual := strings.ToUpper(m) + " " + route
		name := strings.TrimSpace(strOf(op, "operationId"))
		if name == "" {
			name = qual
		}
		sum := strings.TrimSpace(strOf(op, "summary"))
		if sum == "" {
			sum = firstParagraph(strOf(op, "description"))
		}
		var params []string
		for _, src := range []*goyaml.Node{shared, get(op, "parameters")} {
			for _, it := range items(src) {
				if n := paramName(it, root); n != "" && !slices.Contains(params, n) {
					params = append(params, n)
				}
			}
		}
		sig := qual + "(" + strings.Join(params, ", ") + ")"
		if rs := pairs(get(op, "responses")); len(rs) > 0 {
			codes := make([]string, 0, len(rs))
			for _, r := range rs {
				codes = append(codes, r.k.Value)
			}
			sig += " -> " + strings.Join(codes, ", ")
		}
		n := codegraphNode(key, "operation", name, qual, sig, sum, p.k.Line, endLine(op))
		d.connexion(op, item, ptr+"/"+m)
		if tags := names(get(op, "tags")); len(tags) > 0 {
			ts := make([]string, 0, len(tags))
			for _, t := range tags {
				ts = append(ts, clip(t.name, 100))
			}
			n.Attrs = map[string]any{"tags": ts}
		}
		if !d.child(d.rel, n) {
			continue
		}
		ops = append(ops, key)
		d.refsIn(op, key)
	}
	// Path-level parameters apply to every operation of the path.
	if len(ops) == 0 {
		d.refsIn(shared, d.rel)
	}
	for _, k := range ops {
		d.refsIn(shared, k)
	}
}

// paramName is a parameter's name, through a local $ref when it has one.
func paramName(p, root *goyaml.Node) string {
	if ref := strOf(p, "$ref"); ref != "" {
		if strings.HasPrefix(ref, "#/") {
			if t := lookup(root, ref[1:]); t != nil {
				return strOf(t, "name")
			}
		}
		return ""
	}
	return strOf(p, "name")
}

// lookup follows a JSON Pointer from root.
func lookup(root *goyaml.Node, ptr string) *goyaml.Node {
	n := root
	for _, seg := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		if n = get(n, seg); n == nil {
			return nil
		}
	}
	return n
}

// component adds a node for a reusable component, and field nodes for a
// schema's properties.
func (d *doc) component(ptr, kind string, e pair) {
	v := deref(e.v)
	key := d.rel + "::" + ptr
	sum := firstParagraph(strOf(v, "description"))
	if sum == "" {
		sum = strings.TrimSpace(strOf(v, "title"))
	}
	if sum == "" {
		sum = strings.TrimSpace(strOf(v, "summary"))
	}
	var sig string
	switch kind {
	case "schema":
		sig = schemaSig(v)
	case "parameter":
		if n, in := strOf(v, "name"), strOf(v, "in"); n != "" && in != "" {
			sig = n + " in " + in
		}
	case "security_scheme":
		sig = strings.TrimSpace(strOf(v, "type") + " " + strOf(v, "scheme"))
	}
	if !d.child(d.rel, codegraphNode(key, kind, e.k.Value, ptr, sig, sum, e.k.Line, endLine(e.v))) {
		return
	}
	if kind != "schema" {
		d.refsIn(e.v, key)
		return
	}
	for _, p := range pairs(v) {
		switch p.k.Value {
		case "$ref":
			if s, ok := str(p.v); ok {
				d.apiRefs = append(d.apiRefs, apiRef{key, s, p.v.Line})
			}
		case "properties":
			for _, f := range pairs(p.v) {
				fk := key + "/properties/" + pointer(f.k.Value)
				fv := deref(f.v)
				n := codegraphNode(fk, "field", f.k.Value, ptr+"/properties/"+pointer(f.k.Value), schemaSig(fv),
					firstParagraph(strOf(fv, "description")), f.k.Line, endLine(f.v))
				if d.child(key, n) {
					d.refsIn(f.v, fk)
				} else {
					d.refsIn(f.v, key)
				}
			}
		default:
			d.refsIn(p.v, key)
		}
	}
}

// schemaSig describes a schema by its type and property names, or by the
// schemas it refers to or composes.
func schemaSig(s *goyaml.Node) string {
	if s == nil || s.Kind != goyaml.MappingNode {
		return ""
	}
	if ref := strOf(s, "$ref"); ref != "" {
		return refName(ref)
	}
	t := strOf(s, "type")
	if t == "" {
		if n := get(s, "type"); n != nil {
			var ts []string
			for _, x := range names(n) {
				ts = append(ts, x.name)
			}
			t = strings.Join(ts, "|")
		}
	}
	if f := strOf(s, "format"); f != "" && t != "" {
		t += " (" + f + ")"
	}
	switch {
	case get(s, "properties") != nil:
		var ps []string
		for _, p := range pairs(get(s, "properties")) {
			ps = append(ps, p.k.Value)
		}
		if t == "" {
			t = "object"
		}
		return t + " {" + strings.Join(ps, ", ") + "}"
	case get(s, "items") != nil:
		if it := schemaSig(get(s, "items")); it != "" {
			return "array of " + it
		}
	}
	for _, comb := range []string{"allOf", "oneOf", "anyOf"} {
		if n := get(s, comb); n != nil {
			var parts []string
			for _, it := range items(n) {
				if r := strOf(it, "$ref"); r != "" {
					parts = append(parts, refName(r))
				} else if st := strOf(it, "type"); st != "" {
					parts = append(parts, st)
				} else {
					parts = append(parts, "{…}")
				}
			}
			return comb + "(" + strings.Join(parts, ", ") + ")"
		}
	}
	return t
}

// refName is the last segment of a $ref.
func refName(ref string) string {
	if i := strings.LastIndexAny(ref, "/#"); i >= 0 {
		ref = ref[i+1:]
	}
	return strings.ReplaceAll(strings.ReplaceAll(ref, "~1", "/"), "~0", "~")
}

// refsIn records every $ref under n as a reference from owner.
func (d *doc) refsIn(n *goyaml.Node, owner string) {
	walkPairs(n, func(k, v *goyaml.Node) bool {
		if k.Value == "$ref" {
			if s, ok := str(v); ok {
				d.apiRefs = append(d.apiRefs, apiRef{owner, s, v.Line})
			}
		}
		return true
	})
}

// resolveOpenAPI turns $refs into path refs. A pointer into an extracted
// document is cut back to its nearest node: `#/components/schemas/User/
// properties/id` names the User schema's id field, `#/paths/~1a/get/
// responses/200` the operation.
func (c *corpus) resolveOpenAPI() {
	for _, d := range c.docs {
		for _, r := range d.apiRefs {
			target, frag, ok := extract.LocalLink(d.rel, r.ref)
			if !ok {
				continue
			}
			if t := c.byPath[target]; t != nil && t.lang == "openapi" && strings.HasPrefix(frag, "/") {
				for frag != "" {
					if _, ok := t.index[target+"::"+frag]; ok {
						break
					}
					i := strings.LastIndexByte(frag, '/')
					frag = frag[:max(i, 0)]
				}
			}
			d.ref(r.src, "references", target, frag, r.line)
		}
		d.apiRefs = nil
	}
}

// connexion links an operation to the Python function that serves it, as
// connexion resolves it: operationId is a dotted path (app.api.pets.get),
// or a function of the module that x-openapi-router-controller names, on
// the operation or its path item. The module is looked up from the
// repository root, the document's directory and src/, and at every split
// of the path into module and member (a class's method), as refs from
// each candidate function key; only keys that exist resolve, extracted.
func (d *doc) connexion(op, item *goyaml.Node, frag string) {
	id := strings.TrimSpace(strOf(op, "operationId"))
	if id == "" {
		return
	}
	ctl := strings.TrimSpace(strOf(op, "x-openapi-router-controller"))
	if ctl == "" {
		ctl = strings.TrimSpace(strOf(item, "x-openapi-router-controller"))
	}
	dotted := id
	if ctl != "" {
		dotted = ctl + "." + id
	}
	parts := strings.Split(dotted, ".")
	if len(parts) < 2 {
		return
	}
	for _, s := range parts {
		if s == "" || strings.ContainsAny(s, " /-") {
			return
		}
	}
	bases := []string{"", path.Dir(d.rel), "src"}
	for k := 1; k < len(parts); k++ {
		mod, member := strings.Join(parts[:k], "/"), strings.Join(parts[k:], ".")
		for _, b := range bases {
			for _, f := range []string{mod + ".py", mod + "/__init__.py"} {
				file := path.Join(b, f)
				d.refs = append(d.refs, extract.Ref{Src: file + "::" + member, Kind: "implements",
					Path: d.rel, Fragment: frag, Exact: true})
			}
		}
	}
}
