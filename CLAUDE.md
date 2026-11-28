@AGENTS.md

Codeboard is being built out from the Team Memory fork. Read
`docs/decisions/codeboard-architecture.md` before designing or implementing the
graph, client, signal or todo features. Use the `gopls` MCP server (`.mcp.json`)
for Go navigation, diagnostics and references.

## Reading code: Codeboard first

The Codeboard MCP tools are deferred; load them at the start of a session with
ToolSearch `select:mcp__codeboard__graph_find,mcp__codeboard__graph_node,mcp__codeboard__graph_source,mcp__codeboard__graph_neighbors,mcp__codeboard__codeboard_sync_status`.
To read committed code, use `graph_find` (with `include_source: true`) or
`graph_source`, not `sed -n`, `cat`, `head`, `tail`, `awk` or `wc -l`; use
`graph_node` for line ranges, size and callers, and `graph_neighbors` /
`graph_impact` instead of grepping for call sites. The graph holds committed
source only, so for files with uncommitted changes use the Read tool with
`offset`/`limit`. The `codeboard client hook-guard --strict` hook
(`.claude/settings.json`) refuses shell reads of committed files in the
graph; it needs a `codeboard` on PATH built from this change or later.
