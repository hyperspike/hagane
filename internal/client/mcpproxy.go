package client

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProxyOptions configures the local MCP server.
type ProxyOptions struct {
	// Server is the Codeboard server's base URL; Token the user's bearer
	// credential.
	Server, Token string
	UserAgent     string
	Version       string
	// Identity, when set, adds the agent headers to forwarded calls.
	Identity *Identity
	// Defaults supplies arguments the agent left out, by name ("scope",
	// "repo", "ref"), for tools whose input schema declares them. It is
	// called per tool call, so "ref" follows branch switches.
	Defaults func() map[string]string
	// Syncer, when set, backs the codeboard_sync_status tool.
	Syncer *Syncer
	Logger *slog.Logger
	// Transport overrides stdio (tests).
	Transport mcp.Transport
}

const clientInstructions = "This Codeboard server runs locally beside your session and forwards to the team's Codeboard server. " +
	"Graph and memory tools default to this repository's scope, repository and current branch when you omit them. " +
	"codeboard_sync_status reports whether the code graph has caught up with the latest commit."

type bearerTransport struct {
	token, userAgent string
	identity         *Identity
	base             http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	setAgentHeaders(r.Header, b.identity)
	if b.userAgent != "" {
		r.Header.Set("User-Agent", b.userAgent)
	}
	return b.base.RoundTrip(r)
}

// ServeMCP connects to the server's MCP endpoint and serves its tools on
// stdio (or o.Transport) until ctx ends or the local client disconnects.
func ServeMCP(ctx context.Context, o ProxyOptions) error {
	logger := o.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	remote, err := connectRemote(ctx, o, logger)
	if err != nil {
		return err
	}
	defer func() { _ = remote.Close() }()

	instructions := clientInstructions
	if ir := remote.InitializeResult(); ir != nil && ir.Instructions != "" {
		instructions = ir.Instructions + "\n\n" + clientInstructions
	}
	local := mcp.NewServer(&mcp.Implementation{Name: "codeboard", Title: "Codeboard", Version: o.Version},
		&mcp.ServerOptions{Instructions: instructions, Logger: logger})
	n := 0
	for tool, err := range remote.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list the server's tools: %w", err)
		}
		t := *tool
		local.AddTool(&t, forward(remote, t, o.Defaults))
		n++
	}
	if o.Syncer != nil {
		local.AddTool(&mcp.Tool{Name: "codeboard_sync_status", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
			Description: "Report which commit of this repository the shared code graph reflects, and the last sync outcome.",
			InputSchema: json.RawMessage(`{"type":"object"}`)}, syncStatus(o))
	}
	logger.Info("local MCP server ready", "remote_tools", n, "server", o.Server)
	transport := o.Transport
	if transport == nil {
		transport = &mcp.StdioTransport{}
	}
	return local.Run(ctx, transport)
}

func connectRemote(ctx context.Context, o ProxyOptions, logger *slog.Logger) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "codeboard-client", Version: o.Version}, nil)
	endpoint := strings.TrimRight(o.Server, "/") + "/mcp"
	var lastErr error
	for attempt, wait := 0, time.Second; attempt < 4; attempt, wait = attempt+1, wait*2 {
		s, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   endpoint,
			HTTPClient: &http.Client{Transport: bearerTransport{token: o.Token, userAgent: o.UserAgent, identity: o.Identity, base: http.DefaultTransport}},
		}, nil)
		if err == nil {
			return s, nil
		}
		lastErr = err
		logger.Warn("connect to the Codeboard server", "endpoint", endpoint, "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil, fmt.Errorf("connect to %s: %w", endpoint, lastErr)
}

// forward relays one tool, filling defaulted arguments the schema declares.
func forward(remote *mcp.ClientSession, tool mcp.Tool, defaults func() map[string]string) mcp.ToolHandler {
	props := schemaProperties(tool.InputSchema)
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]any{}
		if raw := req.Params.Arguments; len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &args); err != nil {
				return toolError("invalid_argument", "arguments must be a JSON object"), nil
			}
		}
		if defaults != nil {
			for k, v := range defaults() {
				if _, set := args[k]; !set && v != "" && props[k] {
					args[k] = v
				}
			}
		}
		res, err := remote.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: args})
		if err != nil {
			return toolError("unavailable", "the Codeboard server could not be reached: "+err.Error()), nil
		}
		return res, nil
	}
}

func schemaProperties(schema any) map[string]bool {
	out := map[string]bool{}
	b, err := json.Marshal(schema)
	if err != nil {
		return out
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(b, &s) == nil {
		for k := range s.Properties {
			out[k] = true
		}
	}
	return out
}

func syncStatus(o ProxyOptions) mcp.ToolHandler {
	return func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		s := o.Syncer
		status := map[string]any{"server": o.Server, "scope": s.Scope, "repo": s.RepoName, "last_sync": s.Last()}
		if head, err := s.Repo.Head(); err == nil {
			status["branch"], status["head"] = head.Ref, head.Commit
			if st, err := s.Store.Load(s.API.Base, s.Scope, s.RepoName, head.Ref); err == nil {
				status["graph_commit"] = st.Head
				status["up_to_date"] = st.Head == head.Commit
			}
		}
		b, _ := json.MarshalIndent(status, "", "  ")
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}, nil
	}
}

func toolError(code, msg string) *mcp.CallToolResult {
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": msg}})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}
}

func ptr[T any](v T) *T { return &v }
