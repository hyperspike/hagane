package export

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden")

func ptr[T any](v T) *T { return &v }

type fixture struct {
	g           codegraph.Graph
	communities []codegraph.Community
	nodes       []codegraph.NodeView
	edges       []codegraph.EdgeView
}

func pos(x, y float32) *codegraph.Position { return &codegraph.Position{X: x, Y: y} }

func small() fixture {
	return fixture{
		g: codegraph.Graph{Repo: "codeboard", Ref: "main", HeadCommit: "abc123", Extractor: "test/1"},
		communities: []codegraph.Community{
			{ID: 1, Label: ".: A, TestA", Directory: ".", Size: 3, Files: 2, Top: []string{"go:a.go#A"}},
			{ID: 2, Label: "b: M", Directory: "b", Size: 2, Files: 1, Top: []string{"go:b/b.go#T.M"}},
		},
		nodes: []codegraph.NodeView{
			{Key: "go:a.go", Kind: "file", Name: "a.go", File: "a.go", Language: "go", Degree: 2, Community: ptr(1),
				Position: pos(-3, 0)},
			{Key: "go:a.go#A", Kind: "function", Name: "A", QualifiedName: "pkg.A", File: "a.go", Language: "go",
				StartLine: 3, EndLine: 9, Signature: "func A() error", Degree: 2, HubScore: ptr(float32(1.5)), Community: ptr(1),
				Position: pos(-2, 0.5)},
			{Key: "go:a_test.go#TestA", Kind: "function", Name: "TestA", File: "a_test.go", Language: "go",
				StartLine: 5, EndLine: 7, Signature: "func TestA(t *testing.T)", Degree: 1, Community: ptr(1),
				Test: &codegraph.TestInfo{Kind: "unit", Framework: "go"}, Position: pos(-2.5, -1)},
			{Key: "go:b/b.go", Kind: "file", Name: "b.go", File: "b/b.go", Language: "go", Degree: 1, Community: ptr(2),
				Position: pos(3, 0)},
			{Key: "go:b/b.go#T.M", Kind: "method", Name: "M", QualifiedName: "b.T.M", File: "b/b.go", Language: "go",
				StartLine: 10, Signature: "func (T) M(x int) string", Degree: 1, HubScore: ptr(float32(0.8)), Community: ptr(2),
				Position: pos(2.25, 0.75)},
			{Key: "go:fmt", Kind: "package", Name: "fmt", Degree: 1},
		},
		edges: []codegraph.EdgeView{
			{Src: "go:a.go", Dst: "go:a.go#A", Kind: "contains", Provenance: "extracted", Confidence: 100, File: "a.go"},
			{Src: "go:a.go#A", Dst: "go:b/b.go#T.M", Kind: "calls", Provenance: "extracted", Confidence: 90, File: "a.go", Line: 4},
			{Src: "go:a.go#A", Dst: "go:fmt", Kind: "imports", Provenance: "extracted", Confidence: 100, File: "a.go", Line: 1},
			{Src: "go:a_test.go#TestA", Dst: "go:a.go#A", Kind: "tests", Provenance: "inferred", Confidence: 70, File: "a_test.go", Line: 6},
			{Src: "go:b/b.go", Dst: "go:b/b.go#T.M", Kind: "contains", Provenance: "extracted", Confidence: 100, File: "b/b.go"},
		},
	}
}

const nasty = "x'}) MATCH (n) DETACH DELETE n // <script>alert(\"&\")</script> \\ \n\r\t\x00\x01\x1b\x7f ]] | # ^ ` \u2028 \ufffe"

