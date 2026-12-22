package extract

// ToolKind is the node kind of a tool a Model Context Protocol server
// registers ("graph_path", "memory_search"): what agents call by name and
// documents name in prose. Language extractors add one per registration,
// keyed <package>::tool:<name>, with the tool's description as its
// summary, and an edge to the handler that serves it. Prose spans that
// name a tool resolve to it (link.go, bareKinds). See
// docs/decisions/extraction-coverage.md, "MCP tools".
const ToolKind = "tool"
