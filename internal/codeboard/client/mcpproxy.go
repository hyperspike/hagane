package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProxyOptions configures the local MCP server.
type ProxyOptions struct {
	// Server is Hagane's base URL; Token the caller's bearer credential.
	Server, Token string
	UserAgent     string
	Version       string
	// Defaults supplies arguments the agent left out, by name ("owner",
	// "repo", "ref"), for tools whose input schema declares them. It is
	// called per tool call, so "ref" follows branch switches.
	Defaults func() map[string]string
	// Local, when set, answers find_graph_nodes and get_graph_source for
	// the checked-out commit while Built says Hagane hasn't built it, and
	// backs codeboard_index_status.
	Local *LocalGraph
	Built *Built
	// Guard, when set, records each graph tool call for SessionID, which
	// pauses the agent hooks' nudges (guard.go).
	Guard     *Guard
	SessionID string
	// RepoRoot, when set, adds doc_section, which reads Markdown sections
	// from this working tree (section.go).
	RepoRoot string
	Logger   *slog.Logger
	// Transport overrides stdio: a daemon's shim connection, or tests.
	Transport mcp.Transport
	// Tools, when set, caches the server's lists across sessions
	// (a daemon's), so a session serves before it has connected.
	Tools *ToolCache
	// HTTPTransport carries calls to the server (default
	// http.DefaultTransport); TransportWithCA trusts a private CA.
	HTTPTransport http.RoundTripper
}

const clientInstructions = "This MCP server runs locally beside your session and forwards to Hagane. " +
	"Tools that take owner, repo and ref default to this checkout's repository and current branch when you omit them. " +
	"Hagane builds a branch's code graph from what is pushed; until it has built the commit checked out here, " +
	"find_graph_nodes and get_graph_source answer from a local index of that commit (without hub scores or communities), " +
	"and other graph tools describe the last pushed commit. codeboard_index_status says which. " +
	"To read committed code, call find_graph_nodes and get_graph_source rather than shell commands " +
	"(cat, sed -n, head, tail, wc), and get_graph_node for a declaration's callers and callees; " +
	"the graph holds committed source only, so read files you have changed with your file-reading tool."

type bearerTransport struct {
	token, userAgent string
	base             http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+Bearer(r.Context(), b.token))
	if b.userAgent != "" {
		r.Header.Set("User-Agent", b.userAgent)
	}
	return b.base.RoundTrip(r)
}

// ServeMCP connects to the server's MCP endpoint and serves its tools on
// stdio (or o.Transport) until ctx ends or the local client disconnects.
//
// With o.Tools holding this server's lists for this user, it serves them
// at once and connects in the background; calls wait for the connection.
// Either way the lists follow the server's list-changed notifications, and
// the cache is refreshed from every new connection.
func ServeMCP(ctx context.Context, o ProxyOptions) error {
	logger := o.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	key := o.Server + "\x00" + fingerprint(o.Token)
	rs := newRemoteSession()
	defer rs.close()
	p := &proxy{o: o, logger: logger, remote: rs, key: key}
	opts := &mcp.ClientOptions{
		// The handlers run on the client's read loop: list in the
		// background, never inline.
		ToolListChangedHandler:     func(context.Context, *mcp.ToolListChangedRequest) { go p.refresh(ctx) },
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) { go p.refresh(ctx) },
		PromptListChangedHandler:   func(context.Context, *mcp.PromptListChangedRequest) { go p.refresh(ctx) },
	}

	lists := o.Tools.get(key)
	cached := lists != nil
	if !cached {
		s, err := connectRemote(ctx, o, opts, logger)
		if err != nil {
			return err
		}
		rs.set(s, nil)
		if lists, err = fetchLists(ctx, s, logger); err != nil {
			return err
		}
		o.Tools.put(key, lists)
	}

	instructions := clientInstructions
	if lists.Instructions != "" {
		instructions = lists.Instructions + "\n\n" + clientInstructions
	}
	local := mcp.NewServer(&mcp.Implementation{Name: "hagane", Title: "Hagane", Version: o.Version},
		&mcp.ServerOptions{Instructions: instructions, Logger: logger})
	p.mu.Lock()
	p.local = local
	p.mu.Unlock()
	n, nres := p.reconcile(lists)
	if o.RepoRoot != "" {
		registerSectionTool(local, o)
	}
	if o.Local != nil {
		local.AddTool(&mcp.Tool{Name: "codeboard_index_status", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
			Description: "Report the checked-out commit, the commit Hagane's graph of this branch reflects, and whether the local index answers for it.",
			InputSchema: json.RawMessage(`{"type":"object"}`)}, indexStatus(o))
	}
	if cached {
		go func() {
			s, err := connectRemote(ctx, o, opts, logger)
			rs.set(s, err)
			if err == nil {
				p.refresh(ctx)
			} else if ctx.Err() == nil {
				logger.Error("connect to Hagane", "err", err)
			}
		}()
	}
	logger.Info("local MCP server ready", "remote_tools", n, "remote_resources", nres, "server", o.Server, "cached", cached)
	transport := o.Transport
	if transport == nil {
		transport = &mcp.StdioTransport{}
	}
	return local.Run(ctx, transport)
}

