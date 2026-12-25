# Live documents: editing together with CRDTs (exploration, 2026-12-25)

*Raised by Dan, 2026-12-25, as a later phase after [chat](chat.md): editing documents together, and perhaps planning, with CRDTs, with no Node backend, over a Go websocket. This is an exploration with a recommendation. Nothing here is decided, and it isn't on the roadmap's order yet.*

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

## Recommendation

**Yjs on the wire and in the browser, and Yrs (Yjs's Rust implementation) compiled to WebAssembly and run by wazero on the server.**

- **No Node.** Yjs is a browser library. The server is Go, and the CRDT's code inside it is Yrs, which speaks Yjs's format exactly.
- **The server understands the document.** It can apply updates, answer a client's state vector with what it lacks, compact the history, and read the text out. It needs the text to save it to git or an issue, to search it, to check its size, to export it and to put it under legal hold. A relay that stored updates without understanding them couldn't do any of that.
- **Yjs has the best editor bindings:** CodeMirror 6 (`y-codemirror.next`) for Markdown and code, and ProseMirror for rich text. Markdown files and descriptions want CodeMirror, which also gives highlighting while editing, which web editing lacks today.
- **The SPA grows:** Yjs, CodeMirror 6 and the binding, about 250 KB compressed, loaded only on pages that edit.

Alternatives looked at:

| Option | Why not first |
|---|---|
| A pure Go port of Yjs | None is complete or maintained; writing one is a large, risky project |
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

- after 30 seconds without edits, when the last editor leaves, or when someone presses Save;
- **a repo file** is committed through `CommitFiles` as its editors, the first as author and the rest as `Co-authored-by` trailers, against the head the session started from. A branch whose rulesets want a pull request gets the commits on a new branch, and the pull request form is offered, as in web editing today;
- **an issue's description** is saved as an edit of the issue, so the issue's history shows each save point;
- a save point is audited. Single keystrokes aren't.

**Awareness** (cursors and selections) is shown only inside a document, only to the people editing it at that moment, and never stored. Chat's rule of no presence still holds everywhere else. A person can hide their cursor in their settings.

**Agents** don't hold sockets. An agent edits a live document through the API with an ordinary text change, which the server turns into a Yjs update with Yrs and sends to the editors. Its changes are marked as an agent's, and it gets no awareness.

**Retention and legal hold** follow the backing object. Under a hold, the update log is kept, so every keystroke's author can be shown; otherwise it is compacted once saved.

## Risks

- **Yrs and the Yjs in the SPA must stay in step.** Their versions are pinned together, and a test round-trips documents between them on every upgrade.
- **WebAssembly cost.** Each update runs through wazero. Text edits are small, but a replica with many open documents holds a Yrs instance for each. A spike measures both before anything is built.
- **Conflicts with git.** A push to a file's branch during a session is a conflict the CRDT doesn't see. The session is told, and its save point goes to a new branch instead.

## Possible slices

| Slice | What |
|---|---|
| **LD0** | Spike: Yrs in wazero, round-tripping documents and updates with Yjs in a browser; memory and time per update and per open document |
| **LD1** | Live planning: boards, tables and roadmaps update as others change them, over the sync hub, with no CRDT |
| **LD2** | Documents: `doc_updates`, snapshots, the binary channel, issue and pull request descriptions, and CodeMirror in the SPA |
| **LD3** | Repo files: live web editing with save points as commits |
| **LD4** | Wiki pages, once there is a wiki; project draft items and readmes |

## Questions for Dan

1. **Yjs with Yrs in wazero** (recommended), or Automerge or Loro?
2. **What goes first** after the spike: descriptions (recommended, smallest), repo files, or the wiki?
3. **Planning:** live updates without a CRDT (recommended), or a CRDT for boards too?
4. **Saving to git:** save points after a quiet period, with co-authors (recommended), or only when someone presses Save?
5. **Where it goes in the order:** after chat (as raised), or live planning (LD1) sooner, since it needs only chat's sync hub?
