package export

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func diffSVG(t *testing.T, d codegraph.ModuleDiff) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := DiffSVG(&b, d); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// strictSVG parses got as XML and allows only plain drawing elements and
// attributes: no script, link, event handler, foreign namespace or url().
func strictSVG(t *testing.T, got []byte) (rects, paths int) {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(got))
	d.Strict = true
	allowed := map[string]bool{"svg": true, "title": true, "desc": true, "rect": true, "g": true, "path": true, "text": true}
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
		switch se.Name.Local {
		case "rect":
			rects++
		case "path":
			paths++
		}
		for _, a := range se.Attr {
			if strings.HasPrefix(strings.ToLower(a.Name.Local), "on") || a.Name.Local == "href" || a.Name.Local == "style" ||
				(a.Name.Space != "" && a.Name.Local != "xmlns") || strings.Contains(a.Value, "url(") {
				t.Errorf("unexpected attribute %s:%s=%q on <%s>", a.Name.Space, a.Name.Local, a.Value, se.Name.Local)
			}
		}
	}
	return rects, paths
}

func TestDiffSVGGolden(t *testing.T) {
	got := diffSVG(t, moduleDiff())
	strictSVG(t, got)
	golden(t, "diff.svg", got)
	if !bytes.Equal(got, diffSVG(t, moduleDiff())) {
		t.Error("the same diff gives different bytes")
	}
}

func TestDiffSVGAdversarial(t *testing.T) {
	d := moduleDiff()
	d.Head.Ref = nasty
	for i := range d.Modules {
		d.Modules[i].Key += nasty
	}
	for i := range d.Dependencies {
		d.Dependencies[i].From += nasty
		d.Dependencies[i].To += nasty
		d.Dependencies[i].File = nasty
		if len(d.Dependencies[i].Breaks) > 0 {
			d.Dependencies[i].Breaks[0] += nasty
		}
	}
	got := diffSVG(t, d)
	rects, _ := strictSVG(t, got)
	// The background, a box per module, a label per rule edge and four
	// legend keys.
	if want := 1 + len(d.Modules) + 2 + 4; rects != want {
		t.Errorf("%d rects, want %d", rects, want)
	}
	if bytes.Contains(got, []byte("<script")) {
		t.Error("unescaped markup")
	}
}

func TestDiffSVGEmpty(t *testing.T) {
	got := diffSVG(t, codegraph.ModuleDiff{})
	strictSVG(t, got)
	if !bytes.Contains(got, []byte("no module-level changes")) {
		t.Errorf("no notice in\n%s", got)
	}
}

// diffLayout puts importers left of what they import, keeps a cycle's
// back edge drawable, puts unconnected modules below, and overlaps no box.
func TestDiffLayout(t *testing.T) {
	m := func(k string) codegraph.DiffModule {
		return codegraph.DiffModule{Key: k, Status: codegraph.DiffChanged, Added: 1}
	}
	dep := func(a, b string) codegraph.DiffDependency {
		return codegraph.DiffDependency{From: a, To: b, Status: codegraph.DiffAdded}
	}
	d := codegraph.ModuleDiff{
		Modules: []codegraph.DiffModule{m("api"), m("cache"), m("db"), m("lonely1"), m("lonely2"), m("svc"), m("util")},
		Dependencies: []codegraph.DiffDependency{dep("api", "svc"), dep("svc", "db"), dep("svc", "cache"), dep("svc", "util"),
			dep("util", "svc")},
	}
	l := diffLayout(d)
	box := map[string]placedBox{}
	for i, b := range l.boxes {
		box[d.Modules[i].Key] = b
	}
	if !(box["api"].x < box["svc"].x && box["svc"].x < box["db"].x && box["svc"].x < box["cache"].x) {
		t.Errorf("layers out of order: %+v", box)
	}
	if box["lonely1"].y <= box["db"].y+box["db"].h || box["lonely2"].y != box["lonely1"].y {
		t.Errorf("unconnected modules should share a row below: %+v", box)
	}
	for i, a := range l.boxes {
		for j, b := range l.boxes {
			if i < j && a.x < b.x+b.w && b.x < a.x+a.w && a.y < b.y+b.h && b.y < a.y+a.h {
				t.Errorf("%s overlaps %s", d.Modules[i].Key, d.Modules[j].Key)
			}
		}
	}
	if len(l.edges) != 5 {
		t.Errorf("%d edges, want all 5 (the cycle's back edge included)", len(l.edges))
	}
}
