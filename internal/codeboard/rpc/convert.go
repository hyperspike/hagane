// Package rpc converts between the code graph's Go types and the protobuf
// messages Codeboard's client speaks (proto/codeboard). Codeboard's server
// side of the protocol is gone; Hagane serves the graph from G4
// (docs/design/s5-graph.md).
package rpc

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

// IngestRequest converts an ingest to its wire form, for Codeboard's scope
// (the client's until G4). It fails only when a node's attributes hold a
// value protobuf's Struct cannot represent.
func IngestRequest(scope string, in codegraph.IngestInput) (*codeboardv1.IngestRequest, error) {
	req := &codeboardv1.IngestRequest{
		Scope: scope, Repo: in.Repo, Ref: in.Ref, Commit: in.Commit, BaseCommit: in.BaseCommit,
		Full: in.Full, Extractor: in.Extractor, Removed: in.Removed,
		Files: make([]*codeboardv1.File, 0, len(in.Files)),
	}
	for _, f := range in.Files {
		pf := &codeboardv1.File{Path: f.Path, Language: f.Language,
			Nodes: make([]*codeboardv1.Node, 0, len(f.Nodes)), Edges: make([]*codeboardv1.Edge, 0, len(f.Edges))}
		for _, n := range f.Nodes {
			pn := &codeboardv1.Node{Key: n.Key, Kind: n.Kind, Name: n.Name, QualifiedName: n.QualifiedName,
				StartLine: int32Of(n.StartLine), EndLine: int32Of(n.EndLine), Signature: n.Signature, Summary: n.Summary}
			if len(n.Attrs) > 0 {
				s, err := attrsStruct(n.Attrs)
				if err != nil {
					return nil, fmt.Errorf("node %s attributes: %w", n.Key, err)
				}
				pn.Attrs = s
			}
			pf.Nodes = append(pf.Nodes, pn)
		}
		for _, e := range f.Edges {
			pf.Edges = append(pf.Edges, &codeboardv1.Edge{Src: e.Src, Dst: e.Dst, Kind: e.Kind, Provenance: e.Provenance,
				Confidence: int32Of(e.Confidence), Line: int32Of(e.Line)})
		}
		for _, x := range f.ExternalRefs {
			pf.ExternalRefs = append(pf.ExternalRefs, &codeboardv1.ExternalRef{Src: x.Src, Kind: x.Kind,
				Ecosystem: x.Ecosystem, Package: x.Package, Version: x.Version, Target: x.Target, Line: int32Of(x.Line),
				Bound: x.Bound})
		}
		req.Files = append(req.Files, pf)
	}
	return req, nil
}

// IngestInput converts a received ingest to the service's input, less its
// scope, which names no Hagane repo. Validation is the service's job.
func IngestInput(req *codeboardv1.IngestRequest) codegraph.IngestInput {
	in := codegraph.IngestInput{
		Repo: req.GetRepo(), Ref: req.GetRef(), Commit: req.GetCommit(),
		BaseCommit: req.GetBaseCommit(), Full: req.GetFull(), Extractor: req.GetExtractor(), Removed: req.GetRemoved(),
	}
	if len(req.GetFiles()) > 0 {
		in.Files = make([]codegraph.File, 0, len(req.GetFiles()))
	}
	for _, pf := range req.GetFiles() {
		f := codegraph.File{Path: pf.GetPath(), Language: pf.GetLanguage()}
		for _, pn := range pf.GetNodes() {
			n := codegraph.Node{Key: pn.GetKey(), Kind: pn.GetKind(), Name: pn.GetName(),
				QualifiedName: pn.GetQualifiedName(), StartLine: int(pn.GetStartLine()), EndLine: int(pn.GetEndLine()),
				Signature: pn.GetSignature(), Summary: pn.GetSummary()}
			if a := pn.GetAttrs(); a != nil && len(a.GetFields()) > 0 {
				n.Attrs = a.AsMap()
			}
			f.Nodes = append(f.Nodes, n)
		}
		for _, pe := range pf.GetEdges() {
			f.Edges = append(f.Edges, codegraph.Edge{Src: pe.GetSrc(), Dst: pe.GetDst(), Kind: pe.GetKind(),
				Provenance: pe.GetProvenance(), Confidence: int(pe.GetConfidence()), Line: int(pe.GetLine())})
		}
		for _, px := range pf.GetExternalRefs() {
			f.ExternalRefs = append(f.ExternalRefs, codegraph.ExternalRef{Src: px.GetSrc(), Kind: px.GetKind(),
				Ecosystem: px.GetEcosystem(), Package: px.GetPackage(), Version: px.GetVersion(), Target: px.GetTarget(),
				Bound: px.GetBound(), Line: int(px.GetLine())})
		}
		in.Files = append(in.Files, f)
	}
	return in
}

