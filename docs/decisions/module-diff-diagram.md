# Decision: a diagram of what a change does to the architecture

Status: accepted in part, 2026-12-21. Built: the module diff, its Mermaid
and SVG drawings, `graph_diff` with `diagram: mermaid|svg`, `codeboard
client diagram`, and `pr_impact` and `pr_triage` with `diagram: true`.
Not yet built: a portal view, and posting the diagram to a pull request.
Code: `internal/codegraph/modulediff.go`,
`internal/codegraph/export/mermaid.go`, `internal/codegraph/export/diffsvg.go`,
`internal/client/diagram.go`, `internal/client/prs.go`,
`cmd/codeboard/client_diagram.go`.

Archify's `archify-pr` skill attaches a diagram of a pull request's
architectural change to the pull request (`docs/roadmap/archify-gaps.md`,
section 5), and graphify exports a Mermaid call flow
(`graphify-parity.md`, gap 4). Codeboard's `graph_diff` and `pr_impact`
answered in text, and its drawn exports drew a whole graph or a
neighbourhood, never a change.

## Decisions

- **Draw modules, not declarations.** A pull request changes hundreds of
  declarations, and a reviewer asks which parts of the system it touches
  and what new dependencies it adds. The diagram's nodes are the modules
  `graph_rules` and `graph_cycles` use: Go packages, other languages'
  files, and dependencies (`dep:` keys). Its edges are the imports between
  them.
- **One pure function, on the server and in the client.**
  `DiffModuleGraphs` takes two module graphs, the changed files and the
  rules. The server builds the module graphs from two synced branches
  (`graph_diff` with `diagram`), and the client builds them from two local
  extractions (`codeboard client diagram --base origin/main`). CI therefore
  needs no server, as with `rules check`, and both give the same answer
  for the same trees.
- **What counts as changed.**
  - A module is added or removed when it exists on one side only.
  - It is changed when a file in it adds, removes or changes a
    declaration (kind or signature, as `graph_diff` counts), or when the
    caller names one of its files.
  - Body-only edits change no declaration, so the graph cannot see them.
    `files` (on the server) lets a pull request's paths count. The client
    compares extractions, so the same limit applies there.
  - Changed files outside every module, such as documents and
    configuration, are counted (`other_files`) but not drawn.
- **Dependencies.** A dependency is added or removed when the module pair
  has an import on one side only. Imports from test code are left out, as
  rules leave them out by default. Each dependency keeps its first import
  (by file, then line), so the diagram can point at it.
- **Rules use the head's rules on both sides.** The head's
  `.codeboard/rules` is checked against both module graphs, and each side
  is the other's baseline, as in `graph_rules` with `baseline`.
  - Violations only the head has are introduced. Those only the base has
    are fixed.
  - Every hop of such a violation's import chain is drawn, including
    unchanged ones. A transitive violation that a new import completes
    therefore shows its whole path, labelled with the rule.
  - A pull request that edits the rules is judged by its own rules.
- **Capped, and ranked first.** At most 40 modules are drawn by default
  (150 at most) and three times as many edges. Past those limits, the
  diagram keeps modules on a broken or fixed rule's chain first, then
  added and removed modules, then changed modules by how much changed,
  then modules shown only because they are the other end of a
  dependency. Counts stay complete, and `truncated` says that something
  was left out.
- **Deterministic text.** The modules and edges are sorted by key, so the
  same change gives byte-identical Mermaid. A pull request comment that is
  rewritten on each push changes only where the code did. Archify's
  model-written diagrams cannot do this.
- **Safe to paste into a comment.** Module keys, rule text and ref names
  come from the repository.
  - Labels keep letters, digits and `./_-:@+~,=*`. Every other character
    becomes a Mermaid entity code (`#34;`), so a label cannot close
    itself, start a link or an `%%{init}%%` directive, or carry HTML.
  - The header comment keeps only ASCII letters, digits and a few marks.
  - The renderer writes only `<br/>` itself.
  - A test checks every line against the grammar the renderer writes.
    `research/scripts/mermaid-render` renders diagrams with Mermaid
    11.17.2 (`securityLevel: strict`) in headless Chromium. The golden
    diagram and one built from the export tests' hostile strings both
    render, and their SVGs hold no script, event handler or external link.

