package export

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// SVG draws the graph at its stored layout (codegraph layout.go): nodes as
// circles coloured by community and sized by degree, edges as faint lines,
// with labels for the largest communities and the top hubs. Every node has
// a <title>, so a browser shows its name and key on hover. The file holds
// no script, link or external reference: every untrusted string is
// escaped XML text.
const (
	// svgMaxNodes and svgMaxEdges keep a drawing openable; past them the
	// most connected nodes, and the edges between them, are kept.
	svgMaxNodes = 100_000
	svgMaxEdges = 200_000
	// svgScale turns layout units into SVG user units.
	svgScale = 10.0
	// svgEdgesPerPath batches edges into one <path>.
	svgEdgesPerPath = 2000
	// svgHubLabels and svgCommunityLabels are how many labels are drawn.
	svgHubLabels       = 40
	svgCommunityLabels = 30
	// svgLabelRunes shortens long labels.
	svgLabelRunes = 40
)

// shorten keeps the first n runes of s, marking a cut with an ellipsis.
func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// palette colours communities, by number: the Okabe-Ito colours, chosen
// to stay distinct for colour-blind readers, then some of Tableau's.
var palette = []string{"#0072B2", "#E69F00", "#009E73", "#D55E00", "#CC79A7", "#56B4E9",
	"#8C564B", "#F0E442", "#7F7F7F", "#1F77B4", "#B07AA1", "#59A14F"}

const noCommunityColor = "#A0A4A8"

func communityColor(c *int) string {
	if c == nil || *c < 0 {
		return noCommunityColor
	}
	return palette[*c%len(palette)]
}

// drawNode is a positioned node, kept until End.
type drawNode struct {
	key, name, kind string
	community       *int
	degree          int
	hub             float32
	x, y            float64
}

// drawing collects positioned nodes and the edges between them, for the
// SVG and canvas sinks.
type drawing struct {
	g           codegraph.Graph
	nodes       []drawNode
	index       map[string]int32
	edges       [][2]int32
	kinds       []string // edge kind per edge
	communities []codegraph.Community
	unplaced    int
	edgesBegun  bool
	dropped     bool // nodes or edges left out at the caps
}

func (d *drawing) Begin(g codegraph.Graph) error {
	d.g = g
	d.index = map[string]int32{}
	return nil
}

func (d *drawing) Communities(cs []codegraph.Community) error {
	d.communities = cs
	return nil
}

// errTooManyNodes refuses a node past the int32 indexes a drawing or
// wiki keeps.
var errTooManyNodes = errors.New("export: too many nodes to index")

func (d *drawing) Node(n codegraph.NodeView) error {
	if d.edgesBegun {
		return errOrder
	}
	p := n.Position
	if p == nil || !finite(&p.X) || !finite(&p.Y) {
		d.unplaced++
		return nil
	}
	var hub float32
	if finite(n.HubScore) {
		hub = *n.HubScore
	}
	i := len(d.nodes)
	if i >= math.MaxInt32 {
		return errTooManyNodes
	}
	d.index[n.Key] = int32(i)
	d.nodes = append(d.nodes, drawNode{key: n.Key, name: n.Name, kind: n.Kind, community: n.Community,
		degree: n.Degree, hub: hub, x: float64(p.X), y: float64(p.Y)})
	return nil
}

func (d *drawing) Edge(e codegraph.EdgeView) error {
	d.edgesBegun = true
	a, ok1 := d.index[e.Src]
	b, ok2 := d.index[e.Dst]
	if !ok1 || !ok2 || a == b {
		return nil
	}
	d.edges = append(d.edges, [2]int32{a, b})
	d.kinds = append(d.kinds, e.Kind)
	return nil
}