// IngestResponse converts an ingest result to its wire form.
func IngestResponse(r codegraph.IngestResult) *codeboardv1.IngestResponse {
	return &codeboardv1.IngestResponse{
		GraphId: r.GraphID.String(), Repo: r.Repo, Ref: r.Ref, Commit: r.Commit, StateVersion: r.StateVersion,
		FilesChanged: int64(r.FilesChanged), FilesRemoved: int64(r.FilesRemoved), NodesWritten: int64(r.NodesWritten),
		NodesDeleted: r.NodesDeleted, EdgesWritten: r.EdgesWritten, EdgesUnresolved: int64(r.EdgesUnresolved),
		ExternalRefsWritten: r.ExternalRefsWritten,
		FieldsRedacted:      int64(r.FieldsRedacted),
	}
}

// IngestResult converts a received ingest response back to the service's
// result type.
func IngestResult(r *codeboardv1.IngestResponse) (codegraph.IngestResult, error) {
	id, err := uuid.Parse(r.GetGraphId())
	if err != nil {
		return codegraph.IngestResult{}, fmt.Errorf("graph id %q: %w", r.GetGraphId(), err)
	}
	return codegraph.IngestResult{
		GraphID: id, Repo: r.GetRepo(), Ref: r.GetRef(), Commit: r.GetCommit(), StateVersion: r.GetStateVersion(),
		FilesChanged: int(r.GetFilesChanged()), FilesRemoved: int(r.GetFilesRemoved()),
		NodesWritten: int(r.GetNodesWritten()), NodesDeleted: r.GetNodesDeleted(), EdgesWritten: r.GetEdgesWritten(),
		EdgesUnresolved: int(r.GetEdgesUnresolved()), FieldsRedacted: int(r.GetFieldsRedacted()),
		ExternalRefsWritten: r.GetExternalRefsWritten(),
	}, nil
}

// int32Of clamps a line number or confidence to int32. Real values are far
// inside the range; the service rejects out-of-range ones either way.
func int32Of(v int) int32 {
	switch {
	case v > math.MaxInt32:
		return math.MaxInt32
	case v < math.MinInt32:
		return math.MinInt32
	}
	return int32(v)
}

// attrsStruct converts node attributes to a protobuf Struct. Extractors
// use ordinary Go values ([]string, typed maps), which structpb does not
// take, so those go through JSON, the form the server stores anyway.
func attrsStruct(attrs map[string]any) (*structpb.Struct, error) {
	if s, err := structpb.NewStruct(attrs); err == nil {
		return s, nil
	}
	b, err := json.Marshal(attrs)
	if err != nil {
		return nil, err
	}
	var plain map[string]any
	if err := json.Unmarshal(b, &plain); err != nil {
		return nil, err
	}
	return structpb.NewStruct(plain)
}

// Prefix is where Codeboard's server mounted the RPC handlers; a client's
// base URL is the server URL followed by Prefix without its trailing
// slash. The client keeps speaking this protocol until G4
// (docs/design/s5-graph.md).
const Prefix = "/rpc/"
