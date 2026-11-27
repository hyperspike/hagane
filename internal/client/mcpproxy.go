package client

import (
	"context"
	"encoding/json"
	"errors"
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
	// Guard, when set, records each graph tool call for SessionID, which
	// pauses the agent hooks' nudges (guard.go).
	Guard     *Guard
	SessionID string
	// PRs, when set, adds pr_list, pr_impact and pr_triage (prs.go).
	PRs PRSource
	// RepoRoot, when set, adds doc_section, which reads Markdown sections
	// from this working tree (section.go).
	RepoRoot string
	Logger   *slog.Logger
	// Transport overrides stdio (tests).
	Transport mcp.Transport
	// HTTPTransport carries calls to the server (default
	// http.DefaultTransport); TransportWithCA trusts a private CA.
	HTTPTransport http.RoundTripper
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
		// The local doc_section reads the working tree, which is at least
		// as fresh as the server's stored copy.
		if tool.Name == "doc_section" && o.RepoRoot != "" {
			continue
		}
		t := *tool
		local.AddTool(&t, forward(remote, t, o))
		n++
	}
	nres := proxyResources(ctx, remote, local, o, logger)
	if o.PRs != nil {
		registerPRTools(local, remote, o)
	}
	if o.RepoRoot != "" {
		registerSectionTool(local, o)
	}
	if o.Syncer != nil {
		local.AddTool(&mcp.Tool{Name: "codeboard_sync_status", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
			Description: "Report which commit of this repository the shared code graph reflects, and the last sync outcome.",
			InputSchema: json.RawMessage(`{"type":"object"}`)}, syncStatus(o))
	}
	logger.Info("local MCP server ready", "remote_tools", n, "remote_resources", nres, "server", o.Server)
	transport := o.Transport
	if transport == nil {
		transport = &mcp.StdioTransport{}
	}
	return local.Run(ctx, transport)
}

func connectRemote(ctx context.Context, o ProxyOptions, logger *slog.Logger) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "codeboard-client", Version: o.Version}, nil)
	endpoint := strings.TrimRight(o.Server, "/") + "/mcp"
	base := o.HTTPTransport
	if base == nil {
		base = http.DefaultTransport
	}
	var lastErr error
	for attempt, wait := 0, time.Second; attempt < 4; attempt, wait = attempt+1, wait*2 {
		s, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   endpoint,
			HTTPClient: &http.Client{Transport: bearerTransport{token: o.Token, userAgent: o.UserAgent, identity: o.Identity, base: base}},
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

// proxyResources re-registers the server's resources and resource
// templates (the memory scope views), forwarding reads with the user's
// credentials so the server still decides what each read may see. For the
// default scope it also lists each scope view as a concrete resource, since
// agent hosts tend to show concrete resources and not templates. It
// returns how many it registered; a server without resources yields none.
func proxyResources(ctx context.Context, remote *mcp.ClientSession, local *mcp.Server, o ProxyOptions, logger *slog.Logger) int {
	ir := remote.InitializeResult()
	if ir == nil || ir.Capabilities == nil || ir.Capabilities.Resources == nil {
		return 0
	}
	read := forwardResource(remote)
	n := 0
	var templates []mcp.ResourceTemplate
	for t, err := range remote.ResourceTemplates(ctx, nil) {
		if err != nil {
			logger.Warn("list the server's resource templates", "err", err)
			break
		}
		templates = append(templates, *t)
		tc := *t
		local.AddResourceTemplate(&tc, read)
		n++
	}
	for r, err := range remote.Resources(ctx, nil) {
		if err != nil {
			logger.Warn("list the server's resources", "err", err)
			break
		}
		rc := *r
		local.AddResource(&rc, read)
		n++
	}
	scope := ""
	if o.Defaults != nil {
		scope = o.Defaults()["scope"]
	}
	if scope == "" {
		return n
	}
	for _, t := range templates {
		const prefix, slot = "memory://scopes/", "{+scope}"
		if !strings.HasPrefix(t.URITemplate, prefix) || strings.Count(t.URITemplate, slot) != 1 ||
			strings.Count(t.URITemplate, "{") != 1 {
			continue
		}
		local.AddResource(&mcp.Resource{
			URI:         strings.Replace(t.URITemplate, slot, scope, 1),
			Name:        "this-" + strings.TrimPrefix(t.Name, "scopes-"),
			Title:       t.Title + " (" + scope + ")",
			Description: t.Description + " This repository's scope.",
			MIMEType:    t.MIMEType,
		}, read)
		n++
	}
	return n
}

func forwardResource(remote *mcp.ClientSession) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return remote.ReadResource(ctx, &mcp.ReadResourceParams{URI: req.Params.URI})
	}
}

