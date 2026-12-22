package export

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Canvas writes a JSON Canvas 1.0 file (jsoncanvas.org; Obsidian's
// .canvas): a map of the repository's files. Each of the largest
// communities is a group, placed where the stored layout puts it, holding
// a card per file arranged in a grid in layout order; edges between cards
// count the dependency edges from one file's code to another's. A canvas
// of thousands of cards is unusable, so it is capped. Card text is
// Markdown in which every untrusted string is a code span or escaped text.
const (
	canvasMaxGroups = 200
	canvasMaxFiles  = 4000
	canvasMaxEdges  = 1500
	canvasCardW     = 320
	canvasCardH     = 90
	canvasCardGap   = 30
	canvasGroupPad  = 40
	canvasGroupGap  = 160
)

type canvasNode struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Text   string `json:"text,omitempty"`
	Label  string `json:"label,omitempty"`
	Color  string `json:"color,omitempty"`
}

type canvasEdge struct {
	ID       string `json:"id"`
	FromNode string `json:"fromNode"`
	ToNode   string `json:"toNode"`
	ToEnd    string `json:"toEnd,omitempty"`
	Label    string `json:"label,omitempty"`
}

type canvasDoc struct {
	Nodes []canvasNode `json:"nodes"`
	Edges []canvasEdge `json:"edges"`
}

// canvasSink collects files (their community, position, symbol count and
// language) and the file-to-file dependency counts.
type canvasSink struct {
	w           io.Writer
	g           codegraph.Graph
	communities []codegraph.Community
	files       map[string]*canvasFile
	fileOf      map[string]string // node key -> file path
	deps        map[[2]string]int
	edges       bool
}

type canvasFile struct {
	path, language string
	community      *int
	x, y           float64
	placed         bool
	symbols        int
}

func newCanvas(w io.Writer) *canvasSink {
	return &canvasSink{w: w, files: map[string]*canvasFile{}, fileOf: map[string]string{}, deps: map[[2]string]int{}}
}

func (s *canvasSink) Begin(g codegraph.Graph) error {
	s.g = g
	return nil
}

func (s *canvasSink) Communities(cs []codegraph.Community) error {
	s.communities = cs
	return nil
}

func (s *canvasSink) Node(n codegraph.NodeView) error {
	if s.edges {
		return errOrder
	}
	if n.File == "" {
		return nil
	}
	f := s.files[n.File]
	if f == nil {
		f = &canvasFile{path: n.File}
		s.files[n.File] = f
	}
	s.fileOf[n.Key] = n.File
	if n.Kind != "file" {
		f.symbols++
		if f.language == "" {
			f.language = n.Language
		}
		return nil
	}
	f.language = n.Language
	if n.Community != nil {
		c := *n.Community
		f.community = &c
	}
	if p := n.Position; p != nil && finite(&p.X) && finite(&p.Y) {
		f.x, f.y, f.placed = float64(p.X), float64(p.Y), true
	}
	return nil
}

func (s *canvasSink) Edge(e codegraph.EdgeView) error {
	s.edges = true
	if e.Kind == "contains" {
		return nil
	}
	a, ok1 := s.fileOf[e.Src]
	b, ok2 := s.fileOf[e.Dst]
	if ok1 && ok2 && a != b {
		s.deps[[2]string{a, b}]++
	}
	return nil
}

type canvasGroup struct {
	id       int
	label    string
	files    []*canvasFile
	cx, cy   float64 // layout centre
	cols     int
	w, h     float64
	x, y     float64 // placed top-left, canvas units
	original int     // files before the cap
}

