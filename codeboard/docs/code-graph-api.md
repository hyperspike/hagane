# Code graph ingest API

Codeboard clients send the extraction of each commit to the server. Agents
read the result through the `graph_*` MCP tools. Storage and the rules behind
it are in [the code graph schema decision](decisions/code-graph-schema.md);
the transport is in [the client transport decision](decisions/client-transport.md).

## The RPC

Ingest is the Connect-RPC procedure `codeboard.v1.GraphService/Ingest`,
defined in [`proto/codeboard/v1/graph.proto`](../proto/codeboard/v1/graph.proto).
The schema is the reference for every field.

```
POST /rpc/codeboard.v1.GraphService/Ingest
Authorization: Bearer <personal access token or OAuth access token>
```

- The server speaks the Connect, gRPC and gRPC-Web protocols. `codeboard
  client` uses Connect with binary protobuf and gzip. gRPC needs HTTP/2 to
  reach the server.
- The caller needs writer on the scope.
- The message is limited to 64 MiB after decompression
  (`server.Options.MaxIngestBytes`), and the body on the wire to the same.
- Ingests are rate limited per principal (2 per second, burst 30).

Connect accepts JSON for unary calls, so `curl` works for debugging:

```sh
curl -sS https://codeboard.example.com/rpc/codeboard.v1.GraphService/Ingest \
  -H "Authorization: Bearer $CODEBOARD_TOKEN" \
  -H 'Content-Type: application/json' \
  -d @ingest.json
```

```json
{
  "scope": "acme/platform/payments",
  "repo": "payments-api",
  "ref": "main",
  "commit": "<40 or 64 hex>",
  "base_commit": "<the graph head this was computed against; omit for a new graph>",
  "full": false,
  "extractor": "codeboard/6",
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

JSON follows the protobuf JSON mapping. Requests may use `snake_case` or
`lowerCamelCase` field names, and unknown fields are rejected. Responses use
`lowerCamelCase`, and 64-bit counts are strings (`"stateVersion": "2"`).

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

## Reading the report: Report

`codeboard.v1.GraphService/Report` returns a branch graph's report as
Markdown (the text of `GRAPH_REPORT.md`), its head commit and
`analytics_pending`. It needs reader on the scope. `codeboard client
report` and syncs in repositories that opt in use it
(`decisions/code-graph-report.md`).

## Node statistics: NodeStats

`codeboard.v1.GraphService/NodeStats` returns, for every node of a branch
graph in key byte order, the fields the graph worker computes: degree,
hub score (NaN when unscored) and community (-1 when none), as parallel
arrays, with the graph's id, head commit, extractor, state version,
`analytics_pending` and `updated_at`. It needs reader on the scope, and
answers NOT_FOUND to anyone else. The client daemon's local index adds
these to its own extraction (`decisions/client-graph-index.md`).

## Findings: UploadFindings

`codeboard.v1.GraphService/UploadFindings` stores lint and security
findings for a branch at a commit (`decisions/code-graph-findings.md`):
the runs of a SARIF log, each a tool with its findings (rule, level,
category, path relative to the repository, lines, message, the tool's
fingerprint, suppressed). `codeboard client findings upload --sarif FILE`
reads the SARIF and sends it. Per tool, an upload replaces the branch's
earlier findings. The branch's graph must exist (NOT_FOUND otherwise); the
server caps and redacts messages, drops invalid results, derives a
fingerprint and maps each finding to the innermost declaration at its
line. Each tool's result says how many findings it stored, replaced and
skipped, and how many it introduced and fixed compared with the tool's
previous upload on the branch (a first upload is the `baseline`). It needs writer on the scope (PERMISSION_DENIED for readers); at most
50 runs and 50,000 findings, and 64 MiB per request.

## Large ingests: StageIngest

An extraction too large for one message is sent in parts.

1. `codeboard.v1.GraphService/StageIngest` takes `{upload_id, part}`, where
   `part` is an `IngestRequest`.
   - The first call leaves `upload_id` empty and gets one back.
   - Every part repeats the first part's `scope`, `repo`, `ref`, `commit`,
     `base_commit`, `full` and `extractor` exactly, and adds files.
   - Removed paths may travel in any part.
2. A final `Ingest` with `upload_id` set carries the last files.
   - It applies every staged part plus its own files in one transaction:
     nodes of all parts first, then edges, so edges between parts resolve.
   - It follows the same conflict rules as a single ingest.
   - It removes the upload, and so does any refusal. After a conflict, start
     a new upload from the new base.

Limits and rules:

- The per-ingest limits apply to the whole upload (files, nodes, edges),
  together with 1 GiB of staged JSON and 1000 parts.
- Paths and node keys must be unique across parts.
- An upload belongs to the principal that started it. It is visible only
  while that principal can write the scope, and it expires after an hour.
- `StageIngest` has its own rate limit: 5 per second, burst 200.
- The Codeboard client stages automatically above 32 MiB per message
  (`client.DefaultPartBytes`).
- A missing, expired or foreign upload is `not_found`.

## Responses

Success is an `IngestResponse`: `graph_id`, `state_version`, files, nodes and
edges written or deleted, `edges_unresolved` and `fields_redacted`.

| Connect code | HTTP status (Connect protocol) | Meaning |
| --- | --- | --- |
| `invalid_argument` | 400 | Malformed message, unknown fields, bad compression, or a validation failure (the message says which) |
| `unauthenticated` | 401 | Missing or invalid credential |
| `permission_denied` | 403 | Not a writer on the scope, or the token lacks the required scope |
| `not_found` | 404 | Scope does not exist or is not visible to the caller |
| `aborted` | 409 | `base_commit` is not the graph head, or the graph was built by another extractor. The `codeboard.v1.IngestConflict` detail names the head (`head_commit`) and, in the second case, the `extractor`. Re-extract against the head, or send a full ingest |
| `resource_exhausted` | 429 | Rate limited: retry after the `google.rpc.RetryInfo` detail's delay (also sent as `Retry-After`). Or the body is over the limit |
| `unimplemented` | 404 or 501 | Unknown procedure, or an unsupported compression |

Refusals from authentication and rate limiting happen before the body is
read or decompressed.

Ingests are logged in `code_graph_commits`, attributed to the `api` channel,
the `graph_ingest` tool and the client's `User-Agent`, and audited as
`code_graph.ingest`.

## Generated code

`make generate` runs `buf generate` (buf pinned in the Makefile) with
`protoc-gen-go` and `protoc-gen-connect-go` (pinned in `go.mod`'s `tool`
block) into `internal/rpc/gen/`. Generated files are committed. `make lint`
runs `buf lint`; CI also runs `buf breaking` against `main`. Breaking changes
go in a new package (`codeboard.v2`), not into `v1`.