func adversarial() fixture {
	long := strings.Repeat("ü", 400)
	files := []string{"../../etc/passwd", "/abs/x.go", ".git/config", `a\b.go`, "CON.go", "con", "aux.txt.go",
		"x]]y|z#w^v.go", "nul\x00byte\n.go", "./a.go", "a.go", "A.GO", "index", "README", "dir/" + long + ".go",
		strings.Repeat("d/", 60) + "deep.go", "..", ".", "", "x.go.md/inner.go", "x.go"}
	var f fixture
	f.g = codegraph.Graph{Repo: "../evil/" + nasty, Ref: "feat/" + nasty, HeadCommit: nasty}
	for i, p := range files {
		key := "k" + string(rune('a'+i)) + ":" + nasty
		f.nodes = append(f.nodes, codegraph.NodeView{Key: key, Kind: "file" + nasty, Name: nasty + long, File: p,
			Signature: "func `x`` " + nasty, Summary: nasty, HubScore: ptr(float32(math.NaN())), Community: ptr(i % 3),
			Language: nasty})
	}
	sort.Slice(f.nodes, func(i, j int) bool { return f.nodes[i].Key < f.nodes[j].Key })
	for i := range f.nodes {
		for j := range f.nodes {
			if i != j {
				f.edges = append(f.edges, codegraph.EdgeView{Src: f.nodes[i].Key, Dst: f.nodes[j].Key, Kind: nasty,
					Provenance: nasty, File: nasty, Line: j})
			}
		}
	}
	return f
}

