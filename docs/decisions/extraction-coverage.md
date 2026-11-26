# Decision: extraction coverage beyond Go, Python, TypeScript and Rust

Status: accepted in part, 2026-11-26. It extends
`docs/decisions/code-extraction.md` (the extractor model) and
`docs/decisions/tree-sitter-runtime.md` (how grammars run). The six types
from Java down were added from `graphify-parity.md`.

| Type | Status |
| --- | --- |
| Cross-language linking, Markdown | done (`internal/extract/link.go`, `internal/extract/markdown`) |
| Environment variables: nodes, reads and writes in Go, Python, TypeScript/JavaScript and Rust, mentions in Markdown | done (`internal/extract/env.go`) |
| HTML, CSS | done (`internal/extract/web`) |
| YAML, SQL, Terraform, Protocol Buffers, ASN.1 | in progress |
| C, C++, Bash, Perl, OpenAPI, JSON, XML, PDF, images, Java, C#, Swift | planned |

## Problem

The client extracts Go, Python, TypeScript/JavaScript and Rust. Repositories
also hold C and C++, shell and Perl scripts, web front ends (HTML, CSS), and
documentation (Markdown, PDFs and images), interface definitions (Protocol
Buffers, ASN.1 and OpenAPI), and JSON and XML configuration.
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
| Protocol Buffers | `.proto` | `bufbuild/protocompile` parser (pure Go) | `protobuf` |
| ASN.1 | `.asn`, `.asn1` | small hand-written parser of module notation | `asn1` |
| OpenAPI | `.yaml`, `.yml`, `.json` with a top-level `openapi` or `swagger` key | `go.yaml.in/yaml/v3` nodes (JSON is YAML) | `openapi` |
| JSON | `.json` | `encoding/json` token stream | `json` |
| XML | `.xml` and recognised manifests | `encoding/xml` | `xml` |
| PDF | `.pdf` | pure-Go reader, to be chosen (see Open questions) | `pdf` |
| Images | `.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.svg` | `image.DecodeConfig`, `x/image/webp`, `encoding/xml` | `image` |
| Java | `.java` | tree-sitter-java (WebAssembly) | `java` |
| C# | `.cs` | tree-sitter-c-sharp | `csharp` |
| Swift | `.swift` | tree-sitter-swift (community, `alex-pinkus`) | `swift` |
| SQL | `.sql` | tree-sitter-sql (community, `DerekStride`) | `sql` |
| Terraform | `.tf`, `.tfvars` | `hashicorp/hcl/v2` `hclsyntax` (pure Go) | `terraform` |
| YAML | `.yaml`, `.yml` (recognised kinds) | `go.yaml.in/yaml/v3` nodes | `yaml` |

- **`.h` is C**, unless the same directory holds C++ sources and no C
  sources. Then it is C++. That is a path-only rule, so it stays
  deterministic.
- **Shebang detection** reads at most the first 128 bytes of extensionless
  files. It never reads the file mode, which git trees and checkouts can
  disagree on.
- **Why goldmark and not tree-sitter-markdown:** the tree-sitter grammar is
  split into block and inline grammars that must be stitched together, and
  is not CommonMark-exact. goldmark is, and needs no module.
- **Why protocompile for `.proto`:** Buf's compiler front end (Apache-2.0),
  the same parser as the `buf` the Makefile runs. It is a new dependency:
  `buf` runs with `go run`, outside `go.mod`. It gives an AST with positions
  and comments. tree-sitter's proto grammars are community
  ones and lag the language (editions).
- **Why hand-written for ASN.1:** neither tree-sitter nor Go has a
  maintained parser of X.680 notation (`encoding/asn1` handles DER values,
  not schemas). Only module structure is needed (below), which a scanner
  over tokens, comments and balanced braces handles.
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
- **`configures`** (new kind): code or configuration sets an environment
  variable. Reads are `references`. See Environment variables.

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

