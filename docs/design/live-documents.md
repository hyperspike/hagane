# Live documents: editing together with CRDTs (design, 2026-12-25)

*Raised by Dan, 2026-12-25: editing documents together, and perhaps planning, with CRDTs, with no Node backend, over a Go websocket. Decided the same day: **live planning (LD1) comes right after [chat](chat.md); editing documents together (LD0, LD2–LD4) is on hold.** See [Decided](#decided).*

## What it's for

| What | Backed by | Needs a CRDT? |
|---|---|---|
| Issue and pull request descriptions | The issue's body | Yes: text several people write at once |
| Markdown files in a repo, `docs/` and the like | A file on a branch, through web editing (D2) | Yes |
| Wiki pages | The wiki, which doesn't exist yet: a repo plus Markdown | Yes, once there is a wiki |
| A project's draft items, and its readme | The project | Yes, for the text |
| Planning's fields, boards and order | Projects (PL3) | **No.** Each change is one value, which the server already orders. Pushing changes live over the sync hub is enough |

So CRDTs are for text. Planning gets live updates without one: a board moves when someone else moves a card, through the same sync hub chat builds. That half is small and could come right after chat.

## What there is today

- **Web editing** (D2): a textarea, and one commit through gitdb's `CommitFiles`, checked against the head the person was looking at and against the ref's rulesets.
- **The SPA** has five dependencies (Vue, its router, DOMPurify, Mermaid and the API client) and edits in a textarea, with no editor library.
- **wazero** already runs tree-sitter's grammars as WebAssembly in the code graph, so Hagane stays one cgo-free Go binary.
- **The sync hub** comes with chat (CH1): one websocket per tab, authorized per subscription and again on every authorization change.

## Decided

Dan, 2026-12-25:

1. **Live planning after chat; live documents on hold.** LD1 is built once chat's sync hub (CH1) exists. LD0 and LD2–LD4 wait until Dan takes them up again.
2. **Yjs in the browser and on the wire.** On the server, **our own Go implementation** is to be considered, beside Yrs in wazero; the spike (LD0) builds the part of Yjs the server needs in Go and compares the two. See [The server's half](#the-servers-half).
3. **Descriptions first** after the spike: issue and pull request descriptions.
4. **Planning's first phase is live updates only,** with no CRDT. A CRDT for boards stays possible later.
5. **Saving:** both. A save point comes after a quiet period, and Save makes one at once.

## Recommendation (as explored)

**Yjs on the wire and in the browser, and Yrs (Yjs's Rust implementation) compiled to WebAssembly and run by wazero on the server.**

- **No Node.** Yjs is a browser library. The server is Go, and the CRDT's code inside it is Yrs, which speaks Yjs's format exactly.
- **The server understands the document.** It can apply updates, answer a client's state vector with what it lacks, compact the history, and read the text out. It needs the text to save it to git or an issue, to search it, to check its size, to export it and to put it under legal hold. A relay that stored updates without understanding them couldn't do any of that.
- **Yjs has the best editor bindings:** CodeMirror 6 (`y-codemirror.next`) for Markdown and code, and ProseMirror for rich text. Markdown files and descriptions want CodeMirror, which also gives highlighting while editing, which web editing lacks today.
- **The SPA grows:** Yjs, CodeMirror 6 and the binding, about 250 KB compressed, loaded only on pages that edit.

### The server's half

The server doesn't need all of Yjs. It needs to:
- decode and encode updates and state vectors (Yjs's v1 update format);
- integrate updates into a document's item store, in any order, holding back those whose dependencies haven't arrived;
- answer a client's state vector with the updates it lacks;
- compact a history into one update, with deleted content garbage-collected;
- read a `Y.Text` out as a string, and turn a plain text change from an agent into an update.

That is the core of Yjs's algorithm (YATA) for text, without types the editors here don't use. A Go implementation of it keeps Hagane free of WebAssembly at this point and is ours to debug. The cost is matching Yjs exactly: every client update must integrate to the same document Yjs would make. The spike decides it with a test that replays recorded editing sessions from Yjs through both the Go code and Yrs and compares the documents byte for byte, and with the memory and time per update of each.

Alternatives looked at:

| Option | Why not first |
|---|---|
| An existing Go port of Yjs | None is complete or maintained. Our own Go code for the server's half is the option Dan asked to weigh (see above) |
| Automerge or Loro | Both good. Their Go bindings need cgo, which Hagane avoids, and their editor bindings are younger. Either could also run in wazero |
| An opaque relay | The server couldn't save, search, size, export or hold what it can't read |
| Operational transformation | Needs one server to order every edit to a document, which fights several replicas |

## How it would work

**Wire.** Yjs's sync and awareness messages, as binary frames on the sync hub, one channel per open document.

- **Joining** needs the right to write the backing object: comment-level for an issue's description as its author or a triager, `repo.branches.write` and the rulesets for a file, the project's write for a draft item. Readers can watch, receiving updates and sending none.
- **Every authorization change** is checked as for chat. A socket that loses access is removed from the document at once.
- **Limits:** frames of at most 256 KiB, documents of at most 1 MiB of text, 50 editors at once.

**Several replicas.** Yjs updates can be applied in any order and more than once, so no replica needs to own a document.

- Each update is appended to `doc_updates` (the document, the bytes, who and when), then `NOTIFY hagane_doc, '<document id>'`. Other replicas read the rows they lack and send them to their sockets. Updates go through a table because `NOTIFY` carries at most 8,000 bytes.
- A worker compacts a document's updates into `doc_snapshots` when it goes quiet, with Yrs.
- Valkey pub/sub can carry the updates later, through the caching design's switch, if Postgres's load is measured to matter.

**Saving.** A live document is a draft of its backing object, saved at save points:

- after 30 seconds without edits, or when the last editor leaves;
- at once, when someone presses Save (both, decided);
- **a repo file** is committed through `CommitFiles` as its editors, the first as author and the rest as `Co-authored-by` trailers, against the head the session started from. A branch whose rulesets want a pull request gets the commits on a new branch, and the pull request form is offered, as in web editing today;
- **an issue's description** is saved as an edit of the issue, so the issue's history shows each save point;
- a save point is audited. Single keystrokes aren't.

**Awareness** (cursors and selections) is shown only inside a document, only to the people editing it at that moment, and never stored. Chat's rule of no presence still holds everywhere else. A person can hide their cursor in their settings.

**Agents** don't hold sockets. An agent edits a live document through the API with an ordinary text change, which the server turns into a Yjs update with Yrs and sends to the editors. Its changes are marked as an agent's, and it gets no awareness.

**Retention and legal hold** follow the backing object. Under a hold, the update log is kept, so every keystroke's author can be shown; otherwise it is compacted once saved.

## LD1 as built (2026-12-27)

- **Wakes.** Triggers on a project's tables (the project, its fields, items, item values, views and view ranks) and on the issues on it (the issue, its labels, assignees, fields and pull request) send `NOTIFY hagane_chat` with the project's id, the chat feed's channel. Postgres sends one per project and transaction.
- **Following.** A tab's `follow` message to the sync hub takes `projects` (at most 10) beside `conversations`. Each must be one the session reads, and is checked again at every wake: one it can no longer read ends the follow with `not_found`.
- **What the tab hears** is `{"type":"project","projects":[...]}`, at most once a second, and nothing of what changed. The page reads its view, fields and views again under the reader's own permissions, so a card they can't see stays unseen. The wake itself does tell a reader that something changed on a project they read, which the timing of their own reads would show anyway.
- **Not while you type.** A change that arrives while a field of the page has the focus waits until it loses it, so an edit in progress isn't overwritten. A reconnect reads the page again, since changes meanwhile weren't heard.
- **Echoes.** Your own changes wake you too; the page then reads what it already shows.

## Risks

- **Yrs and the Yjs in the SPA must stay in step.** Their versions are pinned together, and a test round-trips documents between them on every upgrade.
- **WebAssembly cost.** Each update runs through wazero. Text edits are small, but a replica with many open documents holds a Yrs instance for each. A spike measures both before anything is built.
- **Conflicts with git.** A push to a file's branch during a session is a conflict the CRDT doesn't see. The session is told, and its save point goes to a new branch instead.

## Possible slices

| Slice | What |
|---|---|
| **LD0** | On hold. Spike: the server's half of Yjs in Go, beside Yrs in wazero; replayed Yjs sessions must give identical documents; memory and time per update and per open document |
| **LD1** | **Done (00238).** Live planning: boards, tables and roadmaps update as others change them, over the sync hub, with no CRDT ([as built](#ld1-as-built)) |
| **LD2** | On hold. Documents: `doc_updates`, snapshots, the binary channel, issue and pull request descriptions, and CodeMirror in the SPA |
| **LD3** | On hold. Repo files: live web editing with save points as commits |
| **LD4** | On hold. Wiki pages, once there is a wiki; project draft items and readmes |
