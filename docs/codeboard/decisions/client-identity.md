# Decision: client identity — principals, agents and sessions

Status: accepted, 2026-11-26. It settles the "client identity" open
question in `docs/decisions/codeboard-architecture.md`, which signals and
todos depend on.

Implemented (2026-11-26):

- **Schema:** migration `00015_agents.sql` adds `principals.handle`,
  `released_handles`, `agents`, `agent_sessions` and `agent_presence`, with
  forced RLS and `cb_agent()` (`app.agent_id`).
- **Service:** `internal/agents`.
- **RPC:** `codeboard.v1.AgentService` (`proto/codeboard/v1/agent.proto`).
- **Server checks:** agent credentials are checked on `/rpc` and `/mcp`.
- **MCP tool:** `agent_list`.
- **Client:** registers, sends heartbeats, ends its session at exit and
  provides `codeboard client agents`.
- **Tests:** `integration/security/agents_test.go` and
  `integration/agents_test.go`.

Signals followed the same day:

- **Schema:** migration `00016_signals.sql` adds signals and per-agent
  deliveries, fanned out by `cb_signal_fan_out`, a `SECURITY DEFINER`
  function.
- **Service:** `internal/signals` resolves handles in `to`.
- **MCP tools:** `signal_send`, `signal_inbox` and `signal_ack`.
- **Stream:** `SignalService.Subscribe` and `Ack`.
- **Client:** keeps the stream open and queues deliveries locally, and
  `codeboard client hook` adds them to the session's context.
- **Tests:** `integration/security/signals_test.go`,
  `integration/security/stream_test.go` and `integration/signals_test.go`.

Rules settled while building signals:

- Sending needs writer on the scope.
- A sending agent becomes present in the scope.
- Every unresolvable address fails with the same "no recipient" error, so
  sending reveals nothing about who exists.

The retirement sweep followed (migration `00017_agent_sweep.sql`,
`internal/agents/sweep.go`, `integration/security/sweep_test.go`).

The portal's view of agents and delivery status followed
(`docs/decisions/web-ui.md`, "Live signals and agent activity"; migration
`00026_portal_signal_activity.sql`), with the Helm ingress settings for
long-lived responses (`ingress.streaming`).

Not built yet: todos.

## Problem

