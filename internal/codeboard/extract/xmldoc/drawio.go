package xmldoc

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Inflation limits for compressed pages and PNG chunks: hostile input
// cannot make the extractor allocate more than this.
const (
	maxInflate   = 32 << 20
	maxInflation = 100 // times the compressed size
)

var errTooLarge = errors.New("inflates beyond the limit")

// inflate decompresses r, stopping at the limits.
func inflate(r io.Reader, compressed int) ([]byte, error) {
	limit := min(maxInflate, maxInflation*max(compressed, 1))
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errTooLarge
	}
	return b, nil
}

// drawio reads a .drawio file.
func (d *doc) drawio(src []byte) {
	d.diagrams(src, 1)
}

// page is one diagram page.
type page struct {
	name, id string
	model    []byte
	line     int
	inline   bool // the model's lines are the file's
}

// diagrams reads an mxfile (or a bare mxGraphModel): its pages, their
// shapes and connections. lineBase is 1 when the XML is the file itself
// (so cell lines are file lines), 0 when it is embedded.
func (d *doc) diagrams(src []byte, lineBase int) {
	var pages []page
	dec := newDecoder(src)
	for {
		line, _ := dec.InputPos()
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "diagram":
			p := page{name: attr(se, "name"), id: attr(se, "id"), line: line * lineBase}
			// Either an inline mxGraphModel or compressed text.
			var inner struct {
				Inner []byte `xml:",innerxml"`
			}
			if err := dec.DecodeElement(&inner, &se); err != nil {
				continue
			}
			body := bytes.TrimSpace(inner.Inner)
			if bytes.HasPrefix(body, []byte("<")) {
				p.model, p.inline = body, lineBase > 0
			} else if m, err := decompress(string(body)); err == nil {
				p.model = m
			} else {
				d.warnings = append(d.warnings, d.rel+": page "+p.name+": "+err.Error())
				continue
			}
			pages = append(pages, p)
		case "mxGraphModel":
			// A bare model: one unnamed page.
			var inner struct {
				Inner []byte `xml:",innerxml"`
			}
			if err := dec.DecodeElement(&inner, &se); err == nil {
				pages = append(pages, page{name: "Page-1", model: append(append([]byte("<mxGraphModel>"), inner.Inner...), "</mxGraphModel>"...), line: line * lineBase, inline: lineBase > 0})
			}
		}
	}
	d.lang("drawio")
	names := map[string]int{}
	for _, p := range pages {
		names[p.name]++
	}
	pageKeys := map[string]string{} // page id -> key
	for i, p := range pages {
		name := p.name
		if name == "" || names[name] > 1 {
			name = p.id
		}
		if name == "" {
			name = "page" + strconv.Itoa(i)
		}
		key := d.rel + "::" + name
		if d.node(nodeOf(key, "diagram", clip(name, 200), p.line), d.rel) {
			pageKeys[p.id] = key
			pages[i].name = name
		}
	}
	for _, p := range pages {
		d.page(p, d.rel+"::"+p.name, pageKeys)
	}
}

// decompress decodes a compressed page: base64, raw DEFLATE, then URI
// encoding.
func decompress(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		return nil, err
	}
	b, err := inflate(flate.NewReader(bytes.NewReader(raw)), len(raw))
	if err != nil {
		return nil, err
	}
	u, err := url.PathUnescape(string(b))
	if err != nil {
		return nil, err
	}
	return []byte(u), nil
}

// cell is an mxCell, with the attributes of an <object> or <UserObject>
// wrapping it.
type cell struct {
	id, label, parent, source, target, link, tooltip string
	vertex, edge                                     bool
	line                                             int
}

func cells(model []byte, line0 int, inline bool) []cell {
	var out []cell
	dec := newDecoder(model)
	var wrap *cell
	for {
		line, _ := dec.InputPos()
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			ln := line0
			if inline {
				ln = line0 + line - 1
			}
			switch t.Name.Local {
			case "object", "UserObject":
				wrap = &cell{id: attr(t, "id"), label: attr(t, "label"), link: attr(t, "link"), tooltip: attr(t, "tooltip"), line: ln}
			case "mxCell":
				c := cell{id: attr(t, "id"), label: attr(t, "value"), parent: attr(t, "parent"), source: attr(t, "source"),
					target: attr(t, "target"), vertex: attr(t, "vertex") == "1", edge: attr(t, "edge") == "1", line: ln,
					link: attr(t, "link"), tooltip: attr(t, "tooltip")}
				if wrap != nil {
					c.id, c.label, c.line = wrap.id, wrap.label, wrap.line
					if wrap.link != "" {
						c.link = wrap.link
					}
					if wrap.tooltip != "" {
						c.tooltip = wrap.tooltip
					}
				}
				out = append(out, c)
			}
		case xml.EndElement:
			if t.Name.Local == "object" || t.Name.Local == "UserObject" {
				wrap = nil
			}
		}
	}
	return out
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

