package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

func init() { knownTools["source_policy"] = true }

type sourcePolicyIn struct {
	scopeRef
}

// registerSourceTools adds source_policy: whether a scope's repositories
// send their files to the server (docs/decisions/source-on-server.md), so
// clients know what to upload and agents know why source is or is not
// available. Changing the setting is for people (the operator CLI, later
// the UI), not agents.
func registerSourceTools(s *mcp.Server, t *tools, src *sourcepolicy.Service) {
	mcp.AddTool(s, &mcp.Tool{Name: "source_policy", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true,
		OpenWorldHint: ptr(false)},
		Description: "Show whether a scope's repositories store their source on the server: off (graph only), index (embedded " +
			"for search, no readable copy) or full, why (the scope's setting or an ancestor's, the organization's ceiling, the " +
			"deployment's), and whether you could read stored source there (that needs a role on the scope itself, not inherited access)."},
		func(ctx context.Context, req *mcp.CallToolRequest, in sourcePolicyIn) (*mcp.CallToolResult, any, error) {
			p, err := principalFrom(req.Extra)
			if err != nil {
				return errorResult(err), nil, nil
			}
			scope, err := t.scope(in.scopeRef)
			if err != nil {
				return errorResult(err), nil, nil
			}
			pol, err := src.Effective(ctx, p, scope)
			if err != nil {
				return errorResult(err), nil, nil
			}
			return jsonResult(pol), nil, nil
		})
}