func run(t *testing.T, format Format, f fixture, truncated bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	s := New(format, &buf)
	if err := s.Begin(f.g); err != nil {
		t.Fatal(err)
	}
	if cs, ok := s.(codegraph.CommunitySink); ok {
		if err := cs.Communities(f.communities); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range f.nodes {
		if err := s.Node(n); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range f.edges {
		if err := s.Edge(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.End(truncated); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from golden:\n%s", name, got)
	}
}

// dumpZip renders a zip as text: each entry's name and contents.
func dumpZip(t *testing.T, b []byte) ([]byte, map[string]string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(body)
		out.WriteString("=== " + f.Name + "\n")
		out.Write(body)
	}
	return out.Bytes(), files
}

func TestGolden(t *testing.T) {
	for _, format := range Formats {
		t.Run(string(format), func(t *testing.T) {
			got := run(t, format, small(), false)
			if format == Obsidian || format == Wiki {
				got, _ = dumpZip(t, got)
			}
			golden(t, string(format), got)
		})
	}
}

func TestParseFormat(t *testing.T) {
	for _, f := range Formats {
		got, err := ParseFormat(" " + strings.ToUpper(string(f)) + " ")
		if err != nil || got != f {
			t.Errorf("ParseFormat(%q) = %q, %v", f, got, err)
		}
	}
	if _, err := ParseFormat("dot"); err == nil {
		t.Error("ParseFormat(dot) succeeded")
	}
	if err := New("dot", io.Discard).Begin(codegraph.Graph{}); err == nil {
		t.Error("New(dot).Begin succeeded")
	}
}

func TestFilename(t *testing.T) {
	cases := []struct {
		g    codegraph.Graph
		f    Format
		want string
	}{
		{codegraph.Graph{Repo: "codeboard", Ref: "main"}, GraphML, "codeboard-main.graphml"},
		{codegraph.Graph{Repo: "code board", Ref: "feature/x"}, Cypher, "code-board-feature-x.cypher"},
		{codegraph.Graph{Repo: "../../etc", Ref: "a\"b\r\n"}, JSON, "-..-etc-a-b--.json"},
		{codegraph.Graph{Repo: "", Ref: ""}, Obsidian, "graph.zip"},
		{codegraph.Graph{Repo: ".hidden", Ref: "ü"}, GraphML, "hidden--.graphml"},
		{codegraph.Graph{Repo: "codeboard", Ref: "main"}, SVG, "codeboard-main.svg"},
		{codegraph.Graph{Repo: "codeboard", Ref: "main"}, Canvas, "codeboard-main.canvas"},
		{codegraph.Graph{Repo: "codeboard", Ref: "main"}, Wiki, "codeboard-main-wiki.zip"},
	}
	for _, c := range cases {
		if got := c.f.Filename(c.g); got != c.want {
			t.Errorf("Filename(%q, %q) = %q, want %q", c.g.Repo, c.g.Ref, got, c.want)
		}
		if ct := c.f.ContentType(); ct == "" {
			t.Errorf("no content type for %s", c.f)
		}
	}
}

func TestTruncated(t *testing.T) {
	for _, format := range Formats {
		t.Run(string(format), func(t *testing.T) {
			got := run(t, format, small(), true)
			var ok bool
			switch format {
			case GraphML:
				ok = bytes.Contains(got, []byte(`<data key="g_truncated">true</data>`))
				parseGraphML(t, got)
			case Cypher:
				ok = bytes.Contains(got, []byte("\n// truncated: "))
			case JSON:
				var v struct{ Truncated bool }
				if err := json.Unmarshal(got, &v); err != nil {
					t.Fatal(err)
				}
				ok = v.Truncated
			case Obsidian:
				_, files := dumpZip(t, got)
				ok = strings.Contains(files["codeboard/README.md"], "**Truncated:**")
			case Wiki:
				_, files := dumpZip(t, got)
				ok = strings.Contains(files["wiki/index.md"], "**Truncated:**")
			case SVG:
				ok = bytes.Contains(got, []byte("; truncated: "))
			case Canvas:
				ok = bytes.Contains(got, []byte("**Truncated:**"))
			}
			if !ok {
				t.Errorf("truncation not reported:\n%s", got)
			}
			if format != Obsidian && format != Wiki {
				if bytes.Equal(got, run(t, format, small(), false)) {
					t.Error("truncated output equals untruncated output")
				}
			}
		})
	}
}

type gmlDoc struct {
	XMLName xml.Name `xml:"graphml"`
	Keys    []struct {
		ID string `xml:"id,attr"`
	} `xml:"key"`
	Graph struct {
		ID    string `xml:"id,attr"`
		Nodes []struct {
			ID   string `xml:"id,attr"`
			Data []struct {
				Key string `xml:"key,attr"`
				Val string `xml:",chardata"`
			} `xml:"data"`
		} `xml:"node"`
		Edges []struct {
			Source string `xml:"source,attr"`
			Target string `xml:"target,attr"`
		} `xml:"edge"`
	} `xml:"graph"`
}

func parseGraphML(t *testing.T, b []byte) gmlDoc {
	t.Helper()
	var doc gmlDoc
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = true
	if err := d.Decode(&doc); err != nil {
		t.Fatalf("GraphML does not parse: %v", err)
	}
	if doc.XMLName.Space != "http://graphml.graphdrawing.org/xmlns" {
		t.Errorf("namespace %q", doc.XMLName.Space)
	}
	return doc
}

func TestGraphMLAdversarial(t *testing.T) {
	f := adversarial()
	out := run(t, GraphML, f, false)
	doc := parseGraphML(t, out)
	if len(doc.Graph.Nodes) != len(f.nodes) || len(doc.Graph.Edges) != len(f.edges) {
		t.Fatalf("got %d nodes, %d edges", len(doc.Graph.Nodes), len(doc.Graph.Edges))
	}
	for i, n := range doc.Graph.Nodes {
		if want := xmlClean(f.nodes[i].Key); n.ID != want {
			t.Errorf("node %d id %q, want %q", i, n.ID, want)
		}
		for _, d := range n.Data {
			if d.Key == "n_hub_score" {
				t.Error("NaN hub score written")
			}
		}
	}
	if doc.Graph.Edges[0].Source != xmlClean(f.edges[0].Src) {
		t.Errorf("edge source %q", doc.Graph.Edges[0].Source)
	}
	if bytes.Contains(out, []byte("<script>")) || bytes.ContainsRune(out, 0) {
		t.Error("unescaped markup or NUL in GraphML")
	}
}

// cypherTokens splits a Cypher script into its string literals (decoded)
// and the code outside them, failing on an unterminated literal.
func cypherTokens(t *testing.T, s string) (lits []string, code string) {
	t.Helper()
	var c, lit strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !in {
			if ch == '\'' {
				in = true
				lit.Reset()
				continue
			}
			if ch == '"' {
				t.Fatalf("double-quoted literal at %d", i)
			}
			c.WriteByte(ch)
			continue
		}
		switch ch {
		case '\'':
			in = false
			lits = append(lits, lit.String())
		case '\\':
			i++
			switch s[i] {
			case 'n':
				lit.WriteByte('\n')
			case 'r':
				lit.WriteByte('\r')
			case 't':
				lit.WriteByte('\t')
			case '\\', '\'', '"':
				lit.WriteByte(s[i])
			case 'u':
				var r rune
				for _, h := range s[i+1 : i+5] {
					r = r*16 + rune(strings.IndexRune("0123456789ABCDEF", h))
				}
				lit.WriteRune(r)
				i += 4
			default:
				t.Fatalf("unknown escape \\%c", s[i])
			}
		case '\n', '\r':
			t.Fatalf("raw line break inside literal at %d", i)
		default:
			if ch < 0x20 {
				t.Fatalf("raw control character %#x inside literal", ch)
			}
			lit.WriteByte(ch)
		}
	}
	if in {
		t.Fatal("unterminated string literal")
	}
	return lits, c.String()
}

func TestCypherAdversarial(t *testing.T) {
	f := adversarial()
	out := string(run(t, Cypher, f, true))
	lits, code := cypherTokens(t, out)
	if strings.Contains(code, "DETACH DELETE") || strings.Contains(code, "<script>") {
		t.Errorf("payload escaped a literal:\n%s", code)
	}
	found := map[string]bool{}
	for _, l := range lits {
		found[l] = true
	}
	for _, n := range f.nodes {
		if !found[n.Key] {
			t.Errorf("key %q does not round-trip", n.Key)
		}
	}
	// Labels and types come only from the sanitisers.
	for _, line := range strings.Split(code, "\n") {
		if i := strings.Index(line, "SET x:"); i >= 0 {
			l := strings.TrimSuffix(line[i+len("SET x:"):], ";")
			if l != cypherLabel(l) || l == "" {
				t.Errorf("unsafe label %q", l)
			}
		}
	}
	if want := cypherRelType(nasty); !strings.Contains(code, "[r:"+want+"]->") || strings.Trim(want, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
		t.Error("relationship type not sanitised as expected")
	}
	if strings.Contains(code, "hub_score") {
		t.Error("NaN hub score written")
	}
}

func TestCypherBatches(t *testing.T) {
	var f fixture
	for i := range 1201 {
		f.nodes = append(f.nodes, codegraph.NodeView{Key: strings.Repeat("k", i%7+1) + string(rune('0'+i%10)), Kind: "function"})
	}
	out := string(run(t, Cypher, f, false))
	if n := strings.Count(out, "CREATE (x:CodeNode) SET x = n;"); n != 3 {
		t.Errorf("%d node batches, want 3", n)
	}
	if n := strings.Count(out, "SET x:Function;"); n != 3 {
		t.Errorf("%d label statements, want 3", n)
	}
}

func TestCypherString(t *testing.T) {
	cases := map[string]string{
		"plain":        `'plain'`,
		`it's`:         `'it\'s'`,
		`a\b`:          `'a\\b'`,
		"a\nb\r\tc":    `'a\nb\r\tc'`,
		"\x00\x1b\x7f": `'\u0000\u001B\u007F'`,
		"\xff":         "'\uFFFD'",
		"\u2028":       `'\u2028'`,
	}
	for in, want := range cases {
		if got := cypherString(in); got != want {
			t.Errorf("cypherString(%q) = %s, want %s", in, got, want)
		}
	}
	for in, want := range map[string]string{"function": "Function", "type_alias": "TypeAlias", "": "",
		"1x": "K1x", "a`b:c": "ABC", "<script>": "Script"} {
		if got := cypherLabel(in); got != want {
			t.Errorf("cypherLabel(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"calls": "CALLS", "": "RELATED", "`": "RELATED", "1x": "REL_1X",
		"changes_with": "CHANGES_WITH"} {
		if got := cypherRelType(in); got != want {
			t.Errorf("cypherRelType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJSONAdversarial(t *testing.T) {
	f := adversarial()
	out := run(t, JSON, f, false)
	var v struct {
		Directed, Multigraph bool
		Graph                struct{ Repo string }
		Nodes                []struct {
			ID       string   `json:"id"`
			Key      string   `json:"key"`
			HubScore *float64 `json:"hub_score"`
		}
		Links []struct {
			Source, Target, Key string
		}
		Truncated bool
	}
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("JSON does not parse: %v", err)
	}
	if !v.Directed || !v.Multigraph || v.Graph.Repo != f.g.Repo {
		t.Errorf("graph header %+v", v)
	}
	if len(v.Nodes) != len(f.nodes) || len(v.Links) != len(f.edges) {
		t.Fatalf("got %d nodes, %d links", len(v.Nodes), len(v.Links))
	}
	for i, n := range v.Nodes {
		if n.ID != f.nodes[i].Key || n.Key != f.nodes[i].Key {
			t.Errorf("node %d id %q", i, n.ID)
		}
		if n.HubScore != nil {
			t.Error("NaN hub score written")
		}
	}
	if v.Links[0].Source != f.edges[0].Src || v.Links[0].Key != f.edges[0].Kind {
		t.Errorf("link %+v", v.Links[0])
	}
	if bytes.Contains(out, []byte("<script>")) {
		t.Error("HTML not escaped")
	}
	empty := run(t, JSON, fixture{}, false)
	if err := json.Unmarshal(empty, &v); err != nil {
		t.Fatalf("empty export does not parse: %v\n%s", err, empty)
	}
}

func TestObsidianAdversarial(t *testing.T) {
	f := adversarial()
	_, files := dumpZip(t, run(t, Obsidian, f, false))
	seen := map[string]bool{}
	dirs := map[string]bool{}
	for name := range files {
		if strings.HasPrefix(name, "/") || filepath.IsAbs(name) || strings.ContainsAny(name, "\\:<>\"|?*#^[]\x00") {
			t.Errorf("unsafe entry %q", name)
		}
		segs := strings.Split(name, "/")
		if segs[0] != sanitizeSegment(f.g.Repo) {
			t.Errorf("entry %q outside the top folder", name)
		}
		for i, seg := range segs {
			if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || len(seg) > maxSegment+4 {
				t.Errorf("unsafe segment %q in %q", seg, name)
			}
			for _, r := range seg {
				if r < 0x20 || r == 0x7f {
					t.Errorf("control character in %q", name)
				}
			}
			stem, _, _ := strings.Cut(strings.ToLower(seg), ".")
			if windowsReserved[stem] {
				t.Errorf("reserved name %q", seg)
			}
			if i < len(segs)-1 {
				dirs[strings.ToLower(strings.Join(segs[:i+1], "/"))] = true
			}
		}
		if len(segs) > maxDepth+2 {
			t.Errorf("entry %q too deep", name)
		}
		low := strings.ToLower(name)
		if seen[low] {
			t.Errorf("duplicate entry %q", name)
		}
		seen[low] = true
	}
	for name := range seen {
		if dirs[name] {
			t.Errorf("entry %q is also a directory", name)
		}
	}
	// Every source file got its own note, plus README and index.
	distinct := map[string]bool{}
	for _, n := range f.nodes {
		if n.File != "" {
			distinct[n.File] = true
		}
	}
	if len(files) != len(distinct)+2 {
		t.Errorf("%d entries for %d files", len(files), len(distinct))
	}
	top := sanitizeSegment(f.g.Repo) + "/"
	for name, body := range files {
		for _, line := range strings.Split(body, "\n") {
			line = stripCodeSpans(line)
			for rest := line; ; {
				i := strings.Index(rest, "[[")
				if i < 0 {
					break
				}
				j := strings.Index(rest[i:], "]]")
				if j < 0 {
					t.Fatalf("unclosed wikilink in %q: %q", name, line)
				}
				target, alias, _ := strings.Cut(rest[i+2:i+j], "|")
				if strings.ContainsAny(target, "#^[]\n") || strings.ContainsAny(alias, "|#^[]\n") {
					t.Errorf("unsafe wikilink %q", rest[i:i+j+2])
				}
				if target != "index.md" {
					if _, ok := files[top+target]; !ok {
						t.Errorf("wikilink %q in %q points at no note", target, name)
					}
				}
				rest = rest[i+j+2:]
			}
			if strings.Contains(line, "<script>") {
				t.Errorf("unescaped HTML in %q: %q", name, line)
			}
		}
	}
	for _, want := range []string{"etc/passwd.md", "abs/x.go.md", "_git/config.md", "a/b.go.md", "_CON.go.md", "_con.md"} {
		found := false
		for name := range files {
			if strings.HasSuffix(name, "/"+want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no note ending in %q", want)
		}
	}
}

// stripCodeSpans removes Markdown code spans, whose contents are literal.
func stripCodeSpans(line string) string {
	var b strings.Builder
	for {
		i := strings.IndexAny(line, "`\\")
		if i < 0 {
			return b.String() + line
		}
		if line[i] == '\\' { // a backslash escape is text, not a delimiter
			end := min(i+2, len(line))
			b.WriteString(line[:end])
			line = line[end:]
			continue
		}
		b.WriteString(line[:i])
		n := i
		for n < len(line) && line[n] == '`' {
			n++
		}
		fence := line[i:n]
		rest := line[n:]
		j := -1
		for k := 0; k+len(fence) <= len(rest); k++ {
			if strings.HasPrefix(rest[k:], fence) && (k+len(fence) == len(rest) || rest[k+len(fence)] != '`') && (k == 0 || rest[k-1] != '`') {
				j = k
				break
			}
		}
		if j < 0 {
			return b.String() + fence + rest
		}
		line = rest[j+len(fence):]
	}
}

func TestObsidianLinkCap(t *testing.T) {
	var f fixture
	f.g.Repo = "r"
	f.nodes = append(f.nodes, codegraph.NodeView{Key: "a", Kind: "function", Name: "a", File: "a.go"})
	for i := range 250 {
		k := fmt.Sprintf("f%03d", i)
		f.nodes = append(f.nodes, codegraph.NodeView{Key: k, Kind: "function", Name: k, File: k + ".go"})
		f.edges = append(f.edges, codegraph.EdgeView{Src: "a", Dst: k, Kind: "calls"})
	}
	_, files := dumpZip(t, run(t, Obsidian, f, false))
	a := files["r/a.go.md"]
	if n := strings.Count(a, "[["); n != obsidianMaxLinks {
		t.Errorf("%d links, want %d", n, obsidianMaxLinks)
	}
	if !strings.Contains(a, "- and 50 more\n") {
		t.Errorf("no overflow line:\n%s", a)
	}
	if !strings.Contains(files["r/f007.go.md"], "## Used by\n\n- [[a.go.md|a.go]]\n") {
		t.Errorf("used-by missing:\n%s", files["r/f007.go.md"])
	}
}

func TestMarkdownEscapes(t *testing.T) {
	if got := mdCode("a`b``c"); got != "``` a`b``c ```" {
		t.Errorf("mdCode = %q", got)
	}
	if got := mdCode("x\ny"); got != "`x y`" {
		t.Errorf("mdCode = %q", got)
	}
	if got := mdText("[[x]] <b> #tag"); got != `\[\[x\]\] \<b\> \#tag` {
		t.Errorf("mdText = %q", got)
	}
	if got := sanitizeSegment(".."); got != "__" {
		t.Errorf("sanitizeSegment(..) = %q", got)
	}
	if got := sanitizeSegment("lpt1.txt"); got != "_lpt1.txt" {
		t.Errorf("sanitizeSegment(lpt1.txt) = %q", got)
	}
	if got := sanitizeSegment("trail. "); got != "trail__" {
		t.Errorf("sanitizeSegment = %q", got)
	}
}
