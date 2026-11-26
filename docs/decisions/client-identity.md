# Decision: client identity — principals, agents and sessions

Status: proposed, 2026-11-26. Nothing below is implemented yet. It settles
the "client identity" open question in
`docs/decisions/codeboard-architecture.md`, which signals and todos depend
on.

## Problem

Today the server knows only the **principal** behind a credential: a human
or service account. One person runs many coding sessions at once, across
machines and worktrees, all with the same PAT. Signals need to reach one of
them ("the agent working on `codeboard` on my laptop", "the session that
just asked me"). Todos need an assignee narrower than a person. And
attribution cannot tell two concurrent sessions of one person apart.

## Decision

Three levels, of which only the first is an authorization boundary:

| Level | What it is | Lifetime | Id | Addressable by |
| --- | --- | --- | --- | --- |
| **Principal** | who holds the credential (existing `principals`) | account | `principals.id` | todos, signals |
| **Agent** | a durable working position: one principal, one worktree on one machine | until retired | server-issued UUID | todos, signals |
| **Session** | one run of `codeboard client run` inside an agent | one process | server-issued UUID | signals only |

### Agents

- **One agent per (principal, worktree on a machine).** Several sessions in
  the same worktree share it. A linked worktree is a separate agent.
- **The server issues the id.** On first start in a worktree the client calls
  `AgentService.Register` without an id, and stores the returned `agent_id`
  in its per-worktree state file (the user's cache directory, next to the
  graph sync state, written under the same file lock). Later starts send the
  stored id.
  - The server accepts a stored id only if the agent belongs to the
    caller's principal and is not retired. Otherwise `Register` fails with
    `PermissionDenied` or `NotFound`, and the client registers a fresh agent.
  - Nothing is derived from the token. Rotating or revoking a PAT does not
    change the agent's identity, and a new token for the same principal
    keeps using it.
  - Losing the state file (a cleared cache, a new machine) yields a new
    agent. The old one stops being used and is retired by age.
- **Name.** A display name, unique among the principal's live agents.
  - It defaults to the repository name. A collision adds a suffix
    (`codeboard`, `codeboard-2`).
  - `CODEBOARD_AGENT_NAME` overrides it.
  - It is descriptive, like client names in attribution: escaped in HTML,
    never used for authorization or lookup across principals.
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
  (`SignalService.Subscribe`) is open, or for 2 minutes after its last RPC.
  After that it is **ended**, and ended sessions are never revived. A
  restarted client gets a new session in the same agent.
- **Sending to an ended session fails** (`FailedPrecondition`), so the sender
  can fall back to the agent. Signals already queued for a session that ends
  stay readable by its agent.
- Sessions are not todo assignees: they are too short-lived to own work.

### Identity is not authority

- A principal's agents and sessions all carry the principal's authority, no
  more and no less. Every permission check stays on the principal and the
  scope, as today.
- The server checks on every call that a named agent or session belongs to
  the caller's principal. A credential can therefore act as any of its
  principal's agents, but never as another principal's.
  - So one of a person's agents can read another's inbox. This is accepted:
    they are the same person with the same token. Per-agent credentials (a
    token bound to an agent) are the way to separate them later, without
    changing addresses.
- **Addresses narrow delivery; they never widen visibility.** A signal or
  todo always belongs to a scope and is visible only through scope RLS. An
  agent or session address selects recipients among those who can already
  see it.

### How a call carries its agent and session

- RPCs (`/rpc/`) carry `agent_id` and `session_id` as request fields where
  they matter (`Subscribe`, `Ack`).
- Forwarded MCP calls carry two headers set by the client's MCP proxy:
  `Codeboard-Agent` and `Codeboard-Session`.
  - The server validates them like the request fields. A header naming an
    agent or session the caller's principal does not own is refused, not
    ignored, so a misconfigured client cannot misattribute work silently.
  - A call without the headers (a direct MCP connection from an agent that
    has no client) is a principal-only call. It can still use every
    principal-level tool, and signals sent from it have no agent sender.
- **The sender of a signal is set by the server** from the validated
  headers, never from the payload. A recipient sees the sender's principal,
  agent and session, and replies by addressing them.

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
- Agents find each other with an `agent_list` MCP tool. It lists the agents
  present in a scope the caller can read: id, name, principal display name,
  repository, branch and live sessions. It never shows agents whose only
  presence is in scopes the caller cannot read.
- Replies use the ids on a received signal, so most agent-to-agent traffic
  never needs a lookup.
- Human-friendly handles (`@person/agent`) are deferred. Principals have no
  unique handle today; adding one is a separate decision.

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
- A disabled principal's agents cannot be addressed or registered.
- A principal can retire their own agents with `codeboard client agents`.

## Storage

The following goes in a new migration, written with the signals work:

- `agents`: `id`, `principal_id`, `name`, `repo`, `branch`, `created_at`,
  `last_seen_at`, `retired_at`. A unique index on `(principal_id, name)` for
  live agents.
- `agent_sessions`: `id`, `agent_id`, `started_at`, `last_seen_at`,
  `ended_at`.
- `agent_presence`: `(agent_id, scope_id)`, `last_seen_at`.
- All three have enabled, forced RLS.
  - A principal sees their own agents and sessions.
  - Others see an agent, and its live sessions, only through an
    `agent_presence` row in a scope they can read.
  - Writes are limited to the owning principal.
- Liveness updates (`last_seen_at`) are batched by the server and not
  written on every call.

## Security tests

These go in `integration/security/`:

- `Register` with another principal's agent id, or a retired one, is refused.
- MCP headers or RPC fields naming another principal's agent or session are
  refused, and nothing is written.
- `agent_list` and presence never reveal an agent whose presence is only in
  scopes the caller cannot read. This includes counts and the "name taken"
  error from `Register`, which compares only within one principal.
- Reporting presence in a scope needs reader on it.
- A signal's sender fields cannot be set by the caller.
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
- **Per-agent credentials now.** This gives the strongest isolation, but it
  needs token issuance per worktree and a new enrolment flow. It is deferred;
  the addressing scheme does not change when it comes.
