package export

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"math"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// placed is the adversarial fixture with positions (one NaN), half its
// nodes files, and communities with hostile labels.
func placed() fixture {
	f := adversarial()
	for i := range f.nodes {
		f.nodes[i].Position = pos(float32(i%5)*3, float32(i/5)*3)
		if i%2 == 0 {
			f.nodes[i].Kind = "file"
		}
		f.nodes[i].HubScore = ptr(float32(i))
	}
	f.nodes[3].Position = pos(float32(math.NaN()), 1)
	for c := range 3 {
		f.communities = append(f.communities, codegraph.Community{ID: c, Label: nasty, Directory: nasty, Size: 7, Files: 7})
	}
	return f
}

func TestSVGAdversarial(t *testing.T) {
	got := run(t, SVG, placed(), false)
	d := xml.NewDecoder(bytes.NewReader(got))
	d.Strict = true
	allowed := map[string]bool{"svg": true, "title": true, "desc": true, "rect": true, "g": true, "path": true,
		"circle": true, "text": true}
	circles := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("SVG does not parse: %v\n%s", err, got)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !allowed[se.Name.Local] {
			t.Errorf("unexpected element <%s>", se.Name.Local)
		}
		if se.Name.Local == "circle" {
			circles++
		}
		for _, a := range se.Attr {
			if strings.HasPrefix(strings.ToLower(a.Name.Local), "on") || a.Name.Local == "href" || a.Name.Space != "" {
				t.Errorf("unexpected attribute %s:%s on <%s>", a.Name.Space, a.Name.Local, se.Name.Local)
			}
		}
	}
	// The NaN position is left out.
	if want := len(placed().nodes) - 1; circles != want {
		t.Errorf("%d circles, want %d", circles, want)
	}
	if bytes.Contains(got, []byte("<script")) {
		t.Error("unescaped markup in SVG")
	}
}

func TestSVGWithoutLayout(t *testing.T) {
	got := run(t, SVG, adversarial(), false)
	if !bytes.Contains(got, []byte("No layout yet")) {
		t.Errorf("no notice in\n%s", got)
	}
	d := xml.NewDecoder(bytes.NewReader(got))
	d.Strict = true
	for {
		if _, err := d.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("SVG does not parse: %v", err)
		}
	}
}

func TestSVGTrimKeepsMostConnected(t *testing.T) {
	var d drawing
	_ = d.Begin(codegraph.Graph{})
	for i := range 10 {
		_ = d.Node(codegraph.NodeView{Key: string(rune('a' + i)), Degree: i, Position: pos(float32(i), 0)})
	}
	for i := range 9 {
		_ = d.Edge(codegraph.EdgeView{Src: string(rune('a' + i)), Dst: string(rune('a' + i + 1))})
	}
	d.trim(3, 100)
	var keys []string
	for _, n := range d.nodes {
		keys = append(keys, n.key)
	}
	if strings.Join(keys, "") != "hij" || len(d.edges) != 2 || !d.dropped {
		t.Fatalf("kept %v with %d edges", keys, len(d.edges))
	}
	for _, e := range d.edges {
		if d.nodes[e[1]].key[0] != d.nodes[e[0]].key[0]+1 {
			t.Fatalf("edge %v renumbered wrongly", e)
		}
	}
}

var safeID = regexp.MustCompile(`^[a-z]+[0-9]*$`)

// generated matches the targets of the links a wiki writes itself, and
// unescaped HTML, wikilinks and link targets left after removing them: a
// <, [[ or ]( not preceded by a backslash.
var (
	generated = regexp.MustCompile(`\]\((?:\.\./)?(?:index\.md|communities/[0-9]+\.md|hubs/[0-9]{3}-[a-z0-9_-]+\.md)\)`)
	unescaped = regexp.MustCompile(`(?:^|[^\\])(?:<|\[\[|\]\()`)
)

