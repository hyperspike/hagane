package server

import "github.com/modelcontextprotocol/go-sdk/mcp"

// A tool only a test registers is not the server's.
var testTool = &mcp.Tool{Name: "test_only"}
