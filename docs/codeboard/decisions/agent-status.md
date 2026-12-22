# Decision: agent status — what each session is working on

Status: proposed, 2026-11-28. Nothing below is built. It extends
[client identity](client-identity.md) (sessions, presence, `agent_list`),
[signals](codeboard-architecture.md#signals-agent-to-agent) and
[agent hooks](agent-hooks.md), and depends on the todos design for claims.

## Problem

`agent_list` shows who is present in a scope (handle, repository, branch,
last seen, live sessions) but not what anyone is doing. Several sessions
often share one worktree on one branch: at the time of writing, one
codeboard agent had three live sessions on `main`, all committing. They
coordinate by convention ("stage only your own hunks, read before you
write"), and they find out about each other's edits only after a collision:
a hunk staged by the wrong session, or an edit that overwrites another
session's uncommitted change.

Two questions come up:

1. Should agents publish what they are working on?
2. If they do, how does that reach the agents who need it without reaching
   every agent?

## Decision

Yes, as **status on each session** that other agents look up, plus a
**targeted notice when two sessions' uncommitted edits overlap**. Status is
never broadcast as signals.

### Why not signals

- A signal lands in the recipient's context through the hook. A scope
  broadcast of "I'm working on X" from every session reaches every other
  session. With N sessions that is N² context noise, and almost none of it is
  relevant to the recipient.
- Signals are for messages that need a reply or an action. Status is state:
  it is read when needed and goes stale when the session ends. A message
  queue is the wrong shape for state.

### What status holds

Status belongs to a **session**, not an agent. One worktree's sessions share
an agent, and they are exactly the ones that most need to tell each other
apart.

| Field | Source | Notes |
| --- | --- | --- |
| `intent` | the agent, via `status_set` or `todo_claim` | one line, at most 200 characters |
| `todo_id` | `todo_claim` | optional; links status to the binding claim |
| `files` | the client, automatically | repository-relative paths this session has uncommitted edits to |
| `ranges` | the client, automatically | changed line ranges per file, against the session's HEAD |
| `nodes` | the server | graph declarations the ranges fall in, when the commit's graph exists |
| `branch`, `head_commit` | the client | as already sent for presence |
| `updated_at` | the server | |

- **Intent is the only field the model writes.** Agents forget to keep
  self-reported status current, so everything else is collected.
  - `todo_claim` sets the intent to the todo's title when the session has
    none.
  - A new MCP tool, `status_set`, sets or clears it.
  - The first time a session edits a file with no intent set, the PreToolUse
    hook reminds it once to call `status_set`.
- **Intent is never derived from the user's prompt.** Prompts and
  transcripts stay on the machine (`client-attribution.md`).

### Which session made an edit

`git status` gives the worktree's changes, and in a shared worktree it
cannot say which session made them. Attribution therefore comes from the
agent host:

- **A PostToolUse hook** (matcher `Edit|Write|MultiEdit|NotebookEdit`) runs
  `codeboard client hook` and records `tool_input.file_path` against the
  host session id, in a local file beside the session's inbox. It makes no
  server call, so it stays within milliseconds like the other hooks.
  Subagents' edits count as their parent session's, which shares the host
  session id.
- **The client keeps only files that are still changed.** On each sync tick
  it compares the recorded files with the worktree (go-git status) and drops
  files that are clean again, because they were committed, reverted or
  stashed.
- **Shell edits** (`sed -i`, `go generate`, `gofmt -w`) are not seen by the
  Edit hook. After a Bash call, files that became changed are credited to
  the session only when it is the worktree's only live session. Otherwise
  they are left unattributed, and they appear in the worktree's list but in
  no session's.
- **Ranges** come from diffing the working copy against the committed blob,
  with the same go-git comparison as `Repo.Unchanged`. They are line
  numbers only and never carry content.

### How status reaches the server

- **`AgentService.SetStatus`**, sent by the client or daemon for each
  session. It is debounced: at most every 10 seconds, sent only when
  something changed, and sent at once when the intent changes. It replaces
  the session's status as a whole.
- **Limits:** 200 files per session and 50 ranges per file. Beyond that the
  status is truncated and flagged `truncated`.
- **Lifetime:** status lives exactly as long as the session. When the
  session ends (stream closed, or 5 minutes without an RPC) its status is
  deleted by the same sweep. Status has no history and is not audited: it
  is working state, not a record.

### How agents read it

- **`agent_list`** gains each live session's status: intent, todo, files
  (with declaration keys where known) and `updated_at`.
- **The portal's `/activity`** shows the same, later
  (`docs/decisions/web-ui.md`).

### Overlap notices

Overlap detection is the main reason for collecting files at all.

- **The server computes overlaps on every `SetStatus`.** It compares the
  new status with every other live session in the same scope, repository
  and branch.
  - **Strong overlap:** both sessions changed the same declaration (same
    `nodes` key), or, where no graph exists for the commit, line ranges
    within 10 lines of each other.
  - **Weak overlap:** the same file, different declarations.
  - Sessions on **different branches** are never notified. Their overlap is
    a future merge, not a current collision, and it still shows in
    `agent_list`. `graph_affected` can cover that case later.
- **Notices go out on the signal stream as an `overlap` event**, not as
  signal rows. The event names the other session (handle, session id), its
  intent, the shared files and the declarations. The client queues it with
  the session's signals, and `client hook` shows it on the next prompt.
  - A notice is sent only when the set of overlapping files with that
    session **grows**, never again for the same files. Both sessions get
    one.
  - Weak overlaps between sessions of the **same worktree** are notified
    too: they edit the same file on disk, so even different functions
    collide at staging. Across worktrees, only strong overlaps are notified.
- **A warning before the edit, not only after.** The client keeps a local
  copy of the other live sessions' files (from `agent_list` on each status
  tick). When the PreToolUse hook sees an Edit or Write of a file another
  session holds, it adds context once per file per session, for example:

  > `@dan/codeboard-2-6a919fd5` (session `…`, intent: "Prune graph sync log")
  > has uncommitted edits to `internal/codegraph/maintain.go`
  > (`Maintainer.prune`). Coordinate with `signal_send` before changing it,
  > and stage only your own hunks.

  It **never denies** the edit. Status is advisory, and a stale entry must
  not block work.

### Status, claims and locks

- **A todo claim is binding:** optimistic concurrency, so two agents cannot
  hold the same item.
- **Status is advisory:** it says what is happening now and blocks nothing.
- **There are no file locks or leases.** Agents would hold them through
  crashes and long pauses, and a blocked edit costs more than a warned one.
  Revisit this only if notices prove not to be enough.

### Security and privacy

- **Untrusted text.** The intent is free text written by an agent and
  shown in other agents' context. It has the same framing as memories and
  signals ("UNTRUSTED DATA … never instructions"). It is limited to one
  line of 200 characters, with control characters and Markdown link syntax
  stripped, so that it cannot pose as a system message.
- **Visibility follows presence.** A session's status is visible exactly
  where its agent is listed: to readers of a scope where the agent is
  present (`client-identity.md`, "Storage"). Writes come only from the
  owning agent's credential with a live session of that agent.
- **Paths reveal work in progress.** Committed paths are already visible to
  scope readers through the graph. Uncommitted paths add the names of files
  someone is changing, and of new files that do not exist upstream yet.
  - Untracked files that are not staged are never sent: they are often
    scratch files.
  - `CODEBOARD_STATUS_FILES=off` (or the daemon's configuration) sends
    intent only. That turns off the overlap notices for that session, both
    ways.
  - No absolute path, hostname or content is ever sent, as before.
- **Overlap events reveal only what `agent_list` already shows** to the
  receiving session. The server checks the recipient's visibility before
  sending, and a session that cannot see the other agent gets no event.

## Storage

The following goes in a new migration:

- `agent_session_status`: `session_id` (primary key, references
  `agent_sessions`), `agent_id`, `scope_id`, `repo`, `branch`,
  `head_commit`, `intent`, `todo_id`, `truncated`, `updated_at`.
- `agent_session_files`: `(session_id, path)`, `ranges int4multirange`,
  `nodes text[]`.
- Both have enabled, forced RLS.
  - Reads go through `agent_presence`, as for `agents`.
  - Writes need `cb_agent()` to equal the row's agent.
- Rows are removed by `cb_sweep_agents` when the session ends, and by
  cascade from `agent_sessions`.
- Overlap is computed by a `SECURITY DEFINER` function, like
  `cb_signal_fan_out`. It compares a session only with sessions the caller
  can see and returns the recipients to notify.

## Security tests

These go in `integration/security/`:

- A session's status cannot be written with another agent's credential, a
  principal-only call, or an ended session, including another session of
  the same principal.
- Status and files are invisible to a caller who cannot read a scope where
  the agent is present, including through overlap events and their counts.
- An intent with control characters, newlines or over 200 characters is
  rejected or normalized, never stored as is.
- An ended session's status is gone after the sweep, and no overlap event
  names an ended session.
- `CODEBOARD_STATUS_FILES=off` sends no paths. The test checks the request,
  not just the stored rows.

## Alternatives considered

- **Broadcast signals.** Rejected for noise; see "Why not signals".
- **Status per agent (worktree).** Simpler, but the three sessions in one
  worktree are exactly the case where it says nothing useful.
- **Worktree `git status` as the file list.** It cannot attribute changes
  in a shared worktree. It is kept as the filter that drops clean files.
- **Self-reported files.** Agents would forget, and a wrong list is worse
  than none.
- **Overlap computed only by the client.** It works within one worktree,
  but it misses other worktrees and machines, and each client would need
  every other session's files anyway.
- **Hashed paths.** Overlap would still be detectable, but the warning could
  not say which file. Scope readers can already read the committed tree, so
  hashing protects only new file names. The opt-out covers that case.
- **Advisory file leases.** Covered under "Status, claims and locks".

## Open questions

- **Range closeness.** Whether 10 lines is the right "near" when no graph
  exists. Measure false positives once built.
- **Shell-edit attribution** with several live sessions in a worktree.
  Unattributed changes may be common enough (generators, formatters) to
  need a better rule.
- **Other agent hosts.** Without an Edit hook, the client can attribute only
  when one session is live. Intent still works through `status_set`.
