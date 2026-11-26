# Decision: extracting C, C++, shell, Perl, web and document files

Status: proposed, 2026-11-26. Nothing below is implemented yet. It extends
`docs/decisions/code-extraction.md` (the extractor model) and
`docs/decisions/tree-sitter-runtime.md` (how grammars run).

## Problem

The client extracts Go, Python, TypeScript/JavaScript and Rust. Repositories
also hold C and C++, shell and Perl scripts, web front ends (HTML, CSS), and
documentation: Markdown, PDFs and images, plus JSON and XML configuration.
Today those files are invisible to the graph. So an agent cannot get from a
design document to the code it describes, from a page to its scripts and
styles, or from a C caller to its callee.

This repository shows the gap. It has 100 Markdown files, and
`docs/decisions/*.md` name code constantly (`extract.Extractor`,
`internal/codegraph/validate.go`), but none of those mentions is an edge.

## Constraints carried over

- **The server never receives source code** (`code-embeddings.md`). For
  documents, prose bodies count as source. Node text is limited to what code
  nodes already carry: names, signatures, short summaries, paths and lines,
  after credential redaction.
- **Static `CGO_ENABLED=0` client.** New grammars are WebAssembly modules
  built by `make grammars`, or the parser is pure Go.
- **Deterministic output.** Every rule below depends only on file contents
  and paths, never on the host, installed tools or file modes.
- **No schema change.** `codegraph.Validate` accepts any well-formed node
  kind, edge kind and language, so new types need extractors, not
  migrations.

## Decisions

### Parsers

| Type | Files | Parser | Language |
| --- | --- | --- | --- |
| C | `.c`, `.h` | tree-sitter-c (WebAssembly) | `c` |
| C++ | `.cc`, `.cpp`, `.cxx`, `.hh`, `.hpp`, `.hxx`, `.ipp` | tree-sitter-cpp | `cpp` |
| Bash | `.sh`, `.bash`; extensionless files with an `sh`/`bash` shebang | tree-sitter-bash | `bash` |
| Perl | `.pl`, `.pm`, `.t`; extensionless files with a `perl` shebang | tree-sitter-perl (community) | `perl` |
| CSS | `.css` | tree-sitter-css | `css` |
| HTML | `.html`, `.htm` | tree-sitter-html | `html` |
| Markdown | `.md`, `.markdown` | goldmark (pure Go, CommonMark + GFM) | `markdown` |
| JSON | `.json` | `encoding/json` token stream | `json` |
| XML | `.xml` and recognised manifests | `encoding/xml` | `xml` |
| PDF | `.pdf` | pure-Go reader, to be chosen (see Open questions) | `pdf` |
| Images | `.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.svg` | `image.DecodeConfig`, `x/image/webp`, `encoding/xml` | `image` |

- **`.h` is C**, unless the same directory holds C++ sources and no C
  sources. Then it is C++. That is a path-only rule, so it stays
  deterministic.
- **Shebang detection** reads at most the first 128 bytes of extensionless
  files. It never reads the file mode, which git trees and checkouts can
  disagree on.
- **Why goldmark and not tree-sitter-markdown:** the tree-sitter grammar is
  split into block and inline grammars that must be stitched together, and
  is not CommonMark-exact. goldmark is, and needs no module.
- **Why the standard library for JSON and XML:** only recognised files get
  more than a file node (below), so a general grammar buys nothing. Decoder
  input offsets give line numbers.
- **Pinned grammars** join `csrc/build.sh` and `wasm/LICENSES.txt` like the
  existing four. A grammar whose release lacks a generated `parser.c` is
  regenerated with the tree-sitter CLI, which the build already needs for
  the Python patch.

### Cross-language linking

Today each extractor resolves within its own language. Documents and markup
mostly point at other languages' nodes, so `extract.Extract` gains a final
pass:

- **Extractors may return pending references:** a source key, a target
  path, an optional fragment or line, or a code span, plus the reference
  line.
- **After every extractor has run,** `Extract` resolves them against an
  index of all emitted nodes (key, name, qualified name, path, line range).
  Resolved references become edges in the source's file, so ingest's
  replace-by-file rule still holds.
