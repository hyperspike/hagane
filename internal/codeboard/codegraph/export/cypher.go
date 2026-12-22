package export

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// cypherBatch is how many nodes or edges one UNWIND statement carries.
const cypherBatch = 500

// cypherSink writes a Neo4j Cypher script: a uniqueness constraint, then
// nodes and edges in UNWIND batches. Every string from the graph goes
// through cypherString; labels and relationship types only through
// cypherLabel and cypherRelType.
type cypherSink struct {
	o       *out
	nodes   []codegraph.NodeView
	edges   []codegraph.EdgeView
	inEdges bool
}

func newCypher(w io.Writer) *cypherSink { return &cypherSink{o: newOut(w)} }

func (s *cypherSink) Begin(g codegraph.Graph) error {
	s.o.str("// Codeboard code graph export: " + safeFileName(g.Repo))
	if g.Ref != "" {
		s.o.str(" @ " + safeFileName(g.Ref))
	}
	s.o.str("\n// Every node has the label CodeNode and a unique key.\n")
	s.o.str("CREATE CONSTRAINT codeboard_node_key IF NOT EXISTS FOR (n:CodeNode) REQUIRE n.key IS UNIQUE;\n")
	return s.o.err
}

func (s *cypherSink) Node(n codegraph.NodeView) error {
	if s.inEdges {
		return errOrder
	}
	s.nodes = append(s.nodes, n)
	if len(s.nodes) >= cypherBatch {
		s.flushNodes()
	}
	return s.o.err
}

func (s *cypherSink) Edge(e codegraph.EdgeView) error {
	if !s.inEdges {
		s.flushNodes()
		s.inEdges = true
	}
	s.edges = append(s.edges, e)
	if len(s.edges) >= cypherBatch {
		s.flushEdges()
	}
	return s.o.err
}

func (s *cypherSink) End(truncated bool) error {
	s.flushNodes()
	s.flushEdges()
	if truncated {
		s.o.str("// truncated: the export stopped at the node limit; only edges between exported nodes are included.\n")
	}
	return s.o.flush()
}

func (s *cypherSink) flushNodes() {
	if len(s.nodes) == 0 {
		return
	}
	s.o.str("\nUNWIND [\n")
	byLabel := map[string][]string{}
	for i, n := range s.nodes {
		if i > 0 {
			s.o.str(",\n")
		}
		s.o.str("  {key: " + cypherString(n.Key) + ", kind: " + cypherString(n.Kind) + ", name: " + cypherString(n.Name))
		s.prop("qualified_name", n.QualifiedName)
		s.prop("file", n.File)
		s.prop("language", n.Language)
		s.intProp("start_line", n.StartLine)
		s.intProp("end_line", n.EndLine)
		s.prop("signature", n.Signature)
		s.prop("summary", n.Summary)
		s.o.str(", degree: " + strconv.Itoa(n.Degree))
		if finite(n.HubScore) {
			s.o.str(", hub_score: " + cypherFloat(*n.HubScore))
		}
		if n.Community != nil {
			s.o.str(", community: " + strconv.Itoa(*n.Community))
		}
		if n.Test != nil {
			s.prop("test_kind", n.Test.Kind)
			s.prop("test_framework", n.Test.Framework)
			s.prop("test_id", n.Test.ID)
		}
		s.o.str("}")
		if l := cypherLabel(n.Kind); l != "" {
			byLabel[l] = append(byLabel[l], n.Key)
		}
	}
	s.o.str("\n] AS n\nCREATE (x:CodeNode) SET x = n;\n")
	for _, l := range sortedKeys(byLabel) {
		s.o.str("UNWIND [")
		for i, k := range byLabel[l] {
			if i > 0 {
				s.o.str(", ")
			}
			s.o.str(cypherString(k))
		}
		s.o.str("] AS k MATCH (x:CodeNode {key: k}) SET x:" + l + ";\n")
	}
	s.nodes = s.nodes[:0]
}

func (s *cypherSink) flushEdges() {
	if len(s.edges) == 0 {
		return
	}
	byType := map[string][]codegraph.EdgeView{}
	for _, e := range s.edges {
		t := cypherRelType(e.Kind)
		byType[t] = append(byType[t], e)
	}
	for _, t := range sortedKeys(byType) {
		s.o.str("\nUNWIND [\n")
		for i, e := range byType[t] {
			if i > 0 {
				s.o.str(",\n")
			}
			s.o.str("  {src: " + cypherString(e.Src) + ", dst: " + cypherString(e.Dst) + ", kind: " + cypherString(e.Kind) +
				", provenance: " + cypherString(e.Provenance) + ", confidence: " + strconv.Itoa(e.Confidence))
			s.prop("file", e.File)
			s.intProp("line", e.Line)
			s.o.str("}")
		}
		s.o.str("\n] AS e\nMATCH (a:CodeNode {key: e.src}), (b:CodeNode {key: e.dst})\n" +
			"CREATE (a)-[r:" + t + "]->(b) SET r.kind = e.kind, r.provenance = e.provenance, " +
			"r.confidence = e.confidence, r.file = e.file, r.line = e.line;\n")
	}
	s.edges = s.edges[:0]
}

// prop writes ", name: 'value'" for a non-empty value; name is a constant.
func (s *cypherSink) prop(name, v string) {
	if v != "" {
		s.o.str(", " + name + ": " + cypherString(v))
	}
}

func (s *cypherSink) intProp(name string, v int) {
	if v != 0 {
		s.o.str(", " + name + ": " + strconv.Itoa(v))
	}
}

// cypherString is s as a single-quoted Cypher string literal: backslash,
// quotes and control characters escaped, invalid UTF-8 replaced.
func cypherString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for _, r := range strings.ToValidUTF8(s, "�") {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7F || r == 0x2028 || r == 0x2029 || (r >= 0x80 && r < 0xA0) {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// cypherFloat formats f as a Cypher float literal.
func cypherFloat(f float32) string {
	v := strconv.FormatFloat(float64(f), 'f', -1, 32)
	if !strings.ContainsRune(v, '.') {
		v += ".0"
	}
	return v
}

// cypherLabel is a node kind as a PascalCase label of [A-Za-z0-9_]
// (function → Function, type_alias → TypeAlias); "" when nothing is left.
func cypherLabel(kind string) string {
	var b strings.Builder
	upper := true
	for _, r := range kind {
		switch {
		case r >= 'a' && r <= 'z':
			if upper {
				r -= 'a' - 'A'
			}
			b.WriteRune(r)
			upper = false
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
			upper = false
		default:
			upper = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	l := b.String()
	if l == "" {
		return ""
	}
	if r, _ := utf8.DecodeRuneInString(l); r >= '0' && r <= '9' {
		l = "K" + l
	}
	return l
}

// cypherRelType is an edge kind as an upper-case relationship type of
// [A-Z0-9_] (calls → CALLS); RELATED when nothing is left.
func cypherRelType(kind string) string {
	var b strings.Builder
	for _, r := range kind {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - ('a' - 'A'))
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 64 {
			break
		}
	}
	t := strings.Trim(b.String(), "_")
	if t == "" {
		return "RELATED"
	}
	if t[0] >= '0' && t[0] <= '9' {
		t = "REL_" + t
	}
	return t
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
