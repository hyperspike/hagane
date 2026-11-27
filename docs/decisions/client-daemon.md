# Decision: a per-user client daemon with stdio shims

Status: proposed, 2026-11-27. Nothing is built yet. It extends
[the client](client.md) and [agent identity](client-identity.md), and
changes neither the server nor the RPC and MCP protocols.

## Context

Today every coding session runs the whole client. A session's MCP
configuration starts `codeboard client run`, and that process:

- watches the worktree's git directory and syncs its graph;
- registers a session for the worktree's agent and holds that session's
  signal stream;
- lists the server's tools and serves them on stdio.

That is correct by design. Sessions in one worktree share an agent, and a
file lock on the sync state serializes their syncs (`client.md`, "One sync
at a time per graph on a machine"). Some work is duplicated per session,
though, and syncing stops when no session is open:

- **Watchers and polls.** N sessions in a worktree mean N fsnotify watchers
  and N 30-second polls. Each commit wakes all of them, and all but one find
  the work done once the lock is released.
- **Startup.** Every session lists the server's tools and resources before
  it can serve. Claude Code may also start a new server on `/clear` or
  resume, which `client.md` still lists as an open question.
- **Connections.** Each process opens its own TLS connection to the server.
- **No session, no sync.** Commits made outside a coding session (in a
  terminal or an IDE) reach the graph only when the next session starts.
  `codeboard client watch` fills that gap, but as a separate process the
  user has to run themselves.
- **Configuration per session.** Each session's environment carries the
  server URL, the scope, the CA file and the token. Running the client from
  Claude Code exposed how fragile that is: an `ENOENT` because the binary
  was not on Claude Code's `PATH`, and the CA file and token to get right in
  every registration.

## Proposal

Split the client in two:

- **A long-running daemon per OS user, `codeboard client daemon`.** It owns
  the watchers, syncs, server connections, sessions and signal streams for
  every worktree it serves.
- **A thin shim per session, `codeboard client shim`.** It is what the MCP
  configuration starts. It connects to the daemon's Unix socket, says which
  worktree and session it is, and then relays bytes between stdio and the
  socket.

`codeboard client run` stays as it is and remains the fallback (see
"Compatibility").

### Decisions

- **The socket speaks MCP.** After a one-line JSON preamble, the shim relays
  its stdio unchanged and the daemon runs one MCP server per connection.
  - So the shim has no MCP code, and the daemon's MCP server is the proxy
    that exists today (`mcpproxy.go`), started per connection instead of per
    process.
  - The preamble carries:
    - the protocol version;
    - the shim's working directory, from which the daemon finds the
      repository;
    - `CLAUDE_CODE_SESSION_ID`;
    - the settings the shim's environment had: `CODEBOARD_SERVER`,
      `CODEBOARD_SCOPE`, `CODEBOARD_REPO`, `CODEBOARD_CA_FILE`,
      `CODEBOARD_TOKEN` and the agent variables.
  - The daemon answers with one line (accepted, or refused with a reason),
    then the MCP stream starts.
- **The per-repository configuration keeps working.** Each connection brings
  its own server, scope and token, so a `.mcp.json` written for `client run`
  needs only its command changed.
  - The daemon keys server connections by (server URL, CA file, token
    fingerprint), so two repositories on one server with one token share a
    connection, and different tokens never share one.
  - When the shim has no `CODEBOARD_TOKEN`, the daemon uses a default from
    its own configuration (see "Configuration"). A registration can then
    hold no secret at all. That is optional, not required.
- **Sessions keep their meaning: one per shim connection.** Today a session
  is one client process (`client-identity.md`, "Sessions").
  - Under the daemon it becomes one shim connection. The daemon calls
    `AgentService.Register` with the worktree's stored agent credential for
    each connection, which returns a new session as it does today.
  - Each session keeps its own signal stream, because the server's liveness
    rule (live while its stream is open) is per session. The daemon cannot
    merge them into one stream per agent without a protocol change, and the
    saving would be small. The streams share one HTTP/2 connection instead.
  - When a shim disconnects, the daemon closes that session's stream. The
    server ends the session after 5 minutes, as it does for an exited
    process.
- **One watcher per worktree, kept while anyone needs it.** The daemon
  starts a worktree's watcher on its first shim and keeps it while shims are
  attached.
  - `codeboard client daemon add DIR` adds a worktree to a persistent watch
    list, so its graph syncs with no session open. `remove DIR` and `list`
    manage the list. It replaces a separate `client watch` process.
  - The sync state files, their locks and the agent state files stay
    exactly where they are, so a daemon, a `client run` and a `client sync`
    can run side by side; the lock still serializes them.
- **The daemon caches the server's tool and resource lists** per server and
  principal. It refreshes them on the server's `listChanged` notifications
  and on reconnects, so a new session starts serving at once.
- **Hooks are unchanged.** `client hook` and `client hook-guard` already read
  per-worktree files under `~/.cache/codeboard/sessions/<worktree>/` (the
  inbox and the guard status), never the client process. The daemon writes
  the same files.
- **Starting the daemon: by the first shim, or by a service unit.**
  - If its socket refuses connections, a shim takes an OS lock on
    `daemon.lock` (so two shims cannot both start one), starts
    `codeboard client daemon` detached, and waits up to 5 seconds for the
    socket.
  - A daemon started by a shim exits after 30 minutes with no shims attached
    and an empty watch list. `--linger` changes the delay, and 0 means never.
  - For syncing without sessions, the client guide will ship a systemd user
    unit and a launchd agent that run it with no idle exit. A watch list
    implies this; the guide says so.
- **Upgrades replace the daemon only when it is idle.** The preamble carries
  the shim's version, and the daemon reports its own in the reply.
  - If the shim is newer, it asks the daemon to drain. When no other shim is
    attached, the daemon finishes any in-flight sync, exits, and the shim
    starts the new binary.
  - If other shims are attached, the shim runs in process this time (as
    `client run` does) and logs why, rather than cutting other sessions off.
    The daemon drains when its last shim leaves.
  - An older shim connecting to a newer daemon that refuses its protocol
    version also falls back to running in process.
- **A daemon crash ends its sessions' MCP connections.** Every shim exits,
  and the agent host shows the server as failed until it reconnects (`/mcp`
  in Claude Code). Reconnecting starts a new daemon.
  - A shim does not reconnect behind the host's back, because the MCP
    session state (initialization and subscriptions) lived in the daemon.
  - Isolating sessions from each other's crashes is the main thing given up;
    see "Costs".

### Security

- **The socket is reachable only by the same OS user.**
  - It lives in a 0700 directory: `$XDG_RUNTIME_DIR/codeboard/` on Linux,
    or the user cache directory on macOS, kept short because macOS limits
    socket paths to 104 bytes.
  - The socket itself is 0600.
  - The daemon also checks the connecting process's uid (`SO_PEERCRED` on
    Linux, `getpeereid` on macOS) and closes the connection on a mismatch.