// trim keeps the maxNodes most connected nodes (then by key) and the
// first maxEdges edges between them, renumbering both.
func (d *drawing) trim(maxNodes, maxEdges int) {
	if len(d.nodes) > maxNodes {
		order := make([]int32, len(d.nodes))
		for i := range order {
			order[i] = int32(i)
		}
		slices.SortStableFunc(order, func(a, b int32) int {
			return cmp.Compare(d.nodes[b].degree, d.nodes[a].degree)
		})
		keep := order[:maxNodes]
		slices.Sort(keep)
		renum := make([]int32, len(d.nodes))
		for i := range renum {
			renum[i] = -1
		}
		nodes := make([]drawNode, len(keep))
		for j, i := range keep {
			nodes[j], renum[i] = d.nodes[i], int32(j)
		}
		var edges [][2]int32
		var kinds []string
		for i, e := range d.edges {
			if a, b := renum[e[0]], renum[e[1]]; a >= 0 && b >= 0 {
				edges, kinds = append(edges, [2]int32{a, b}), append(kinds, d.kinds[i])
			}
		}
		d.nodes, d.edges, d.kinds, d.dropped = nodes, edges, kinds, true
	}
	if len(d.edges) > maxEdges {
		d.edges, d.kinds, d.dropped = d.edges[:maxEdges], d.kinds[:maxEdges], true
	}
}

type svgSink struct {
	drawing
	w   io.Writer
	esc bytes.Buffer
}

func newSVG(w io.Writer) *svgSink { return &svgSink{w: w} }

