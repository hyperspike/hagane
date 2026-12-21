# Decision: a diagram of what a change does to the architecture

Status: accepted in part, 2026-12-21. Built: the module diff, its Mermaid
drawing, `graph_diff` with `diagram: mermaid` and `codeboard client
diagram`. Not yet built: an SVG drawing, a portal view, and `pr_triage`
attaching the diagram to its comment. Code: `internal/codegraph/modulediff.go`,
`internal/codegraph/export/mermaid.go`, `internal/client/diagram.go`,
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

## Measured

`codeboard client diagram` on this repository, from `6dbd454` to
`871634b` (164 files, 12,238 lines added), took 6.7 s, nearly all of it
extracting both trees. It drew 9 modules: 7 changed packages, a new
external test package (`internal/postgres_test`) and `go.yaml.in/yaml/v3`,
which `internal/extract/java` and `internal/extract/python` newly import.
`git diff` confirms both imports come from new files. The tests and
fixtures those commits added stayed out.

## Not built yet

- **SVG.** It would draw the module diff at stable positions for
  surfaces that do not render Mermaid. The stored layout moves when
  communities change (`code-graph-layout.md`), so the positions would come
  from the base branch's layout. That branch is usually `main`, which moves
  more slowly than a pull request.
- **Portal.** The diff view would get the diagram, from an API endpoint
  that returns the module diff.
- **`pr_triage`** would attach the Mermaid diagram to the comment it
  posts. Until then, CI can post `codeboard client diagram` output itself.

## Open questions

- Test-only Go packages (`package x_test`) are modules, so a new one is
  drawn as added. Leaving them out would match rules' default, but would
  hide that a change added tests.
- Whether a module whose only change is a moved declaration (same key,
  new file) should count as changed. Today it does not, as in
  `graph_diff`.
