# Decision: doc_section reads Markdown sections on the client

Status: accepted, 2026-11-27. Code: `internal/client/section.go`. MCP tool
(local MCP server): `doc_section`.

graphify's `get_section` returns a Markdown section's text: it finds the
heading's node, re-reads the file and returns the lines up to the next
heading of the same or a higher level, at most 8,000 characters. An agent
then reads one section of a long document instead of the whole file.

Codeboard's server does not hold section bodies: document text counts as
source (`extraction-coverage.md`). Until `source-on-server.md` (accepted)
is built, and afterwards for scopes in `off` or `index` mode, the text is
read where it is, by the client.

## Decisions

- **A local tool,** `doc_section`, in the client's MCP server beside the
  forwarded tools, offered whenever the client runs in a repository.
- **Same keys as the graph.** The client extracts the one file with the
  Markdown extractor the graph uses, so a key from `graph_find` or
  `graph_node` (`docs/guide.md::setup`, with `-1`, `-2` for repeated
  headings) finds the same section, with the same line range:
  subsections included, up to the next heading of its level.
- **Selectors:** a section key; a Markdown file, for its whole text after
  any front matter; or a heading title, matched case-insensitively across
  the repository's Markdown files (an ambiguous title lists the keys).
- **The working tree, now.** It reads the checked-out files, uncommitted
  edits included, as graphify re-reads the file. A heading changed since
  the last sync is reported as not found.
- **Contained.** Files are read through `os.Root` at the repository root,
  so neither `..` nor a symlink reaches outside it; only `.md` and
  `.markdown` files.
- **Bounded and marked.** At most `max_chars` (default 8,000, at most
  50,000); a cut result names the lines that hold the rest. Control
  characters are removed, and the result is marked untrusted, since anyone
  with write access wrote the document.
- **It counts as using the graph** for the agent hooks (`agent-hooks.md`),
  and the hook suggests it before an agent reads a whole Markdown file.

## Consequences

- **Without the client, sections come from stored source.** The server
  has its own `doc_section` for scopes in `full` source mode
  (`source-on-server.md`, step 4). The client does not forward it: its
  local tool reads the working tree, which is at least as fresh, and
  works in every mode.
- **Only Markdown.** HTML sections and PDF outlines can follow the same
  pattern when needed.
