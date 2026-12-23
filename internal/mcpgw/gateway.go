// Package mcpgw serves the generated MCP tools (mcp/tools.json) by turning
// each tool call into one call to the public REST API.
//
// The gateway holds no authority of its own: it forwards the caller's
// Authorization header, so the API applies the same authz, x-agent policy,
// validation and audit to a tool call as to a direct API call. It never
// inspects or rewrites a response beyond mapping it to an MCP result.
package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcptools "github.com/hyperspike/hagane/mcp"
)

// tool is one entry of tools.json.
type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations struct {
		ReadOnly    bool `json:"readOnlyHint"`
		Destructive bool `json:"destructiveHint"`
		Idempotent  bool `json:"idempotentHint"`
	} `json:"annotations"`
	Op struct {
		ID, Method, Path, Agent string
		Args                    map[string]struct{ In, Name string }
	} `json:"x-operation"`
}

// New returns an MCP server whose tools call the API at apiBase (for
// example http://forge/api/v1) with client.
func New(apiBase string, client *http.Client) (*mcp.Server, error) {
	var tools []tool
	if err := json.Unmarshal(mcptools.JSON, &tools); err != nil {
		return nil, err
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "forge", Version: "spike"}, &mcp.ServerOptions{
		Instructions: "Tools for the forge API. Calls run as you, the agent, on behalf of your human. " +
			"A tool may answer that a human must approve it: tell your human, wait, " +
			"then repeat the identical call with approval_id.",
	})
	for _, t := range tools {
		destructive := t.Annotations.Destructive
		srv.AddTool(&mcp.Tool{
			Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.InputSchema,
			Annotations: &mcp.ToolAnnotations{
				Title: t.Title, ReadOnlyHint: t.Annotations.ReadOnly,
				DestructiveHint: &destructive, IdempotentHint: t.Annotations.Idempotent,
			},
		}, handler(apiBase, client, t))
	}
	addPrompts(srv)
	return srv, nil
}

func handler(apiBase string, client *http.Client, t tool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return failure("arguments are not a JSON object"), nil
			}
		}
		hreq, err := buildRequest(ctx, apiBase, t, args)
		if err != nil {
			return failure(err.Error()), nil
		}
		if req.Extra != nil {
			if a := req.Extra.Header.Get("Authorization"); a != "" {
				hreq.Header.Set("Authorization", a)
			}
		}
		resp, err := client.Do(hreq)
		if err != nil {
			return nil, err // the API is unreachable: a protocol error, not the tool's
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return toResult(t, resp, body), nil
	}
}

// buildRequest places each argument where tools.json says it goes.
func buildRequest(ctx context.Context, apiBase string, t tool, args map[string]any) (*http.Request, error) {
	path, query, header := t.Op.Path, url.Values{}, http.Header{}
	for name, v := range args {
		if name == "body" {
			continue
		}
		where, ok := t.Op.Args[name]
		if !ok {
			return nil, fmt.Errorf("unknown argument %q", name)
		}
		s := scalar(v)
		switch where.In {
		case "path":
			path = strings.Replace(path, "{"+where.Name+"}", url.PathEscape(s), 1)
		case "query":
			// An array is the parameter repeated (style form, explode),
			// as the API reads it.
			if vs, ok := v.([]any); ok {
				for _, e := range vs {
					query.Add(where.Name, scalar(e))
				}
				continue
			}
			query.Set(where.Name, s)
		case "header":
			header.Set(where.Name, s)
		}
	}
	if strings.Contains(path, "{") {
		return nil, fmt.Errorf("missing a path argument for %s", t.Op.Path)
	}
	u := apiBase + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if b, ok := args["body"]; ok {
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
		header.Set("Content-Type", "application/json")
	}
	hreq, err := http.NewRequestWithContext(ctx, t.Op.Method, u, body)
	if err != nil {
		return nil, err
	}
	hreq.Header = header
	hreq.Header.Set("Accept", "application/json, application/problem+json")
	return hreq, nil
}

func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%f", x), "0"), ".")
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// toResult maps an API response to a tool result. Problems become tool
// errors (isError) carrying the problem, so the model sees the API's own
// explanation. A 202 approval is not an error: the call is waiting.
func toResult(t tool, resp *http.Response, body []byte) *mcp.CallToolResult {
	var structured any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &structured)
	}
	text := string(body)
	switch {
	case resp.StatusCode == http.StatusAccepted:
		text = "A human must approve this call before it runs. Approval: " + text +
			"\nTell your human, then call get_approval until its state is approved, and repeat this " +
			"exact call (same arguments) with approval_id set to its id."
	case resp.StatusCode == http.StatusNoContent:
		text = fmt.Sprintf("Done (%s).", t.Op.ID)
	case resp.StatusCode >= 400:
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	}
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	if m, ok := structured.(map[string]any); ok {
		if etag := resp.Header.Get("ETag"); etag != "" {
			m["_etag"] = etag // for if_match on the next write
		}
		res.StructuredContent = m
	}
	return res
}

func failure(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}
