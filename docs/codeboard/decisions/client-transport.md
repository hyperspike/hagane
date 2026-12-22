# Decision: client ↔ server transport

Status: accepted, 2026-11-26. Implemented the same day:

- `GraphService/Ingest` and the `/rpc/` stack (`internal/rpc`,
  `proto/codeboard/v1/`);
- `AgentService`;
- `SignalService`: Subscribe and Ack. The `LISTEN` hub is in
  `internal/signals/hub.go`.

Implementation notes:

- The stream handler lifts the server's read and write timeouts for its
  connection.
- Each wake-up re-reads the subscriber's inbox through RLS. A heartbeat
  every 25 s also re-reads it and keeps the session live.

Still to do: the longer ingress read timeout for `/rpc` in the Helm values.

The Codeboard client (`docs/decisions/client.md`) talks to the server in three
ways:

| Traffic | Shape | Today |
| --- | --- | --- |
| Graph ingest, one per commit | unary, up to 64 MiB decoded | `GraphService/Ingest` under `/rpc/` (`internal/rpc`); it replaced `POST /api/v1/graph/ingest` |
| Forwarded agent tools | unary | `/mcp`, streamable HTTP (`internal/client/mcpproxy.go`) |
| Signal delivery | server push, long-lived | not built |

This decision covers the first and third. The second stays MCP.

## Decision

Client-to-server RPC uses **Connect-RPC** with protobuf schemas. It is
mounted on the existing `net/http` mux, so the server keeps a single listener
and a single middleware stack.

The implementation uses **connect-go v2** (`connectrpc.com/connect/v2`,
v2.0.2), not v1. v2 is the current major version: its generated code has
plain `func(ctx, *Req) (*Res, error)` signatures, its `ErrorWriter` lets HTTP
middleware answer in the caller's protocol, it enforces the decompressed-size
limit while inflating, and it never serializes an error message that was not
written on purpose (`connect.NewError`). Handlers are registered on a
`connect.Server` and mounted with `connecthttp.Mount`.

### Services

- `codeboard.v1.GraphService`
  - `Ingest(IngestRequest) returns (IngestResponse)`: unary. It replaces
    `POST /api/v1/graph/ingest` with the same fields and the same semantics.
- `codeboard.v1.AgentService` (added with `docs/decisions/client-identity.md`):
  registration, heartbeats, session end, credential rotation, and listing
  and retiring your own agents. Agent calls carry `Codeboard-Agent-Token`
  and `Codeboard-Session` next to the bearer credential.
- `codeboard.v1.SignalService`
  - `Subscribe(SubscribeRequest) returns (stream SignalEvent)`: server
    streaming. The request carries the agent id, the scopes and a resume
    cursor (the last signal id seen).
  - `Ack(AckRequest) returns (AckResponse)`: unary.
- Agents still send, read and acknowledge signals through the MCP tools
  `signal_send`, `signal_inbox` and `signal_ack`. These RPCs are only for the
  client's own connection.

There is no bidirectional streaming. That keeps every call usable over
HTTP/1.1.

### Mounting and protocols

- Handlers are mounted under one prefix, `/rpc/`, with `http.StripPrefix`. The
  client's base URL is `<server>/rpc`.
  - Procedures are `/rpc/codeboard.v1.GraphService/Ingest` and so on.
  - The Helm ingress needs only one new path. Note that it does not route
    `/api/` today.
- The server accepts all three protocols Connect handlers speak: Connect, gRPC
  and gRPC-Web. Codeboard's own client uses the Connect protocol.
  - The Connect protocol works over HTTP/1.1 and HTTP/2, including server
    streaming, so it passes through HTTP/1.1-only proxies and the current
    ingress.
  - Third-party gRPC tooling (grpcurl, generated clients in other languages)
    works where HTTP/2 reaches the server.
  - Unary Connect calls accept `application/json`, so `curl` still works for
    debugging.