func (s *canvasSink) End(truncated bool) error {
	labels := map[int]string{}
	for _, c := range s.communities {
		labels[c.ID] = c.Label
	}
	byComm := map[int]*canvasGroup{}
	for _, p := range sortedKeys(s.files) {
		f := s.files[p]
		if f.community == nil || !f.placed {
			continue
		}
		g := byComm[*f.community]
		if g == nil {
			g = &canvasGroup{id: *f.community, label: labels[*f.community]}
			byComm[*f.community] = g
		}
		g.files = append(g.files, f)
	}
	groups := make([]*canvasGroup, 0, len(byComm))
	for _, g := range byComm {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b *canvasGroup) int {
		if c := cmp.Compare(len(b.files), len(a.files)); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	capped := truncated
	if len(groups) > canvasMaxGroups {
		groups, capped = groups[:canvasMaxGroups], true
	}
	// Share the file budget out largest group first.
	budget := canvasMaxFiles
	for i, g := range groups {
		g.original = len(g.files)
		share := max(1, budget/(len(groups)-i))
		if len(g.files) > share {
			// Keep the files with the most symbols.
			slices.SortStableFunc(g.files, func(a, b *canvasFile) int { return cmp.Compare(b.symbols, a.symbols) })
			g.files, capped = g.files[:share], true
		}
		budget -= len(g.files)
	}
	var doc canvasDoc
	doc.Nodes, doc.Edges = []canvasNode{}, []canvasEdge{}
	if len(groups) == 0 {
		doc.Nodes = append(doc.Nodes, canvasNode{ID: "empty", Type: "text", Width: 480, Height: 120,
			Text: "No layout yet: the graph worker has not laid this graph out, or it has no files."})
		return s.write(doc)
	}
	for _, g := range groups {
		for _, f := range g.files {
			g.cx, g.cy = g.cx+f.x, g.cy+f.y
		}
		g.cx, g.cy = g.cx/float64(len(g.files)), g.cy/float64(len(g.files))
		g.cols = int(math.Ceil(math.Sqrt(float64(len(g.files)))))
		rows := (len(g.files) + g.cols - 1) / g.cols
		g.w = float64(g.cols*(canvasCardW+canvasCardGap) - canvasCardGap + 2*canvasGroupPad)
		g.h = float64(rows*(canvasCardH+canvasCardGap) - canvasCardGap + 2*canvasGroupPad)
		// Cards in layout order: rows by y, each row by x.
		slices.SortStableFunc(g.files, func(a, b *canvasFile) int { return cmp.Compare(a.y, b.y) })
		for r := 0; r < len(g.files); r += g.cols {
			row := g.files[r:min(r+g.cols, len(g.files))]
			slices.SortStableFunc(row, func(a, b *canvasFile) int { return cmp.Compare(a.x, b.x) })
		}
	}
	placeGroups(groups)
	cardID := map[string]string{}
	for gi, g := range groups {
		label := g.label
		if label == "" {
			label = "Community " + strconv.Itoa(g.id)
		}
		if g.original > len(g.files) {
			label += fmt.Sprintf(" (%d of %d files)", len(g.files), g.original)
		}
		color := communityColor(&g.id)
		doc.Nodes = append(doc.Nodes, canvasNode{ID: "g" + strconv.Itoa(gi), Type: "group", X: int(g.x), Y: int(g.y),
			Width: int(g.w), Height: int(g.h), Label: oneLine(clip(label)), Color: color})
		for i, f := range g.files {
			id := "f" + strconv.Itoa(len(cardID))
			cardID[f.path] = id
			x := int(g.x) + canvasGroupPad + (i%g.cols)*(canvasCardW+canvasCardGap)
			y := int(g.y) + canvasGroupPad + (i/g.cols)*(canvasCardH+canvasCardGap)
			text := mdCode(f.path) + "\n\n" + strconv.Itoa(f.symbols) + " symbols"
			if f.language != "" {
				text += " · " + mdText(f.language)
			}
			doc.Nodes = append(doc.Nodes, canvasNode{ID: id, Type: "text", X: x, Y: y, Width: canvasCardW,
				Height: canvasCardH, Text: text, Color: color})
		}
	}
	type dep struct {
		a, b string
		n    int
	}
	var deps []dep
	for k, n := range s.deps {
		if cardID[k[0]] != "" && cardID[k[1]] != "" {
			deps = append(deps, dep{k[0], k[1], n})
		}
	}
	slices.SortFunc(deps, func(x, y dep) int {
		if c := cmp.Compare(y.n, x.n); c != 0 {
			return c
		}
		if c := cmp.Compare(x.a, y.a); c != 0 {
			return c
		}
		return cmp.Compare(x.b, y.b)
	})
	if len(deps) > canvasMaxEdges {
		deps, capped = deps[:canvasMaxEdges], true
	}
	for i, d := range deps {
		doc.Edges = append(doc.Edges, canvasEdge{ID: "e" + strconv.Itoa(i), FromNode: cardID[d.a], ToNode: cardID[d.b],
			ToEnd: "arrow", Label: strconv.Itoa(d.n)})
	}
	if capped {
		doc.Nodes = append(doc.Nodes, canvasNode{ID: "note", Type: "text", X: int(groups[0].x), Y: int(groups[0].y) - 200,
			Width: 560, Height: 120, Text: "**Truncated:** this map shows the largest communities and their files with the " +
				"most symbols, and the busiest links between them. Export GraphML or JSON for the whole graph."})
	}
	return s.write(doc)
}

func (s *canvasSink) write(doc canvasDoc) error {
	o := newOut(s.w)
	b, err := json.MarshalIndent(doc, "", "\t")
	if err != nil {
		return err
	}
	o.bytes(b)
	o.str("\n")
	return o.flush()
}

// placeGroups sets each group's top-left corner: its layout centre scaled
// so the groups would roughly fit, moved along a spiral to the nearest
// spot where it overlaps no group already placed (largest first).
func placeGroups(groups []*canvasGroup) {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	var area float64
	for _, g := range groups {
		minX, minY = min(minX, g.cx), min(minY, g.cy)
		maxX, maxY = max(maxX, g.cx), max(maxY, g.cy)
		area += (g.w + canvasGroupGap) * (g.h + canvasGroupGap)
	}
	// Scale the centres' square extent to about twice the groups' area; a
	// square, because centres in a line have no area.
	side := max(maxX-minX, maxY-minY, 1)
	scale := math.Sqrt(2*area) / side
	type rect struct{ x0, y0, x1, y1 float64 }
	var placed []rect
	free := func(r rect) bool {
		for _, p := range placed {
			if r.x0 < p.x1+canvasGroupGap && p.x0 < r.x1+canvasGroupGap && r.y0 < p.y1+canvasGroupGap && p.y0 < r.y1+canvasGroupGap {
				return false
			}
		}
		return true
	}
	for _, g := range groups {
		tx, ty := (g.cx-minX)*scale-g.w/2, (g.cy-minY)*scale-g.h/2
		step := max(min(g.w, g.h)/2, canvasCardW)
		x, y := tx, ty
		for i := 0; !free(rect{x, y, x + g.w, y + g.h}); i++ {
			ox, oy := sunflowerPoint(i, step)
			x, y = tx+ox, ty+oy
		}
		g.x, g.y = math.Round(x), math.Round(y)
		placed = append(placed, rect{g.x, g.y, g.x + g.w, g.y + g.h})
	}
}

// sunflowerPoint is the i-th point of a golden-angle spiral, spacing apart.
func sunflowerPoint(i int, spacing float64) (float64, float64) {
	const golden = 2.399963229728653
	r := spacing * math.Sqrt(float64(i)+0.5)
	a := float64(i) * golden
	return r * math.Cos(a), r * math.Sin(a)
}
