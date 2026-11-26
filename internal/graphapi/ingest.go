// Package graphapi serves the code graph ingest endpoint that Codeboard
// clients post commit extractions to:
//
//	POST /api/v1/graph/ingest
//	Authorization: Bearer <personal access token or OAuth access token>
//	Content-Type: application/json
//	Content-Encoding: gzip (optional)
//
// The body is a codegraph.IngestInput; the response is a
// codegraph.IngestResult, or {"error": {"code", "message", ...}}.
package graphapi

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"vouchersecurity.com/codeboard/internal/auth"
	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/ratelimit"
	"vouchersecurity.com/codeboard/internal/telemetry"
)

// Path is where the ingest endpoint is mounted.
const Path = "/api/v1/graph/ingest"

// DefaultMaxBodyBytes bounds the decoded request body. A full extraction at
// codegraph's limits is far larger; clients split such repositories.
const DefaultMaxBodyBytes = 64 << 20

// Options configures the endpoint.
type Options struct {
	Logger *slog.Logger
	// MaxBodyBytes caps the decoded body (default DefaultMaxBodyBytes). The
	// compressed body is held to the same cap.
	MaxBodyBytes int64
	// Limiter rate-limits ingests per principal; nil means no limit.
	Limiter *ratelimit.Limiter
	// OnAuthFailure is called for every rejected credential (audit).
	OnAuthFailure func(r *http.Request, kind, reason string)
	// ServerVersion is recorded in client attribution.
	ServerVersion string
}

// Handler returns the ingest endpoint. There is no unauthenticated mode.
func Handler(graphs *codegraph.Service, authn auth.Authenticator, opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = DefaultMaxBodyBytes
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, span := telemetry.Tracer.Start(r.Context(), "graph.ingest")
		defer span.End()
		r = r.WithContext(ctx)

		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(token) == "" {
			w.Header().Set("WWW-Authenticate", `Bearer`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "missing bearer credential")
			return
		}
		p, _, err := authn.Authenticate(ctx, strings.TrimSpace(token))
		switch {
		case errors.Is(err, auth.ErrInsufficientScope):
			opts.authFailure(r, token, "insufficient_scope")
			writeError(w, http.StatusForbidden, "insufficient_scope", "the credential lacks the required scope")
			return
		case errors.Is(err, auth.ErrInvalidCredential):
			opts.authFailure(r, token, "invalid_credential")
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "missing or invalid credentials")
			return
		case err != nil:
			opts.Logger.Error("authentication failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		if opts.Limiter != nil {
			if ok, wait := opts.Limiter.Allow(p.ID.String()); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
				writeError(w, http.StatusTooManyRequests, "rate_limited", "too many ingests; retry later")
				return
			}
		}
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send application/json")
			return
		}

		in, status, err := decode(w, r, opts.MaxBodyBytes)
		if err != nil {
			code := "invalid_argument"
			if status == http.StatusRequestEntityTooLarge {
				code = "too_large"
			} else if status == http.StatusUnsupportedMediaType {
				code = "unsupported_media_type"
			}
			writeError(w, status, code, err.Error())
			return
		}

		a := p.Attribution
		a.Channel = "api"
		a.AuthMethod = p.AuthMethod
		a.Tool = "graph_ingest"
		a.ServerVersion = opts.ServerVersion
		a.RequestID = memory.RequestID(ctx)
		a.TraceID = telemetry.TraceID(ctx)
		if ua := strings.TrimSpace(r.Header.Get("User-Agent")); ua != "" && a.ClientName == "" {
			a.ClientName, a.ClientSource = ua, memory.ClientSourceUserAgent
		}
		ctx = memory.WithAttribution(ctx, a)

		start := time.Now()
		res, err := graphs.Ingest(ctx, p, in)
		span.SetAttributes(attribute.String("graph.repo", in.Repo), attribute.Bool("graph.full", in.Full),
			attribute.Int("graph.files", len(in.Files)))
		if err != nil {
			status, body := classify(err)
			if status >= 500 {
				span.SetStatus(codes.Error, "ingest failed")
				opts.Logger.Error("graph ingest", "err", err)
			}
			writeJSON(w, status, map[string]any{"error": body})
			return
		}
		opts.Logger.Info("graph ingest", "graph", res.GraphID, "commit", res.Commit, "full", in.Full,
			"files", res.FilesChanged, "removed", res.FilesRemoved, "nodes", res.NodesWritten,
			"edges", res.EdgesWritten, "duration", time.Since(start).String())
		writeJSON(w, http.StatusOK, res)
	})
}