- **This is the boundary `client-identity.md` already states.** "Processes
  running as the same OS user can read each other's state files". A
  same-user process could read the agent state files today, so a socket it
  can connect to adds no new access.
- **The preamble may carry a token.** It stays on the socket, as it would in
  the environment of the process it replaces. The daemon keeps tokens in
  memory only, never logs them, and logs fingerprints instead.
- **No network listener.** The daemon never listens on TCP, loopback
  included (see "Alternatives").

### Configuration

- **The daemon reads the same variables as `client run`,** from its own
  environment. They are defaults for shims whose preamble leaves them out.
- **`codeboard client daemon --config FILE`** (default
  `~/.config/codeboard/client.json`) can set the defaults and the watch
  list. A token in that file must be mode 0600 or the daemon refuses to
  start.
- **`CODEBOARD_CLIENT_DAEMON=off`** in a shim's environment makes it run in
  process without trying the daemon. That keeps the current behavior one
  variable away.

### Compatibility

- **`client run` keeps working** and is what the guides keep documenting
  until the daemon has been used for a while. The shim's fallback is
  `client run`'s code path in the same binary, so there is one
  implementation of the proxy and the sync.
- **Mixed setups work.** One repository under the daemon and another under
  `client run`, or a daemon beside a manual `client sync`, coordinate
  through the existing locks and state files.
