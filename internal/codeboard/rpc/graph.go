package rpc

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
	"github.com/hyperspike/hagane/internal/codeboard/sourcestore"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

type graphService struct {
	codeboardv1connect.UnimplementedGraphServiceHandler
	graphs   *codegraph.Service
	memories *memory.Service
	source   *sourcepolicy.Service
	blobs    *sourcestore.Store
	findings *findings.Service
	// portalPath is where the portal is mounted, for import source URIs.
	portalPath func() (string, bool)
	logger     *slog.Logger
}

// SourcePolicy reports a scope's effective source mode.
func (g *graphService) SourcePolicy(ctx context.Context, req *codeboardv1.SourcePolicyRequest) (*codeboardv1.SourcePolicyResponse, error) {
	if g.source == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "source storage is not configured")
	}
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	pol, err := g.source.Effective(ctx, p, req.GetScope())
	if err != nil {
		return nil, g.sourceError(err)
	}
	return &codeboardv1.SourcePolicyResponse{Mode: pol.Mode, Reason: pol.Reason}, nil
}

// MissingBlobs returns the hashes a scope does not store.
func (g *graphService) MissingBlobs(ctx context.Context, req *codeboardv1.MissingBlobsRequest) (*codeboardv1.MissingBlobsResponse, error) {
	if g.blobs == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "source storage is not configured")
	}
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	missing, err := g.blobs.Missing(ctx, p, req.GetScope(), req.GetSha256())
	if err != nil {
		return nil, g.sourceError(err)
	}
	return &codeboardv1.MissingBlobsResponse{Sha256: missing}, nil
}

// PutBlobs stores redacted source files.
func (g *graphService) PutBlobs(ctx context.Context, req *codeboardv1.PutBlobsRequest) (*codeboardv1.PutBlobsResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.put_blobs")
	defer span.End()
	if g.blobs == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "source storage is not configured")
	}
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("source.files", len(req.GetFiles())))
	hashes, stored, err := g.blobs.Put(ctx, p, req.GetScope(), req.GetFiles())
	if err != nil {
		return nil, g.sourceError(err)
	}
	return &codeboardv1.PutBlobsResponse{Sha256: hashes, Stored: int32(stored)}, nil
}

// Report renders a branch graph's report as Markdown.
func (g *graphService) Report(ctx context.Context, req *codeboardv1.ReportRequest) (*codeboardv1.ReportResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.report")
	defer span.End()
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	gr, r, err := g.graphs.GraphReport(ctx, p, codegraph.GraphRef{Scope: req.GetScope(), Repo: req.GetRepo(), Ref: req.GetRef()})
	if err != nil {
		var ve *memory.ValidationError
		switch {
		case errors.As(err, &ve):
			return nil, connect.NewError(connect.CodeInvalidArgument, ve.Msg)
		case errors.Is(err, memory.ErrNotFound):
			return nil, connect.NewError(connect.CodeNotFound, "graph not found or not visible to you")
		case errors.Is(err, memory.ErrForbidden):
			return nil, connect.NewError(connect.CodePermissionDenied, "reading the graph needs reader on the scope")
		}
		span.SetStatus(codes.Error, "report failed")
		g.logger.Error("graph report", "err", err)
		return nil, connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
	}
	return &codeboardv1.ReportResponse{Markdown: r.Markdown(gr), HeadCommit: gr.HeadCommit, Extractor: gr.Extractor,
		AnalyticsPending: gr.AnalyticsPending}, nil
}

// NodeStats returns a graph's server-computed node fields for the client
// daemon's local index.
func (g *graphService) NodeStats(ctx context.Context, req *codeboardv1.NodeStatsRequest) (*codeboardv1.NodeStatsResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.node_stats")
	defer span.End()
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	gr, st, err := g.graphs.NodeStats(ctx, p, codegraph.GraphRef{Scope: req.GetScope(), Repo: req.GetRepo(), Ref: req.GetRef()})
	if err != nil {
		var ve *memory.ValidationError
		switch {
		case errors.As(err, &ve):
			return nil, connect.NewError(connect.CodeInvalidArgument, ve.Msg)
		case errors.Is(err, memory.ErrNotFound):
			return nil, connect.NewError(connect.CodeNotFound, "graph not found or not visible to you")
		case errors.Is(err, memory.ErrForbidden):
			return nil, connect.NewError(connect.CodePermissionDenied, "reading the graph needs reader on the scope")
		}
		span.SetStatus(codes.Error, "node stats failed")
		g.logger.Error("graph node stats", "err", err)
		return nil, connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
	}
	return &codeboardv1.NodeStatsResponse{GraphId: gr.ID.String(), Repo: gr.Repo, Ref: gr.Ref, HeadCommit: gr.HeadCommit,
		Extractor: gr.Extractor, StateVersion: gr.StateVersion, AnalyticsPending: gr.AnalyticsPending,
		UpdatedAt: gr.UpdatedAt.Format(time.RFC3339Nano), Keys: st.Keys, Degrees: st.Degrees, HubScores: st.HubScores,
		Communities: st.Communities}, nil
}

