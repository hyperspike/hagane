package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	"google.golang.org/genproto/googleapis/rpc/errdetails"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/rpc"
	codeboardv1 "vouchersecurity.com/codeboard/internal/rpc/gen/codeboard/v1"
	"vouchersecurity.com/codeboard/internal/rpc/gen/codeboard/v1/codeboardv1connect"
)

// API talks to a Codeboard server over Connect-RPC.
type API struct {
	// Base is the server's URL, e.g. https://codeboard.example.com. RPCs go
	// to Base followed by /rpc.
	Base  string
	Token string
	HTTP  *http.Client
	// UserAgent identifies the client in the server's attribution.
	UserAgent string

	once  sync.Once
	graph codeboardv1connect.GraphServiceClient
}

// IngestConflict is an ABORTED ingest: the graph's head moved, or it was
// built by another extractor.
type IngestConflict struct {
	CurrentHead      string
	CurrentExtractor string
	Message          string
}

func (e *IngestConflict) Error() string { return e.Message }

// APIError is any other refusal.
type APIError struct {
	Code    connect.Code
	Message string
	// RetryAfter is the server's requested delay when it rate-limited the
	// call.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("codeboard server: %s: %s", e.Code, e.Message)
}

func (a *API) graphClient() codeboardv1connect.GraphServiceClient {
	a.once.Do(func() {
		hc := a.HTTP
		if hc == nil {
			hc = &http.Client{Timeout: 5 * time.Minute}
		}
		base := strings.TrimRight(a.Base, "/") + strings.TrimSuffix(rpc.Prefix, "/")
		transport := connecthttp.NewTransport(&credentialed{hc: hc, token: a.Token, userAgent: a.UserAgent}, base,
			connecthttp.WithSendGzip())
		a.graph = codeboardv1connect.NewGraphServiceClient(connect.NewClient(transport))
	})
	return a.graph
}

// Ingest sends one ingest, gzip-compressed.
func (a *API) Ingest(ctx context.Context, in codegraph.IngestInput) (codegraph.IngestResult, error) {
	req, err := rpc.IngestRequest(in)
	if err != nil {
		return codegraph.IngestResult{}, err
	}
	res, err := a.graphClient().Ingest(ctx, req)
	if err != nil {
		return codegraph.IngestResult{}, apiError(err)
	}
	return rpc.IngestResult(res)
}

// apiError turns a failed RPC into *IngestConflict or *APIError. Transport
// failures (no connection, a cancelled context) are returned unchanged.
func apiError(err error) error {
	var ce *connect.Error
	if !errors.As(err, &ce) || !ce.IsRemote() {
		return err
	}
	out := &APIError{Code: ce.Code(), Message: ce.Message()}
	for _, d := range ce.Details() {
		msg, derr := connectproto.UnmarshalErrorDetail(d)
		if derr != nil {
			continue
		}
		switch m := msg.(type) {
		case *codeboardv1.IngestConflict:
			if ce.Code() == connect.CodeAborted {
				return &IngestConflict{CurrentHead: m.GetHeadCommit(), CurrentExtractor: m.GetExtractor(), Message: ce.Message()}
			}
		case *errdetails.RetryInfo:
			out.RetryAfter = m.GetRetryDelay().AsDuration()
		}
	}
	return out
}

// credentialed adds the bearer token and User-Agent to every request. The
// token goes only to the server URL the transport was built with.
type credentialed struct {
	hc        *http.Client
	token     string
	userAgent string
}

func (c *credentialed) Do(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	return c.hc.Do(req) //nolint:gosec // G704: the request targets the configured Codeboard server
}
