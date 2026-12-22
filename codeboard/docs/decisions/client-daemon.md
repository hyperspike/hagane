# Decision: a per-user client daemon with stdio shims

Status: accepted and built, 2026-11-27. It extends
[the client](client.md) and [agent identity](client-identity.md), and
changes neither the server nor the RPC and MCP protocols. "As built" below
records where the implementation departs from the proposal, and the
measurements. User guide: `docs/clients/codeboard-client.md`, "One daemon
for every session".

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
  - Amended 2026-11-29 by [hook-guard-daemon.md](hook-guard-daemon.md):
    `codeboard-shim hook-guard` asks the running daemon first, which keeps
    the guard's state warm, and falls back to `client hook-guard`. The
    files stay the record of state.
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

## As built

Code: `internal/shim` (paths, protocol, locks, the shim; standard library
only), `cmd/codeboard-shim`, `internal/client/daemon.go`, `shared.go`
(transport pool, watcher pool), `session.go` (`RunSession`, the one session
implementation `client run` and the daemon share) and the tool cache in
`mcpproxy.go`. Departures from the proposal:

- **The shim is its own small binary, `codeboard-shim`** (5 MB).
  `codeboard client shim` exists too, but every process of the codeboard
  binary initializes all of its packages (goldmark, the extractors, apd and
  more; 5.6 MB allocated in init alone) whatever the subcommand, which cost
  about 9 MiB of private memory per shim. `codeboard-shim` finds
  `codeboard` beside itself or on `PATH`, starts the daemon with it, and
  falls back by exec'ing `codeboard client run`. The cost is a second binary
  to install.
- **Build identity is the executable's version, size and modification
  time.** Development builds all report `0.1.0-dev`, so the version alone
  cannot tell a rebuilt binary from the running one. A shim compares the
  build of the `codeboard` it would start, not its own, and counts as newer
  when that file's modification time is later.
- **While draining, the daemon refuses new sessions** (reply `draining`),
  even from the old binary, and those shims run in process until it exits.
  Otherwise a busy daemon might never become idle enough to replace.
- **A daemon a shim starts gets no session settings in its environment.**
  The shim strips `SessionEnv` before starting it, so one session's scope or
  token never becomes every session's default. Defaults come from the config
  file or a service unit's environment only.
- **After an upgrade drain, a daemon with a watch list starts its
  successor** (the binary at its original path), unless `--supervised`, in
  which case the service manager restarts it.
- **The shared watcher acts as an attached session's agent:** its
  `Identity` follows the most recently attached live session, so ingests
  are still attributed to an agent. A watch-list watcher with no session
  syncs as the user alone, as `client sync` does.
- **Cached tool lists are served at once; the server connection follows in
  the background.** Calls wait for it. The cache is keyed by server and
  token fingerprint, updated from every new connection and on the server's
  `listChanged` notifications. Those notifications now also update a
  running session's tools, which `client run` did not do before.
- **Settings are checked before a shim is accepted.** A missing token or a
  directory outside a repository is a `settings` reply, and the shim exits
  with that message, as `client run` would. It does not fall back to running
  in process, which would fail the same way.
- **`SessionEnv` also carries `GH_TOKEN`, `GITHUB_TOKEN` and
  `GITHUB_API_URL`,** so the pull request tools work the same through the
  daemon.
- **Socket directory:** `$XDG_RUNTIME_DIR/codeboard` (Linux), the user
  cache directory's `codeboard/run` (macOS), or `codeboard-UID` in the
  temporary directory when the runtime directory is unset or the path would
  exceed the 104-byte socket limit. An existing directory must be a real
  directory owned by the user; its mode is tightened to 0700.
- **Logs:** the journal (stderr) under the service units; a shim-started
  daemon writes `~/.cache/codeboard/daemon.log`, rotated at 10 MiB at each
  start. Session lines carry the session id, the host session and the
  worktree.
- **Starting processes is confined to the shim.** The module bars running
  programs (`docs/decisions/git-library.md`, "Enforcement"). The shim
  starting the daemon, and `codeboard-shim` exec'ing `codeboard client run`
  as its fallback, are exempted by directory (`internal/shim`,
  `cmd/codeboard-shim`), and only ever run the user's own `codeboard`. The
  check now also catches `os.StartProcess` and the `syscall` exec calls
  everywhere else, which it missed before.
- **Windows:** the client already locks files with `flock`, so it builds on
  Unix only. Nothing changed there.

### Measurements

Measured by `integration/client_bench_test.go` (`TestClientSessionCost`,
opt-in with `CODEBOARD_CLIENT_BENCH`) on Linux against the in-process test
server: sessions in one worktree of 40 Go files, idle memory after start-up
settled, start-to-`tools/list` time, and the work for one commit. Memory is
proportional set size, because RSS counts the binary's shared pages once per
process (27 of an idle process's 36 MiB RSS are the binary's file pages).

| Sessions | `client run` | `client shim` + daemon | `codeboard-shim` + daemon |
| --- | --- | --- | --- |
| 1 | 45.7 MiB, 52 ms | 54.8 MiB, 77 ms | 51.3 MiB, 69 ms |
| 3 | 75.4 MiB, ~35 ms | 78.1 MiB, ~21 ms after the first | 58.4 MiB, ~12 ms after the first |
| 10 | 180.3 MiB, ~32 ms | 147.0 MiB, ~20 ms after the first | 76.1 MiB, ~11 ms after the first |
| Syncs per commit (10 sessions) | 10 (1 extraction) | 1 | 1 |

Private (anonymous) memory for ten sessions: 148.0 MiB with `client run`,
41.3 MiB with `codeboard-shim`. The first session through a daemon starts
more slowly because it starts the daemon. Against a local test server,
start-up is fast either way; over a real network the cached lists save a
round trip of initialize and tools/list per session. CPU per commit was
below the 10 ms clock-tick resolution in every case, so it does not
distinguish them on a repository this small.

Not yet checked: whether Claude Code starts a new stdio server on `/clear`,
resume or for subagents (`client.md` lists it as open). The daemon makes
each such start cheap either way.

## Before building (as proposed)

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
