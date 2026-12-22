package proxy

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Override replaces the input schema of the server's note_search, which
// the proxy forwards: a copy, not a tool of its own.
func Override() *mcp.Tool {
	t := mcp.Tool{Name: "note_search", InputSchema: nil}
	return &t
}

// Local tools are registered from a list in a loop.
var Local = []*mcp.Tool{{Name: "local_status"}}
