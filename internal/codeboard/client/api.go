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
	"google.golang.org/protobuf/proto"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/rpc"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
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
	// Identity, when set, is the agent and session every call acts as.
	Identity *Identity
	// PartBytes overrides DefaultPartBytes (tests).
	PartBytes int

	once    sync.Once
	graph   codeboardv1connect.GraphServiceClient
	agent   codeboardv1connect.AgentServiceClient
	signals codeboardv1connect.SignalServiceClient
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

func (a *API) clients() {
	a.once.Do(func() {
		hc := a.HTTP
		if hc == nil {
			hc = &http.Client{Timeout: 5 * time.Minute}
		}
		base := strings.TrimRight(a.Base, "/") + strings.TrimSuffix(rpc.Prefix, "/")
		cred := &credentialed{hc: hc, token: a.Token, userAgent: a.UserAgent, identity: a.Identity}
		transport := connecthttp.NewTransport(cred, base, connecthttp.WithSendGzip())
		c := connect.NewClient(transport)
		a.graph = codeboardv1connect.NewGraphServiceClient(c)
		a.agent = codeboardv1connect.NewAgentServiceClient(c)
		// The signal stream lives for hours: no overall request timeout.
		streamHC := *hc
		streamHC.Timeout = 0
		streamCred := &credentialed{hc: &streamHC, token: a.Token, userAgent: a.UserAgent, identity: a.Identity}
		a.signals = codeboardv1connect.NewSignalServiceClient(connect.NewClient(
			connecthttp.NewTransport(streamCred, base, connecthttp.WithSendGzip())))
	})
}

// Subscribe streams the current session's deliveries after cursor to fn
// until the stream ends; it returns why (an *AgentRefused when the server
// refused the session).
func (a *API) Subscribe(ctx context.Context, after int64, fn func(*codeboardv1.Signal) error) error {
	a.clients()
	st, err := a.signals.Subscribe(ctx, &codeboardv1.SubscribeRequest{After: after})
	if err != nil {
		return apiError(err)
	}
	defer func() { _ = st.Close() }()
	for {
		res, err := st.Receive()
		if err != nil {
			return apiError(err)
		}
		if s := res.GetSignal(); s != nil {
			if err := fn(s); err != nil {
				return err
			}
		}
	}
}

// AckSignals acknowledges the current agent's deliveries.
func (a *API) AckSignals(ctx context.Context, ids []string) ([]string, error) {
	a.clients()
	res, err := a.signals.Ack(ctx, &codeboardv1.AckRequest{Ids: ids})
	if err != nil {
		return nil, apiError(err)
	}
	return res.GetAcknowledged(), nil
}

func (a *API) graphClient() codeboardv1connect.GraphServiceClient {
	a.clients()
	return a.graph
}

func (a *API) agentClient() codeboardv1connect.AgentServiceClient {
	a.clients()
	return a.agent
}

// Register creates an agent, or re-attaches to the one whose credential is
// token, and starts a session. A refused credential is *AgentRefused.
func (a *API) Register(ctx context.Context, token string, req *codeboardv1.RegisterRequest) (*codeboardv1.RegisterResponse, error) {
	res, err := a.agentClient().Register(context.WithValue(ctx, registerKey{}, token), req)
	if err != nil {
		return nil, apiError(err)
	}
	return res, nil
}

// Heartbeat keeps the current session live.
func (a *API) Heartbeat(ctx context.Context) error {
	_, err := a.agentClient().Heartbeat(ctx, &codeboardv1.HeartbeatRequest{})
	return apiError(err)
}

// EndSession ends the current session.
func (a *API) EndSession(ctx context.Context) error {
	_, err := a.agentClient().EndSession(ctx, &codeboardv1.EndSessionRequest{})
	return apiError(err)
}

// ListAgents lists the caller's own agents.
func (a *API) ListAgents(ctx context.Context, includeRetired bool) ([]*codeboardv1.Agent, error) {
	res, err := a.agentClient().ListAgents(ctx, &codeboardv1.ListAgentsRequest{IncludeRetired: includeRetired})
	if err != nil {
		return nil, apiError(err)
	}
	return res.GetAgents(), nil
}

// RetireAgent retires one of the caller's own agents.
func (a *API) RetireAgent(ctx context.Context, id string) error {
	_, err := a.agentClient().RetireAgent(ctx, &codeboardv1.RetireAgentRequest{AgentId: id})
	return apiError(err)
}

// RotateCredential replaces the current agent's credential.
func (a *API) RotateCredential(ctx context.Context) (string, error) {
	res, err := a.agentClient().RotateCredential(ctx, &codeboardv1.RotateCredentialRequest{})
	if err != nil {
		return "", apiError(err)
	}
	return res.GetAgentToken(), nil
}

// stage sends all but the last part of req and returns the last part,
// naming the upload. Removed paths travel with the first part; a file
// larger than max is a part of its own.
func (a *API) stage(ctx context.Context, req *codeboardv1.IngestRequest, max int) (*codeboardv1.IngestRequest, error) {
	header := func() *codeboardv1.IngestRequest {
		return &codeboardv1.IngestRequest{Scope: req.GetScope(), Repo: req.GetRepo(), Ref: req.GetRef(), Commit: req.GetCommit(),
			BaseCommit: req.GetBaseCommit(), Full: req.GetFull(), Extractor: req.GetExtractor()}
	}
	var chunks []*codeboardv1.IngestRequest
	cur, size := header(), 0
	cur.Removed = req.GetRemoved()
	for _, f := range req.GetFiles() {
		fs := proto.Size(f)
		if size > 0 && size+fs > max {
			chunks = append(chunks, cur)
			cur, size = header(), 0
		}
		cur.Files = append(cur.Files, f)
		size += fs
	}
	chunks = append(chunks, cur)
	upload := ""
	for _, part := range chunks[:len(chunks)-1] {
		res, err := a.graphClient().StageIngest(ctx, &codeboardv1.StageIngestRequest{UploadId: upload, Part: part})
		if err != nil {
			return nil, apiError(err)
		}
		upload = res.GetUploadId()
	}
	last := chunks[len(chunks)-1]
	last.UploadId = upload
	return last, nil
}

