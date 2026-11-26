# Code graph ingest API

Codeboard clients send the extraction of each commit to the server. Agents
read the result through the `graph_*` MCP tools. Storage and the rules behind
it are in [the code graph schema decision](decisions/code-graph-schema.md).

## Request

```
POST /api/v1/graph/ingest
Authorization: Bearer <personal access token or OAuth access token>
Content-Type: application/json
Content-Encoding: gzip            (optional)
```

The caller needs writer on the scope. The body is limited to 64 MiB after
decompression (`server.Options.MaxIngestBytes`). Ingests are rate limited per
principal (2 per second, burst 30).

```json
{
  "scope": "acme/platform/payments",
  "repo": "payments-api",
  "ref": "main",
  "commit": "<40 or 64 hex>",
  "base_commit": "<the graph head this was computed against; omit for a new graph>",
  "full": false,
  "extractor": "codeboard/1",
  "files": [
    {
      "path": "internal/pay/retry.go",
      "language": "go",
      "nodes": [
        {"key": "internal/pay/retry.go", "kind": "file", "name": "retry.go"},
        {"key": "internal/pay/retry.go::Retry", "kind": "function", "name": "Retry",
         "qualified_name": "pay.Retry", "start_line": 12, "end_line": 40,
         "signature": "func Retry(ctx context.Context, op Op) error", "summary": "Retries op with backoff."}
      ],
      "edges": [
        {"src": "internal/pay/retry.go", "dst": "internal/pay/retry.go::Retry", "kind": "contains",
         "provenance": "extracted", "confidence": 100},
        {"src": "internal/pay/retry.go::Retry", "dst": "internal/pay/backoff.go::Next", "kind": "calls",
         "provenance": "inferred", "confidence": 90, "line": 20}
      ]
    }
  ],
  "removed": ["internal/pay/old.go"]
}
```

**What to send:**

- `files`: every file changed since `base_commit`, each with its complete
  current nodes and the edges whose source is one of them.
- `full: true`: the whole repository instead. The first ingest of a branch
  must be full, and `removed` must then be empty.

**Validation:**

- Paths must be clean and repository-relative.
- Keys must be unique within the graph.
- An edge's `src` must be a node of the file it is listed under.
- `dst` may be any node in the ingest or already in the graph. Edges to
  unknown targets are dropped and counted.
- Fields that look like credentials are blanked and counted, not rejected.

## Responses

| Status | `error.code` | Meaning |
| --- | --- | --- |
| 200 | | An `IngestResult`: `graph_id`, `state_version`, files, nodes and edges written or deleted, `edges_unresolved`, `fields_redacted` |
| 400 | `invalid_argument` | Malformed JSON, unknown fields, or validation failure (message says which) |
| 401 | `unauthenticated` | Missing or invalid credential |
| 403 | `permission_denied`, `insufficient_scope` | Not a writer on the scope, or the token lacks the scope |
| 404 | `not_found` | Scope does not exist or is not visible to the caller |
| 405, 413, 415 | `method_not_allowed`, `too_large`, `unsupported_media_type` | Transport problems |
| 409 | `conflict` | `base_commit` is not the graph head; `error.current_head` names it. Re-extract against it, or send a full ingest |
| 429 | `rate_limited` | Retry after `Retry-After` seconds |

Ingests are logged in `code_graph_commits`, attributed to the `api` channel
and the client's `User-Agent`, and audited as `code_graph.ingest`.
