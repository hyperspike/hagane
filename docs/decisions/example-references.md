# Decision: references written as examples

Status: open, 2026-11-30. Nothing is built, and there is not yet enough
evidence to choose. This record sets out the problem, what was measured
on this repository, the options, and what would settle it. Script:
`research/scripts/example_spans.py`.

## Problem

A document or comment that names code becomes an edge in the graph
(`extraction-coverage.md`, "Cross-language linking"). That is the point:
it is how a decision record reaches the code it decides. But some names
are written to **illustrate**, not to point:

- `code-extraction.md` has a table of key formats. Its "Interface method"
  row is `` `internal/auth::Authenticator.Authenticate` ``. The document
  is about how keys look, not about authentication.
- `extraction-coverage.md` explains proto package keys with
  `` `proto/codeboard/v1::codeboard.v1` ``.
- A comment in `internal/extract/yaml/yaml.go` shows an OpenAPI key as
  `api/openapi.yaml::/components/schemas/User`. The comment scanner reads
  the path and links the extractor to the API spec.

Each resolves, so each becomes an edge. A full key in a code span contains
a slash, so `linker.span` treats it as a path, finds it among the node
keys, and makes the edge `extracted` at confidence 100. That is the
strongest kind there is, higher than the 60 a bare name gets. A path in a
comment is `extracted` too. Confidence cannot tell an illustration from a
pointer.

### Where it shows

- **Surprising connections** (`code-graph-report.md`). An illustration
  usually joins two parts of the code that are otherwise unrelated,
  which is exactly what the report ranks first. On 2026-11-30 three of
  this repository's ten surprises were illustrations: the three above.
  The other seven were real: three comments citing the document or script
  that explains them, one document pointing at the file that implements
  it, and three code links (the OpenAPI spec reusing codegraph's Go types,
  telemetry reading the version from `internal/mcp` (since moved to
  `internal/version`), and the portal reading OAuth provider names).
- **Incoming references.** `graph_node` on
  `internal/auth::Authenticator.Authenticate` lists `code-extraction.md`
  among the things that reference it. An agent may read that as the
  document describing it.
- **Not measured yet:** whether illustrations change `graph_impact`,
  `documented_in` or `doc_section` results in ways that mislead.

## Measured on this repository (2026-11-30, graph at `aad73aa`)

`example_spans.py` approximates the linker (exact keys and file paths
only, no bare names or fragments) over tracked Markdown and code comments:

| Source | References | With an example cue |
| --- | --- | --- |
| Markdown code spans resolving to a key or a file | 961 | 39 cue words, 2 in a table headed "example" |
| Paths in code comments | 384 | 1 |

The case that matters most is a full declaration key (with `::`) in a
document, because it is `extracted` at 100. There are 22. Read by hand:

- **11 illustrate key syntax**: the `code-extraction.md` table (3), the
  proto, SQL, section and `go.mod` key formats in `extraction-coverage.md`,
  `package-manifests.md` and the changelog (8).
- **10 cite measurements**: "`internal/portal::assets` links its …", the
  report's own list of surprises in `code-graph-report.md`. They were true
  about this code when written. They are evidence, not documentation,
  and can go stale.
- **1 is a design reference** to the symbol: "per-rpc handlers
  (`internal/rpc::graphService.Ingest`) would be valuable".

**Lexical cues found none of the 11.** The key-format table's header is
"Kind | Key", not "Example", and the prose around the others says "keyed
by" or "for the package", not "for example".

Illustrations are about 1% of the references documents make. They matter
because they are over-represented among surprises, not because they are
common.

## Options

1. **Do nothing; say so in the report.** Surprises already come with a
   "why" question and a `graph_node` call to check. Add one line telling
   the reader that a document edge may be an illustration. Cheap and
   honest, but the noise stays: three of ten slots here.
2. **An author's mark.** Following `codeboard:mirrors` (`co-change.md`),
   a mark tells the linker that the names in a span are examples:
   - Markdown: an HTML comment `<!-- codeboard:examples -->` before a
     table, list or paragraph, covering that block.
   - Comments: `codeboard:example` on the comment.
   Marked names are either not linked, or linked with an `example`
   attribute (option 4). It is exact and costs nothing at extraction.
   It only helps where authors know about it. This repository could mark
   its 11 in one change; other repositories would not.
3. **Detect illustrations heuristically.** Cue words failed (0 of 11).
   Untested signals:
   - **Subject mismatch:** the target shares no words with the
     section's heading or the document's title (`Authenticator` under
     "Decisions" in `code-extraction.md`).
   - **Section fan-out:** a section whose spans reach many unrelated
     communities is a catalogue of formats, not a description of one part.
   - **Key-shaped text:** a span written as a full key (`dir::Name`) in
     a document about keys or extraction. This repository writes keys
     this way to illustrate; most repositories never do, so the signal
     may be unique to codeboard.
   Each needs measuring for false positives. Dropping a real design
   pointer would be worse than keeping an illustration.
4. **Keep the edge, rank it differently.** Instead of deciding whether a
   name is an example, the report could treat edges from documents and
   comments as their own class of bridge. They join areas by nature, so
   they could be ranked after code-to-code bridges or shown in a separate
   "documentation bridges" list. This needs no detection. It also demotes
   the real pointers (four of this repository's seven real surprises came
   from comments or documents), and one of the code-to-code surprises
   would then lead.

Options 2 and 4 combine: the report ranks documentation bridges separately,
and a mark removes known illustrations from all results.

## What would settle it

- **Other repositories.** Codeboard writes about its own key formats more
  than most code bases do. Run `example_spans.py` and read the top
  surprises on voucher, utopia and two or three public repositories with
  substantial docs. If illustrations rarely appear outside codeboard,
  option 1 (or 2, for this repository alone) is enough.
- **Harm beyond the report.** Check whether illustrations change
  `graph_impact`, `graph_affected` or `documented_in` answers an agent
  would act on. If they only cost report slots, ranking (option 4) is
  proportionate; if they mislead impact analysis, they need removing
  (option 2 or 3).
- **Measurement citations.** The 10 cited measurements are a separate
  question: true statements that go stale. Whether they should count as
  "documents this code" belongs with `doc-history-links.md`, not here.

## Not decided

Whether anything changes. The evidence so far is one repository and one
report. The script and this record exist so the next look starts from
numbers.