// registerKey carries, for a Register call, the agent credential to send
// in place of the Identity's (and no session).
type registerKey struct{}

// DefaultPartBytes is the encoded size above which an ingest is sent in
// parts: well under the server's 64 MiB message limit.
const DefaultPartBytes = 32 << 20

// Ingest sends one ingest, gzip-compressed. One larger than PartBytes is
// staged in parts (GraphService.StageIngest) and applied by a final Ingest,
// still as one transaction on the server.
func (a *API) Ingest(ctx context.Context, in codegraph.IngestInput) (codegraph.IngestResult, error) {
	req, err := rpc.IngestRequest(in)
	if err != nil {
		return codegraph.IngestResult{}, err
	}
	max := a.PartBytes
	if max <= 0 {
		max = DefaultPartBytes
	}
	if proto.Size(req) > max {
		if req, err = a.stage(ctx, req, max); err != nil {
			return codegraph.IngestResult{}, err
		}
	}
	res, err := a.graphClient().Ingest(ctx, req)
	if err != nil {
		return codegraph.IngestResult{}, apiError(err)
	}
	return rpc.IngestResult(res)
}

// SourcePolicy is a scope's effective source mode (off, index or full).
func (a *API) SourcePolicy(ctx context.Context, scope string) (string, string, error) {
	res, err := a.graphClient().SourcePolicy(ctx, &codeboardv1.SourcePolicyRequest{Scope: scope})
	if err != nil {
		return "", "", apiError(err)
	}
	return res.GetMode(), res.GetReason(), nil
}

// GraphReport is a branch graph's report as Markdown (GRAPH_REPORT.md).
type GraphReport struct {
	Markdown         string
	HeadCommit       string
	AnalyticsPending bool
}

// Report fetches the report of scope's repo@ref graph.
func (a *API) Report(ctx context.Context, scope, repo, ref string) (GraphReport, error) {
	res, err := a.graphClient().Report(ctx, &codeboardv1.ReportRequest{Scope: scope, Repo: repo, Ref: ref})
	if err != nil {
		return GraphReport{}, apiError(err)
	}
	return GraphReport{Markdown: res.GetMarkdown(), HeadCommit: res.GetHeadCommit(), AnalyticsPending: res.GetAnalyticsPending()}, nil
}

// Check asks the server which problems head adds against base: new rule
// violations, findings and hotspots (the Check RPC).
func (a *API) Check(ctx context.Context, req *codeboardv1.CheckRequest) (*codeboardv1.CheckResponse, error) {
	res, err := a.graphClient().Check(ctx, req)
	if err != nil {
		return nil, apiError(err)
	}
	return res, nil
}

// NodeStats returns the server-computed fields of a branch graph's nodes
// (degree, hub score, community), with the graph they describe, for the
// local index (localgraph.go).
func (a *API) NodeStats(ctx context.Context, scope, repo, ref string) (*codeboardv1.NodeStatsResponse, error) {
	res, err := a.graphClient().NodeStats(ctx, &codeboardv1.NodeStatsRequest{Scope: scope, Repo: repo, Ref: ref})
	if err != nil {
		return nil, apiError(err)
	}
	return res, nil
}

// MissingBlobs returns which hashes the scope does not store.
func (a *API) MissingBlobs(ctx context.Context, scope string, hashes [][]byte) ([][]byte, error) {
	res, err := a.graphClient().MissingBlobs(ctx, &codeboardv1.MissingBlobsRequest{Scope: scope, Sha256: hashes})
	if err != nil {
		return nil, apiError(err)
	}
	return res.GetSha256(), nil
}

// PutBlobs uploads redacted files and returns their hashes, in order.
func (a *API) PutBlobs(ctx context.Context, scope string, files [][]byte) ([][]byte, error) {
	res, err := a.graphClient().PutBlobs(ctx, &codeboardv1.PutBlobsRequest{Scope: scope, Files: files})
	if err != nil {
		return nil, apiError(err)
	}
	return res.GetSha256(), nil
}

// apiError turns a failed RPC into *IngestConflict, *AgentRefused or
// *APIError. Transport failures (no connection, a cancelled context) are
// returned unchanged.
func apiError(err error) error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if !errors.As(err, &ce) || !ce.IsRemote() {
		return err
	}
	if re := agentRefusal(err); re != nil {
		return re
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

// credentialed adds the bearer token, the agent headers and User-Agent to
// every request. Credentials go only to the server URL the transport was
// built with.
type credentialed struct {
	hc        *http.Client
	token     string
	userAgent string
	identity  *Identity
}

func (c *credentialed) Do(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+c.token)
	if t, ok := req.Context().Value(registerKey{}).(string); ok {
		if t != "" {
			req.Header.Set(agents.HeaderAgentToken, t)
		}
	} else {
		setAgentHeaders(req.Header, c.identity)
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	return c.hc.Do(req) //nolint:gosec // G704: the request targets the configured Codeboard server
}