Today the server knows only the **principal** behind a credential: a human
or service account. One person runs many coding sessions at once, across
machines and worktrees, all with the same PAT. Signals need to reach one of
them ("the agent working on `codeboard` on my laptop", "the session that
just asked me"). Todos need an assignee narrower than a person. And
attribution cannot tell two concurrent sessions of one person apart.

## Decision

Three levels:

| Level | What it is | Lifetime | Credential | Addressable by |
| --- | --- | --- | --- | --- |
| **Principal** | who holds the credential (existing `principals`) | account | PAT or OAuth token | todos, signals |
| **Agent** | a durable working position: one principal, one worktree on one machine (or one CI pipeline) | until retired | agent credential, issued at registration | todos, signals |
| **Session** | one run of `codeboard client run` inside an agent | one process | none of its own: the agent credential plus a session id | signals only |

- **Scope permissions come from the principal.** Neither an agent nor a
  session ever has more access than its principal.
- **Inboxes are private to the agent.** The agent credential is what keeps
  one of a person's agents out of another's inbox, even though both run
  with the same PAT.

### Agents

- **One agent per (principal, worktree on a machine).** Several sessions in
  the same worktree share it. A linked worktree is a separate agent.
- **The server issues the id and an agent credential.** On first start in
  a worktree, the client calls `AgentService.Register` with only its
  principal credential.
  - The server creates the agent and returns its `agent_id` and an agent
    credential: `cba_` followed by 256 random bits, stored only as a hash,
    like PATs.
  - The client keeps both in its per-worktree state file, mode 0600, in the
    user's cache directory, next to the graph sync state and under the same
    file lock.
- **Re-attaching needs the agent credential, not just the id.** A later
  start presents the stored credential. A principal credential alone can
  create new agents but can never take over an existing one, even one of
  its own principal's.
- **Stale agents are refused, never adopted.** An unknown or retired agent
  credential fails with `Unauthenticated`, with a reason of `agent_unknown`
  or `agent_retired`. A rotated-away credential is no longer stored, so it
  reads as `agent_unknown`. A refused session reads as `session_ended` or
  `session_unknown`.
  - On `/rpc` the reason is a `google.rpc.ErrorInfo` detail (domain
    `codeboard.dev`). On `/mcp` it is a 401 with a `Codeboard-Agent-Error`
    header.
  - The client then registers a fresh agent and logs that it did.
  - It never keeps working under the stale identity, and the server never
    guesses which agent was meant.
- **Both credentials are needed.** Every agent call carries the principal
  credential and the agent credential, and the server checks that they
  belong to the same principal.
  - Revoking a PAT therefore stops its agents until a new PAT is used.
  - The agent's identity survives PAT rotation, because nothing is derived
    from the PAT.
- **Losing the state file** (a cleared cache, a new machine) yields a new
  agent. The old one stops being used and is retired by age.
- **Local threat model.** The agent credential keeps one agent's inbox from
  another agent *through the server*. Processes running as the same OS user
  can read each other's state files. On one machine the boundary between
  agents is the OS user, and Codeboard does not claim more.
- **Name.** A display name, unique among the principal's live agents.
  - It defaults to the repository name, lowercased and restricted to
    `[a-z0-9-]`. A collision adds a suffix (`codeboard`, `codeboard-2`).
  - `CODEBOARD_AGENT_NAME` overrides it.
  - It is the agent part of the handle (see Handles), never used for
    authorization.
- **No machine identity is collected.** No hostname, IP address, username or
  filesystem path leaves the machine (`docs/decisions/client-attribution.md`).
  The worktree is identified only locally, by which state file holds the id.
- **Presence.** An agent reports the scopes it works in: the client's
  default scope, and any it subscribes to signals for. Reporting presence
  in a scope needs reader on it. The server also records the repository and
  current branch, which the client already sends with every ingest.

### Sessions

- **A session is one client process.** `Register` returns a new
  `session_id` every time it is called, so every `codeboard client run`
  starts a session.
- **Liveness.** A session is live while its signal stream
  (`SignalService.Subscribe`) is open, or for 5 minutes after its last RPC.
  Five minutes covers brief network drops and a client restarting its
  stream without keeping ended sessions addressable for long.
  After that it is **ended**, and ended sessions are never revived. A
  restarted client gets a new session in the same agent.
- **Sending to an ended session fails** (`FailedPrecondition`), so the sender
  can fall back to the agent. Signals already queued for a session that ends
  stay readable by its agent.
- Sessions are not todo assignees: they are too short-lived to own work.

### Authority and isolation

- **Scope permissions stay on the principal.** Every read and write check is
  the principal's and the scope's, as today. An agent credential adds
  nothing to them.
- **Agent-private data is isolated by the agent credential, in RLS.**
  - The server sets `app.agent_id` (next to `app.principal_id`) from the
    verified agent credential.
  - Policies on inbox data (signal deliveries and acknowledgements) and on
    session state match on it.
  - An addressed signal is readable only by the agents it was delivered to
    and by its sender.
  - A principal-only call, or another agent of the same principal, sees none
    of it.
- **Fan-out is per agent.** A signal to `@dan`, or a scope broadcast, makes
  one delivery for each matching agent. Each agent reads and acknowledges
  its own copy, so one agent's ack does not mark another's as read.
- **Addresses narrow delivery; they never widen visibility.** A signal or
  todo always belongs to a scope, and only callers who can read the scope
  can be recipients.
- The portal shows a person their agents, sessions and delivery status
  (delivered, acknowledged), not other agents' message bodies.

### How a call carries its agent and session

- Every agent call, RPC or forwarded MCP, carries the principal credential
  as `Authorization: Bearer` and the agent credential as
  `Codeboard-Agent-Token`. The agent id comes from the credential, never
  from a request field.
- Session-level calls also carry `Codeboard-Session`. The server checks that
  the session belongs to the credential's agent and is live. A session id is
  not a secret, so the agent credential carries the authority.
- **Mismatches are refused, not ignored**, so a misconfigured client cannot
  misattribute work silently. This covers an agent credential from another
  principal, a session of another agent, and an ended session.
- A call without an agent credential is a principal-only call, for example a
  direct MCP connection from an agent that has no client.
  - It can still use every principal-level tool.
  - It has no inbox.
  - Signals sent from it have no agent sender.
- **The sender of a signal is set by the server** from the verified
  credentials, never from the payload. A recipient sees the sender's
  principal, agent and session, and replies by addressing them.

### CI and other service principals

CI runs as a **service principal** (`codeboard principal create --kind
service`) holding a service token: a PAT issued to that principal by an
operator. Jobs are short-lived and run in parallel, so they use two kinds of
agent:

- **Enrolled agents, for a stable identity per pipeline.**
  - An operator runs `codeboard client agents enroll --name deploy` with the
    service token, and stores the agent credential it prints as a CI secret,
    `CODEBOARD_AGENT_TOKEN`.
  - The client reads the credential from that variable instead of a state
    file. Every run of the pipeline is then `@ci/deploy-<serial>`, with one
    inbox and one todo assignee across runs.
  - Pipelines sharing the service principal still cannot read each other's
    inboxes.
  - Concurrent runs of one pipeline share its inbox, each as its own
    session.
- **Ephemeral agents, for one-off jobs.** A job with no enrolled credential
  registers with `ephemeral: true`.
  - The agent is retired as soon as its last session ends, not after 90 days.
  - It can send signals and receive replies during the job, and it is left
    out of the retirement metrics.
- **Not decided here:** narrowing service tokens to a list of scopes, so a
  leaked CI secret is worth less than the service principal's full access.
  PATs carry no scope restriction today. That belongs with the token model,
  not with identity.

### Local delivery: which session does a hook belong to?

The MCP tools (`signal_inbox`, `signal_ack`) run inside the client process,
so they always know their session exactly. The hook (`codeboard client
hook`) is a separate, short-lived process, and it has to find the session
whose queue it should drain.

- **Host session id.** Claude Code sets `CLAUDE_CODE_SESSION_ID` in the
  environment of stdio MCP servers (the value at spawn) and of hooks, and
  passes the same value as `session_id` on the hook's stdin. The client
  records it at start in a local session file, under the worktree's state
  directory, alongside its own `session_id` and process id.
  - The hook reads `session_id` from stdin and drains the queue of the
    client session that recorded the same host id.
- **When they diverge.** Hooks see a new id after `/clear`, while the MCP
  server keeps its spawn-time id. After `--continue`, or `--resume` without
  an id, the MCP server may hold the startup id.
  - If exactly one live client session runs in the worktree, the hook
    adopts it and adds the new host id to its file, so later hooks match
    directly.
  - Otherwise the hook delivers only signals addressed to the agent, the
    principal or the scope, which any session of the agent may show. Signals
    addressed to one session wait for `signal_inbox`. Showing them in the
    wrong session would be worse than showing them late.
- **Other agent hosts.** A host that sets no such variable falls into the
  same fallback. A host-neutral `CODEBOARD_HOST_SESSION` can be added if
  another host needs it.
- **The host session id never leaves the machine.** The server has no use
  for it, and it identifies a transcript on disk.
- **Unverified:** whether Claude Code respawns stdio MCP servers on `/clear`
  or resume. This is not documented. If it does, the ids simply match more
  often, and the fallback is unchanged. Check it when building the hook.

### Addressing

- Signal recipients are written as typed ids:
  - `principal:<uuid>`: all of a principal's agents present in the scope;
  - `agent:<uuid>`: one agent's sessions, or its inbox if none is live;
  - `session:<uuid>`: one live session;
  - `scope:<path>`: a broadcast to every agent present in the scope.
  - Each id form has a handle form (below), which is what people type and
    read.
- Agents find each other with an `agent_list` MCP tool. It lists the agents
  present in a scope the caller can read: handle, id, principal display name,
  repository, branch, last seen and live sessions.
  - It never shows agents whose only presence is in scopes the caller cannot
    read.
  - It hides agents idle for more than 7 days unless asked.
- Replies use the ids on a received signal, so most agent-to-agent traffic
  never needs a lookup.

### Handles

Agents have human-friendly handles of the form `@<person>/<agent>-<serial>`,
for example `@dan/codeboard-9f3a1c2e`. The serial plays the role of a gpg key
id: a short fingerprint that tells apart agents whose names look the same.

- **Person:** `org_members.handle`, the person's handle in one
  organization (migration `00048`; it was `principals.handle` until
  [portal-admin.md](portal-admin.md#organizations-and-people)).
  - It is unique across the organization and immutable once set. The same
    handle can belong to different people in different organizations.
  - An agent works in one organization (`agents.org_id`), and its handle is
    read there; a handle never resolves in an organization where its person
    is not a member.
  - It is lowercase ASCII `[a-z0-9-]`, 2–32 characters.
  - It is proposed at provisioning from the IdP username (or the email local
    part), and an administrator can set it. A collision gets a numeric
    suffix, never a silent merge.
  - A released handle is never reissued in its organization, so an old
    address can never reach a new person there. Removing a member releases
    their handle.
- **Agent:** the agent's name, restricted to the same alphabet, 1–32
  characters. It is unique among the principal's live agents.
- **Serial:** the first 8 hex characters of SHA-256 over the agent's
  server-issued id. It is always under 12 characters.
  - It is fixed for the agent's life. Renaming an agent keeps its serial, so
    a rename is visible.
  - Two agents with the same name, for example a retired one and its
    replacement, have different serials.
  - If two of a principal's agents ever share a serial, the newer one
    extends to the first 10 hex characters.
- **ASCII only.** The alphabet rules out homoglyphs: `@dan` and `@dаn` (with
  a Cyrillic а) cannot both exist. Handles are compared byte for byte.
- **Resolving a handle in `to`:**
  - `@dan/codeboard-9f3a1c2e`: the full handle. The serial must match the
    agent the name points to; a mismatch is refused, never redirected. Show
    and copy this form.
  - `@dan/codeboard`: accepted only while exactly one live agent of that
    principal has the name. The reply carries the full handle, so the
    sender sees which agent it reached.
  - `@dan`: the principal, like `principal:<uuid>`.
  - `codeboard-2`, with no person: one of the caller's own agents.
- **A handle is an address, not an authority.** It resolves to an id and
  then follows the same scope RLS. A handle for an agent the caller cannot
  see resolves to "not found", whether or not it exists.
- A serial is a fingerprint for people, not a signature. It proves nothing
  about who sent a signal. Signal authenticity comes from the server setting
  the sender from verified credentials.
  - Agent credentials are bearer secrets, not signing keys.
  - Signatures a recipient could check without trusting the server would
    need a key pair per agent. That is a later option, and it would not
    change handles or addresses.

### Todos

- A todo's assignee is a principal or an agent.
- `todo_claim` from a call with a validated agent assigns the agent;
  without one, the principal.
- Claims stay optimistic (`docs/decisions/codeboard-architecture.md`).

### Attribution

- `memory.Attribution` gains `AgentID`, `AgentName` (a snapshot) and
  `SessionID`.
- Revisions and lifecycle events record the agent name, as they record
  client names now. The ids go to the restricted audit log only.
- Existing rows keep empty values, as with client attribution.

### Retirement

- An agent with no session for 90 days is **retired**. It is hidden from
  `agent_list`, cannot be addressed, and cannot be re-registered. Its row is
  kept, so audit references and todo history still resolve.
- 90 days is a starting value, not a measured one. It is a server setting
  (`CODEBOARD_AGENT_RETIRE_AFTER`).
- **Revisit it with data.** The server records, as metrics:
  - how long agents were idle before they were next used;
  - how many retired agents' worktrees came back as new agents with the
    same name;
  - how many signals and todo claims were waiting on agents idle for more
    than 7, 30 and 60 days.
  If agents commonly come back after long gaps, the window grows. If almost
  none come back after a few weeks, and dead agents hold signals or claims,
  it shrinks.
- **How the sweep runs:** `serve` runs it hourly through
  `cb_sweep_agents`, a `SECURITY DEFINER` function, and `codeboard agents
  sweep` runs it once as the operator. One replica sweeps at a time; the
  others skip.
  - The function fixes its own rules: the session lifetime is constant, and
    the period must be at least 7 days. A caller can therefore never retire
    an agent that has a live session, or one idle for less than a week.
  - Each pass ends sessions whose client stopped without ending them,
    recording them as ended when they lapsed.
  - It retires ephemeral agents with no session left, then agents idle for
    the period with no live session. Each retirement is audited with no
    actor.
- **Metrics on serve's metrics listener:**
  - The first measurement is `codeboard_agent_reattach_idle_seconds`.
  - The second is `codeboard_agent_replaced_retired_seconds`: a new agent
    taking a name the same person's agent had when it retired.
  - The third is `codeboard_agent_signals_waiting{over="7d|30d|60d"}`. Todo
    claims will join it with the todos.
  - Context for all three: `codeboard_agents_live`,
    `codeboard_agents_idle{over=...}`, `codeboard_agents_retired_total{reason}`
    and `codeboard_agent_sessions_lapsed_total`.
  - The gauges are totals across tenants, like pgGraph's status functions.
    They are never shown to users, and the ingress never routes the metrics
    listener.
- Todo claims do not wait for retirement. A todo claimed by an agent idle
  for 7 days goes back to open (settled with the todos design).
- A disabled principal's agents cannot be addressed or registered.
- A principal can list and retire their own agents with `codeboard client
  agents`. Retiring ends the agent and needs only the principal credential,
  because it takes nothing over.
- **Rotating** replaces an agent's credential and keeps its identity. It
  needs the agent's current credential (`codeboard client agents rotate`
  with `CODEBOARD_AGENT_TOKEN`).
  - A principal credential alone cannot rotate. That would hand a PAT
    holder an existing agent's identity, which agent credentials exist to
    prevent.
  - So "revoking" a lost credential means retiring the agent and enrolling
    a new one.

## Storage

The following goes in a new migration, written with the signals work:

- `principals.handle`: unique and immutable once set. A
  `released_handles` table keeps released handles from being reissued.
  Migration `00048` moved handles to `org_members.handle` and gave
  `released_handles` an `org_id`; `principals.handle` is no longer written.
- `agents`: `id`, `principal_id`, `name`, `serial`, `credential_hash`,
  `ephemeral`, `repo`, `branch`, `created_at`, `last_seen_at`,
  `retired_at`.
  - The credential hash is never returned by any query the app role can
    run. Lookup by hash goes through a `SECURITY DEFINER` function, as for
    PATs.
  - A unique index on `(principal_id, name)` covers live agents.
  - A unique index on `(principal_id, serial)` covers all agents.
- `agent_sessions`: `id`, `agent_id`, `started_at`, `last_seen_at`,
  `ended_at`.
- `agent_presence`: `(agent_id, scope_id)`, `last_seen_at`.
- All three have enabled, forced RLS.
  - A principal sees their own agents and sessions (metadata only).
  - Others see an agent, and its live sessions, only through an
    `agent_presence` row in a scope they can read.
  - Writes are limited to the owning principal.
- Liveness updates (`last_seen_at`) are batched by the server and not
  written on every call.

## Security tests

These go in `integration/security/`:

- **Same-principal isolation:**
  - Agent A's credential cannot read, ack or subscribe to agent B's
    deliveries, though both belong to one principal.
  - A principal-only call sees no deliveries at all.
  - The same holds through the replay after a stream reconnect.
- A principal credential alone cannot attach to an existing agent.
- An agent credential presented with another principal's PAT is refused.
- Rotated-away, retired and unknown agent credentials are refused with
  their reason, and nothing is written.
- A session id belonging to another agent, or to an ended session, is
  refused.
- Two enrolled CI agents under one service principal cannot read each
  other's inboxes.
- An ephemeral agent is retired, and unaddressable, once its last session
  ends.
- `agent_list` and presence never reveal an agent whose presence is only in
  scopes the caller cannot read. This includes counts and the "name taken"
  error from `Register`, which compares only within one principal.
- Reporting presence in a scope needs reader on it.
- A signal's sender fields cannot be set by the caller.
- Handles:
  - A full handle whose serial does not match is refused.
  - A short handle that matches several agents is refused.
  - A handle for an agent outside the caller's visible scopes reads "not
    found", exactly like one that does not exist.
  - Non-ASCII and mixed-case handles are rejected at creation.
  - A released principal handle cannot be claimed again.
- Sending to an ended session fails without revealing whether the session
  ever existed under another principal.

## Alternatives considered

- **Derive the agent id from the PAT and a worktree hash.** This is stable
  without server state. But it changes when the token is rotated, it makes
  OAuth sessions (whose tokens rotate constantly) impossible to follow, and
  it sends a function of a filesystem path to the server.
- **Sessions only, with no agent level.** This is simpler, but every restart
  would orphan pending signals and claimed todos. And "the agent on that
  worktree" is the thing people actually want to address.
- **Use the agent host's session id (for example Claude Code's) as the
  session.** It isn't available to every agent host. Codeboard's session has
  to exist before any prompt, when the client connects. It is still used
  locally to route the hook (see below).
- **A shared inbox per principal**, with every agent of a person reading
  every signal. This is simpler and needs no agent credential. It is
  rejected because one person's agents work on unrelated tasks, and service
  principals shared by several CI pipelines would leak between pipelines.
- **Isolation by checking the agent id the client sends, with no agent
  credential.** Any holder of the PAT could claim any of its principal's
  agent ids, so this isolates nothing.