- **Resolution, strongest first:**
  - **Path → file node:** `extracted` (100). File keys are paths in every
    language, Go included.
  - **Path + `#fragment`:** a Markdown section or HTML anchor is
    `extracted`. A GitHub-style line fragment (`#L40`, `#L40-L52`) resolves
    to the innermost declaration spanning that line, also `extracted`.
  - **Code span → symbol:** see Markdown. `inferred` or `ambiguous`.
- **Link targets that no extractor handles** (a `.yaml`, `.txt` or `.sql`
  file) get a bare file node, so the edge survives instead of being dropped
  as unresolved. Only targets get one: it is not a catch-all file walk,
  which would press on `codegraph.MaxFiles`.
- External URLs (`http:`, `https:`, `mailto:`) are not edges. Neither are
  paths that leave the repository.

### Edge kinds

Existing kinds, plus one new one (`defines`), with these meanings:

- **`imports`:** a file loads another for its own use. That covers
  `#include`, `source` / `.`, `use` / `require`, `@import`,
  `<script src>`, `<link rel="stylesheet">`, tsconfig `extends`, XInclude
  and XSD/XSLT includes, and Maven modules / `ProjectReference`.
- **`references`:** a link or mention. That covers Markdown and HTML links,
  `<img>`, `<a>`, `<iframe>`, `var(--x)`, HTML `class` → CSS selector, and
  code spans.
- **`calls`, `inherits`, `contains`, `method`, `rationale_for`:** as for the
  existing languages.
- **`defines`** (new kind): a C/C++ definition → its declaration. See C and
  C++.

### C and C++

- **Nodes:**
  - **C:** `function`, `struct`, `union`, `enum`, `typedef`, `macro`
    (object- and function-like), and file-scope `variable`.
  - **C++** adds `class`, `namespace` and `method`.
  - Keys are file-based, like Python's: `src/net/conn.c::conn_open`,
    `include/net/conn.hpp::net.Conn.open`. Qualified names use the
    language's own form (`conn_open`, `net::Conn::open`).
  - Overloads, and declarations repeated under `#if` branches, merge into
    one node by key, as for TypeScript overloads.
- **A declaration and its definition are both nodes,** each in its own
  file, joined by `defines` (definition → declaration, `extracted`). That
  applies to header prototypes and to C++ out-of-line members
  (`void Conn::open() {}` in a `.cpp`).
  - Keeping both nodes keeps each file's output independent of every other
    file, which incremental ingest needs.
  - Uses resolve to the declaration the caller can see, because that is
    what the source names. Agents follow `defines` to reach the body.
- **Includes:**
  - `"quoted"` includes resolve relative to the including file, then
    against the corpus by unique path suffix (`inferred` 60, or `ambiguous`
    25 when two or three files match).
  - `<angle>` includes resolve only by unique path suffix, so a project's
    own `include/` directory works without `-I` flags. System headers fall
    out because they are not in the corpus.
  - `compile_commands.json` is not read. It is usually untracked, and
    reading it would make output depend on build configuration.
- **Calls:**
  - **`extracted`:** a same-file `static` function, or a declaration
    visible through the file's resolved includes, transitively.
  - **C:** otherwise, a unique external definition of that name in the
    corpus (`inferred` 60).
  - **C++:** member calls on receivers of unknown type use the existing
    50/25 tiers. Templates, ADL and overload selection are not modelled;
    calls they would decide are `ambiguous` or have no edge.
- **Macros:**
  - A function-like macro's invocations are calls to the `macro` node.
  - Calls inside macro bodies use the same `name(` token scan as Rust
    macros.
  - Code under `#if 0` is skipped. Other conditionals contribute both
    branches.
- **Summaries:** the comment block directly above a declaration (`/** */`,
  `///`, or a plain `//` / `/* */` block), cleaned with
  `resolve.CleanComment`. Rationale markers work as everywhere else.

### Bash

- **Nodes:** the file node and `function` nodes
  (`scripts/release.sh::build_image`).
- **`source` / `.`** with a literal or `$(dirname "$0")`-relative path is
  `imports`. Paths built from other variables are skipped.
- **Calls:**
  - **`extracted`:** a command word naming a function from the same file or
    a sourced file.
  - **`references`:** a command word that is a corpus path
    (`./scripts/x.sh`, `bash hack/gen.sh`).
  - Anything else (external commands) is not an edge.
- **Summaries:** the comment block above a function. A file's summary is the
  comment block after its shebang.

### Perl

