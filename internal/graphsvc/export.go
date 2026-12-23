package graphsvc

import (
	"context"
	"io"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/export"
	"github.com/hyperspike/hagane/internal/server"
)

// Export streams the branch's graph in p.Format, as Codeboard's portal
// download did.
func (s *Service) Export(ctx context.Context, r server.GraphRepo, p api.ExportGraphParams, start func(filename string) io.Writer) (bool, error) {
	f, err := export.ParseFormat(string(p.Format))
	if err != nil {
		return false, &server.GraphInvalid{Msg: err.Error()}
	}
	c, err := read(r, p.Ref, "")
	if err != nil {
		return false, err
	}
	w := &laterWriter{}
	inner := export.New(f, w)
	sink := &startSink{ExportSink: inner, w: w, format: f, start: start}
	var out codegraph.ExportSink = sink
	if cs, ok := inner.(codegraph.CommunitySink); ok {
		out = communityStartSink{startSink: sink, cs: cs}
	}
	if _, err := s.graph.Export(ctx, c.Caller, c.ref, codegraph.ExportOptions{Synthetic: p.Synthetic}, out); err != nil {
		return false, mapErr(err)
	}
	return sink.truncated, nil
}

// laterWriter writes to what start returns, once the export begins.
type laterWriter struct{ w io.Writer }

func (l *laterWriter) Write(b []byte) (int, error) { return l.w.Write(b) }

// startSink calls start when the export begins: the graph is found, so
// the response can start.
type startSink struct {
	codegraph.ExportSink
	w         *laterWriter
	format    export.Format
	start     func(string) io.Writer
	truncated bool
}

func (k *startSink) Begin(g codegraph.Graph) error {
	k.w.w = k.start(k.format.Filename(g))
	return k.ExportSink.Begin(g)
}

func (k *startSink) End(truncated bool) error {
	k.truncated = truncated
	return k.ExportSink.End(truncated)
}

// communityStartSink is a startSink whose format wants the communities'
// summaries; Export reads them only for such a sink.
type communityStartSink struct {
	*startSink
	cs codegraph.CommunitySink
}

func (k communityStartSink) Communities(cs []codegraph.Community) error { return k.cs.Communities(cs) }