// label is a shape's text: HTML dropped, entities decoded, whitespace
// collapsed.
func label(s string) string {
	s = strings.NewReplacer("<br>", " ", "<br/>", " ", "<br />", " ", "<div>", " ", "</div>", " ").Replace(s)
	s = html.UnescapeString(tagRe.ReplaceAllString(s, " "))
	return strings.Join(strings.Fields(s), " ")
}

var spanRe = regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`)

// page records a page's labelled shapes, their containment and their
// connections.
func (d *doc) page(p page, pageKey string, pageKeys map[string]string) {
	cs := cells(p.model, max(p.line, 1), p.inline)
	byID := map[string]*cell{}
	shapes := map[string]string{} // cell id -> shape key
	for i := range cs {
		c := &cs[i]
		byID[c.id] = c
		if c.vertex && !c.edge {
			if l := label(c.label); l != "" && c.id != "" {
				shapes[c.id] = pageKey + "/" + c.id
			}
		}
	}
	for _, c := range cs {
		key, ok := shapes[c.id]
		if !ok {
			continue
		}
		l := label(c.label)
		n := nodeOf(key, "shape", clip(l, 200), c.line)
		if len(l) > 200 {
			n.Summary = clip(l, 2000)
		}
		if t := label(c.tooltip); t != "" {
			n.Summary = clip(t, 2000)
		}
		// Contained by the nearest labelled ancestor, else the page.
		parent := pageKey
		for x, seen := byID[c.parent], 0; x != nil && seen < 64; x, seen = byID[x.parent], seen+1 {
			if k, ok := shapes[x.id]; ok {
				parent = k
				break
			}
		}
		d.node(n, parent)
		d.link(key, c.link, c.line, pageKeys)
		if spanRe.MatchString(l) && strings.ContainsAny(l, "/.") {
			// A label that names a path or a symbol.
			d.refs = append(d.refs, extract.Ref{Src: key, Kind: "references", Line: c.line, Span: l})
		} else {
			d.refs = append(d.refs, extract.LabelRefs(key, l, c.line)...)
		}
	}
	for _, c := range cs {
		if !c.edge {
			continue
		}
		src, ok1 := shapes[c.source]
		dst, ok2 := shapes[c.target]
		if ok1 && ok2 {
			d.edge(src, dst, "connects", c.line)
		}
	}
}

// link references a shape's link: a relative path, or another page
// (data:page/id,PAGEID).
func (d *doc) link(src, l string, line int, pageKeys map[string]string) {
	switch {
	case l == "":
	case strings.HasPrefix(l, "data:page/id,"):
		if k, ok := pageKeys[strings.TrimPrefix(l, "data:page/id,")]; ok {
			d.edge(src, k, "references", line)
		}
	default:
		d.ref(src, "references", l, line)
	}
}

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// png reads an editable .drawio.png: its size from IHDR and the diagram
// from the text chunk with keyword mxfile.
func (d *doc) png(src []byte) {
	d.lang("drawio")
	if !bytes.HasPrefix(src, pngSig) {
		return
	}
	b := src[len(pngSig):]
	for len(b) >= 12 {
		n := int(binary.BigEndian.Uint32(b[:4]))
		typ := string(b[4:8])
		if n < 0 || n > len(b)-12 {
			return
		}
		data := b[8 : 8+n]
		b = b[12+n:]
		switch typ {
		case "IHDR":
			if len(data) >= 8 {
				d.nodes[0].Attrs = setAttr(d.nodes[0].Attrs, "format", "png")
				d.nodes[0].Attrs["width"] = int(binary.BigEndian.Uint32(data[0:4]))
				d.nodes[0].Attrs["height"] = int(binary.BigEndian.Uint32(data[4:8]))
			}
		case "tEXt", "zTXt", "iTXt":
			kw, rest, ok := bytes.Cut(data, []byte{0})
			if !ok || string(kw) != "mxfile" {
				continue
			}
			text, err := chunkText(typ, rest)
			if err != nil {
				d.warnings = append(d.warnings, d.rel+": "+err.Error())
				return
			}
			if strings.HasPrefix(text, "%3C") || strings.HasPrefix(text, "%3c") {
				if u, err := url.PathUnescape(text); err == nil {
					text = u
				}
			}
			d.diagrams([]byte(text), 0)
			return
		case "IEND":
			return
		}
	}
}

// chunkText is a PNG text chunk's text (after the keyword).
func chunkText(typ string, rest []byte) (string, error) {
	switch typ {
	case "tEXt":
		return string(rest), nil
	case "zTXt":
		if len(rest) < 1 {
			return "", errors.New("short zTXt chunk")
		}
		return zlibText(rest[1:])
	default: // iTXt: compression flag, method, language\0, translated keyword\0, text
		if len(rest) < 2 {
			return "", errors.New("short iTXt chunk")
		}
		compressed := rest[0] == 1
		r := rest[2:]
		for range 2 {
			_, after, ok := bytes.Cut(r, []byte{0})
			if !ok {
				return "", errors.New("malformed iTXt chunk")
			}
			r = after
		}
		if compressed {
			return zlibText(r)
		}
		return string(r), nil
	}
}

func zlibText(b []byte) (string, error) {
	zr, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	out, err := inflate(zr, len(b))
	return string(out), err
}