func (s *svgSink) End(truncated bool) error {
	s.trim(svgMaxNodes, svgMaxEdges)
	o := newOut(s.w)
	num := func(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }
	text := func(v string) {
		s.esc.Reset()
		_ = xml.EscapeText(&s.esc, []byte(xmlClean(oneLine(clip(v)))))
		o.bytes(s.esc.Bytes())
	}
	o.str(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	title := s.g.Repo
	if s.g.Ref != "" {
		title += " @ " + s.g.Ref
	}
	if len(s.nodes) == 0 {
		o.str(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 120" width="640" height="120">` + "\n<title>")
		text(title)
		o.str("</title>\n" + `<rect width="640" height="120" fill="#ffffff"/>` + "\n" +
			`<text x="20" y="64" font-family="sans-serif" font-size="16" fill="#333333">`)
		text("No layout yet: the graph worker has not laid this graph out.")
		o.str("</text>\n</svg>\n")
		return o.flush()
	}
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, n := range s.nodes {
		minX, minY = min(minX, n.x), min(minY, n.y)
		maxX, maxY = max(maxX, n.x), max(maxY, n.y)
	}
	pad := 4.0
	x0, y0 := (minX-pad)*svgScale, (minY-pad)*svgScale
	w, h := (maxX-minX+2*pad)*svgScale, (maxY-minY+2*pad)*svgScale
	// Display size: the longer side 2,000 px.
	dw, dh := 2000.0, 2000.0*h/w
	if h > w {
		dw, dh = 2000.0*w/h, 2000.0
	}
	o.str(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="` + num(x0) + " " + num(y0) + " " + num(w) + " " + num(h) +
		`" width="` + num(dw) + `" height="` + num(dh) + `" font-family="sans-serif">` + "\n<title>")
	text(title)
	o.str("</title>\n<desc>")
	desc := "Code graph exported from Codeboard"
	if s.g.HeadCommit != "" {
		desc += " at commit " + s.g.HeadCommit
	}
	desc += ": " + strconv.Itoa(len(s.nodes)) + " nodes, " + strconv.Itoa(len(s.edges)) + " edges"
	if s.unplaced > 0 {
		desc += "; " + strconv.Itoa(s.unplaced) + " nodes without a position (no structural edges) not drawn"
	}
	if truncated || s.dropped {
		desc += "; truncated: some nodes or edges were left out at the limits"
	}
	text(desc + ".")
	o.str("</desc>\n")
	o.str(`<rect x="` + num(x0) + `" y="` + num(y0) + `" width="` + num(w) + `" height="` + num(h) + `" fill="#ffffff"/>` + "\n")
	// Edges, batched into paths.
	o.str(`<g fill="none" stroke="#5F6368" stroke-opacity="0.18" stroke-width="0.8">` + "\n")
	for i := 0; i < len(s.edges); i += svgEdgesPerPath {
		o.str(`<path d="`)
		for _, e := range s.edges[i:min(i+svgEdgesPerPath, len(s.edges))] {
			a, b := s.nodes[e[0]], s.nodes[e[1]]
			o.str("M" + num(a.x*svgScale) + " " + num(a.y*svgScale) + "L" + num(b.x*svgScale) + " " + num(b.y*svgScale))
		}
		o.str(`"/>` + "\n")
	}
	o.str("</g>\n")
	// Nodes, grouped by colour.
	byColor := map[string][]int{}
	for i, n := range s.nodes {
		c := communityColor(n.community)
		byColor[c] = append(byColor[c], i)
	}
	for _, c := range append(slices.Clone(palette), noCommunityColor) {
		if len(byColor[c]) == 0 {
			continue
		}
		o.str(`<g fill="` + c + `" stroke="#ffffff" stroke-width="0.4">` + "\n")
		for _, i := range byColor[c] {
			n := s.nodes[i]
			r := min(3+1.6*math.Sqrt(float64(n.degree)), 24)
			o.str(`<circle cx="` + num(n.x*svgScale) + `" cy="` + num(n.y*svgScale) + `" r="` + num(r) + `"><title>`)
			text(n.name + " (" + n.kind + ") " + n.key)
			o.str("</title></circle>\n")
		}
		o.str("</g>\n")
	}
	// Labels are sized in display pixels: user units per pixel of the
	// 2,000-pixel longer side.
	s.labels(o, num, text, max(w, h)/2000)
	o.str("</svg>\n")
	return o.flush()
}

// labels writes the largest communities' labels at their members' centre,
// then the top hubs' names beside them.
func (s *svgSink) labels(o *out, num func(float64) string, text func(string), px float64) {
	type acc struct {
		x, y float64
		n    int
	}
	centres := map[int]*acc{}
	for _, n := range s.nodes {
		if n.community == nil {
			continue
		}
		a := centres[*n.community]
		if a == nil {
			a = &acc{}
			centres[*n.community] = a
		}
		a.x, a.y, a.n = a.x+n.x, a.y+n.y, a.n+1
	}
	o.str(`<g text-anchor="middle" fill="#202124" stroke="#ffffff" stroke-width="` + num(3*px) + `" paint-order="stroke">` + "\n")
	drawn := 0
	for _, c := range s.communities {
		a := centres[c.ID]
		if a == nil || drawn >= svgCommunityLabels {
			continue
		}
		drawn++
		size := min(13+0.15*math.Sqrt(float64(a.n)), 22) * px
		o.str(`<text x="` + num(a.x/float64(a.n)*svgScale) + `" y="` + num(a.y/float64(a.n)*svgScale) +
			`" font-size="` + num(size) + `" font-weight="bold" fill-opacity="0.75">`)
		text(shorten(c.Label, svgLabelRunes))
		o.str("</text>\n")
	}
	hubs := make([]int, 0, len(s.nodes))
	for i, n := range s.nodes {
		if n.hub > 0 && n.kind != "file" {
			hubs = append(hubs, i)
		}
	}
	slices.SortStableFunc(hubs, func(a, b int) int {
		if c := cmp.Compare(s.nodes[b].hub, s.nodes[a].hub); c != 0 {
			return c
		}
		return cmp.Compare(s.nodes[b].degree, s.nodes[a].degree)
	})
	for _, i := range hubs[:min(svgHubLabels, len(hubs))] {
		n := s.nodes[i]
		r := min(3+1.6*math.Sqrt(float64(n.degree)), 24)
		o.str(`<text x="` + num(n.x*svgScale) + `" y="` + num(n.y*svgScale-r-4*px) + `" font-size="` + num(11*px) + `">`)
		text(shorten(n.name, svgLabelRunes))
		o.str("</text>\n")
	}
	o.str("</g>\n")
}
