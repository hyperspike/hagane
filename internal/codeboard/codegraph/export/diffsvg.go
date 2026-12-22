package export

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// DiffSVG draws a module diff (codegraph.DiffModuleGraphs) as a standalone
// SVG, for surfaces that do not render Mermaid. It shows what DiffMermaid
// shows, in the same colours: modules as boxes by status, dependencies as
// arrows (thick when added, dashed when removed, red and labelled when on
// a rule violation the change introduces), and a legend.
//
// The layout is computed here, layered from left to right with an importer
// before what it imports (diffLayout), rather than read from the stored
// graph layout. A client drawing two extractions has no stored layout, the
// modules a change adds have no stored position, and a stored layout moves
// whenever communities do. A layered layout of the few modules drawn reads
// better, and depends only on the diff, so the same change always gives
// the same bytes.
//
// Like the graph SVG, it holds no script, link, external reference or
// url(): arrowheads are drawn as paths, and every string from the graph
// is escaped XML text.
func DiffSVG(w io.Writer, d codegraph.ModuleDiff) error {
	l := diffLayout(d)
	o := newOut(w)
	var esc bytes.Buffer
	text := func(v string) {
		esc.Reset()
		_ = xml.EscapeText(&esc, []byte(xmlClean(oneLine(clip(v)))))
		o.bytes(esc.Bytes())
	}
	num := func(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

	header := diffHeader(d)
	summary := diffSummary(d)
	width := max(l.width, legendWidth(), 1.2*textWidth(header), textWidth(summary)) + 2*svgDiffMargin
	width = max(width, svgDiffMinWidth)
	top := svgDiffMargin + 2*svgDiffLine + 8 // header and summary lines
	legendY := top + l.height + 24
	height := legendY + svgDiffLegend + svgDiffMargin
	o.str(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	o.str(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ` + num(width) + " " + num(height) + `" width="` + num(width) +
		`" height="` + num(height) + `" font-family="sans-serif" font-size="12">` + "\n<title>")
	text(header)
	o.str("</title>\n<desc>")
	text(summary)
	o.str("</desc>\n")
	o.str(`<rect width="` + num(width) + `" height="` + num(height) + `" fill="#ffffff"/>` + "\n")
	o.str(`<text x="` + num(svgDiffMargin) + `" y="` + num(svgDiffMargin+svgDiffLine) + `" font-size="14" font-weight="bold" fill="#24292f">`)
	text(header)
	o.str("</text>\n" + `<text x="` + num(svgDiffMargin) + `" y="` + num(svgDiffMargin+2*svgDiffLine) + `" fill="#57606a">`)
	text(summary)
	o.str("</text>\n")
	ox, oy := svgDiffMargin, top

	if len(l.boxes) == 0 {
		o.str(`<text x="` + num(ox) + `" y="` + num(oy+svgDiffLine) + `" fill="#57606a">no module-level changes</text>` + "\n")
	}
	// Edges under boxes, then their labels above both.
	var labels []func()
	for _, e := range l.edges {
		st := diffEdgeStyles[e.dep.Status]
		if len(e.dep.Breaks) > 0 {
			st = svgEdgeStyle{color: "#CC0000", width: 3}
		}
		a, b := l.boxes[e.from], l.boxes[e.to]
		x1, y1 := ox+a.x+a.w, oy+a.y+a.h/2
		x2, y2 := ox+b.x-svgDiffArrow, oy+b.y+b.h/2
		var c1x, c1y, c2x, c2y float64
		if b.x > a.x {
			dx := (x2 - x1) / 2
			c1x, c1y, c2x, c2y = x1+dx, y1, x2-dx, y2
		} else {
			// Back edges (closing a cycle) leave the bottom of the source and
			// enter the bottom of the target, looping below both.
			x1, y1 = ox+a.x+a.w/2, oy+a.y+a.h
			x2, y2 = ox+b.x+b.w/2, oy+b.y+b.h+svgDiffArrow
			drop := 40 + math.Abs(x2-x1)/4
			c1x, c1y, c2x, c2y = x1, y1+drop, x2, y2+drop
		}
		dash := ""
		if st.dashed {
			dash = ` stroke-dasharray="6 4"`
		}
		o.str(`<path d="M` + num(x1) + " " + num(y1) + "C" + num(c1x) + " " + num(c1y) + " " + num(c2x) + " " + num(c2y) + " " +
			num(x2) + " " + num(y2) + `" fill="none" stroke="` + st.color + `" stroke-width="` + num(st.width) + `"` + dash + "><title>")
		text(e.dep.From + " imports " + e.dep.To + " (" + e.dep.Status + ")" + where(e.dep))
		o.str("</title></path>\n")
		// The arrowhead points along the curve's last tangent.
		ang := math.Atan2(y2-c2y, x2-c2x)
		if b.x <= a.x {
			ang = -math.Pi / 2
		}
		tx, ty := x2+svgDiffArrow*math.Cos(ang), y2+svgDiffArrow*math.Sin(ang)
		lx, ly := x2+5*math.Cos(ang+math.Pi/2), y2+5*math.Sin(ang+math.Pi/2)
		rx, ry := x2+5*math.Cos(ang-math.Pi/2), y2+5*math.Sin(ang-math.Pi/2)
		o.str(`<path d="M` + num(tx) + " " + num(ty) + "L" + num(lx) + " " + num(ly) + "L" + num(rx) + " " + num(ry) + `Z" fill="` + st.color + `"/>` + "\n")
		if lab := edgeLabel(e.dep); lab != "" {
			// The curve's midpoint.
			mx := 0.125*x1 + 0.375*c1x + 0.375*c2x + 0.125*x2
			my := 0.125*y1 + 0.375*c1y + 0.375*c2y + 0.125*y2
			color := st.color
			labels = append(labels, func() {
				tw := textWidth(lab)
				o.str(`<rect x="` + num(mx-tw/2-4) + `" y="` + num(my-11) + `" width="` + num(tw+8) + `" height="16" rx="3" fill="#ffffff" fill-opacity="0.9" stroke="` +
					color + `" stroke-width="0.8"/>` + "\n")
				o.str(`<text x="` + num(mx) + `" y="` + num(my+1) + `" text-anchor="middle" font-size="11" fill="#24292f">`)
				text(lab)
				o.str("</text>\n")
			})
		}
	}
	for i, b := range l.boxes {
		m := d.Modules[i]
		st := diffBoxStyles[m.Status]
		rx := "4"
		if m.External {
			rx = num(b.h / 2)
		}
		dash := ""
		if m.Status == codegraph.DiffRemoved {
			dash = ` stroke-dasharray="5 3"`
		}
		o.str(`<g><title>`)
		text(m.Key + " (" + m.Status + ")" + countsText(m))
		o.str(`</title><rect x="` + num(ox+b.x) + `" y="` + num(oy+b.y) + `" width="` + num(b.w) + `" height="` + num(b.h) + `" rx="` + rx +
			`" fill="` + st.fill + `" stroke="` + st.stroke + `" stroke-width="2"` + dash + "/>\n")
		cy := oy + b.y + b.h/2 + 4
		c := counts(m)
		if c != "" {
			cy -= 7
		}
		o.str(`<text x="` + num(ox+b.x+b.w/2) + `" y="` + num(cy) + `" text-anchor="middle" fill="` + st.text + `">`)
		text(b.label)
		o.str("</text>\n")
		if c != "" {
			o.str(`<text x="` + num(ox+b.x+b.w/2) + `" y="` + num(cy+15) + `" text-anchor="middle" font-size="11" fill="` + st.text + `">`)
			text(c)
			o.str("</text>\n")
		}
		o.str("</g>\n")
	}
	for _, f := range labels {
		f()
	}
	diffLegend(o, num, legendY)
	o.str("</svg>\n")
	return o.flush()
}

// SVG module diff geometry, in user units (pixels at 100%).
const (
	svgDiffMargin   = 20.0
	svgDiffLine     = 18.0
	svgDiffMinWidth = 640.0
	svgDiffLegend   = 20.0
	svgDiffArrow    = 9.0
	svgDiffBoxH     = 32.0 // a box with one line; two lines add svgDiffLine
	svgDiffGapX     = 90.0
	svgDiffGapY     = 18.0
	svgDiffLabel    = 60 // runes of a module label
	// svgDiffGrid is how many unconnected modules share a row.
	svgDiffGrid = 4
)

type svgBoxStyle struct{ fill, stroke, text string }

type svgEdgeStyle struct {
	color  string
	width  float64
	dashed bool
}

// The colours DiffMermaid uses: Okabe-Ito, distinct for colour-blind
// readers, with removal also shown by dashes.
var diffBoxStyles = map[string]svgBoxStyle{
	codegraph.DiffAdded:     {"#d9f2e6", "#009E73", "#0b3d2a"},
	codegraph.DiffRemoved:   {"#fbe3d6", "#D55E00", "#4d1f00"},
	codegraph.DiffChanged:   {"#fdf0d5", "#E69F00", "#3d2a00"},
	codegraph.DiffUnchanged: {"#f3f4f6", "#8c959f", "#24292f"},
}

var diffEdgeStyles = map[string]svgEdgeStyle{
	codegraph.DiffAdded:     {color: "#009E73", width: 2},
	codegraph.DiffRemoved:   {color: "#D55E00", width: 2, dashed: true},
	codegraph.DiffUnchanged: {color: "#8c959f", width: 1.2},
}

// legendKeys are the legend's box and line keys, in order.
var (
	legendBoxes = []string{codegraph.DiffAdded, codegraph.DiffRemoved, codegraph.DiffChanged, codegraph.DiffUnchanged}
	legendLines = []struct {
		label string
		st    svgEdgeStyle
	}{{"new import", diffEdgeStyles[codegraph.DiffAdded]}, {"dropped import", diffEdgeStyles[codegraph.DiffRemoved]},
		{"breaks a rule", svgEdgeStyle{color: "#CC0000", width: 3}}}
)

// legendWidth is how wide diffLegend draws.
func legendWidth() float64 {
	w := 0.0
	for _, s := range legendBoxes {
		w += 30 + textWidth(s)
	}
	for _, e := range legendLines {
		w += 40 + textWidth(e.label)
	}
	return w
}

func diffLegend(o *out, num func(float64) string, y float64) {
	x := svgDiffMargin
	for _, s := range legendBoxes {
		st := diffBoxStyles[s]
		dash := ""
		if s == codegraph.DiffRemoved {
			dash = ` stroke-dasharray="5 3"`
		}
		o.str(`<rect x="` + num(x) + `" y="` + num(y) + `" width="14" height="14" rx="2" fill="` + st.fill + `" stroke="` + st.stroke + `" stroke-width="2"` + dash + "/>")
		o.str(`<text x="` + num(x+20) + `" y="` + num(y+11) + `" fill="#57606a">` + s + "</text>\n")
		x += 30 + textWidth(s)
	}
	for _, e := range legendLines {
		dash := ""
		if e.st.dashed {
			dash = ` stroke-dasharray="6 4"`
		}
		o.str(`<path d="M` + num(x) + " " + num(y+7) + "h24" + `" stroke="` + e.st.color + `" stroke-width="` + num(e.st.width) + `"` + dash + "/>")
		o.str(`<text x="` + num(x+30) + `" y="` + num(y+11) + `" fill="#57606a">` + e.label + "</text>\n")
		x += 40 + textWidth(e.label)
	}
}

// diffHeader names the comparison, as DiffMermaid's first line does.
func diffHeader(d codegraph.ModuleDiff) string {
	h := strings.TrimSpace(d.Head.Repo + " " + d.Base.Ref + "..." + d.Head.Ref)
	if d.Base.HeadCommit != "" || d.Head.HeadCommit != "" {
		h += " (" + short(d.Base.HeadCommit) + ".." + short(d.Head.HeadCommit) + ")"
	}
	return h
}

// diffSummary is a module diff's counts in one line.
func diffSummary(d codegraph.ModuleDiff) string {
	c := d.Counts
	s := strconv.Itoa(c.ModulesAdded) + " modules added, " + strconv.Itoa(c.ModulesRemoved) + " removed, " +
		strconv.Itoa(c.ModulesChanged) + " changed; " + strconv.Itoa(c.DependenciesAdded) + " dependencies added, " +
		strconv.Itoa(c.DependenciesRemoved) + " removed; " + strconv.Itoa(c.RulesBroken) + " rule violations introduced, " +
		strconv.Itoa(c.RulesFixed) + " fixed"
	if c.OtherFiles > 0 {
		s += "; " + strconv.Itoa(c.OtherFiles) + " other files changed"
	}
	if d.Truncated {
		s += "; truncated: some modules or dependencies are not drawn"
	}
	return s
}

func edgeLabel(x codegraph.DiffDependency) string {
	var parts []string
	for _, r := range x.Breaks {
		parts = append(parts, "breaks: "+shorten(r, 48))
	}
	for _, r := range x.Fixes {
		parts = append(parts, "fixes: "+shorten(r, 48))
	}
	return strings.Join(parts, "; ")
}

func where(x codegraph.DiffDependency) string {
	if x.File == "" {
		return ""
	}
	if x.Line > 0 {
		return " at " + x.File + ":" + strconv.Itoa(x.Line)
	}
	return " in " + x.File
}

func countsText(m codegraph.DiffModule) string {
	if c := counts(m); c != "" {
		return " " + c
	}
	return ""
}

// textWidth estimates the width of s at 12px sans-serif: an SVG cannot be
// measured without a renderer, and a slight overestimate only widens a box.
func textWidth(s string) float64 { return 7.2 * float64(len([]rune(s))) }

// placedBox is a module's box in a layout, relative to the drawing area.
type placedBox struct {
	x, y, w, h float64
	label      string
}

type placedEdge struct {
	from, to int
	dep      codegraph.DiffDependency
}

type moduleLayout struct {
	boxes         []placedBox // by index of ModuleDiff.Modules
	edges         []placedEdge
	width, height float64
}

// diffLayout places the diff's modules in layers, left to right:
//   - Cycles are broken by depth-first search in key order, so only for
//     ranking; every edge is still drawn.
//   - A module's layer is the longest import chain reaching it, so what it
//     imports lies to its right.
//   - Within a layer, modules are ordered by key, then by four sweeps of
//     the barycentre heuristic (ties keep the earlier order), which pulls
//     connected modules level and reduces crossings.
//   - Modules with no drawn dependency sit in a grid below the layers.
//
// Every choice breaks ties by key, so the layout depends only on the diff.
func diffLayout(d codegraph.ModuleDiff) moduleLayout {
	n := len(d.Modules)
	idx := make(map[string]int, n)
	for i, m := range d.Modules {
		idx[m.Key] = i
	}
	var l moduleLayout
	l.boxes = make([]placedBox, n)
	out := make([][]int, n)
	in := make([][]int, n)
	for _, x := range d.Dependencies {
		a, okA := idx[x.From]
		b, okB := idx[x.To]
		if !okA || !okB || a == b {
			continue
		}
		l.edges = append(l.edges, placedEdge{from: a, to: b, dep: x})
		out[a] = append(out[a], b)
		in[b] = append(in[b], a)
	}
	for i := range n {
		slices.SortFunc(out[i], func(x, y int) int { return strings.Compare(d.Modules[x].Key, d.Modules[y].Key) })
		slices.SortFunc(in[i], func(x, y int) int { return strings.Compare(d.Modules[x].Key, d.Modules[y].Key) })
	}
	// Order of d.Modules is by key (DiffModuleGraphs sorts it); sort indexes
	// anyway so the layout does not depend on that.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(x, y int) int { return strings.Compare(d.Modules[x].Key, d.Modules[y].Key) })

	// Back edges from an iterative DFS in key order.
	back := map[[2]int]bool{}
	state := make([]int8, n) // 0 new, 1 on stack, 2 done
	for _, s := range order {
		if state[s] != 0 {
			continue
		}
		type frame struct{ v, next int }
		stack := []frame{{s, 0}}
		state[s] = 1
		for len(stack) > 0 {
			f := &stack[len(stack)-1]
			if f.next == len(out[f.v]) {
				state[f.v] = 2
				stack = stack[:len(stack)-1]
				continue
			}
			w := out[f.v][f.next]
			f.next++
			switch state[w] {
			case 0:
				state[w] = 1
				stack = append(stack, frame{w, 0})
			case 1:
				back[[2]int{f.v, w}] = true
			}
		}
	}
	// Longest-path layers over the forward edges, in topological order.
	indeg := make([]int, n)
	for a := range n {
		for _, b := range out[a] {
			if !back[[2]int{a, b}] {
				indeg[b]++
			}
		}
	}
	layer := make([]int, n)
	queue := []int{}
	for _, v := range order {
		if indeg[v] == 0 {
			queue = append(queue, v)
		}
	}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, w := range out[v] {
			if back[[2]int{v, w}] {
				continue
			}
			layer[w] = max(layer[w], layer[v]+1)
			if indeg[w]--; indeg[w] == 0 {
				queue = append(queue, w)
			}
		}
	}
	connected := func(v int) bool { return len(out[v])+len(in[v]) > 0 }
	var layers [][]int
	var loose []int
	for _, v := range order {
		if !connected(v) {
			loose = append(loose, v)
			continue
		}
		for len(layers) <= layer[v] {
			layers = append(layers, nil)
		}
		layers[layer[v]] = append(layers[layer[v]], v)
	}
	// Barycentre sweeps: right using predecessors, then left using
	// successors.
	pos := make([]float64, n)
	setPos := func() {
		for _, ly := range layers {
			for i, v := range ly {
				pos[v] = float64(i)
			}
		}
	}
	setPos()
	sweep := func(li int, nbrs [][]int) {
		ly := layers[li]
		bary := make(map[int]float64, len(ly))
		for _, v := range ly {
			if len(nbrs[v]) == 0 {
				bary[v] = pos[v]
				continue
			}
			sum := 0.0
			for _, u := range nbrs[v] {
				sum += pos[u]
			}
			bary[v] = sum / float64(len(nbrs[v]))
		}
		slices.SortStableFunc(ly, func(x, y int) int { return cmp.Compare(bary[x], bary[y]) })
		for i, v := range ly {
			pos[v] = float64(i)
		}
	}
	for range 4 {
		for li := 1; li < len(layers); li++ {
			sweep(li, in)
		}
		for li := len(layers) - 2; li >= 0; li-- {
			sweep(li, out)
		}
	}

	size := func(v int) {
		m := d.Modules[v]
		label := shorten(strings.TrimPrefix(m.Key, "dep:"), svgDiffLabel)
		w := max(textWidth(label), textWidth(counts(m))) + 24
		h := svgDiffBoxH
		if counts(m) != "" {
			h += svgDiffLine - 4
		}
		l.boxes[v] = placedBox{w: w, h: h, label: label}
	}
	for v := range n {
		size(v)
	}
	// Columns: each as wide as its widest box; boxes centred in it, and
	// each column centred on the tallest.
	x := 0.0
	colH := make([]float64, len(layers))
	for li, ly := range layers {
		for _, v := range ly {
			colH[li] += l.boxes[v].h + svgDiffGapY
		}
		colH[li] -= svgDiffGapY
	}
	tallest := 0.0
	for _, h := range colH {
		tallest = max(tallest, h)
	}
	// The gap after a layer fits the widest label on an edge leaving it, so
	// labels, drawn at an edge's midpoint, sit between the columns.
	gap := make([]float64, len(layers))
	for i := range gap {
		gap[i] = svgDiffGapX
	}
	for _, e := range l.edges {
		if lab := edgeLabel(e.dep); lab != "" && layer[e.from] < len(gap) {
			gap[layer[e.from]] = max(gap[layer[e.from]], textWidth(lab)+40)
		}
	}
	for li, ly := range layers {
		cw := 0.0
		for _, v := range ly {
			cw = max(cw, l.boxes[v].w)
		}
		y := (tallest - colH[li]) / 2
		for _, v := range ly {
			b := &l.boxes[v]
			b.x, b.y = x+(cw-b.w)/2, y
			y += b.h + svgDiffGapY
		}
		x += cw + gap[li]
	}
	if len(layers) > 0 {
		x -= gap[len(layers)-1]
	}
	l.width = max(x, 0)
	l.height = tallest
	// Back edges loop below their boxes: leave room for them.
	hasBack := false
	for _, e := range l.edges {
		if l.boxes[e.to].x <= l.boxes[e.from].x {
			hasBack = true
		}
	}
	if hasBack {
		l.height += 60
	}
	if len(loose) > 0 {
		y := l.height
		if len(layers) > 0 {
			y += 2 * svgDiffGapY
		}
		cols := min(svgDiffGrid, len(loose))
		cw := 0.0
		for _, v := range loose {
			cw = max(cw, l.boxes[v].w)
		}
		rowH := 0.0
		for i, v := range loose {
			if i > 0 && i%cols == 0 {
				y += rowH + svgDiffGapY
				rowH = 0
			}
			b := &l.boxes[v]
			b.x, b.y = float64(i%cols)*(cw+svgDiffGapY)+(cw-b.w)/2, y
			rowH = max(rowH, b.h)
		}
		l.width = max(l.width, float64(cols)*(cw+svgDiffGapY)-svgDiffGapY)
		l.height = y + rowH
	}
	return l
}