Implemented with HTML in one extractor, `web` (`internal/extract/web`),
because a page's classes resolve against the stylesheets it loads.

- **Nodes:**
  - `selector` nodes for class and id selectors (`web/app.css::.btn`).
    Every class in a compound or combined selector counts
    (`.btn:hover, .btn.active` gives `.btn` and `.active`); pseudo-classes
    (`:root`, `:hover`) do not. Rules for the same selector in a file merge
    into one node, which keeps the first rule's lines, selector text
    (signature) and preceding comment (summary).
  - `variable` nodes for custom properties (`web/app.css::--accent`), and
    `keyframes` for `@keyframes` names (`web/app.css::@spin`).
  - Element and attribute selectors are not nodes. There would be too many,
    with too little identity.
- **Edges:**
  - `@import` is `imports`.
  - `var(--x)` and `animation` / `animation-name` values are `references`
    from the rule's first selector (or the file) to the variable or
    keyframes: `extracted` when defined in this file or one it imports,
    transitively, else by name across the corpus (`inferred` 60, two or
    three `ambiguous` 25).
  - `url()` in any declaration (backgrounds, fonts) is a `references` path.
    It is matched with a regular expression over the declaration, because
    the grammar turns unquoted relative URLs (`url(../a.png)`) into errors.
- `.min.css` is skipped. SCSS and Less are out of scope; they have their own
  grammars, and could follow later in the same shape.

### HTML

- **Nodes:**
  - The file node, with the document's `<title>` as its summary (entities
    decoded, template actions removed).
  - `anchor` nodes for elements with an `id`
    (`site/docs.html::#install`, spanning the element), so
    `docs.html#install` links resolve. The linker tries `path::#fragment`
    after `path::fragment`.
- **Edges:**
  - `<script src>` and `<link rel="stylesheet">` are `imports` from the
    file. Other `<link>`s (icons, manifests, preloads) are `references`.
  - `href`, `src`, `poster`, `data` and `action` on `a`, `area`, `img`,
    `iframe`, `frame`, `embed`, `source`, `track`, `video`, `audio`,
    `object`, `form` and `input` are `references`, when local. They come
    from the innermost enclosing element with an id, else the file, so a
    link inside `<section id="install">` belongs to that section.
  - `class="a b"` gives `references` edges to the `.a` and `.b` selectors,
    from the same source. Selectors in the page's own `<style>` blocks and
    in the stylesheets it loads (with their imports) are `extracted`; else
    by name across the corpus (`inferred` 60, two or three `ambiguous` 25).
  - Destinations are resolved by `extract.LocalLink`, shared with Markdown.
    External URLs, `data:` URLs and template expressions (`{{...}}`,
    `{%...%}`, `${...}`) are not edges.
- **Inline `<style>` blocks** are parsed with the CSS front end after the
  pages, and their selectors and variables belong to the page
  (`site/index.html::.hero`), with lines offset to the page.
- **Inline `<script>` bodies are not parsed yet.** Their declarations would
  need the TypeScript front end to accept a fragment with a line offset.
