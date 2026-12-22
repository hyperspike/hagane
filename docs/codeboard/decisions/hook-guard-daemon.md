# Decision: hook-guard answered by the client daemon

Status: accepted, 2026-11-29. It amends [agent hooks](agent-hooks.md) and
the "Hooks are unchanged" bullet of [the client daemon](client-daemon.md).
Code: `cmd/codeboard-shim/hook.go`, `internal/shim/hook.go`,
`internal/client/guardcache.go`, `internal/client/daemon.go`.

## Context

`codeboard client hook-guard` runs before every Read, Glob, Grep and Bash
call in a Claude Code session. Each run is a new process of the full
`codeboard` binary. Measured on this repository at 4133f72 (50 runs each,
Linux, warm page cache):

| Run | Time per call | Peak RSS |
| --- | --- | --- |
| `codeboard client hook-guard --strict`, a `cat go.mod` payload | 17 ms | 40 MB |
| the same with an empty payload (process start and `OpenRepo` only) | 13 ms | 40 MB |
| `codeboard-shim --help` (the shim's process start) | 2 ms | 6 MB |

So about 13 ms goes to starting a 97 MB binary that initializes some 580
packages and to opening the repository with go-git. Another 4 ms goes to
`Guard.Decide`: it parses `graph.json`, scans the whole file list with
`slices.Contains`, and `Repo.Unchanged` walks HEAD's commit and tree
through go-git, all on every call. None of that work changes between
calls unless a commit or sync happens.

The shim exists because every `codeboard` process pays that start-up cost
(`cmd/codeboard-shim/main.go`). The guard cannot simply move into the
shim: `internal/client` would pull those 580 packages into it, and even a
split-out guard needs go-git for `Unchanged`.

The client daemon already runs for this user, already serves a Unix
socket that only this user can connect to, and can keep the repository,
the graph status and HEAD's tree warm.

## Decisions

- **`codeboard-shim hook-guard [--strict]`** is the hook command. It reads
  the payload from stdin (at most 1 MiB, as `ReadGuardInput` does) and
  sends it to the daemon as one preamble line:
  `{"kind": "hook", "op": "guard", "hook": <payload>, "strict": ...}`.
  The daemon answers with a normal `Reply` whose `result` is
  `{"output": "<hook stdout>"}`, and the shim prints that output.
  - `CODEBOARD_HOOK_STRICT` is read by the shim, not the daemon, so the
    session's environment decides strictness as it does today.
- **The protocol change is additive.** `Protocol` stays at 1. A daemon
  built before this change answers an unknown kind with `ReplyInvalid`,
  and the shim falls back.
- **A hook never starts a daemon.** Starting one takes seconds, too long
  for a tool call. The shim dials without `start`. The whole exchange,
  dial included, has a 300 ms deadline.
- **Fallback: the in-process hook, as today.** When the daemon is not
  running, refuses the request, times out or is disabled
  (`CODEBOARD_CLIENT_DAEMON=off`), the shim runs `codeboard client
  hook-guard` with the same flags, hands it the payload on stdin and
  passes its output through. The fallback keeps `--strict` enforced;
  failing open would drop it whenever the daemon is down. The shim finds
  `codeboard` as it does for `client run` (`--codeboard`, `CODEBOARD_BIN`,
  next to the shim, then `PATH`). If none is found, it prints nothing.
- **Hook connections never change the daemon's lifecycle.** They skip the
  build comparison, so an older daemon never drains because of a hook. They
  are not counted as sessions and do not hold back the idle timer. The
  peer-UID check in `serve` applies, as for every connection.
- **The daemon caches one guard entry per worktree.** Keyed by the
  payload's `cwd`, resolved to the worktree root once and remembered. Any
  worktree works, not only watched ones: everything the guard reads is a
  local file the daemon's user can read anyway. Each entry holds:
  - the opened `Repo` and its `Guard`;
  - the parsed `GraphStatus` with its files as a set, reloaded when
    `graph.json`'s size or modification time changes (one `stat` per
    call);
  - HEAD's blob for each file asked about (size and hash), cached per
    commit and dropped when HEAD moves.
  - HEAD itself is read on every call (two small file reads), so a branch
    switch or commit takes effect immediately.
  - The working copy is hashed on every call, never cached by mtime: a
    file is hashed in microseconds, and an mtime cache brings git's
    "racy timestamp" problem back for no measurable gain.
  - An entry has its own mutex, since go-git's repository is not safe for
    concurrent reads. Entries unused for an hour are dropped.
- **Decisions are the same code.** The daemon calls `Guard.Decide` with
  options from the entry. Session markers (`.nudges`, `.denied`,
  `.queried`) and `graph.json` stay on disk as the only record of state,
  so the daemon and the fallback agree, a daemon restart loses nothing,
  and in-process `client run` proxies keep calling `MarkQueried`.
- **`install-hooks` writes the shim** when `codeboard-shim` is next to the
  binary and `--command` is not given: `<shim> hook-guard [--strict]`.
  With `--command`, it writes `<command> client hook-guard` as before.
  Either form is recognised as Codeboard's when settings are merged again,
  so a reinstall replaces the other form.

## Consequences

- **A hook call costs about the shim's start plus one socket round trip**
  when the daemon runs, instead of a full `codeboard` start. "As built"
  below records the measurement.
- **Without a daemon, a call costs about 2 ms more than today**: the
  failed dial plus starting the shim before `codeboard`.
- **A stale daemon answers with its own guard logic** until it is
  replaced. Sessions already run on that daemon, so hooks and tools stay
  consistent with each other.
- **The daemon and the hook must agree on the cache directory.** Guard
  state lives under the user cache directory. A hook environment with a
  different `XDG_CACHE_HOME` from the daemon's would make the daemon read
  a different `graph.json`. That is the same constraint the inbox already
  has between the daemon and the hooks.
- **The signals hook (`client hook`) is not moved yet.** It runs once per
  prompt rather than once per tool call. It can use the same path later,
  with `op: "signals"`.

## As built

Built as proposed. `Guard.Decide` takes the cached status and file set
through two new optional `GuardOptions` fields (`Status`, `InGraph`), and
`Repo.Unchanged` is split into `commitBlob` (HEAD's side, which the cache
keeps) and `matchesBlob` (the working copy, hashed every time). The shim
sends an empty `Build`, since the daemon does not compare builds for hooks.

Measured as in "Context", 50 runs of the `cat go.mod` payload with
`--strict`, against a daemon started for the benchmark:

| Run | Time per call | Peak RSS |
| --- | --- | --- |
| `codeboard-shim hook-guard`, daemon running | 2.6 ms | 6 MB |
| `codeboard client hook-guard` (in process, as before) | 17.2 ms | 40 MB |
| `codeboard-shim hook-guard`, no daemon (fallback) | 19.3 ms | 40 MB |

The daemon's answers were byte for byte the in-process ones for a shell
read, a search and a file outside the graph.
