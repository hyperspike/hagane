# Decision: the portal is a Vue web UI over an OpenAPI API

Status: accepted, 2026-11-27. This replaces the proposal of the same date,
which put a separate Vue UI under `/ui/` beside the server-rendered portal
and had it call Connect-RPC. It supersedes the "no JavaScript at all" rule
of `portal.md`. The portal's sign-in, session and CSRF rules carry over
unchanged.

## Context

`portal.md` chose server-rendered Go templates with no JavaScript, because
nothing in v1 (read, search, review) needed state in the browser. The code
graph changed that:

- **Outputs.** `graphify-parity.md` listed outputs as a gap: no graph
  visualization, no report file, no export. Exploring a graph of thousands
  of nodes needs pan, zoom, layout and filtering in the browser.
- **Richer review.** Graph diffs, pull request impact and upgrade-impact
  views (`reference-graphs.md`) are interactive tables and trees over large
  results.
- **Live data**, later: signals and agent activity arrive as a stream.

Two portals, one rendered on the server and one in the browser, would have
meant two designs, two navigation schemes and every page kept twice. So
the whole portal moves to the browser, except signing in.

## Decision

### One web UI at the portal base path

- **Vue 3, TypeScript and Vite.**
  - The source is in `web/`. Vite writes the build to
    `internal/webui/dist`, which `internal/webui` embeds with `//go:embed`
    under the `webui` build tag.
  - The binary stays one static, `CGO_ENABLED=0` file.
- **Without the tag**, an untagged stub serves a one-page "UI not built"
  notice, as `internal/embeddings/onnx_disabled.go` does for ONNX.
  - Plain `go build`, `go test` and `go vet` never need Node.
  - `make build-ui` runs `npm ci --ignore-scripts` and the Vite build.
  - `make build` adds the tag when `dist/index.html` exists.
  - The Dockerfile has a Node stage, pinned by digest like the others, that
    builds `dist/`. The Go stage copies it in and builds with the tag.
- **URLs.**
  - The UI is served at the portal base path (default `/portal`).
  - It keeps the old portal's URLs, so links in memories, chat and docs
    still work: `/s/<scope>`, `/m/<id>`, `/search`, `/review/<scope>`,
    `/audit/<scope>`, `/members/<scope>`, `/promotions/<id>`, `/account`.
  - The graph pages are new: `/graphs` and `/graph/{report,explore,node,diff,impact,export}`.
- **Serving** (`internal/portal/spa.go`).
  - Built files are served from the embedded tree. Hashed `assets/*` get a
    year of `immutable` caching; `index.html` gets `no-cache`.
  - Any other GET under the base path is a client route. It answers
    `index.html` to a signed-in viewer, and redirects to sign-in with `next`
    otherwise, as the old pages did.
  - Never under the UI: the API, `login`, `logout`, `static/` and
    `account/link/` under the base path. At the root of a hostname, also
    `/rpc/`, `/mcp`, `/oauth/`, `/.well-known/`, `/healthz`, `/readyz` and
    `/welcome`.
  - `index.html` carries `<base href="/__CODEBOARD_BASE__/">`. The server
    replaces it with the base path, so relative asset URLs and the router
    work under any mount point without an inline script.
- **Sign-in stays server-rendered.** Login (token and SSO), the SSO
  callback, logout and Connect SSO are the existing Go handlers.
  - Logout and Connect SSO are plain HTML forms posted from the UI with the
    session's CSRF token.
  - OAuth consent for MCP clients (`internal/auth/oauth`) was never part of
    the portal and is unchanged.

### A spec-first OpenAPI API

- **The contract is `api/openapi.yaml`** (OpenAPI 3.0.3, written by hand).
  It is mounted at `<base>/api/v1`, under the base path, because the
  session cookie's `Path` is the base path.
- **Both sides are generated from it**, and the outputs are committed and
  checked like sqlc's (`make check-generate`, and the `web` CI job):
  - Go: oapi-codegen generates a strict server interface and models in
    `internal/portal/apigen`.
  - TypeScript: openapi-typescript generates `web/src/api/schema.d.ts`,
    which openapi-fetch uses.