- Each RPC goes through the same wrappers as the other routes:
  - `s.ready.gate` (readiness);
  - the existing `auth.Authenticator` chain: PATs, OAuth access tokens and
    the same principal in the request context;
  - the per-principal rate limiter;
  - auth-failure recording.
  - These run as HTTP middleware around the Connect handler, not as Connect
    interceptors, so there is one implementation to secure and test.

### Limits and errors

- Ingest: `connecthttp.WithReadMaxBytes` is set from
  `server.Options.MaxIngestBytes` (64 MiB). gzip is Connect's built-in
  compression, so the hand-rolled `Content-Encoding` handling goes.
- The HTTP statuses used today map to Connect codes:

  | Today | Connect code | Error detail |
  | --- | --- | --- |
  | 401 | `Unauthenticated` | |
  | 403 | `PermissionDenied` | |
  | 400 (validation) | `InvalidArgument` | |
  | 409 stale base or extractor mismatch | `Aborted` | `IngestConflict{head_commit, extractor}` |
  | 429 with `Retry-After` | `ResourceExhausted` | retry delay |

- The client's conflict handling (adopt, rebase onto an ancestor head, or
  skip) is unchanged; it reads the detail instead of a 409 body.

### Signal stream

- **Fan-out:** each replica holds **one** dedicated `LISTEN` connection and
  fans events out to its open streams in process. Streams never hold a pool
  connection.
- **Authorization:** the `NOTIFY` payload is an opaque signal id and nothing
  else. That connection sees every tenant, so the payload never carries
  content or scope names.
  - Before sending a signal on a stream, the server reads the row with an
    RLS-bound query as the subscriber.
  - A signal the subscriber cannot see is dropped silently.
- **Durability:** signals are rows, and the stream is only a wake-up.
  - On reconnect, the client resumes from its cursor, and the server first
    replays unacknowledged rows after the cursor.
  - A dropped stream loses nothing.
  - The client queues delivered signals locally for `codeboard client hook`.
- **Keepalive:** the server sends a heartbeat event every 25 s. That is under
  common proxy idle timeouts (60 s in ingress-nginx); the Helm values add a
  longer read timeout for `/rpc/`.
- **Draining:** at SIGTERM, when readiness fails, the server ends streams with
  `Unavailable`. Clients reconnect with jittered backoff and land on another
  replica.

### Schemas and generation

- Protobuf sources live in `proto/codeboard/v1/`, with `buf.yaml` and
  `buf.gen.yaml` at the repository root.
- `protoc-gen-go` and `protoc-gen-connect-go` generate code into
  `internal/rpc/gen/`. `make generate` runs `buf generate` alongside sqlc, and
  generated files are committed, as sqlc output is.
- `make lint` runs `buf lint`, and CI runs `buf breaking` against `main`
  (`make buf-breaking`; skipped while `main` has no `proto/`). Breaking
  changes go in a new package (`codeboard.v2`), not into `v1`.
- Protobuf types stay in the transport layer. `internal/codegraph` and the
  coming signal service keep their Go types, and `internal/rpc` converts
  between them.

### Migration (done)

- `POST /api/v1/graph/ingest` and `internal/graphapi` were never in a
  release, so they were removed when the client switched to
  `GraphService/Ingest`, with no deprecation period.
- `docs/code-graph-api.md` is rewritten around the proto.
- The ingest tests (`integration/graphrpc_test.go`) and
  `integration/client_test.go` use the RPC client.

### Discovery

- The client is given the server URL explicitly, as it is today. It sends its
  token only to that URL.
- A `/.well-known/codeboard` document on an organization's domain (server URL
  and supported API versions) is the planned way to find a server. It relies
  on DNS and TLS trust and works across networks.
- **No gossip, and no mDNS by default.** See Alternatives.

## Security tests

These belong in `integration/security/` and run with `make test-security`.
The first two are in `integration/security/rpc_test.go`; the rest arrive with
`SignalService`.

- RPCs without a credential, with a revoked or expired one, and with a
  credential that cannot write the scope.