- **No server change.** Sessions, agents, signals and ingests are used as
  they are today.
- **Windows** has neither Unix sockets for this nor the uid checks. There
  the shim always runs in process, until named pipes are worth doing.

## Costs

- **A shared failure domain.** A daemon bug or crash takes down every
  session's Codeboard tools at once, where today it takes one. The fallback
  and the crash behavior make that visible and recoverable, not
  impossible.
- **A lifecycle to own.** Auto-start races, stale sockets, idle exit,
  drains on upgrade and service units are all new code that `client run`
  does not need.
- **Version skew.** Two binaries' versions now matter at once. The preamble
  and the drain-or-fallback rule keep it safe, at the price of sometimes
  running in process.
- **Harder debugging.** Logs for every session go to one place: the daemon's
  stderr or the journal. Each log line needs the session and worktree on
  it.

## Benefits

- **One watcher and one poll per worktree**, however many sessions are open.
- **Sessions start serving immediately**, from cached tool lists, which
  matters most if Claude Code starts servers again on `/clear` or resume.
- **Graphs stay current without a session open**, through the watch list,
  with no separate process to remember.
- **Fewer connections:** one HTTP/2 connection per server and token, which
  carries every session's calls and signal streams.
- **Optionally, no token in agent-host configuration**, when the daemon's
  configuration holds the default.

## Alternatives

- **Keep one client per session (today).** It is correct, simple and
  isolated. Its costs grow with sessions per worktree, and it cannot sync
  without a session. It is the fallback either way.
- **Leader election among session clients.** The first client in a worktree
  serves the others over a socket and hands over when it exits. That gives
  no new process kind, but handover in the middle of an MCP session is
  harder than a daemon's whole lifecycle, and it still cannot sync with no
  session open. Rejected.
- **The daemon serving MCP over loopback HTTP, with no shim**
  (`claude mcp add --transport http codeboard http://127.0.0.1:PORT/mcp`).
  It needs no shim and no stdio, but it loses what the shim provides:
  - the session's working directory, so it can't tell which repository the
    session is in;
  - the session ID that the hooks are keyed by.

  Loopback TCP is also reachable by other users on the machine, so it would
  need its own credential, and that credential would sit in the agent
  host's configuration. Rejected for agent hosts. A local HTTP listener may
  still suit tools that are not agent hosts.
- **systemd socket activation only.** It gives clean lifecycle on Linux but
  nothing on macOS, and it still needs the shim. The service units are
  offered on top of auto-start instead.

## Before building

- **Measure the problem.** Record the following, then compare the daemon
  against the same numbers before merging it:
  - the resident memory of an idle `client run`;
  - session start time (process start to the first `tools/list` served);
  - wakeups per commit, with 1, 3 and 10 sessions in one worktree.

  If several sessions per worktree turn out to be rare, the watch list
  alone, which a single `client watch` can provide, may be the only part
  worth building.
- **Check Claude Code's behavior** on `/clear`, resume and subagents: whether
  each starts a new stdio server. That decides how much faster startup is
  worth.
- **Decide the log destination.** The options are the journal, a rotating
  file in the cache directory, or both.

## Not in scope

- Sharing one daemon between OS users, or across machines.
- Any change to the server, the RPC protocol or the MCP tools.
- Reconnecting a shim transparently after a daemon crash.