- **Graph responses reuse `internal/codegraph`'s Go types** through
  `x-go-type`, so the API and the MCP graph tools return the same JSON.
  - The integration suite validates every API response it receives against
    the spec (kin-openapi), which catches drift between the spec and those
    types.
- **Optional fields are plain values with `omitzero`, not pointers.** A
  field that must tell zero from absent opts out; the community `id`
  parameter is one.
- **Why not Connect-RPC**, which the proposal chose:
  - A REST API with a published spec is what other tools and scripts
    expect, for example curl for an export.
  - It is readable in the browser's network panel.
  - It keeps browser-specific shapes (page views, element trees) out of the
    client protocol.
  - The same service methods back both, so there is still one
    implementation of every rule.
- **Same rule as the portal and MCP.** Every operation runs the existing
  service methods (`internal/memory`, `internal/search`, `internal/codegraph`)
  in the caller's transaction under RLS, and never reads tenant tables
  itself.

### Authentication

- **Session cookie.**
  - The portal session cookie authenticates the UI: `HttpOnly`,
    `SameSite=Lax`, server-side sessions with the same timeouts and
    rotation as before.
  - `GET /session` returns the session's CSRF token. The UI keeps it in
    memory only: never in `localStorage`, `sessionStorage`, cookies or URLs.
    The one value the UI does keep in `localStorage` is the header toggle's
    light or dark theme (`web/src/lib/theme.ts`), which is not a secret.
  - Every state-changing request needs an `X-CSRF-Token` header equal to
    that token, and the `Origin`/`Sec-Fetch-Site` check, or it gets 403
    `csrf`.
  - Only these requests count as a browser review (`memory.AuthPortal`), so
    approval still requires a signed-in person in a browser.
- **Bearer personal access tokens** are accepted for GET requests only:
  reads and exports from scripts.
  - A bearer token is never ambient, so it needs no CSRF token.
  - When an `Authorization` header is present the cookie is ignored, and
    any other method is refused.
  - A bearer request is a PAT request, so it can never approve anything.
  - Service principals can read with a token, but still cannot hold portal
    sessions.
  - Failed tokens spend the sign-in rate limit of the client address.

### Content Security Policy

- **UI responses (`index.html`):**
  `default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self' <IdP origins>`.
  - There is no `unsafe-inline` and no `unsafe-eval`. Vue's runtime-only
    build is used, with templates compiled by Vite.
  - `base-uri 'self'` admits the `<base>` element.
  - `npm run check:dist` fails the build if `index.html` has an inline
    script or style or a `style` attribute.
  - The graph layout runs on the main thread in bounded iterations, so no
    `worker-src` or blob URLs are needed.
- **API responses:** `default-src 'none'; frame-ancestors 'none'; base-uri 'none'`.
- **Server-rendered sign-in pages** keep `portal.md`'s script-free policy.

### Untrusted content is never markup

- Memory text, names, scope paths, graph keys and signatures, and audit
  details are rendered as text.
  - ESLint's `vue/no-v-html` is an error, and CI runs it.
- **Formatted memory text** arrives as an element tree. The server's
  renderer (`internal/portal/render.go`) parses its small Markdown subset
  into a closed set of tags (`p`, `h3`-`h5`, lists, `blockquote`, `pre`,
  `code`, `em`, `strong`, `hr`, `br`, `a`, plus text and an image
  placeholder).
  - `MemoryText.vue` maps each tag to a fixed element.
  - Links keep `portal.md`'s rules: allowlisted schemes only, and
    `rel="noopener noreferrer nofollow"`. The client drops script schemes
    again.
  - Images stay placeholders.

### Graph outputs

- **Report:** `graph_report` as a page, with a download of
  `GRAPH_REPORT.md` (`/graph/report/markdown`) to commit to the
  repository.
