package yaml

import (
	"strconv"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// CustomResourceDefinitions: each version's openAPIV3Schema is a schema
// node of the CRD, its properties field nodes keyed by JSON Pointer, as in
// OpenAPI documents. A version's schema links to the Go type it was
// generated from (extract.Ref.APIType), and custom resources reference
// their CRD.

// maxSchemaDepth is how deep a CRD schema's nested properties become
// nodes.
const maxSchemaDepth = 8

// crd extracts a CustomResourceDefinition's version schemas.
func (c *corpus) crd(o *k8sObj, root *goyaml.Node) {
	spec := get(root, "spec")
	group, kind := strOf(spec, "group"), strOf(get(spec, "names"), "kind")
	if group == "" || !k8sKind.MatchString(kind) {
		return
	}
	c.crds[group+"/"+kind] = append(c.crds[group+"/"+kind], o)
	// apiextensions.k8s.io/v1beta1 has one schema for every version.
	shared := getPath(spec, "validation", "openAPIV3Schema")
	sharedKey := ""
	for i, v := range items(get(spec, "versions")) {
		version := strOf(v, "name")
		if version == "" {
			continue
		}
		s, ptr := getPath(v, "schema", "openAPIV3Schema"), "/spec/versions/"+strconv.Itoa(i)+"/schema/openAPIV3Schema"
		if s == nil && shared != nil {
			if sharedKey == "" {
				sharedKey = o.d.crdSchema(o.key, "/spec/validation/openAPIV3Schema", group+"/"+kind, kind, shared)
			}
			if sharedKey != "" {
				o.d.refs = append(o.d.refs, extract.Ref{Src: sharedKey, Kind: "references", Line: v.Line,
					APIType: group + "/" + version + "/" + kind})
			}
			continue
		}
		if s == nil {
			continue
		}
		if key := o.d.crdSchema(o.key, ptr, group+"/"+version+"/"+kind, kind, s); key != "" {
			o.d.refs = append(o.d.refs, extract.Ref{Src: key, Kind: "references", Line: s.Line,
				APIType: group + "/" + version + "/" + kind})
		}
	}
	if spec != nil && len(items(get(spec, "versions"))) == 0 && shared != nil {
		if key := o.d.crdSchema(o.key, "/spec/validation/openAPIV3Schema", group+"/"+kind, kind, shared); key != "" {
			if v := strOf(spec, "version"); v != "" {
				o.d.refs = append(o.d.refs, extract.Ref{Src: key, Kind: "references", Line: shared.Line,
					APIType: group + "/" + v + "/" + kind})
			}
		}
	}
}

// crdSchema adds a version's schema node under the CRD and its properties
// as field nodes, and returns its key ("" if it was not added).
func (d *doc) crdSchema(parent, ptr, qual, name string, s *goyaml.Node) string {
	key := d.rel + "::" + ptr
	if !d.child(parent, codegraphNode(key, "schema", name, qual, crdSig(s), crdSummary(s), s.Line, endLine(s))) {
		return ""
	}
	d.crdFields(key, ptr, qual, s, 1)
	return key
}

// crdFields adds field nodes for the properties of schema s, and of its
// items' and additionalProperties' schemas, under parent.
func (d *doc) crdFields(parent, ptr, qual string, s *goyaml.Node, depth int) {
	if s == nil || s.Kind != goyaml.MappingNode {
		return
	}
	if depth > maxSchemaDepth {
		if get(s, "properties") != nil {
			d.cut = true
		}
		return
	}
	for _, sub := range []string{"items", "additionalProperties"} {
		if v := get(s, sub); v != nil && v.Kind == goyaml.MappingNode {
			d.crdFields(parent, ptr+"/"+sub, qual, v, depth)
		}
	}
	for _, f := range pairs(get(s, "properties")) {
		fp := ptr + "/properties/" + pointer(f.k.Value)
		fq := qual + "." + f.k.Value
		fv := deref(f.v)
		fk := d.rel + "::" + fp
		if d.child(parent, codegraphNode(fk, "field", f.k.Value, fq, crdSig(fv), crdSummary(fv), f.k.Line, endLine(f.v))) {
			d.crdFields(fk, fp, fq, fv, depth+1)
		}
	}
}

// crdSig is a schema's signature with the structural-schema extensions
// that change its meaning.
func crdSig(s *goyaml.Node) string {
	sig := schemaSig(s)
	var ext []string
	for _, x := range []struct{ key, label string }{
		{"x-kubernetes-int-or-string", "int-or-string"},
		{"x-kubernetes-preserve-unknown-fields", "preserve-unknown-fields"},
		{"x-kubernetes-embedded-resource", "embedded-resource"},
	} {
		if strOf(s, x.key) == "true" {
			ext = append(ext, x.label)
		}
	}
	if lt := strOf(s, "x-kubernetes-list-type"); lt != "" {
		l := "list-type=" + lt
		if ks := names(get(s, "x-kubernetes-list-map-keys")); len(ks) > 0 {
			keys := make([]string, 0, len(ks))
			for _, k := range ks {
				keys = append(keys, k.name)
			}
			l += " keys=" + strings.Join(keys, ",")
		}
		ext = append(ext, l)
	}
	if len(ext) == 0 {
		return sig
	}
	return strings.TrimSpace(sig + " [" + strings.Join(ext, ", ") + "]")
}

// crdSummary is a schema's description, with its CEL validation rules'
// messages (the rules themselves are dropped).
func crdSummary(s *goyaml.Node) string {
	sum := firstParagraph(strOf(s, "description"))
	for _, v := range items(get(s, "x-kubernetes-validations")) {
		if m := strings.TrimSpace(strOf(v, "message")); m != "" {
			if sum != "" {
				sum += " "
			}
			sum += "Validation: " + m
		}
	}
	return sum
}

// customResource references the CRD defining o's group and kind.
func (c *corpus) customResource(o *k8sObj) {
	group, _, ok := strings.Cut(o.api, "/")
	if !ok || o.kind == "CustomResourceDefinition" {
		return
	}
	ts := c.crds[group+"/"+o.kind]
	if len(ts) == 1 {
		o.d.edge(o.key, ts[0].key, "references", codegraph.ProvenanceExtracted, confCertain, o.line)
		return
	}
	pick(o.d, o.key, nearest(o, ts), codegraph.ProvenanceExtracted, confCertain, o.line)
}