- **Template languages are not parsed.**
  - Go `html/template` files (this repository's portal) and Jinja-style
    files still parse as HTML, because their actions are text to the HTML
    grammar. Classes inside actions (`{{if .On}}active{{end}}`) still
    count, since they are applied when the condition holds.
  - Templates usually load stylesheets by their served URL
    (`/static/portal.css`), not their repository path, so their classes
    resolve by name (`inferred`), as the portal's do.
  - `{{define}}` / `{{template}}` links between templates are a possible
    later addition.
  - `.vue` and `.svelte` are out of scope.
- **Not linked yet:** HTML ids to CSS id selectors (`#main` in both).

**Measured** (32-thread x86-64, 8 parse workers):

| Corpus | Files | HTML/CSS bytes | Time | Peak RSS | Nodes | Edges |
| --- | --- | --- | --- | --- | --- | --- |
| This repository | 335 | under 1 MB | 0.36 s | not measured | 4,282 | 16,015 |
| `/usr/share/gtk-doc` | 2,699 | 74 MB | 6.4 s | 1.2 GB | 21,706 | 114,491 |

Both runs use every extractor (`codeboard graph extract`). The web
extractor alone takes 5.7 s of gtk-doc's 6.4 s.

- On this repository: 56 selectors, 18 anchors, 73 extracted and 99
  inferred references from pages and stylesheets.
- On gtk-doc, 82% of CPU time is in the WebAssembly parser. The HTML
  grammar runs at about 1.6 MB/s per core, half Python's 3.5 MB/s. Per-file
  parse caching (`code-extraction.md`, Next) is the remedy for large
  documentation trees.
- The two grammars add 309 KB of WebAssembly to the binary.

### Markdown

- **Nodes:**
  - **File node:** named by its file name, like every other file node, so
    `graph_find` finds `README.md`. Its summary is the document's first
    paragraph. The H1 is a section node, which is what `graph_search`
    embeds.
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
- **Front matter** (YAML or TOML) is blanked before parsing, keeping line
  numbers, so it never parses as a heading.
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
  - `$defs` / `definitions` entries are `schema` nodes keyed by JSON
    Pointer (`schemas/user.json::/$defs/Address`), with their `description`
    as summary.
  - `$ref`s are `references`. A `$ref`'s fragment is a JSON Pointer, so
    `other.json#/$defs/Address` resolves through the linker's key-suffix
    rule with no special case.
- **Maven `pom.xml`:** `<modules>` entries are `imports` to the child
  `pom.xml`.
- **MSBuild (`.csproj`, `.fsproj`, `.vbproj`, `.props`, `.targets`):**
  `ProjectReference` and `Import` are `imports`.
- **XSD and XSLT:** `include` / `import` with a relative location, and
  XInclude `href`, are `imports`.
- OpenAPI documents have their own section below.

### Protocol Buffers

- **Nodes:**
  - `package` (the proto package) and the file node.
  - `message`, `enum` and `service`. Nested messages and enums nest by
    name.
  - `rpc` per service method, and `field` per message field and enum value.
    Fields are what schema questions ask about ("which messages carry a
    `scope_id`?").
  - Keys are file-based, with proto names inside:
    `proto/codeboard/v1/graph.proto::GraphService.Ingest`,
    `...::IngestRequest.files`. Qualified names are full proto names
    (`codeboard.v1.GraphService.Ingest`).
  - Signatures: `rpc Ingest(IngestRequest) returns (IngestResponse)`, and
    `repeated File files = 3` for fields. Leading comments are summaries.
- **Edges:**
  - `import "x/y.proto"` is `imports`. Import paths are relative to an
    include root, so they resolve by the roots in `buf.yaml` /
    `buf.work.yaml` when present (`extracted`), else by unique path suffix
    in the corpus (`inferred` 60). `google/protobuf/*` well-known types are
    not in the corpus and give no edge.
  - Field types and rpc request/response types are `references` to the
    message or enum. Names resolve by protobuf scoping rules (innermost
    scope outwards, then the package, then imported packages), so they are
    `extracted`.
  - `service -method-> rpc` and `message -contains-> field`, as for code.
  - `extend` blocks attach their fields to the extended message with a
    `references` edge.
- **Generated code is not linked to its schema yet.** An edge from
  `GraphService.Ingest` to the Go handler that implements it
  (`internal/rpc::graphService.Ingest`) would be valuable. It needs per-
  plugin naming rules (connect-go, grpc-go, protoc-gen-go), so it is an
  open question.

### ASN.1

- **Nodes:**
  - `module` per module definition
    (`specs/pkix.asn::PKIX1Explicit88`), with its OID in `attrs.oid` when
    given.
  - `type` per type assignment (`Name ::= SEQUENCE { ... }`), `value` per
    value assignment, and `class` per information object class. Keys sit
    under the module: `specs/pkix.asn::PKIX1Explicit88.Certificate`. A file
    may define several modules.
  - Signatures: the assignment's right-hand side up to its first `{`, e.g.
    `Certificate ::= SEQUENCE`. The comment block (`--`) above an
    assignment is its summary.
- **Edges:**
  - `IMPORTS a, b FROM OtherModule` is `imports` from module to module.
    Modules are found by name across the corpus (`extracted` if unique,
    `ambiguous` 25 for two or three, matched by OID first when both sides
    state one).
  - Type references in a definition's body (component types,
    `SEQUENCE OF X`, parameterised types) are `references`: to an imported
    name through its module (`extracted`), to a local assignment
    (`extracted`), and otherwise not at all.
  - `module -contains-> assignment`.
- **Out of scope:** X.208 macros, and deeper semantics (tagging,
  constraints, value checking). The extractor reads structure, not
  encodings.

### OpenAPI

- **Detection:** a `.yaml`, `.yml` or `.json` file whose top-level mapping
  has an `openapi` (3.x) or `swagger` (2.0) key. Other YAML is not
  extracted, except as a bare link target.
- **Nodes keyed by JSON Pointer,** like JSON Schema, so `$ref`s resolve
  without special cases:
  - `operation` per path and method:
    `api/openapi.yaml::/paths/~1users~1{id}/get`. Its name is the
    `operationId`, or `GET /users/{id}` without one. The qualified name is
    `GET /users/{id}`, and the summary is `summary`, else the first
    paragraph of `description`. Parameters and the response codes go in the
    signature (`GET /users/{id}(id) -> 200, 404`).
  - `schema` per `components/schemas` (3.x) or `definitions` (2.0) entry,
    with its `description` as summary.
  - `parameter`, `response`, `requestBody` and `securityScheme` entries
    under `components` are nodes too, since `$ref`s target them.
  - The file node's summary is `info.title` and `info.summary`.
- **Edges:**
  - Every `$ref` is a `references` edge from the enclosing operation or
    component. Local (`#/components/schemas/User`) and relative-file
    (`./schemas/user.yaml#/User`) refs both resolve through the linker,
    `extracted`.
  - `tags` are not nodes. They are labels, and stay in `attrs.tags`.
- **Links to handlers are an open question,** as for protobuf services: an
  `operationId` often matches a handler name, but by convention only.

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

### Java

`package`, `class`, `interface`, `enum`, `record`, `method`,
`field`. Keys use the package (`com.shop.Cart.add`), as Go's do, because
Java's package and directory agree by convention. `import` and
`extends` / `implements` resolve by fully qualified name (`extracted`);
wildcard imports and same-package names by lookup in the package.

### C#

`namespace`, `class`, `struct`, `interface`, `enum`, `record`,
`method`, `property`. Namespaces do not follow directories, so keys are
file-based (`src/Cart.cs::Shop.Cart.Add`). `using` plus the project's
namespaces resolve types; `partial` classes merge by qualified name with a
`defines`-style edge per part. `.csproj` `ProjectReference` is already
planned under XML.

### Swift

`class`, `struct`, `enum`, `protocol`, `extension`, `func`,
`var`. Modules come from `Package.swift` targets; `extension` members
attach to the extended type (`method`), and protocol conformance is
`implements`. The grammar is a community one, so the grammar-quality
caveat for Perl applies.

### SQL

`table`, `view`, `column`, `index`, `function` and `trigger`
nodes from DDL, keyed by schema-qualified name inside the file
(`migrations/00010_code_graph.sql::public.code_nodes`). `REFERENCES` (foreign
keys) are `references` edges column to column; `ALTER TABLE` in a later
migration attaches to the table from the first. The dialect is
PostgreSQL first. Queries in `.sql` files (sqlc's `-- name:` blocks) are
`query` nodes with `references` to the tables they read and write.

### Terraform

`resource`, `data`, `module`, `variable`, `output` and
`local` nodes (`infra/main.tf::aws_s3_bucket.logs`). Expressions
referencing them are `references` (`extracted`, because HCL references
are static). A local `module` `source` is `imports` to the module
directory's files; `file()` and `templatefile()` with literal paths are
`references`.

### YAML

Only recognised kinds get more than a file node, as for JSON:

- **GitHub Actions** (`.github/workflows/*`): `job` and `step` nodes;
  `uses: ./path` is `imports`; `needs` is a `references` edge between
  jobs.
- **Compose:** `service` nodes; `build.context` / `dockerfile` reference
  the Dockerfile; `depends_on` links services.
- **Kubernetes manifests and Helm values:** one node per object
  (`kind/name`), with `references` for ConfigMap, Secret and
  ServiceAccount names used by workloads.
- OpenAPI stays in its own extractor (see OpenAPI).
- Any other YAML file gets a file node, so links into it resolve.

### Links from configuration and schemas into code

The new languages add links that cross from configuration and schemas into
code, through the same linking pass:

- **SQL ↔ code.** sqlc query nodes link to the Go functions sqlc generates
  for them (`GetPrincipal` → `internal/postgres/db::Queries.GetPrincipal`),
  `extracted` by sqlc's naming rule. Table names inside SQL string
  literals in other languages are `references` to the table, `inferred`.
- **Generated code ↔ schema.** The same rule shape covers protobuf services
  to connect-go handlers (see Open questions) and
  OpenAPI operations to handlers.
- **Environment variables.** Done for code and documents; deployment
  (Helm templates, Compose, Actions `env:`) comes with YAML. See
  Environment variables below.
- **Infrastructure ↔ code.** Compose and Kubernetes objects reference the
  Dockerfiles and images they build or run; Actions steps that run a
  repository script (`run: ./scripts/x.sh`) reference it, as Bash does.
- **Terraform ↔ Helm and Kubernetes.** A `helm_release` with a local
  `chart` path references the chart's `Chart.yaml`.
- Resolution strength is as in Cross-language linking: exact paths and
  naming rules are `extracted`; matches by name are `inferred` (60) or
  `ambiguous` (25).

### Environment variables

Implemented in `internal/extract/env.go`, with detection in each language
and `resolve.Module.AddEnv` for the tree-sitter ones.

- **Nodes:** one `env` node per variable, keyed `env:NAME`
  (`env:CODEBOARD_OLLAMA_URL`), with the name as name and qualified name.
  Only names, never values, enter the graph.
- **Where they live:** a variable belongs to no file, so `extract.Link`
  puts every variable some edge targets into one synthetic file,
  `.codeboard/env` (`extract.EnvPath`). It sits under a hidden directory,
  which `SkipDir` prunes, so no corpus file can collide with it. Ingest
  upserts nodes by key, so edges from unchanged files survive when the file
  changes; clients diff it by hash like any other file.
- **Edges:** `references` where code reads a variable, `configures` where
  code or configuration sets it, from the innermost declaration spanning
  the access (else the file).
  - **Go:** `os.Getenv`, `os.LookupEnv`, `os.Setenv`, `os.Unsetenv` (and
    `syscall`'s), and `Setenv(name, value)` methods (`t.Setenv`), with a
    constant name, literal or named: `extracted`. Packages outside the
    corpus are empty to the type checker, so these are recognised through
    the import, not their `types.Func`. A call with a constant to a corpus
    function that passes one of its parameters straight to `os.Getenv`
    (`func env(key, def string) string`) is `extracted` too. A computed name
    (a loop over a map of names) links the function's upper-case string
    constants, `inferred` 60.
  - **Python:** `os.environ[...]` (and a from-imported `environ`),
    `os.getenv`, `environ.get`, `setdefault`, `putenv`, `unsetenv`, `pop`
    and pytest's `monkeypatch.setenv` / `delenv`, with a plain string
    literal. Assignment to or `del` of a subscript sets.
  - **TypeScript/JavaScript:** members of `process.env`, `import.meta.env`
    and `Bun.env`, dotted, subscripted by a string or destructured
    (`const { A, B: b, C = "x" } = process.env`); `Deno.env.get`, `has`,
    `set` and `delete`. Assignment and `delete` set.
  - **Rust:** `std::env::var`, `var_os`, `set_var` and `remove_var` (also as
    `env::...`) with a string literal, and `env!` / `option_env!`.
  - Names computed at run time in Python, TypeScript and Rust give no edge.
- **Documents:** a Markdown code span that looks like a variable (upper
  case with an underscore: `CODEBOARD_TOKEN`, `$X_Y`, `${X_Y}`,
  `X_Y=value`) is a `Ref.Env`. It resolves, `inferred` 60, only to a
  variable some extractor linked, so a constant named in prose
  (`MAX_FILES`) never becomes a variable. Fenced code blocks are skipped,
  as for code spans.
- **For new extractors:** emit an edge to `extract.EnvKey(name)` with kind
  `extract.EnvReads` or `extract.EnvSets`; `Link` creates the node.
  Documents and other weak mentions use `Ref{Env: name}` instead.
- **Measured on this repository:** 88 variables. Go: 99 extracted edges
  (11 of them `configures`, mostly `t.Setenv` in tests) and 12 inferred,
  all real reads through loops over maps of names. TypeScript: 5, from the
  Playwright configuration and specs. Markdown: 163 mentions. Every
  `CODEBOARD_*` string in Go code is linked except name prefixes and an
  `onnx`-tagged test, which the fixed build context excludes.

### Versioning and limits

- **`extract.Version` bumps with each type,** since unchanged trees gain
  files and edges: `codeboard/3` with Markdown, `codeboard/4` with HTML and
  CSS (`codeboard/5` came with fields, `code-extraction.md`), `codeboard/6`
  with environment variables.
- **Measure before merging each type.** Every addition is measured on this
  repository and one large public corpus per language, like the tables in
  `code-extraction.md`: time, nodes, edges, warnings and calls by
  provenance.
- **Binary size is reported per grammar.** The four current grammars plus
  wazero added 7.8 MB. tree-sitter-cpp's parser is several times larger
  than the others.

## Order

1. ~~Cross-language linking pass and Markdown.~~ Done.
2. ~~HTML and CSS.~~ Done.
3. **In progress:** YAML with the environment-variable links, SQL with the
   sqlc link, Terraform, Protocol Buffers and ASN.1.
4. **C and Bash.**
5. **OpenAPI,** which reuses the JSON Pointer and linker rules.
6. **Recognised JSON and XML, and images,** which are small.
7. **Java and C#, then Swift.**
8. **C++ and Perl.** These are the largest grammar and the weakest grammar.
9. **PDF,** after the library question is settled.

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
- **Schemas to implementations.** Linking protobuf rpcs and OpenAPI
  operations to the code that serves them needs per-generator naming rules
  (connect-go, grpc-go, oapi-codegen). Worth doing once agents ask "what
  serves this endpoint?".
- **ASN.1 corpus.** Choose test modules: the PKIX RFC modules (RFC 5912)
  and 3GPP specifications are both large and use parameterised types and
  information object classes.
- **Go templates** (`{{define}}` / `{{template}}`) as nodes and edges:
  worth it for this repository's portal. It needs its own small parser.
- **hcl/v2 is MPL-2.0.** File-level copyleft is compatible with shipping an
  Apache-2.0 binary, but it is the first MPL dependency; confirm before
  adding it.
- **SQL dialects.** tree-sitter-sql is permissive across dialects; how much
  PostgreSQL-specific DDL (policies, `CREATE EXTENSION`, `DO` blocks) it
  parses needs measuring on `migrations/`.
- **Swift grammar quality** on modern Swift (macros, result builders).