// remoteSession is the connection to the server, which may still be
// connecting when the local server starts serving cached lists.
type remoteSession struct {
	ready chan struct{}
	once  sync.Once
	s     *mcp.ClientSession
	err   error
}

func newRemoteSession() *remoteSession { return &remoteSession{ready: make(chan struct{})} }

func (r *remoteSession) set(s *mcp.ClientSession, err error) {
	r.once.Do(func() { r.s, r.err = s, err; close(r.ready) })
}

// get waits for the connection.
func (r *remoteSession) get(ctx context.Context) (*mcp.ClientSession, error) {
	select {
	case <-r.ready:
		if r.err != nil {
			return nil, r.err
		}
		return r.s, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *remoteSession) close() {
	r.set(nil, errors.New("the session ended"))
	if r.s != nil {
		_ = r.s.Close()
	}
}

// remoteLists is what the local server mirrors from the server: its
// instructions, tools, resource templates, resources and prompts.
type remoteLists struct {
	Instructions string
	Tools        []*mcp.Tool
	Templates    []*mcp.ResourceTemplate
	Resources    []*mcp.Resource
	Prompts      []*mcp.Prompt
	Fetched      time.Time
}

// ToolCache keeps each server's lists per user, so a new session can serve
// before it has connected. A nil cache keeps nothing.
type ToolCache struct {
	mu sync.Mutex
	m  map[string]*remoteLists
}

func (c *ToolCache) get(key string) *remoteLists {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[key]
}

func (c *ToolCache) put(key string, l *remoteLists) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*remoteLists{}
	}
	c.m[key] = l
}

// Len is the number of servers and users cached.
func (c *ToolCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

func fetchLists(ctx context.Context, remote *mcp.ClientSession, logger *slog.Logger) (*remoteLists, error) {
	l := &remoteLists{Fetched: time.Now()}
	ir := remote.InitializeResult()
	if ir != nil {
		l.Instructions = ir.Instructions
	}
	for tool, err := range remote.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("list the server's tools: %w", err)
		}
		l.Tools = append(l.Tools, tool)
	}
	if ir != nil && ir.Capabilities != nil && ir.Capabilities.Prompts != nil {
		for pr, err := range remote.Prompts(ctx, nil) {
			if err != nil {
				logger.Warn("list the server's prompts", "err", err)
				break
			}
			l.Prompts = append(l.Prompts, pr)
		}
	}
	if ir == nil || ir.Capabilities == nil || ir.Capabilities.Resources == nil {
		return l, nil
	}
	for t, err := range remote.ResourceTemplates(ctx, nil) {
		if err != nil {
			logger.Warn("list the server's resource templates", "err", err)
			break
		}
		l.Templates = append(l.Templates, t)
	}
	for r, err := range remote.Resources(ctx, nil) {
		if err != nil {
			logger.Warn("list the server's resources", "err", err)
			break
		}
		l.Resources = append(l.Resources, r)
	}
	return l, nil
}

// proxy is one local server mirroring the server's lists.
type proxy struct {
	o      ProxyOptions
	logger *slog.Logger
	remote *remoteSession
	key    string
	local  *mcp.Server

	mu        sync.Mutex
	tools     map[string]string // name: JSON, to see changes
	templates map[string]string
	resources map[string]string
	prompts   map[string]string
}

// refresh lists the server's tools, resources and prompts again, updates the local
// server and the cache.
func (p *proxy) refresh(ctx context.Context) {
	s, err := p.remote.get(ctx)
	if err != nil {
		return
	}
	l, err := fetchLists(ctx, s, p.logger)
	if err != nil {
		if ctx.Err() == nil {
			p.logger.Warn("refresh the server's tools", "err", err)
		}
		return
	}
	p.o.Tools.put(p.key, l)
	p.reconcile(l)
}