// DocumentLinks reports whether a scope imports decision records, and
// which documents of a repository it has imported.
func (g *graphService) DocumentLinks(ctx context.Context, req *codeboardv1.DocumentLinksRequest) (*codeboardv1.DocumentLinksResponse, error) {
	if g.memories == nil || g.source == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "decision imports are not configured")
	}
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	links, err := g.memories.DocLinks(ctx, p, req.GetScope(), req.GetRepo(), g.source.ModeTx)
	var off *memory.ErrDocImportsOff
	if errors.As(err, &off) {
		return &codeboardv1.DocumentLinksResponse{Reason: off.Reason}, nil
	}
	if err != nil {
		return nil, g.importError(err)
	}
	out := &codeboardv1.DocumentLinksResponse{Enabled: true}
	if g.portalPath != nil {
		if path, ok := g.portalPath(); ok {
			out.PortalPath, out.PortalAtRoot = path, path == ""
		}
	}
	for _, l := range links {
		out.Links = append(out.Links, &codeboardv1.DocumentLink{Path: l.Path, MemoryId: l.MemoryID.String(), Blob: l.Blob, Commit: l.Commit})
	}
	return out, nil
}

// ImportDocuments creates or updates the memories imported from decision
// records.
func (g *graphService) ImportDocuments(ctx context.Context, req *codeboardv1.ImportDocumentsRequest) (*codeboardv1.ImportDocumentsResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.import_documents")
	defer span.End()
	if g.memories == nil || g.source == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "decision imports are not configured")
	}
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	in := memory.DocImportInput{Scope: req.GetScope(), Repo: req.GetRepo(), Ref: req.GetRef(), Commit: req.GetCommit(),
		Removed: req.GetRemoved()}
	for _, d := range req.GetDocuments() {
		in.Documents = append(in.Documents, memory.ImportDocument{Path: d.GetPath(), Blob: d.GetBlob(), RenamedFrom: d.GetRenamedFrom(),
			Title: d.GetTitle(), Content: d.GetContent(), Rationale: d.GetRationale(), SourceURI: d.GetSourceUri(),
			ChangeNote: d.GetChangeNote(), SupersededBy: d.GetSupersededBy()})
	}
	span.SetAttributes(attribute.Int("docs.documents", len(in.Documents)), attribute.Int("docs.removed", len(in.Removed)))
	res, err := g.memories.ImportDocuments(ctx, p, in, g.source.ModeTx)
	if err != nil {
		return nil, g.importError(err)
	}
	out := &codeboardv1.ImportDocumentsResponse{}
	for _, r := range res {
		id := ""
		if r.MemoryID != uuid.Nil {
			id = r.MemoryID.String()
		}
		out.Results = append(out.Results, &codeboardv1.ImportDocumentResult{Path: r.Path, Action: r.Action, MemoryId: id, Message: r.Message})
	}
	return out, nil
}

// UploadFindings stores a branch's findings, per tool.
func (g *graphService) UploadFindings(ctx context.Context, req *codeboardv1.UploadFindingsRequest) (*codeboardv1.UploadFindingsResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.upload_findings")
	defer span.End()
	if g.findings == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "findings are not configured")
	}
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	in := findings.UploadInput{Scope: req.GetScope(), Repo: req.GetRepo(), Ref: req.GetRef(), Commit: req.GetCommit()}
	n := 0
	for _, r := range req.GetRuns() {
		run := findings.Run{Tool: r.GetTool(), Version: r.GetToolVersion(), Skipped: int(max(r.GetSkipped(), 0))}
		for _, f := range r.GetFindings() {
			run.Findings = append(run.Findings, findings.Finding{RuleID: f.GetRuleId(), Level: f.GetLevel(), Category: f.GetCategory(),
				Path: f.GetPath(), StartLine: int(f.GetStartLine()), EndLine: int(f.GetEndLine()), Message: f.GetMessage(),
				Fingerprint: f.GetFingerprint(), Suppressed: f.GetSuppressed()})
		}
		n += len(run.Findings)
		in.Runs = append(in.Runs, run)
	}
	span.SetAttributes(attribute.Int("findings.runs", len(in.Runs)), attribute.Int("findings.results", n))
	res, err := g.findings.Upload(ctx, p, in)
	if err != nil {
		var ve *memory.ValidationError
		switch {
		case errors.As(err, &ve):
			return nil, connect.NewError(connect.CodeInvalidArgument, ve.Msg)
		case errors.Is(err, memory.ErrNotFound):
			return nil, connect.NewError(connect.CodeNotFound, "scope or branch graph not found or not visible to you; sync the branch first")
		case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited):
			return nil, connect.NewError(connect.CodePermissionDenied, "uploading findings needs writer on the scope")
		}
		g.logger.Error("findings upload", "err", err)
		return nil, connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
	}
	out := &codeboardv1.UploadFindingsResponse{GraphCommit: res.Graph.HeadCommit}
	for _, t := range res.Tools {
		out.Tools = append(out.Tools, &codeboardv1.FindingToolResult{Tool: t.Tool, Stored: t.Stored, Suppressed: int32(t.Suppressed),
			Replaced: t.Replaced, Skipped: int32(t.Skipped), Introduced: int32(t.Introduced), Fixed: int32(t.Fixed), Baseline: t.Baseline,
			StyleSkipped: int32(t.StyleSkipped)})
	}
	return out, nil
}