- **Explore:** sigma.js over graphology.
  - It opens on the community overview: the largest communities, with the
    edge counts between them (`/graph/communities/overview`,
    `codegraph.Service.CommunityOverview`).
  - From there, communities, node search (by name or meaning) and
    click-to-expand neighbourhoods (`/graph/subgraph`, at most 200 nodes
    per fetch).
  - Paths are highlighted on the canvas.
  - "Draw whole graph" draws the most connected nodes of the whole graph
    (up to 100,000) at positions the graph worker stored
    (`/graph/layout`, `code-graph-layout.md`), with no layout in the
    browser.
  - A table view shows the same nodes and edges, for keyboard and
    screen-reader users.
- **Code search** (`/graph/search`, added 2026-11-28) covers `graph_find`,
  `graph_search` and `graph_grep` (`/graph/nodes`, `/graph/grep`).
  - One box, three modes: names (exact, prefix and substring, then
    typo-tolerant), meaning (symbol embeddings) and text (stored source,
    literal or RE2, optionally case-sensitive, under a path).
  - One repository at a chosen branch, or every repository of a scope at
    its default branch. The page asks each repository in turn, at most 10;
    there is no scope-wide endpoint. Each repository's error, such as a
    scope that stores no source, shows in its own section.
  - Results link to the node's page.
  - On graph pages the top search box searches code in that graph's scope
    and repository; elsewhere it searches memories, as before.
- **Node, diff and impact views** cover `graph_node`, `graph_affected`,
  `graph_source`, `graph_diff` and `graph_impact`.
  - The pull request view compares a synced head branch's graph with its
    base. The server stores no pull request metadata (`pr-impact.md`), so it
    lists branches, not pull requests.
