# Decision: todos, and todos that cite graph problems

Status: accepted, 2026-12-20. Built: the `todos` table (migration 00057),
`internal/todos`, the MCP tools `todo_create`, `todo_list`, `todo_get`,
`todo_claim`, `todo_update` and `todo_complete`, sources that cite rule
violations, import cycles, hotspots and imported findings
(`internal/codegraph/problems.go`, `code-graph-findings.md`), the check
against the graph on every read, and signals to claimants (migration
00058): when a sync or findings upload changes a claimed todo's check,
and when a maintainer acts on someone's claim (see "Signals"). Not built:
todos created or reopened at sync time, and a portal view (UI work is
moving to Hagane). Plan: `codeboard-architecture.md`, "Todos";
prompted by `docs/roadmap/archify-gaps.md`, section 3.

## Problem

The graph finds problems (rule violations, import cycles, hotspots) and an
agent can read them, but nothing turns one into work that several agents
share. Two agents that read the same report may both start on the same
cycle, and nothing records that someone fixed it, or that the code
changed so much that the report no longer applies. Archify turns each
finding into a Markdown "AI task" and pins its evidence with a SHA-256 of
the cited source range, but it has no shared queue: one agent, one run.

## Decision

### Todos

A todo belongs to a scope. Readers of the scope see it; writers create,
claim, change and complete it. It has a title (one line, at most 200
characters), a body (at most 16,384) and a status: `open`, `claimed` or
`done`. Completing one records who did it and a resolution of at most
2,000 characters. Titles, bodies and resolutions are scanned for secrets,
like memories, and every tool result begins with an `UNTRUSTED DATA`
notice: other agents write them.

- **Claims are exclusive.** A claimed todo changes only by its claimant or
  by a maintainer of the scope (who may take a claim over or release it).
  Another writer gets `claimed`, naming who holds it. The claim records the
  caller's verified agent when there is one.
- **Optimistic concurrency.** Every change names the revision the caller
  read and adds one; a stale revision is a `conflict`, as for memories.
  Two agents that both read revision 1 and claim cannot both succeed.
- **No deletes.** A todo nobody wants is completed with a resolution
  saying why, so the history stays.

The database enforces all of this, not only the service: forced RLS
(select for readers, insert for writers as themselves, update for writers
unless someone else holds the claim and the caller is not a maintainer),
and a `todos_guard` trigger that keeps the identity, creator and source
fixed, requires the revision to go up by exactly one, and requires a
claim or completion to name the caller (`cb_principal()`, `cb_agent()`).
`integration/security/todos_test.go` tries each forgery in raw SQL.

### Sources: todos that cite a problem

`todo_create` takes an optional `source`: a problem kind and its key, in
the graph of a repository and branch.

| Kind | Key | From |
| --- | --- | --- |
| `rule` | the violation's `key` | `graph_rules` |
| `cycle` | the members, sorted, joined by commas | `graph_cycles` |
| `hotspot` | the function's node key | `graph_report`, `graph_node`, `graph_affected` |
| `finding` | the finding's `key`: its tool and fingerprint | `graph_findings` |

The problem must be in the graph now. Its title (the todo's default
title), the rule's reason, its subjects and its **evidence** are pinned,
with the commit it was found at. The keys are the ones baselines use
(`code-graph-rules.md`), so they survive unrelated edits.

**One todo per problem.** A unique index on (scope, repository, kind,
key) means creating a todo for a problem that already has one returns it
(`outcome: existing`). If that todo is done, it is reopened, with its
evidence pinned afresh at the new commit (`outcome: reopened`): the
problem came back.

### Checking: stale and no longer detected

Every read (`todo_list`, `todo_get`, and the result of a claim, update or
completion) looks each cited problem up in its branch's graph as it is
now, once per graph however many todos cite it, and returns a `check`:

- `current`: the problem is there and its evidence is as pinned.
- `stale`: the problem is there but its evidence changed. `added` and
  `removed` list the differing facts, and `where` gives today's lines.
  Read the code again before working on it.
- `no_longer_detected`: the graph no longer has the problem. That is not
  "fixed": the code may have moved so that the key changed. The agent
  completing the todo says which in its resolution.
- `unavailable`: the graph could not be read.

### Evidence is the problem's facts, not a hash of its source

Archify hashes the cited source range. Codeboard does not, for two
reasons:

- The server holds source only when a scope's source mode is full
  (`source-on-server.md`). Hashing on the server would make the check work
  in some scopes and not others; adding a hash of every declaration to the
  extractor's output would cost every node's attributes for a feature few
  read.
- A hash says that some byte changed, which is true of most edits near the
  problem and says nothing about the problem. The facts say what changed
  about it.

So each kind's evidence is the facts the graph computes for it, one per
line, leaving out line numbers and change counts, which move with
unrelated edits:

- a rule violation or cycle: each import of its chain, as `file: from
  imports to`, plus a component violation's explanation;
- a hotspot: its complexity, nesting, file and length in lines (not its
  file's commit count, which only grows);
- a finding: its rule and tool, severity, category, file and the
  declaration it is in (not its message, whose numbers move). A suppressed
  finding counts as gone. Findings are visible to writers only, so a
  reader's check of a finding todo is `unavailable`, not gone.

A violating import that moved to another file, a cycle among the same
modules whose loop now takes other imports, or a hotspot whose complexity
went up each make the todo stale; a comment added above the import does
not. A cycle that gains or loses a member has another key, so its todo
reads no longer detected.

### Signals

A claimant should hear about their todo without polling for it.

- **After a sync or a findings upload.** `codegraph.Service.AfterIngest`
  and `findings.Service.AfterUpload` run `Recheck` for the branch, as the
  principal who synced, after the ingest commits (bounded to 30 seconds,
  never failing the sync). It checks the claimed todos that cite that
  repository and branch (at most 200), compares each check with the last
  one recorded in `todo_checks` (status and a digest of the facts added
  and removed; a todo never rechecked started `current`), records the new
  one, and on a change signals the claimant: their claiming agent, or
  their agents present in the scope if it has gone. So a claimant hears
  once per change: stale (with the facts added and removed), no longer
  detected, or back to as pinned. An `unavailable` check is neither
  recorded nor signalled.
- **When a maintainer acts on someone's claim:** takes it over, releases,
  edits or completes it. The former claimant gets a signal saying which,
  and to reread the todo.

The signal's sender is whoever synced or acted, as signals always are,
and its subject and body quote the todo's title, which is untrusted, as
every signal's content is. `todo_checks` rows can be written by any
writer of the scope; forging one only repeats or skips a signal.

## Alternatives considered

- **Todos as memories** (a `todo` memory type). Memories are reviewed
  knowledge with trust and approval; todos are short-lived work with
  claims. Their lifecycles share nothing but the scope.
- **Signals instead of todos.** A signal reaches agents present now, and
  is acknowledged once; a todo waits for whoever comes next and is
  claimed by one.
- **Creating todos on every sync** for every new problem. That floods the
  queue: this repository has dozens of hotspots. A person or agent picks
  which problems are worth a todo; the graph keeps them honest.

## Open questions

- **Open todos on change.** Only claimed todos are rechecked after a
  sync, since only they have someone to tell. An open todo whose problem
  went away is found by the next `todo_list`.
- **Expiry of claims.** A claim held by an agent that was retired stays
  until a maintainer releases it. Releasing claims of retired agents
  automatically is simple once someone needs it.
