# Portal API

The web portal's JSON API is described by
[`api/openapi.yaml`](../api/openapi.yaml), the contract that both the server
and the web UI are generated from (`docs/decisions/web-ui.md`). It is mounted
under the portal base path: with the default base path, the API is at
`https://codeboard.example.com/portal/api/v1`.

## Authentication

- **In a browser,** sign in to the portal. The session cookie authenticates
  the API. Every state-changing request also needs the session's CSRF token,
  from `GET /session`, in an `X-CSRF-Token` header.
- **From a script,** send a personal access token as a bearer token. Bearer
  tokens can make GET requests only: reads and exports. Reviews and other
  changes need a browser session.

```sh
export CODEBOARD_TOKEN=...   # from codeboard token create
api=https://codeboard.example.com/portal/api/v1

# Graphs you can read
curl -fsS -H "Authorization: Bearer $CODEBOARD_TOKEN" "$api/graphs"

# The report, as GRAPH_REPORT.md
curl -fsS -H "Authorization: Bearer $CODEBOARD_TOKEN" \
  "$api/graph/report/markdown?scope=acme/platform&repo=api&ref=main" -o GRAPH_REPORT.md

# The whole graph as GraphML (graphml, cypher, json, obsidian, svg, canvas or wiki)
curl -fsS -H "Authorization: Bearer $CODEBOARD_TOKEN" -OJ \
  "$api/graph/export?scope=acme/platform&repo=api&ref=main&format=graphml"

# The most connected 10,000 nodes at their stored layout, as JSON
curl -fsS -H "Authorization: Bearer $CODEBOARD_TOKEN" \
  "$api/graph/layout?scope=acme/platform&repo=api&ref=main&limit=10000"
```

## Behaviour

- **Row-level security.** Every response is computed in the caller's
  database transaction, so it contains only what that caller may read. An
  id the caller cannot see answers exactly as an id that does not exist
  does: `404 not_found`.
- **Errors** use the `Error` schema: a stable `error` code, a `message` for
  people, and the `request_id` to quote in a report.
- **Untrusted data.** Memory text, names and graph records were written by
  people and agents. Treat them as data, and render them as text. Formatted
  memory text is also returned as an element tree (`content_tree`,
  `excerpt`) of a closed set of tags.
- **Exports** stream a consistent snapshot of the graph. Exports larger than
  the server's limit (500,000 nodes by default) stop early and say so inside
  the file.

## Changing the API

1. Edit `api/openapi.yaml`.
2. Run `make generate` to regenerate `internal/portal/apigen` and
   `web/src/api/schema.d.ts` (the second needs `web/node_modules`).
3. Implement the new operation in `internal/portal/api_*.go`.

The integration suite validates every response it receives against the
spec.
