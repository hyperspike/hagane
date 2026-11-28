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

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/memory"
	codeboardv1 "vouchersecurity.com/codeboard/internal/rpc/gen/codeboard/v1"
	"vouchersecurity.com/codeboard/internal/rpc/gen/codeboard/v1/codeboardv1connect"
	"vouchersecurity.com/codeboard/internal/sourcepolicy"
	"vouchersecurity.com/codeboard/internal/sourcestore"
	"vouchersecurity.com/codeboard/internal/telemetry"
)

type graphService struct {
	codeboardv1connect.UnimplementedGraphServiceHandler
	graphs *codegraph.Service
	source *sourcepolicy.Service
	blobs  *sourcestore.Store
	logger *slog.Logger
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