// reconcile makes the local server's forwarded tools, resources and
// prompts l's, adding, replacing and removing only what changed. It
// returns how many tools and resources it mirrors.
func (p *proxy) reconcile(l *remoteLists) (tools, resources int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.local == nil {
		return 0, 0 // a list change before the local server exists
	}
	o := p.o
	wantTools := map[string]*mcp.Tool{}
	for _, t := range l.Tools {
		// The local doc_section reads the working tree, which is at least
		// as fresh as the server's stored copy.
		if t.Name == "doc_section" && o.RepoRoot != "" {
			continue
		}
		wantTools[t.Name] = t
	}
	wantTemplates := map[string]*mcp.ResourceTemplate{}
	for _, t := range l.Templates {
		wantTemplates[t.URITemplate] = t
	}
	wantResources := map[string]*mcp.Resource{}
	for _, r := range l.Resources {
		wantResources[r.URI] = r
	}
	// For the default scope, each scope view is also a concrete resource,
	// since agent hosts tend to show concrete resources and not templates.
	scope := ""
	if o.Defaults != nil {
		scope = o.Defaults()["scope"]
	}
	for _, t := range l.Templates {
		const prefix, slot = "memory://scopes/", "{+scope}"
		if scope == "" || !strings.HasPrefix(t.URITemplate, prefix) || strings.Count(t.URITemplate, slot) != 1 ||
			strings.Count(t.URITemplate, "{") != 1 {
			continue
		}
		r := &mcp.Resource{
			URI:         strings.Replace(t.URITemplate, slot, scope, 1),
			Name:        "this-" + strings.TrimPrefix(t.Name, "scopes-"),
			Title:       t.Title + " (" + scope + ")",
			Description: t.Description + " This repository's scope.",
			MIMEType:    t.MIMEType,
		}
		wantResources[r.URI] = r
	}

	read := forwardResource(p.remote)
	p.tools = sync1(p.tools, wantTools, p.local.RemoveTools, func(t *mcp.Tool) {
		tc := *t
		p.local.AddTool(&tc, forward(p.remote, tc, o))
	})
	p.templates = sync1(p.templates, wantTemplates, p.local.RemoveResourceTemplates, func(t *mcp.ResourceTemplate) {
		tc := *t
		p.local.AddResourceTemplate(&tc, read)
	})
	p.resources = sync1(p.resources, wantResources, p.local.RemoveResources, func(r *mcp.Resource) {
		rc := *r
		p.local.AddResource(&rc, read)
	})
	wantPrompts := map[string]*mcp.Prompt{}
	for _, pr := range l.Prompts {
		wantPrompts[pr.Name] = pr
	}
	p.prompts = sync1(p.prompts, wantPrompts, p.local.RemovePrompts, func(pr *mcp.Prompt) {
		pc := *pr
		p.local.AddPrompt(&pc, forwardPrompt(p.remote, pc, o))
	})
	return len(p.tools), len(p.templates) + len(p.resources)
}

// sync1 brings one kind of item from have (key: JSON) to want, through
// remove and add, and returns the new have.
func sync1[T any](have map[string]string, want map[string]T, remove func(...string), add func(T)) map[string]string {
	next := make(map[string]string, len(want))
	var gone []string
	for k := range have {
		if _, ok := want[k]; !ok {
			gone = append(gone, k)
		}
	}
	if len(gone) > 0 {
		slices.Sort(gone)
		remove(gone...)
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b, _ := json.Marshal(want[k])
		next[k] = string(b)
		if have[k] != string(b) {
			add(want[k])
		}
	}
	return next
}

func connectRemote(ctx context.Context, o ProxyOptions, opts *mcp.ClientOptions, logger *slog.Logger) (*mcp.ClientSession, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "codeboard-client", Version: o.Version}, opts)
	endpoint := strings.TrimRight(o.Server, "/") + "/mcp"
	base := o.HTTPTransport
	if base == nil {
		base = http.DefaultTransport
	}
	var lastErr error
	for attempt, wait := 0, time.Second; attempt < 4; attempt, wait = attempt+1, wait*2 {
		s, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   endpoint,
			HTTPClient: &http.Client{Transport: bearerTransport{token: o.Token, userAgent: o.UserAgent, base: base}},
		}, nil)
		if err == nil {
			return s, nil
		}
		lastErr = err
		logger.Warn("connect to Hagane", "endpoint", endpoint, "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil, fmt.Errorf("connect to %s: %w", endpoint, lastErr)
}

func forwardResource(remote *remoteSession) mcp.ResourceHandler {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		s, err := remote.get(ctx)
		if err != nil {
			return nil, fmt.Errorf("Hagane could not be reached: %w", err)
		}
		return s.ReadResource(ctx, &mcp.ReadResourceParams{URI: req.Params.URI})
	}
}

