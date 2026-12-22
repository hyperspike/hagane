package server

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const searchDesc = "Search the notes. " + "Ranked by meaning."

type tools struct{}

func (tools) search(ctx context.Context, req *mcp.CallToolRequest, in any) (*mcp.CallToolResult, any, error) {
	return nil, nil, nil
}

func (tools) path(ctx context.Context, req *mcp.CallToolRequest, in any) (*mcp.CallToolResult, any, error) {
	return nil, nil, nil
}

// Register registers the tools: a literal, and a helper building one from
// its parameters.
func Register(s *mcp.Server) {
	var t tools
	mcp.AddTool(s, &mcp.Tool{Name: "note_search", Description: searchDesc}, t.search)
	add := func(name, desc string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: desc}
	}
	mcp.AddTool(s, add("graph_path", "Find the shortest path."), t.path)
	s.AddTool(&mcp.Tool{Name: "ping"}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return nil, nil
	})
}
