// Package mcptools embeds the MCP tool definitions specgen generates.
package mcptools

import _ "embed"

//go:embed tools.json
var JSON []byte