- **Nodes:** `package` and `function` (subs), keyed by file:
  `lib/Shop/Cart.pm::Shop::Cart.add`. Qualified name `Shop::Cart::add`.
- **`use` / `require Module::Name`** resolves to the unique corpus file
  ending in `Module/Name.pm` (`extracted` if it is under `lib/`, else
  `inferred` 60).
- **`use parent` / `use base` / `@ISA`** with literal class names are
  `inherits` edges.
- **Calls:**
  - `Pkg::f()` and `Pkg->m()` are `extracted` through the import.
  - `$obj->m()` uses the 50/25 tiers.
- **Summaries:** POD directly above a sub (`=head2 name` / `=item name`
  through `=cut`), first paragraph only.
- **Grammar quality is the weakest of the set.** A file that parses with
  errors still emits what parsed, plus a warning, as other languages do.

### CSS

- **Nodes:**
  - `selector` nodes for class and id selectors (`web/app.css::.btn`). Every
    rule for the same selector in a file merges into one node.
  - `variable` nodes for custom properties (`web/app.css::--accent`), and
    `keyframes` for `@keyframes` names.
  - Element and attribute selectors are not nodes. There would be too many,
    with too little identity.
- **Edges:**
  - `@import` is `imports`.
  - `var(--x)` is a `references` edge to the variable: `extracted` when
    defined in this file or an imported one, else unique in the corpus
    (`inferred` 60).
- SCSS and Less are out of scope. They have their own grammars, and could
  follow later in the same shape.

### HTML

- **Nodes:**
  - The file node, with the document's `<title>` as its summary.
  - `anchor` nodes for elements with an `id`
    (`site/docs.html::#install`), so `docs.html#install` links resolve.
- **Edges:**
  - `<script src>` and `<link rel="stylesheet">` are `imports`.
  - `<a href>`, `<img src>`, `<iframe src>` and `<form action>` are
    `references`, when local.
  - `class="a b"` gives `references` edges to the `.a` and `.b` selector
    nodes, preferring stylesheets the page imports (`extracted`), then by
    unique name (`inferred` 60, `ambiguous` 25).
- **Inline `<script>` and `<style>` bodies** are parsed with the
  JavaScript and CSS front ends. Their declarations belong to the HTML file
  (`site/index.html::init`), with lines offset to the page.
- **Template languages are not parsed.**
  - Go `html/template` files (this repository's portal) and Jinja-style
    files still parse as HTML, because their actions are text to the HTML
    grammar.
  - `{{define}}` / `{{template}}` links between templates are a possible
    later addition.
  - `.vue` and `.svelte` are out of scope.

### Markdown

- **Nodes:**
  - **File node:** its name is the first H1 if there is one. Its summary is
    the first paragraph.
  - **`section` per heading:** keyed by the GitHub anchor slug
    (`docs/decisions/rls.md::decision`, with `-1`, `-2` for repeats), so
    links with fragments resolve. The qualified name is the heading path
    (`Decision: database roles and row-level security over the scope tree
    › Decision`). Sections nest by level, with `contains` edges.
- **Section summary:** the section's first paragraph, flattened and clipped
  to 1,000 characters. This matches a docstring summary, which already goes
  to the server. Section bodies, lists, tables and code blocks are never
  sent (see Open questions).
- **Links and images** (inline, reference-style and autolinks) are
  pending path references. They resolve as described under Cross-language
  linking.
- **Code spans** that look like identifiers are pending code-span
  references:
  - **What counts:** a dotted or `::` path of at least two segments
    (`extract.Extractor`, `resolve.Resolve()`, `net::Conn`), with an
    optional trailing `()`. They match a node whose qualified name ends with
    those segments. One match is `inferred` 60; two or three are
    `ambiguous` 25; more give no edge.
  - A span that is a corpus path (`internal/codegraph/validate.go`) is
    `extracted`.
  - Single bare identifiers are not matched. Too many are common words or
    shell commands.
  - Spans inside fenced code blocks are not matched.
- **Front matter** (YAML or TOML) is skipped. A `title` key, if present,
  names the file node.
- **Rationale markers** in prose (`NOTE:`, `WHY:`) are not rationale nodes.
  They are aimed at code comments, and a document's whole text is already
  rationale.

### JSON and XML

Only recognised files get more than a file node. Any other `.json` or `.xml`
gets a file node, so links into it resolve, and nothing else.

- **`package.json`:** `main`, `module`, `types`, `bin` and `exports` paths
  are `references`. Workspace package resolution keeps living in the
  TypeScript extractor.
- **`tsconfig.json` / `jsconfig.json`:** `extends` and `references[].path`
  are `imports`. JSON with comments is accepted, as the TypeScript extractor
  already does.
- **JSON Schema** (has `$schema`):
  - `$defs` / `definitions` entries are `schema` nodes, with their
    `description` as summary.
  - Relative `$ref`s are `references` to the definition node or file.
- **Maven `pom.xml`:** `<modules>` entries are `imports` to the child
  `pom.xml`.
- **MSBuild (`.csproj`, `.fsproj`, `.vbproj`, `.props`, `.targets`):**
  `ProjectReference` and `Import` are `imports`.
- **XSD and XSLT:** `include` / `import` with a relative location, and
  XInclude `href`, are `imports`.
- **OpenAPI documents** (operations as nodes, keyed by `operationId`, with
  their `summary`) would be valuable, but are deferred to keep this
  proposal bounded.

### PDF

- **Nodes:**
  - **File node:** summary from the document's Title and Subject (Info
    dictionary, or XMP when there is no Info).
  - **`section` per outline entry (bookmark):** nested by level, with
    `contains`. The page number goes in `attrs.page`. Lines stay empty,
    because PDFs have no lines.