func (o Options) authFailure(r *http.Request, token, reason string) {
	if o.OnAuthFailure == nil {
		return
	}
	kind := "jwt"
	if strings.HasPrefix(strings.TrimSpace(token), auth.TokenPrefix) {
		kind = "pat"
	}
	o.OnAuthFailure(r, kind, reason)
}

// decode reads the (optionally gzip-compressed) JSON body, holding both the
// wire bytes and the decoded bytes to max.
func decode(w http.ResponseWriter, r *http.Request, max int64) (codegraph.IngestInput, int, error) {
	var in codegraph.IngestInput
	if r.ContentLength > max {
		return in, http.StatusRequestEntityTooLarge, errors.New("request body too large")
	}
	var body io.Reader = http.MaxBytesReader(w, r.Body, max)
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(body)
		if err != nil {
			return in, tooLargeOr(err, http.StatusBadRequest), errors.New("body is not valid gzip")
		}
		defer func() { _ = zr.Close() }()
		// One byte over the limit tells an oversized body from one that
		// ends exactly at it.
		body = &limitedReader{r: zr, n: max + 1}
	default:
		return in, http.StatusUnsupportedMediaType, errors.New("Content-Encoding must be gzip or identity")
	}
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var lr *limitError
		var mbe *http.MaxBytesError
		if errors.As(err, &lr) || errors.As(err, &mbe) {
			return in, http.StatusRequestEntityTooLarge, errors.New("request body too large")
		}
		return in, http.StatusBadRequest, errors.New("body is not a valid ingest document: " + err.Error())
	}
	if dec.More() {
		return in, http.StatusBadRequest, errors.New("body must hold exactly one JSON document")
	}
	return in, 0, nil
}

func tooLargeOr(err error, status int) int {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return http.StatusRequestEntityTooLarge
	}
	return status
}

type limitError struct{}

func (*limitError) Error() string { return "decoded body exceeds the limit" }

// limitedReader is io.LimitReader that reports exceeding the limit as an
// error instead of a silent EOF, so truncated JSON is never mistaken for a
// syntax error.
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, &limitError{}
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n <= 0 && err == nil {
		return n, &limitError{}
	}
	return n, err
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// For code "conflict": the graph's current head, so the client can
	// re-extract against it, and the graph's extractor when that was the
	// reason.
	CurrentHead      string `json:"current_head,omitempty"`
	CurrentExtractor string `json:"current_extractor,omitempty"`
}

func classify(err error) (int, apiError) {
	var ve *memory.ValidationError
	var ce *codegraph.ConflictError
	switch {
	case errors.As(err, &ce):
		return http.StatusConflict, apiError{Code: "conflict", Message: ce.Error(), CurrentHead: ce.CurrentHead,
			CurrentExtractor: ce.CurrentExtractor}
	case errors.As(err, &ve):
		return http.StatusBadRequest, apiError{Code: "invalid_argument", Message: ve.Msg}
	case errors.Is(err, memory.ErrNotFound):
		return http.StatusNotFound, apiError{Code: "not_found", Message: "scope not found or not visible to you"}
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited):
		return http.StatusForbidden, apiError{Code: "permission_denied", Message: "ingesting needs writer on the scope"}
	}
	return http.StatusInternalServerError, apiError{Code: "internal", Message: "internal error"}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": apiError{Code: code, Message: msg}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