// forwardPrompt relays one prompt, filling the defaulted arguments it
// declares (owner, repo and ref) as forward does a tool's.
func forwardPrompt(remote *remoteSession, prompt mcp.Prompt, o ProxyOptions) mcp.PromptHandler {
	props := map[string]bool{}
	for _, a := range prompt.Arguments {
		props[a.Name] = true
	}
	return func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		s, err := remote.get(ctx)
		if err != nil {
			return nil, fmt.Errorf("Hagane could not be reached: %w", err)
		}
		return s.GetPrompt(ctx, &mcp.GetPromptParams{Name: req.Params.Name, Arguments: promptArgs(req.Params.Arguments, o, props)})
	}
}

// promptArgs is a prompt's arguments with fillDefaults' defaults, as
// strings. An argument given as empty counts as not given.
func promptArgs(given map[string]string, o ProxyOptions, props map[string]bool) map[string]string {
	if o.Defaults == nil {
		return given
	}
	args := map[string]any{}
	for k, v := range given {
		if v != "" {
			args[k] = v
		}
	}
	fillDefaults(args, o.Defaults(), props)
	out := make(map[string]string, len(args))
	for k, v := range args {
		out[k], _ = v.(string)
	}
	return out
}

// forward relays one tool, filling defaulted arguments the schema declares.
func forward(remote *remoteSession, tool mcp.Tool, o ProxyOptions) mcp.ToolHandler {
	props := schemaProperties(tool.InputSchema)
	defaults := o.Defaults
	graphTool := strings.Contains(tool.Name, "graph")
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]any{}
		if raw := req.Params.Arguments; len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &args); err != nil {
				return toolError("invalid_argument", "arguments must be a JSON object"), nil
			}
		}
		if defaults != nil {
			fillDefaults(args, defaults(), props)
		}
		// The local index answers for a commit Hagane hasn't built.
		if o.Local != nil && unbuilt(ctx, o) {
			if res, ok := o.Local.Serve(ctx, tool.Name, args); ok {
				if o.Guard != nil {
					_ = o.Guard.MarkQueried(o.SessionID)
				}
				return res, nil
			}
		}
		s, err := remote.get(ctx)
		if err != nil {
			return toolError("unavailable", "Hagane could not be reached: "+err.Error()), nil
		}
		res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: args})
		if err != nil {
			return toolError("unavailable", "Hagane could not be reached: "+err.Error()), nil
		}
		if graphTool && o.Guard != nil && !res.IsError {
			_ = o.Guard.MarkQueried(o.SessionID) // only pauses hints
		}
		return res, nil
	}
}

// unbuilt says Hagane's graph of the checked-out branch isn't at the
// checked-out commit, which the local index then answers for.
func unbuilt(ctx context.Context, o ProxyOptions) bool {
	st, ok := o.Local.Status()
	if !ok {
		return false
	}
	return o.Built == nil || o.Built.Commit(ctx, st.Ref) != st.Commit
}

// fillDefaults sets the defaulted arguments args leaves out and the tool
// declares. The defaults nest: owner, then repo, then ref. A repo is filled
// only for the default owner and a ref only for the default repo, so a
// call naming another repository reaches that repository's own graph
// instead of one at this worktree's branch.
func fillDefaults(args map[string]any, d map[string]string, props map[string]bool) {
	same := true // args still address the default owner, repo, ...
	for _, k := range []string{"owner", "repo", "ref"} {
		v := d[k]
		given, set := args[k]
		switch {
		case set:
			if g, _ := given.(string); g != v {
				same = false
			}
		case same && v != "" && props[k]:
			args[k] = v
		}
	}
	for k, v := range d {
		if k == "owner" || k == "repo" || k == "ref" {
			continue
		}
		if _, set := args[k]; !set && v != "" && props[k] {
			args[k] = v
		}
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

func indexStatus(o ProxyOptions) mcp.ToolHandler {
	return func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		l := o.Local
		status := map[string]any{"hagane": o.Server, "repo": l.Owner + "/" + l.Name}
		if head, err := l.Repo.Head(); err == nil {
			status["branch"], status["head"] = head.Ref, head.Commit
			if o.Built != nil {
				built := o.Built.Commit(ctx, head.Ref)
				status["hagane_graph_commit"] = built
				status["hagane_up_to_date"] = built == head.Commit
			}
		}
		if st, ok := l.Status(); ok {
			status["local_index"] = st
			status["answers_locally"] = unbuilt(ctx, o)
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
			"(docs/guide.md::setup, as find_graph_nodes and get_graph_node list them), by heading title, or a whole document. " +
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