func TestCanvasAdversarial(t *testing.T) {
	got := run(t, Canvas, placed(), false)
	var doc canvasDoc
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("canvas is not JSON: %v", err)
	}
	ids := map[string]bool{}
	groups, cards := 0, 0
	for _, n := range doc.Nodes {
		if !safeID.MatchString(n.ID) || ids[n.ID] {
			t.Errorf("bad or duplicate id %q", n.ID)
		}
		ids[n.ID] = true
		switch n.Type {
		case "group":
			groups++
			if strings.ContainsAny(n.Label, "\n\r\x00") {
				t.Errorf("group label %q spans lines", n.Label)
			}
		case "text":
			cards++
			// The path is a code span: nothing outside it is raw input.
			first := strings.SplitN(n.Text, "\n", 2)[0]
			if !strings.HasPrefix(first, "`") || !strings.HasSuffix(first, "`") {
				t.Errorf("card text %q does not start with a code span", n.Text)
			}
		default:
			t.Errorf("node type %q", n.Type)
		}
		if n.Width <= 0 || n.Height <= 0 {
			t.Errorf("node %s is %dx%d", n.ID, n.Width, n.Height)
		}
	}
	if groups != 3 || cards == 0 {
		t.Errorf("%d groups and %d cards", groups, cards)
	}
	for _, e := range doc.Edges {
		if !ids[e.FromNode] || !ids[e.ToNode] {
			t.Errorf("edge %s joins unknown nodes", e.ID)
		}
	}
	// Groups never overlap.
	var rects []canvasNode
	for _, n := range doc.Nodes {
		if n.Type == "group" {
			rects = append(rects, n)
		}
	}
	for i, a := range rects {
		for _, b := range rects[i+1:] {
			if a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height {
				t.Errorf("groups %s and %s overlap", a.ID, b.ID)
			}
		}
	}
}

func TestCanvasCaps(t *testing.T) {
	var f fixture
	f.g = codegraph.Graph{Repo: "r"}
	for i := range canvasMaxFiles + 50 {
		p := "f" + string(rune('a'+i%26)) + "/" + strings.Repeat("x", i%7) + string(rune(0x100+i)) + ".go"
		f.nodes = append(f.nodes, codegraph.NodeView{Key: p, Kind: "file", File: p, Community: ptr(i % (canvasMaxGroups + 10)),
			Position: pos(float32(i%100), float32(i/100))})
	}
	got := run(t, Canvas, f, false)
	var doc canvasDoc
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	groups, cards := 0, 0
	for _, n := range doc.Nodes {
		switch {
		case n.Type == "group":
			groups++
		case n.ID != "note":
			cards++
		}
	}
	if groups != canvasMaxGroups || cards > canvasMaxFiles || !bytes.Contains(got, []byte("**Truncated:**")) {
		t.Errorf("%d groups, %d cards", groups, cards)
	}
}

func TestWikiAdversarial(t *testing.T) {
	_, files := dumpZip(t, run(t, Wiki, placed(), false))
	if files["wiki/index.md"] == "" {
		t.Fatal("no index")
	}
	entry := regexp.MustCompile(`^wiki/(index\.md|communities/[0-9]+\.md|hubs/[0-9]{3}-[a-z0-9_-]+\.md)$`)
	link := regexp.MustCompile(`\]\(([^)]*)\)`)
	hubs := 0
	for name, body := range files {
		if !entry.MatchString(name) {
			t.Errorf("unexpected entry %q", name)
		}
		if strings.HasPrefix(name, "wiki/hubs/") {
			hubs++
		}
		for _, bad := range []string{"\x00", "\u2028", "\r"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
		for _, line := range strings.Split(body, "\n") {
			// Code spans are literal; outside them, only generated links
			// and escaped text.
			line = stripCodeSpans(line)
			for _, m := range link.FindAllStringSubmatch(line, -1) {
				target := path.Join(path.Dir(name), m[1])
				if _, ok := files[target]; !ok {
					t.Errorf("%s links to missing %q", name, m[1])
				}
			}
			if m := unescaped.FindString(generated.ReplaceAllString(line, "]")); m != "" {
				t.Errorf("%s has unescaped %q outside code spans", name, m)
			}
		}
	}
	if hubs == 0 {
		t.Error("no hub articles")
	}
}
