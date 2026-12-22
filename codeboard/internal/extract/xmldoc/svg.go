package xmldoc

import (
	"encoding/xml"
	"regexp"
	"strconv"
	"strings"
)

var numRe = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*(px)?\s*$`)

// size reads an SVG length in user units or px; relative units are not
// sizes.
func size(s string) (int, bool) {
	m := numRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return int(f + 0.5), true
}

// svg reads an SVG's size (width and height, else its viewBox), its
// <title> as summary, and the files its <a>, <image> and <use> elements
// link. An SVG whose root carries a draw.io diagram (an editable
// .drawio.svg) is read as that diagram too.
func (d *doc) svg(src []byte) {
	dec := newDecoder(src)
	depth := 0
	inTitle, titled := false, false
	var title strings.Builder
	for {
		line, _ := dec.InputPos()
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 1 {
				d.svgRoot(t)
			}
			switch t.Name.Local {
			case "title":
				if depth == 2 && !titled {
					inTitle = true
				}
			case "a", "image", "use", "feImage":
				d.ref(d.rel, "references", attr(t, "href"), line)
			}
		case xml.CharData:
			if inTitle {
				title.Write(t)
			}
		case xml.EndElement:
			if inTitle && t.Name.Local == "title" {
				inTitle, titled = false, true
			}
			depth--
		}
	}
	if s := strings.Join(strings.Fields(title.String()), " "); s != "" && d.nodes[0].Summary == "" {
		d.nodes[0].Summary = clip(s, 2000)
	}
}

func (d *doc) svgRoot(t xml.StartElement) {
	attrs := map[string]any{"format": "svg"}
	w, wok := size(attr(t, "width"))
	h, hok := size(attr(t, "height"))
	if !wok || !hok {
		if f := strings.Fields(strings.ReplaceAll(attr(t, "viewBox"), ",", " ")); len(f) == 4 {
			if vw, err := strconv.ParseFloat(f[2], 64); err == nil {
				w, wok = int(vw+0.5), true
			}
			if vh, err := strconv.ParseFloat(f[3], 64); err == nil {
				h, hok = int(vh+0.5), true
			}
		}
	}
	if wok && hok {
		attrs["width"], attrs["height"] = w, h
	}
	d.nodes[0].Attrs = attrs
	if c := attr(t, "content"); strings.Contains(c, "<mxfile") || strings.Contains(c, "<mxGraphModel") {
		d.lang("drawio")
		d.diagrams([]byte(c), 0)
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