// forward relays one tool, filling defaulted arguments the schema declares.
func forward(remote *mcp.ClientSession, tool mcp.Tool, o ProxyOptions) mcp.ToolHandler {
	props := schemaProperties(tool.InputSchema)
	defaults := o.Defaults
	graphTool := strings.HasPrefix(tool.Name, "graph_")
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
		if graphTool && o.Guard != nil && !res.IsError {
			_ = o.Guard.MarkQueried(o.SessionID) // only pauses hints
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

type prListIn struct {
	Base  string `json:"base,omitempty" jsonschema:"base branch (default: the repository's default branch)"`
	Repo  string `json:"github_repo,omitempty" jsonschema:"owner/name on GitHub (default: this checkout's)"`
	Limit int    `json:"limit,omitempty" jsonschema:"most pull requests (default 50, max 200)"`
}

type prImpactIn struct {
	Number int    `json:"number" jsonschema:"pull request number"`
	Repo   string `json:"github_repo,omitempty" jsonschema:"owner/name on GitHub (default: this checkout's)"`
}

// registerPRTools adds the pull request tools, which run gh locally and
// ask the server's graph_impact what each change touches.
func registerPRTools(local *mcp.Server, remote *mcp.ClientSession, o ProxyOptions) {
	impact := mcp.Tool{Name: "graph_impact", InputSchema: json.RawMessage(
		`{"type":"object","properties":{"scope":{},"repo":{},"base":{},"head":{},"files":{}}}`)}
	call := forward(remote, impact, o)
	t := &PRTools{Source: o.PRs, Impact: func(ctx context.Context, base, head string, files []string) (json.RawMessage, error) {
		args, _ := json.Marshal(map[string]any{"base": base, "head": head, "files": files})
		res, err := call(ctx, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "graph_impact", Arguments: args}})
		if err != nil {
			return nil, err
		}
		text := ""
		if len(res.Content) > 0 {
			if tc, ok := res.Content[0].(*mcp.TextContent); ok {
				text = tc.Text
			}
		}
		if res.IsError {
			return nil, errors.New(text)
		}
		return json.RawMessage(text), nil
	}}
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(true)}
	mcp.AddTool(local, &mcp.Tool{Name: "pr_list", Annotations: ro, Description: "List the repository's open pull requests " +
		"on GitHub against a base branch, worst status first (CI-FAIL, CHANGES-REQ, DRAFT, STALE, PENDING, " +
		"APPROVED, READY), with CI and review state and age."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in prListIn) (*mcp.CallToolResult, any, error) {
			prs, other, err := t.List(ctx, in.Repo, in.Base, in.Limit)
			if err != nil {
				return toolError("unavailable", err.Error()), nil, nil
			}
			return noticeResult(PRNotice, map[string]any{"pull_requests": nonNilPRs(prs), "other_base": other}), nil, nil
		})
	mcp.AddTool(local, &mcp.Tool{Name: "pr_impact", Annotations: ro, Description: "Assess one pull request: its CI and review " +
		"state, and from the code graph the declarations it changes, what depends on them, the test files to run and the " +
		"communities it touches (graph_impact with its branch and changed files)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in prImpactIn) (*mcp.CallToolResult, any, error) {
			if in.Number <= 0 {
				return toolError("invalid_argument", "number is required"), nil, nil
			}
			p, err := t.One(ctx, in.Repo, in.Number)
			if err != nil {
				return toolError("unavailable", err.Error()), nil, nil
			}
			return noticeResult(PRNotice, map[string]any{"pull_request": p}), nil, nil
		})
	mcp.AddTool(local, &mcp.Tool{Name: "pr_triage", Annotations: ro, Description: "Rank the open pull requests against a " +
		"base branch for review: stale ones and those against other bases are left out; the rest come in status order, then " +
		"by how many declarations depend on the change (blast radius), then oldest first, each with its graph impact."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in prListIn) (*mcp.CallToolResult, any, error) {
			prs, err := t.Triage(ctx, in.Repo, in.Base, in.Limit)
			if err != nil {
				return toolError("unavailable", err.Error()), nil, nil
			}
			return noticeResult(PRNotice, map[string]any{"pull_requests": nonNilPRs(prs)}), nil, nil
		})
}

func nonNilPRs(p []PR) []PR {
	if p == nil {
		return []PR{}
	}
	return p
}

// noticeResult marks a result as untrusted data with notice first.
func noticeResult(notice string, v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(map[string]any{"notice": notice, "result": v}, "", "  ")
	if err != nil {
		return toolError("internal", err.Error())
	}
	return &mcp.CallToolResult{Meta: mcp.Meta{"codeboard/untrusted-content": true},
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}
}

type docSectionIn struct {
	Section  string `json:"section" jsonschema:"a section key from the graph (docs/guide.md::setup), a Markdown file (docs/guide.md), or a heading title"`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"most characters returned (default 8000, max 50000)"`
}

// registerSectionTool adds doc_section, graphify's get_section: section
// text is never on the server, so it is read here, from the working tree.
func registerSectionTool(local *mcp.Server, o ProxyOptions) {
	mcp.AddTool(local, &mcp.Tool{Name: "doc_section", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
		Description: "Return the text of one Markdown section, subsections included, from this checkout: by its graph key " +
			"(docs/guide.md::setup, as graph_find and graph_node list them), by heading title, or a whole document. " +
			"Use it instead of reading a long document to find one section."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in docSectionIn) (*mcp.CallToolResult, any, error) {
			s, err := ReadSection(ctx, o.RepoRoot, in.Section, in.MaxChars)
			var amb *AmbiguousSectionError
			switch {
			case errors.As(err, &amb):
				return toolError("ambiguous", err.Error()), nil, nil
			case errors.Is(err, ErrSectionNotFound):
				return toolError("not_found", err.Error()), nil, nil
			case err != nil:
				return toolError("invalid_argument", err.Error()), nil, nil
			}
			if o.Guard != nil {
				_ = o.Guard.MarkQueried(o.SessionID)
			}
			return noticeResult(SectionNotice, s), nil, nil
		})
}
