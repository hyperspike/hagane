package export

import (
	"encoding/json"
	"io"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// jsonSink streams networkx node-link JSON (directed multigraph): nodes
// carry "id" plus every NodeView field, links carry source, target and key
// (the edge kind) plus the EdgeView fields.
type jsonSink struct {
	o       *out
	nodes   int
	links   int
	inLinks bool
}

type jsonMeta struct {
	Repo       string `json:"repo"`
	Ref        string `json:"ref"`
	HeadCommit string `json:"head_commit,omitempty"`
	Extractor  string `json:"extractor,omitempty"`
}

type jsonNode struct {
	ID string `json:"id"`
	codegraph.NodeView
}

type jsonLink struct {
	Source     string `json:"source"`
	Target     string `json:"target"`
	Key        string `json:"key"`
	Kind       string `json:"kind"`
	Provenance string `json:"provenance"`
	Confidence int    `json:"confidence"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
}

func newJSON(w io.Writer) *jsonSink { return &jsonSink{o: newOut(w)} }

func (s *jsonSink) Begin(g codegraph.Graph) error {
	b, err := json.Marshal(jsonMeta{Repo: g.Repo, Ref: g.Ref, HeadCommit: g.HeadCommit, Extractor: g.Extractor})
	if err != nil {
		return err
	}
	s.o.str(`{"directed":true,"multigraph":true,"graph":`)
	s.o.bytes(b)
	s.o.str(`,"nodes":[`)
	return s.o.err
}

func (s *jsonSink) Node(n codegraph.NodeView) error {
	if s.inLinks {
		return errOrder
	}
	if n.HubScore != nil && !finite(n.HubScore) {
		n.HubScore = nil // NaN and infinities are not JSON
	}
	if p := n.Position; p != nil && (!finite(&p.X) || !finite(&p.Y)) {
		n.Position = nil
	}
	b, err := json.Marshal(jsonNode{ID: n.Key, NodeView: n})
	if err != nil {
		return err
	}
	if s.nodes > 0 {
		s.o.str(",")
	}
	s.o.str("\n")
	s.o.bytes(b)
	s.nodes++
	return s.o.err
}

func (s *jsonSink) Edge(e codegraph.EdgeView) error {
	s.startLinks()
	b, err := json.Marshal(jsonLink{Source: e.Src, Target: e.Dst, Key: e.Kind, Kind: e.Kind,
		Provenance: e.Provenance, Confidence: e.Confidence, File: e.File, Line: e.Line})
	if err != nil {
		return err
	}
	if s.links > 0 {
		s.o.str(",")
	}
	s.o.str("\n")
	s.o.bytes(b)
	s.links++
	return s.o.err
}

func (s *jsonSink) End(truncated bool) error {
	s.startLinks()
	if truncated {
		s.o.str("\n],\"truncated\":true}\n")
	} else {
		s.o.str("\n],\"truncated\":false}\n")
	}
	return s.o.flush()
}

func (s *jsonSink) startLinks() {
	if !s.inLinks {
		s.inLinks = true
		s.o.str("\n],\"links\":[")
	}
}
