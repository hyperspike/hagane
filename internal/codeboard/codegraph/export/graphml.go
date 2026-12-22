package export

import (
	"bytes"
	"encoding/xml"
	"io"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// graphmlKey declares a GraphML data attribute.
type graphmlKey struct{ id, domain, name, typ string }

var graphmlKeys = []graphmlKey{
	{"g_repo", "graph", "repo", "string"},
	{"g_ref", "graph", "ref", "string"},
	{"g_head_commit", "graph", "head_commit", "string"},
	{"g_extractor", "graph", "extractor", "string"},
	{"g_truncated", "graph", "truncated", "boolean"},
	{"n_kind", "node", "kind", "string"},
	{"n_name", "node", "name", "string"},
	{"n_qualified_name", "node", "qualified_name", "string"},
	{"n_file", "node", "file", "string"},
	{"n_language", "node", "language", "string"},
	{"n_start_line", "node", "start_line", "int"},
	{"n_end_line", "node", "end_line", "int"},
	{"n_signature", "node", "signature", "string"},
	{"n_summary", "node", "summary", "string"},
	{"n_degree", "node", "degree", "int"},
	{"n_hub_score", "node", "hub_score", "float"},
	{"n_community", "node", "community", "int"},
	{"n_test_kind", "node", "test_kind", "string"},
	// The stored layout, under the names Gephi reads positions from.
	{"n_x", "node", "x", "float"},
	{"n_y", "node", "y", "float"},
	{"e_kind", "edge", "kind", "string"},
	{"e_provenance", "edge", "provenance", "string"},
	{"e_confidence", "edge", "confidence", "int"},
	{"e_file", "edge", "file", "string"},
	{"e_line", "edge", "line", "int"},
}

// graphmlSink writes GraphML 1.0. Node ids are the node keys, escaped but
// otherwise unchanged (so not always the schema's NMTOKEN).
type graphmlSink struct {
	o     *out
	esc   bytes.Buffer
	edges bool
}

func newGraphML(w io.Writer) *graphmlSink { return &graphmlSink{o: newOut(w)} }

func (s *graphmlSink) Begin(g codegraph.Graph) error {
	s.o.str(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	s.o.str(`<graphml xmlns="http://graphml.graphdrawing.org/xmlns" ` +
		`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" ` +
		`xsi:schemaLocation="http://graphml.graphdrawing.org/xmlns http://graphml.graphdrawing.org/xmlns/1.0/graphml.xsd">` + "\n")
	for _, k := range graphmlKeys {
		s.o.str(`  <key id="` + k.id + `" for="` + k.domain + `" attr.name="` + k.name + `" attr.type="` + k.typ + `"/>` + "\n")
	}
	s.o.str(`  <graph id="`)
	s.text(g.Repo)
	s.o.str(`" edgedefault="directed">` + "\n")
	s.data("    ", "g_repo", g.Repo)
	s.data("    ", "g_ref", g.Ref)
	s.data("    ", "g_head_commit", g.HeadCommit)
	s.data("    ", "g_extractor", g.Extractor)
	return s.o.err
}

func (s *graphmlSink) Node(n codegraph.NodeView) error {
	if s.edges {
		return errOrder
	}
	s.o.str(`    <node id="`)
	s.text(n.Key)
	s.o.str(`">` + "\n")
	const in = "      "
	s.data(in, "n_kind", n.Kind)
	s.data(in, "n_name", n.Name)
	s.data(in, "n_qualified_name", n.QualifiedName)
	s.data(in, "n_file", n.File)
	s.data(in, "n_language", n.Language)
	s.dataInt(in, "n_start_line", n.StartLine)
	s.dataInt(in, "n_end_line", n.EndLine)
	s.data(in, "n_signature", n.Signature)
	s.data(in, "n_summary", n.Summary)
	s.data(in, "n_degree", strconv.Itoa(n.Degree))
	if finite(n.HubScore) {
		s.data(in, "n_hub_score", strconv.FormatFloat(float64(*n.HubScore), 'g', -1, 32))
	}
	if n.Community != nil {
		s.data(in, "n_community", strconv.Itoa(*n.Community))
	}
	if n.Test != nil {
		s.data(in, "n_test_kind", n.Test.Kind)
	}
	if p := n.Position; p != nil && finite(&p.X) && finite(&p.Y) {
		s.data(in, "n_x", strconv.FormatFloat(float64(p.X), 'g', -1, 32))
		s.data(in, "n_y", strconv.FormatFloat(float64(p.Y), 'g', -1, 32))
	}
	s.o.str("    </node>\n")
	return s.o.err
}

func (s *graphmlSink) Edge(e codegraph.EdgeView) error {
	s.edges = true
	s.o.str(`    <edge source="`)
	s.text(e.Src)
	s.o.str(`" target="`)
	s.text(e.Dst)
	s.o.str(`">` + "\n")
	const in = "      "
	s.data(in, "e_kind", e.Kind)
	s.data(in, "e_provenance", e.Provenance)
	s.data(in, "e_confidence", strconv.Itoa(e.Confidence))
	s.data(in, "e_file", e.File)
	s.dataInt(in, "e_line", e.Line)
	s.o.str("    </edge>\n")
	return s.o.err
}

func (s *graphmlSink) End(truncated bool) error {
	if truncated {
		s.data("    ", "g_truncated", "true")
	}
	s.o.str("  </graph>\n</graphml>\n")
	return s.o.flush()
}

// data writes one <data> element; nothing for an empty value.
func (s *graphmlSink) data(indent, key, val string) {
	if val == "" {
		return
	}
	s.o.str(indent + `<data key="` + key + `">`)
	s.text(val)
	s.o.str("</data>\n")
}

func (s *graphmlSink) dataInt(indent, key string, v int) {
	if v != 0 {
		s.data(indent, key, strconv.Itoa(v))
	}
}

// text writes v escaped for XML text or a double-quoted attribute, without
// characters XML 1.0 does not allow.
func (s *graphmlSink) text(v string) {
	s.esc.Reset()
	_ = xml.EscapeText(&s.esc, []byte(xmlClean(v)))
	s.o.bytes(s.esc.Bytes())
}

// xmlClean drops the characters XML 1.0 cannot represent; invalid UTF-8
// becomes U+FFFD.
func xmlClean(v string) string {
	ok := true
	for _, r := range v {
		if !xmlChar(r) {
			ok = false
			break
		}
	}
	if ok {
		return v
	}
	return strings.Map(func(r rune) rune {
		if xmlChar(r) {
			return r
		}
		return -1
	}, v)
}

func xmlChar(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D ||
		(r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || (r >= 0x10000 && r <= 0x10FFFF)
}
