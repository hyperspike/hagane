package cedar

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// jv is a JSON value with the line of its key (or start).
type jv struct {
	obj  map[string]*jv
	keys []string
	arr  []*jv
	str  string
	line int
}

func (v *jv) list() []*jv {
	if v == nil {
		return nil
	}
	return v.arr
}

func (v *jv) get(k string) *jv {
	if v == nil || v.obj == nil {
		return nil
	}
	return v.obj[k]
}

// decodeJSON reads a JSON document keeping lines.
func decodeJSON(src string) (*jv, error) {
	dec := json.NewDecoder(strings.NewReader(src))
	dec.UseNumber()
	lineAt := func(off int64) int { return bytes.Count([]byte(src[:min(int(off), len(src))]), []byte{'\n'}) + 1 }
	var read func(depth int) (*jv, error)
	read = func(depth int) (*jv, error) {
		if depth > 64 {
			return nil, errors.New("nested too deeply")
		}
		line := lineAt(dec.InputOffset())
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		v := &jv{line: line}
		switch t := t.(type) {
		case json.Delim:
			switch t {
			case '{':
				v.obj = map[string]*jv{}
				for dec.More() {
					kl := lineAt(dec.InputOffset())
					kt, err := dec.Token()
					if err != nil {
						return nil, err
					}
					k, _ := kt.(string)
					c, err := read(depth + 1)
					if err != nil {
						return nil, err
					}
					c.line = kl
					if _, dup := v.obj[k]; !dup {
						v.keys = append(v.keys, k)
					}
					v.obj[k] = c
				}
			case '[':
				for dec.More() {
					c, err := read(depth + 1)
					if err != nil {
						return nil, err
					}
					v.arr = append(v.arr, c)
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
		case string:
			v.str = t
		case bool:
			v.str = "true"
			if !t {
				v.str = "false"
			}
		}
		return v, nil
	}
	return read(0)
}

// jsonSchema reads the JSON schema format: {"Namespace": {"entityTypes":
// {...}, "actions": {...}, "commonTypes": {...}}}.
func (s *state) jsonSchema(f *file, src string) error {
	root, err := decodeJSON(src)
	if err != nil {
		return err
	}
	for _, ns := range root.keys {
		nv := root.obj[ns]
		parent := f.rel
		if ns != "" {
			parent = f.rel + "::" + ns
			f.node(codegraph.Node{Key: parent, Kind: "namespace", Name: ns, QualifiedName: ns, StartLine: nv.line,
				EndLine: nv.line}, f.rel)
		}
		p := &schemaParser{s: s, f: f}
		doc := func(v *jv) string {
			if a := v.get("annotations").get("doc"); a != nil && a.obj == nil {
				return a.str
			}
			return ""
		}
		if ct := nv.get("commonTypes"); ct != nil {
			for _, name := range ct.keys {
				v := ct.obj[name]
				key, qual := qualify(f.rel, ns, name)
				if f.node(codegraph.Node{Key: key, Kind: "type", Name: name, QualifiedName: qual, Summary: doc(v),
					Signature: jsonType(p, ns, key, v, 0), StartLine: v.line, EndLine: v.line}, parent) {
					s.declare(qual, key)
				}
			}
		}
		if et := nv.get("entityTypes"); et != nil {
			for _, name := range et.keys {
				v := et.obj[name]
				key, qual := qualify(f.rel, ns, name)
				sig := "entity " + name
				var parents []string
				for _, m := range v.get("memberOfTypes").list() {
					parents = append(parents, m.str)
				}
				if len(parents) > 0 {
					sig += " in [" + strings.Join(parents, ", ") + "]"
				}
				if !f.node(codegraph.Node{Key: key, Kind: "entity", Name: name, QualifiedName: qual, Summary: doc(v),
					Signature: sig, StartLine: v.line, EndLine: v.line}, parent) {
					continue
				}
				s.declare(qual, key)
				for _, m := range v.get("memberOfTypes").list() {
					p.typeRef(ns, key, m.str, m.line)
				}
				if sh := v.get("shape"); sh != nil {
					jsonAttrs(p, ns, key, sh, 1)
				}
			}
		}
		if as := nv.get("actions"); as != nil {
			typ := "Action"
			if ns != "" {
				typ = ns + "::Action"
			}
			for _, name := range as.keys {
				v := as.obj[name]
				qual := actionName(typ, name)
				key := f.rel + "::" + qual
				if !f.node(codegraph.Node{Key: key, Kind: "action", Name: name, QualifiedName: qual, Summary: doc(v),
					Signature: "action " + name, StartLine: v.line, EndLine: v.line}, parent) {
					continue
				}
				s.declare(qual, key)
				for _, m := range v.get("memberOf").list() {
					t := typ
					if mt := m.get("type"); mt != nil && mt.str != "" {
						t = mt.str
					}
					if id := m.get("id"); id != nil {
						f.pend = append(f.pend, pending{src: key, kind: "references", names: []string{actionName(t, id.str)},
							line: m.line})
					}
				}
				at := v.get("appliesTo")
				for _, k := range []string{"principalTypes", "resourceTypes"} {
					for _, t := range at.get(k).list() {
						p.typeRef(ns, key, t.str, t.line)
					}
				}
				if c := at.get("context"); c != nil {
					jsonType(p, ns, key, c, maxDepth+1)
				}
			}
		}
	}
	return nil
}

// jsonType records a JSON schema type's references and returns its text.
func jsonType(p *schemaParser, ns, owner string, v *jv, depth int) string {
	switch t := v.get("type"); {
	case t == nil:
		return ""
	case t.str == "Set":
		if el := v.get("element"); el != nil {
			return "Set<" + jsonType(p, ns, owner, el, depth) + ">"
		}
		return "Set"
	case t.str == "Record":
		jsonAttrs(p, ns, owner, v, depth+1)
		return "Record"
	case t.str == "Entity" || t.str == "EntityOrCommon" || t.str == "Extension":
		if n := v.get("name"); n != nil {
			p.typeRef(ns, owner, n.str, n.line)
			return n.str
		}
		return t.str
	default:
		p.typeRef(ns, owner, t.str, t.line) // a common type by name
		return t.str
	}
}

// jsonAttrs adds a Record's attributes as fields of owner.
func jsonAttrs(p *schemaParser, ns, owner string, rec *jv, depth int) {
	attrs := rec.get("attributes")
	if attrs == nil {
		return
	}
	for _, name := range attrs.keys {
		v := attrs.obj[name]
		key := owner + "." + name
		src := owner
		if depth <= maxDepth && p.f.node(codegraph.Node{Key: key, Kind: "field", Name: name, StartLine: v.line, EndLine: v.line},
			owner) {
			src = key
		}
		sig := jsonType(p, ns, src, v, depth)
		if src == key {
			opt := ""
			if r := v.get("required"); r != nil && r.str == "false" {
				opt = "?"
			}
			p.setSigNoTok(key, name+opt+": "+sig)
		}
	}
}

func (p *schemaParser) setSigNoTok(key, sig string) {
	for i := range p.f.out.Nodes {
		if p.f.out.Nodes[i].Key == key {
			p.f.out.Nodes[i].Signature = clip(sig, 400)
		}
	}
}