- A body over the decoded limit, including a gzip bomb (Connect and
  gRPC-Web), and an unauthenticated bomb, refused before decompression.
- **Stream isolation:** a subscriber to scope A never receives, or learns the
  existence of, a signal in scope B, including through the replay that runs
  after a reconnect.
- **Cursor tampering:** a cursor pointing into another tenant's ids reveals
  nothing.
- The `NOTIFY` payload never contains anything but an id.

## Consequences

- New dependency: `connectrpc.com/connect/v2`.
  `google.golang.org/protobuf` and `google.golang.org/genproto/googleapis/rpc`
  (for `google.rpc.RetryInfo`) were already in the module graph and become
  direct.
- New tools, so `make generate` needs nothing else installed:
  - `protoc-gen-go` and `protoc-gen-connect-go` are pinned in `go.mod`'s
    `tool` block. They come from the same modules as the runtimes the
    generated code links against, so they cannot drift from them.
  - buf is pinned in the Makefile (`BUF_VERSION`) and run with `go run`,
    like sqlc. In the `tool` block its dependencies would join the server's
    module graph; buf v1.75.0 alone would have pulled in a protobuf release
    candidate and dozens of indirect modules.
- The Helm ingress gains the `/rpc` path. The longer read timeout comes with
  `SignalService`, the first long-lived call; ingress timeouts are set per
  controller, not portably per Ingress. The service, port and network policy
  are unchanged.
- Metrics label every `/rpc/` request as the route `/rpc`, so unknown paths
  cannot add labels.
- The portal could call these services from the browser over the Connect
  protocol later, but nothing here depends on that.

## Alternatives considered

- **grpc-go (`google.golang.org/grpc`):**
  - It needs HTTP/2 end to end. That means gRPC backend settings on the
    ingress and failures behind HTTP/1.1-only corporate proxies.
  - It brings its own server, so authentication, rate limiting, readiness and
    auth-failure recording would be reimplemented as interceptors next to the
    HTTP versions the security tests already cover.
  - Connect speaks the gRPC protocol anyway, so gRPC clients are not lost.
- **JSON over HTTP plus Server-Sent Events:**
  - It is the smallest change and would work.
  - Rejected because ingest and signal payloads are the client's main contract
    with the server and will be versioned and checked for breaking changes;
    protobuf with `buf breaking` does that mechanically.
- **WebSockets:** bidirectional, which nothing needs. It also has worse
  support in proxies than streamed HTTP responses, and there is no schema.
- **MCP `subscriptions/listen` (2026-07-28):**
  - `/mcp` is stateless and faces agents (`docs/decisions/mcp-sdk.md`).
  - Signal delivery is a long-lived, resumable stream per client with cursors.
    Putting it on MCP would tie it to resource-subscription semantics and to
    the SDK's support for stateless streaming.
- **Gossip (memberlist/serf):**
  - Between server replicas it duplicates `LISTEN/NOTIFY`, and Postgres is the
    source of truth.
  - Between clients it bypasses forced RLS, the audit log and PAT scoping. It
    also lets any host on the network inject signals into an agent's context,
    which is a prompt-injection path.
  - Making it safe needs mTLS and server-issued identities, which puts the
    server back in the loop.
  - Clients in one repository on one machine already coordinate through the
    state-file lock. Any further local coordination uses a Unix socket under
    `$XDG_RUNTIME_DIR`.
- **Zeroconf/Bonjour (mDNS):**
  - Multicast does not cross Kubernetes or cloud networks, which is the main
    deployment.
  - Any host on the LAN can answer for `_codeboard._tcp`. A client that sends
    its token or graph extractions (which reveal source structure) to whoever
    answers leaks both.
  - If it is added later for local development:
    - it is off by default;
    - the server advertises only in dev mode;
    - a discovered server is shown to the user and never selected on its own;
    - TLS is required;
    - discovery never changes the URL a token is bound to.