- **No body text,** for two reasons: content stays on the client, and
  extraction from multi-column or scanned PDFs is unreliable enough to
  mislead an agent.
- **Hostile input:**
  - Files over 32 MiB are skipped with a warning.
  - Parsing runs under a per-file deadline (5 s). A file that times out or
    panics costs that file, with a warning.
  - Encrypted PDFs get a file node only.

### Images

- **Nodes:** a file node with `attrs` `{format, width, height}`. An SVG's
  `<title>` is its summary.
- **Only headers are read:** `image.DecodeConfig` and the SVG root element.
  Images over 32 MiB get a file node with no attributes.
- **No OCR and no vision model.** Images matter mainly as targets: Markdown
  and HTML references to them now resolve instead of being dropped.

### Versioning and limits

- **`extract.Version` becomes `codeboard/3`** when the first of these ships,
  since unchanged trees gain files and edges. Each later type bumps it
  again.
- **Measure before merging each type.** Every addition is measured on this
  repository and one large public corpus per language, like the tables in
  `code-extraction.md`: time, nodes, edges, warnings and calls by
  provenance.
- **Binary size is reported per grammar.** The four current grammars plus
  wazero added 7.8 MB. tree-sitter-cpp's parser is several times larger
  than the others.

## Order

1. **Cross-language linking pass and Markdown.** This repository benefits
   at once: documents gain edges to code.
2. **HTML and CSS,** which share the class/selector linking.
3. **C and Bash.**
4. **Recognised JSON and XML, and images,** which are small.
5. **C++ and Perl.** These are the largest grammar and the weakest grammar.
6. **PDF,** after the library question is settled.

## Rejected alternatives

- **ctags for the long tail:** definitions only, no edges and no doc
  comments, an external C binary, and output that varies by ctags version
  and build. That breaks deterministic extraction.
- **Zoekt (or any trigram index) for documents and code text:** it indexes
  contents, so it would need source on the server, and its shard files sit
  outside row-level security.
- **One node per JSON or XML element:** noise, with no identity that
  survives edits.
- **Sending Markdown and PDF section bodies to the server for
  embedding:** deferred together with code bodies. See below.

## Open questions

- **Document bodies.** Should section bodies be embedded? Options 2 and 3 of
  `code-embeddings.md` ("Extending to source bodies") apply unchanged. This
  should be settled once for code and documents. Until then, headings and
  first paragraphs carry `graph_search`, and long-form knowledge belongs in
  memories.
- **PDF library.** Candidates are pdfcpu (Apache-2.0) and smaller readers.
  Requirements: pure Go, outline and Info/XMP access, recovers from
  malformed files, and deterministic. To be decided by a spike on a corpus
  of real-world PDFs.
- **tree-sitter-perl** is a community grammar. Check before adopting it
  that a pinned release builds with the current runtime, and how often it
  errors on CPAN code.
- **Go templates** (`{{define}}` / `{{template}}`) as nodes and edges:
  worth it for this repository's portal. It needs its own small parser.