- **SVG, laid out here rather than from the stored layout.** The first
  plan took positions from the base branch's stored layout
  (`code-graph-layout.md`). That fails three ways: a client drawing two
  extractions has no stored layout, the modules a change adds have no
  stored position, and a force layout of packages scattered by community
  reads worse than a drawing of who imports whom. `DiffSVG` lays out the
  few modules drawn itself (`diffLayout`):
  - **Layers.** Modules go in layers from left to right, each module in
    the layer of the longest import chain reaching it, so what a module
    imports lies to its right. Cycles are broken by a depth-first search in
    key order, for ranking only: a cycle's back edge is still drawn, looping
    below the boxes.
  - **Order within a layer.** By key, then four sweeps of the barycentre
    heuristic, which pulls connected modules level and reduces crossings.
  - **Unconnected modules.** Changed modules with no drawn dependency sit
    in a grid below the layers.
  - **Gaps and canvas.** The gap after a layer fits the widest rule label
    on an edge leaving it, and the canvas fits the header and the legend.
  Every tie breaks by key, so the bytes depend only on the diff. Positions
  move only when the modules drawn do, which is the stability the stored
  layout was meant to give.
- **The SVG is as plain as the graph export's.** It holds only `svg`, `g`,
  `rect`, `path`, `text`, `title` and `desc` elements. Arrowheads are
  computed paths rather than markers, so it has no `url()` reference, no
  script, no link and no event handler. Every string is escaped XML text,
  and a test parses hostile output strictly against that allowlist. Each
  box and arrow has a `<title>`, so a browser shows the module, its counts
  and the import's file and line on hover.

- **Pull request tools return the diagram; they do not post it.**
  `pr_impact` and `pr_triage` are read-only. They read GitHub and ask the
  server, and an earlier draft of this record wrongly said `pr_triage`
  posts a comment. With `diagram: true`, each pull request gets an
  `architecture` field. It holds the counts, the rule violations
  introduced and fixed, and the Mermaid diagram, all from `graph_diff`
  with `diagram: mermaid` on its base and head branches and its files.
  The module lists are left out, since the diagram shows them, which
  keeps a triage of many pull requests small. The option is off by
  default for the same reason.
  - **The head branch must be synced.** The server holds graphs only of
    synced branches. For any other branch, `architecture_error` gives the
    server's answer and the command that draws the diagram locally,
    `codeboard client diagram --base origin/BASE --rev origin/HEAD`.
    `pr_triage` does not extract branches itself: at about 7 s for each
    pair of trees on this repository, triaging ten pull requests would
    take over a minute.

## Measured

`codeboard client diagram` on this repository, from `6dbd454` to
`871634b` (164 files, 12,238 lines added), took 6.7 s, nearly all of it
extracting both trees. It drew 9 modules: 7 changed packages, a new
external test package (`internal/postgres_test`) and `go.yaml.in/yaml/v3`,
which `internal/extract/java` and `internal/extract/python` newly import.
`git diff` confirms both imports come from new files. The tests and
fixtures those commits added stayed out.

## Not built yet

- **Portal.** The diff view would get the diagram, from an API endpoint
  that returns the module diff.
- **Posting to the pull request.** Writing a comment to GitHub would be
  the client's first write to GitHub. It needs a token that may write,
  a decision on whether an agent may publish without a person's
  approval, and a sticky comment it updates rather than adds to. Until
  then, an agent can post `pr_impact`'s diagram through its own GitHub
  tools, and CI can post `codeboard client diagram` output itself. The
  SVG is for surfaces that do not render Mermaid: the portal, documents
  and CI artefacts.

## Open questions

- Test-only Go packages (`package x_test`) are modules, so a new one is
  drawn as added. Leaving them out would match rules' default, but would
  hide that a change added tests.
- Whether a module whose only change is a moved declaration (same key,
  new file) should count as changed. Today it does not, as in
  `graph_diff`.