- **Fetching dependencies** (added 2026-11-30): each repository on the
  Code graphs page has a "Fetch dependencies" switch, off by default, over
  `POST /graphs/fetch-dependencies` (`reference-graphs.md`, "What triggers
  a fetch"). Maintainers of the scope get the switch; other viewers see
  whether the repository's dependencies are fetched. The setting is the
  repository's, so each branch's `Graph` carries the same
  `fetch_dependencies`. Tested in `e2e/tests/portal.spec.ts`,
  `integration/fetchdependencies_test.go` and
  `integration/security/fetchdependencies_test.go`.
- **Advisories** (`/graph/advisories`, added 2026-11-29) list the OSV
  advisories `graph_advisories` matches to the repository's dependencies
  (`dependency-advisories.md`), worst first: a card per advisory and
  dependency version with its severity, level (reachable, imported,
  pinned), aliases, the version and where it came from, the fixed
  version, why it went no further, and for reachable matches the code
  reaching it, linked to its node. Level buttons and a text box filter in
  the browser. Advisory summaries are third-party text, shown as text.
  Tested in `e2e/tests/advisories.spec.ts` (including a summary holding
  markup) and `integration/portal_advisories_test.go`.
- **Exports** (`/graph/export`) stream a whole graph inside one read-only
  snapshot (`codegraph.Service.Export`, which pages by key). Writers are in
  `internal/codegraph/export`:
  - **GraphML** (graph tools such as Gephi and yEd);
  - **Cypher** (a Neo4j script, every literal through one escaping
    function);
  - **node-link JSON** (networkx);
  - **an Obsidian vault**: a zip with one note per file, its symbols, and
    wikilinks along dependencies, with every path segment sanitised;
  - **SVG** and **JSON Canvas** drawings at the stored layout
    (`code-graph-layout.md`);
  - **a Markdown wiki**: a zip of articles from `index.md`, one per
    community and one per top hub, joined by relative links, as graphify's
    wiki export is. Paths are generated from numbers and sanitised names.
  - Synthetic edges and nodes (similarity, co-change, groups) are left out
    unless asked for.
  - Exports stop at `ExportMaxNodes` (default 500,000) and say so in the
    file.

### Live signals and agent activity

Added 2026-11-28. This resolves the streaming open question.

- **What a person sees.** `client-identity.md` keeps inboxes private to the
  agent: "The portal shows a person their agents, sessions and delivery
  status (delivered, acknowledged), not other agents' message bodies."
  - **Agents** (`GET /agents`): your own, with repository, branch, live
    sessions and last seen; or, with `scope`, the agents present in a scope
    you can read, as `agent_list` lists them.
  - **Delivery status** (`GET /signals/deliveries`): for each signal
    delivered to one of your agents, who sent it, the scope, the agent, how
    it was addressed, and whether the agent acknowledged it. Never the
    subject or body.
  - **No acknowledging from the portal.** An acknowledgement removes the
    signal from the agent's inbox; doing that for an agent that never read
    it would hide the signal from the only reader allowed to see it.
- **How the database decides.** Deliveries' RLS (00016) is unchanged: a
  principal-only call still sees none. `cb_portal_deliveries` (migration
  00026) is a `SECURITY DEFINER` function that returns the metadata columns
  only, and only:
  - when `cb_auth_method()` is `portal` and no agent acts (`cb_agent()` is
    null);
  - for deliveries to the caller's own agents;
  - in scopes the caller can still read;
  - of signals from the last 30 days (the longest TTL).
- **Browser sessions only.** A personal access token is what every one of a
  person's agents holds, so a bearer request gets 403 on delivery status
  and the stream. The function refuses the same at the database. Listing
  agents works with a token.
- **Server-Sent Events, not polling.** `GET /signals/stream` is a
  `text/event-stream` for `EventSource`.
  - **A GET that changes nothing.** `EventSource` sends the cookie
    same-origin and cannot set headers, so the stream needs no CSRF token.
    It fits `connect-src 'self'` and needs no other CSP change.
  - **Why not polling.** Polling would extend the session's idle timeout
    for as long as a tab is open. It also adds a request per tab every few
    seconds, and it is never as quick. WebSockets would add an upgrade path
    through every proxy for one-way data.
  - **It reuses the signal hub.** A wake-up carries nothing. Every read is
    the caller's own query in their transaction, so the listening
    connection never decides visibility.
  - **Events.**
    - `delivery`: a new one carries `id: <seq>`. A later acknowledgement
      repeats it without an id, found by re-reading the newest 50 at each
      heartbeat.
    - `agents`: the person's agents, at the start and when they change.
    - `heartbeat`: every 25 s.
    - `end`: with a reason, `lifetime`, `draining` or `session`.
  - **Resuming.** The page lists the newest deliveries and opens the stream
    with `after=<cursor>`. `EventSource` reconnects with `Last-Event-ID`,
    which wins over `after`. With no cursor, the stream starts at now.
- **Bounded and tied to the session.**
  - **Lifetime.** A stream ends after 10 minutes (`StreamLifetime`), and
    the browser reconnects, so no connection outlives a deploy or a proxy
    limit for long. The server lifts its 60 s write timeout for that
    connection alone, up to the lifetime.
  - **Drain.** When the server drains (`signals.ErrDraining`), open streams
    get `end: draining` and new ones 503.
  - **Session checks.** Every heartbeat, and every wake-up before anything
    is sent, re-reads the session without touching it. Sign-out on any
    replica, idle or absolute expiry, or a disabled principal therefore end
    the stream with `end: session` within a heartbeat. Sign-out on the same
    replica ends it at once.
  - **Idle timeout.** Neither the stream nor `EventSource` reconnecting it
    extends the session's idle timeout. An open tab is not a person.
  - **Cap.** A session holds at most 4 streams at once
    (`MaxStreamsPerSession`). The next gets 429 `rate_limited`.
- **The UI.**
  - **Activity page** (`/activity`): your agents and the delivery table.
  - **Navigation.** A live dot shows while the stream is open. After the
    page has been visited, the stream stays open, and a count shows new
    deliveries.
  - **A refused stream** (signed out, the cap, a restart) pauses with a
    Reconnect button. `end: session` goes to sign-in.
  - **Text only.** All signal metadata is rendered as text.
- **What a proxy needs.** No buffering, and a read timeout above the 25 s
  heartbeat (an hour is ample).
  - The stream sends `X-Accel-Buffering: no` for nginx.
  - **Helm.** With an ingress-nginx class, the chart's `ingress.streaming`
    (default on) adds `proxy-buffering: "off"`,
    `proxy-request-buffering: "off"` and 3600 s read and send timeouts.
    Values in `ingress.annotations` win. ingress-nginx's 60 s default read
    timeout is above the heartbeat, but its buffering is configurable per
    cluster.
  - **Traefik** (the chart's default class) needs no annotations. It
    flushes `text/event-stream` at once, and its entry points have no write
    timeout by default. Traefik v3's entry point `readTimeout` (60 s by
    default) is meant for reading the request. If streams drop after 60 s
    behind Traefik, raise
    `entryPoints.<name>.transport.respondingTimeouts.readTimeout` in
    Traefik's own configuration, which the chart does not manage. This was
    not tested against a live Traefik.
  - **The LAN proxy** (`deploy/lan`) already had buffering off and 1 h
    timeouts for `/rpc` streams.

### Dependencies are few and checked

- **Runtime:** `vue`, `vue-router`, `openapi-fetch`, `graphology`,
  `graphology-layout`, `graphology-layout-forceatlas2` and `sigma`, all MIT.
  There is no state library; a small reactive store holds the session.
- **Pinned and audited.**
  - Versions are exact, with a committed lockfile.
  - `npm ci --ignore-scripts` is used everywhere.
  - The `web` CI job runs `npm audit --audit-level=high` and an allowlist
    licence check.

## Alternatives

| Option | Why not |
| --- | --- |
| Keep server-rendered pages and add a separate `/ui/` (the proposal) | Two portals to design, secure and keep in step |
| Connect-RPC for the UI (the proposal) | See above: a published REST spec serves scripts and other tools too |
| Code-first OpenAPI (huma) | A framework dependency, and the spec becomes a by-product rather than the contract |
| Generate OpenAPI from the protos | The REST shapes would follow the client protocol's |
| htmx | Cannot lay out a graph or hold a stream |
| A separate SPA deployable | A second image and a CORS surface, against the one-binary rule |
| Bearer tokens in browser storage | Readable by any injected script |

## Security tests

These live in `integration/security/`, as `make test-security` runs them:

- **Session properties:** the portal's existing guarantees, now checked
  through the API. Hierarchy visibility, indistinguishable 404s, a removed
  member losing access on the next request, stored XSS, session fixation,
  timeouts and rotation, a disabled principal, and the approve and
  promotion flows.
- **CSRF:** a missing or wrong `X-CSRF-Token`, another session's token, or
  a cross-site `Origin` or `Sec-Fetch-Site` is refused, and nothing
  changes.
- **Bearer tokens:** they read, but cannot write even with a cookie and a
  CSRF header alongside. A bad bearer token does not fall back to the
  cookie.
- **RLS on graph endpoints and exports** across tenants.
- **Fallback boundaries:** the UI never answers for the API or the
  server's other surfaces, and UI responses carry the CSP.
- **Contract:** every API response validates against the spec, and every
  event of the activity stream against its event's schema.
- **Signals and activity** (`portal_activity_test.go`):
  - Delivery status reaches only the recipient's own person, through the
    list and the stream. It is never seen by another reader of the scope,
    another scope, the sender, another tenant or a cascading owner, and
    never carries the text.
  - It follows scope access, and reports acknowledgements live.
  - Bearer tokens get 403 even beside a cookie.
  - Under raw SQL, the function answers only a portal call with no agent.
  - The stream ends at sign-out (here and on another replica), at idle and
    absolute expiry, for a disabled principal, at its lifetime and on
    drain.
  - It never extends the session, and the per-session cap holds.

The Playwright suite (`make test-e2e`) runs against the built UI and fails
on any `securitypolicyviolation`.

## Open questions

- **Binary size.** Track what `dist/` adds to the tagged binary.
- **Very large graphs**: resolved by a layout the graph worker stores
  (`code-graph-layout.md`); the whole-graph view draws up to 100,000
  nodes.
