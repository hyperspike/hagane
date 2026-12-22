// Package export writes code graph exports for download: GraphML, a Neo4j
// Cypher script, networkx node-link JSON, an Obsidian vault, an SVG
// drawing, a JSON Canvas file map and a Markdown wiki. Each format
// is a codegraph.ExportSink; every value in a graph (keys, names,
// signatures, paths) is untrusted and is escaped or sanitised for its
// format.
package export

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Format is an export format.
type Format string

// The export formats.
const (
	GraphML  Format = "graphml"
	Cypher   Format = "cypher"
	JSON     Format = "json"
	Obsidian Format = "obsidian"
	SVG      Format = "svg"
	Canvas   Format = "canvas"
	Wiki     Format = "wiki"
)

// Formats lists every format, for help text and validation.
var Formats = []Format{GraphML, Cypher, JSON, Obsidian, SVG, Canvas, Wiki}

// ParseFormat returns the format named s, case-insensitively.
func ParseFormat(s string) (Format, error) {
	f := Format(strings.ToLower(strings.TrimSpace(s)))
	switch f {
	case GraphML, Cypher, JSON, Obsidian, SVG, Canvas, Wiki:
		return f, nil
	}
	return "", fmt.Errorf("unknown export format %q (want graphml, cypher, json, obsidian, svg, canvas or wiki)", s)
}

// ContentType is the HTTP media type of an export in f.
func (f Format) ContentType() string {
	switch f {
	case GraphML:
		return "application/graphml+xml; charset=utf-8"
	case Cypher:
		return "text/plain; charset=utf-8"
	case JSON:
		return "application/json"
	case Obsidian, Wiki:
		return "application/zip"
	case SVG:
		return "image/svg+xml"
	case Canvas:
		return "application/json"
	}
	return "application/octet-stream"
}

// Extension is the file name ending of an export in f: its extension, with
// its dot, and for the wiki a "-wiki" suffix so it differs from a vault.
func (f Format) Extension() string {
	switch f {
	case GraphML:
		return ".graphml"
	case Cypher:
		return ".cypher"
	case JSON:
		return ".json"
	case Obsidian:
		return ".zip"
	case Wiki:
		return "-wiki.zip"
	case SVG:
		return ".svg"
	case Canvas:
		return ".canvas"
	}
	return ".bin"
}

// Filename is a download name for g in f, such as codeboard-main.graphml:
// the repository and ref reduced to [A-Za-z0-9._-].
func (f Format) Filename(g codegraph.Graph) string {
	name := safeFileName(g.Repo)
	if g.Ref != "" {
		name += "-" + safeFileName(g.Ref)
	}
	return name + f.Extension()
}

// New returns a sink writing an export in f to w. An unknown format gives a
// sink whose Begin fails.
func New(f Format, w io.Writer) codegraph.ExportSink {
	switch f {
	case GraphML:
		return newGraphML(w)
	case Cypher:
		return newCypher(w)
	case JSON:
		return newJSON(w)
	case Obsidian:
		return newObsidian(w)
	case SVG:
		return newSVG(w)
	case Canvas:
		return newCanvas(w)
	case Wiki:
		return newWiki(w)
	}
	return errSink{fmt.Errorf("unknown export format %q", string(f))}
}

type errSink struct{ err error }

func (s errSink) Begin(codegraph.Graph) error   { return s.err }
func (s errSink) Node(codegraph.NodeView) error { return s.err }
func (s errSink) Edge(codegraph.EdgeView) error { return s.err }
func (s errSink) End(bool) error                { return s.err }

// errOrder is returned when a node arrives after the edges began.
var errOrder = errors.New("export: node after edges")

// out is a buffered writer that keeps its first error.
type out struct {
	w   *bufio.Writer
	err error
}

func newOut(w io.Writer) *out { return &out{w: bufio.NewWriterSize(w, 64<<10)} }

func (o *out) str(s string) {
	if o.err == nil {
		_, o.err = o.w.WriteString(s)
	}
}

func (o *out) bytes(b []byte) {
	if o.err == nil {
		_, o.err = o.w.Write(b)
	}
}

func (o *out) flush() error {
	if o.err == nil {
		o.err = o.w.Flush()
	}
	return o.err
}

// safeFileName keeps [A-Za-z0-9._-] of s, replacing anything else with -,
// without leading dots, at most 100 bytes; "graph" when nothing is left.
func safeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 100 {
			break
		}
	}
	name := strings.TrimLeft(b.String(), ".")
	if name == "" {
		return "graph"
	}
	return name
}

// finite reports whether a hub score can be written as a number.
func finite(f *float32) bool {
	return f != nil && !math.IsNaN(float64(*f)) && !math.IsInf(float64(*f), 0)
}