func (g *graphService) importError(err error) *connect.Error {
	var ve *memory.ValidationError
	var off *memory.ErrDocImportsOff
	switch {
	case errors.As(err, &off):
		return connect.NewError(connect.CodeFailedPrecondition, off.Error())
	case errors.As(err, &ve):
		return connect.NewError(connect.CodeInvalidArgument, ve.Msg)
	case errors.Is(err, memory.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, "scope or repository not found or not visible to you")
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited):
		return connect.NewError(connect.CodePermissionDenied, "importing documents needs writer on the scope")
	}
	g.logger.Error("document import", "err", err)
	return connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
}

func (g *graphService) sourceError(err error) *connect.Error {
	var ve *memory.ValidationError
	switch {
	case errors.Is(err, sourcestore.ErrNotFull):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	case errors.As(err, &ve):
		return connect.NewError(connect.CodeInvalidArgument, ve.Msg)
	case errors.Is(err, memory.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, "scope not found or not visible to you")
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited):
		return connect.NewError(connect.CodePermissionDenied, "uploading source needs writer on the scope")
	}
	g.logger.Error("source storage", "err", err)
	return connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
}

// StageIngest stores one part of a staged ingest.
func (g *graphService) StageIngest(ctx context.Context, req *codeboardv1.StageIngestRequest) (*codeboardv1.StageIngestResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.stage_ingest")
	defer span.End()
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	upload := uuid.Nil
	if id := req.GetUploadId(); id != "" {
		if upload, err = uuid.Parse(id); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "upload_id must be an upload id")
		}
	}
	if req.GetPart() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "part is required")
	}
	if req.GetPart().GetUploadId() != "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "set upload_id on the StageIngest request, not on its part")
	}
	in := IngestInput(req.GetPart())
	upload, n, err := g.graphs.Stage(ctx, p, upload, in)
	if err != nil {
		ce := ingestError(err)
		if ce.Code() == connect.CodeInternal {
			span.SetStatus(codes.Error, "stage failed")
			g.logger.Error("graph stage ingest", "err", err)
		}
		return nil, ce
	}
	return &codeboardv1.StageIngestResponse{UploadId: upload.String(), Parts: int32(n)}, nil
}

func (g *graphService) Ingest(ctx context.Context, req *codeboardv1.IngestRequest) (*codeboardv1.IngestResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.ingest")
	defer span.End()
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	in := IngestInput(req)
	span.SetAttributes(attribute.String("graph.repo", in.Repo), attribute.Bool("graph.full", in.Full),
		attribute.Int("graph.files", len(in.Files)))

	start := time.Now()
	var res codegraph.IngestResult
	if id := req.GetUploadId(); id != "" {
		upload, perr := uuid.Parse(id)
		if perr != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "upload_id must be an upload id")
		}
		span.SetAttributes(attribute.Bool("graph.staged", true))
		res, err = g.graphs.IngestUpload(ctx, p, upload, in)
	} else {
		res, err = g.graphs.Ingest(ctx, p, in)
	}
	if err != nil {
		ce := ingestError(err)
		if ce.Code() == connect.CodeInternal {
			span.SetStatus(codes.Error, "ingest failed")
			g.logger.Error("graph ingest", "err", err)
		}
		return nil, ce
	}
	g.logger.Info("graph ingest", "graph", res.GraphID, "commit", res.Commit, "full", in.Full,
		"files", res.FilesChanged, "removed", res.FilesRemoved, "nodes", res.NodesWritten,
		"edges", res.EdgesWritten, "duration", time.Since(start).String())
	return IngestResponse(res), nil
}

// ingestError maps the ingest service's errors to Connect codes. Only the
// messages written here reach the caller; causes stay on the server.
func ingestError(err error) *connect.Error {
	var ve *memory.ValidationError
	var ce *codegraph.ConflictError
	switch {
	case errors.As(err, &ce):
		e := connect.NewError(connect.CodeAborted, ce.Error())
		if d, derr := connectproto.NewErrorDetail(&codeboardv1.IngestConflict{
			HeadCommit: ce.CurrentHead, Extractor: ce.CurrentExtractor,
		}); derr == nil {
			e = e.WithDetail(d)
		}
		return e
	case errors.As(err, &ve):
		return connect.NewError(connect.CodeInvalidArgument, ve.Msg)
	case errors.Is(err, codegraph.ErrUploadNotFound):
		return connect.NewError(connect.CodeNotFound, codegraph.ErrUploadNotFound.Error())
	case errors.Is(err, memory.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, "scope not found or not visible to you")
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited):
		return connect.NewError(connect.CodePermissionDenied, "ingesting needs writer on the scope")
	}
	return connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
}
