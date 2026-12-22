# Decision: extraction coverage beyond Go, Python, TypeScript and Rust

Status: accepted in part, 2026-11-26. It extends
`docs/decisions/code-extraction.md` (the extractor model) and
`docs/decisions/tree-sitter-runtime.md` (how grammars run). The six types
from Java down were added from `graphify-parity.md`. Go assembly,
Dockerfile, Make, Just, Kconfig, draw.io and CUE were added on 2026-11-27.
Cedar, Rego, CMake, GraphQL, NASM, Graphviz, Mermaid and the Kubernetes
follow-ups (CRDs, Helm templates and values, more kustomize) were added
later the same day.
Linting and SAST findings are a separate proposal,
`code-graph-findings.md`.

| Type | Status |
| --- | --- |
| Cross-language linking, Markdown | done (`internal/extract/link.go`, `internal/extract/markdown`) |
| Claude Code memory files: `@path` imports in `CLAUDE.md` and `CLAUDE.local.md` | done (`internal/extract/markdown`) |
| Calls through interfaces (Go): `indirect_call` from interface methods to implementations, from conversions to the converted type's methods, and from calls through an unnamed interface (`x.(interface{ m() })`) to the methods of each type satisfying it, when at most 8 do | done (`internal/extract/golang/dispatch.go`, `emit.go`) |
| Dispatch and constructors (Python, TypeScript, Java, C#, Rust, Swift, C++): `indirect_call` from an interface, protocol, trait or base method to each subtype's own method of that name (constructors aside); calling a type also calls its constructor | done (`internal/extract/resolve`) |
| Typed locals (Swift, Rust): calls on a parameter or `let` of a stated type, or one initialised by calling a type (Rust: `T::f()`, `T { }`), resolve through that type and its fields | done (`internal/extract/swift`, `internal/extract/rust`) |
| Test fixtures (Go): tests linked to the `testdata` files and directories they name | done (`internal/extract/golang/fixtures.go`, `internal/extract/link.go`) |
| Environment variables: nodes, reads and writes in Go, Python, TypeScript/JavaScript and Rust, mentions in Markdown | done (`internal/extract/env.go`) |
| Configuration keys: viper reads and writes in Go, YAML config files, mentions in Markdown | done (`internal/extract/config.go`) |
| Program commands: cobra commands in Go, the command lines that run them | done (`internal/extract/golang/cobra.go`) |
| HTML, CSS | done (`internal/extract/web`) |
| SQL | done (`internal/extract/sql`) |
| Terraform | done (`internal/extract/terraform`) |
| Protocol Buffers | done (`internal/extract/protobuf`) |
| ASN.1 | done (`internal/extract/asn1`) |
| YAML: OpenAPI, GitHub Actions, Compose, Kubernetes, kustomize, Helm `Chart.yaml` | done (`internal/extract/yaml`) |
| Swift | done (`internal/extract/swift`) |
| C, C++ | done (`internal/extract/cfamily`) |
| Vue single-file components: scripts in place, template component tags, `<style>` blocks and template class names | done (`internal/extract/sfc`, `internal/extract/typescript/vue.go`, `internal/extract/web`) |
| TypeScript imports of components, styles and assets (Vite `?url`-style queries stripped) | done (`internal/extract/typescript`) |
| Vite root, public directory and `resolve.alias`; CSS modules (`*.module.css`, `<style module>`, `$style`, `useCssModule`) | done (`internal/extract/vite`, `internal/extract/typescript`, `internal/extract/web`) |
| protobuf rpcs to connect-go and grpc-go handlers and clients, and to Connect-ES and protobuf-es code and client calls | done (`internal/extract/golang/rpc.go`, `internal/extract/typescript/rpc.go`) |
| D-Bus (Rust zbus): an `rpc` node per member of each `#[interface(name = ...)]` impl, implemented by its methods and called by the methods of `#[proxy(interface = ...)]` traits; the generated `XProxy` and `XProxyBlocking` types implement the trait, so a proxy's callers reach the server | done (`internal/extract/rust/dbus.go`) |
| OpenAPI operations to Go routes and generated servers, and schemas to generated Go and TypeScript types; openapi-fetch requests | done (`internal/extract/golang/openapi.go`, `internal/extract/typescript/schemas.go`, `extract.Link`) |
| Vue template expressions (event handlers, bindings, directives, `{{ }}`) and options-API members | done (`internal/extract/typescript/vue.go`) |
| Svelte and Astro components; SvelteKit and Astro file routes (pages, endpoints, layouts, form actions) and the requests that reach them | done (`internal/extract/sfc/markup.go`, `internal/extract/typescript/markup.go`, `fileroutes.go`, `internal/extract/web/markup.go`) |
| `//go:embed` to embedded files, and to the Vite project whose build output is embedded | done (`internal/extract/golang/embed.go`) |
| SCSS: `.scss` files and `<style lang="scss">` blocks | done (`internal/extract/web/scss.go`) |
| vue-router routes and navigations; Go HTTP routes and the client requests that reach them | done (`internal/extract/typescript/routes.go`, `internal/extract/golang/routes.go`) |
| Go routes registered through local helpers and under computed bases; the middleware each route is served through | done (`internal/extract/golang/routes.go`, `internal/extract/golang/middleware.go`) |
| Make (with Kbuild), Kconfig (with defconfigs and C's `CONFIG_` symbols) | done (`internal/extract/makefile`, `internal/extract/kconfig`) |
| Bash | done (`internal/extract/bash`) |
| Flex and Bison (and lex and yacc) | done (`internal/extract/cfamily/lexyacc.go`, `lexyacc_link.go`) |
| Just, Dockerfile | done (`internal/extract/just`, `internal/extract/dockerfile`) |
| CMake | done (`internal/extract/cmake`) |
| Go assembly | done (`internal/extract/goasm`) |
| Java | done (`internal/extract/java`) |
| C# | done (`internal/extract/csharp`) |
| Zig (with `build.zig` modules and `build.zig.zon` path dependencies) | done (`internal/extract/zig`) |
| Lua (with LuaRocks rockspec modules and busted tests) | done (`internal/extract/lua`) |
| Perl, PowerShell | planned |
| Kotlin: declarations, imports, calls with Java in one resolver pass, JUnit and kotest tests; Spring and Ktor routes, Ktor and Retrofit requests; grpc-kotlin, grpc-java and Connect-Kotlin rpc links | done (`internal/extract/java/kotlin.go`, `kotlin_http.go`, `kotlin_grpc.go`, `kotlin_tests.go`) |
| Gradle projects, project dependencies, Maven coordinates and version catalogs (Kotlin and Groovy DSL) | done (`internal/extract/manifest/gradle.go`, `package-manifests.md`) |
| R, Julia | planned |
| JSON, XML, SVG, draw.io (`.drawio`, `.drawio.svg`, `.drawio.png`, and diagrams saved as `.xml`), SAML 2.0 metadata | done (`internal/extract/jsondoc`, `internal/extract/xmldoc`) |
| Manual pages: mdoc(7), with `.Xr` cross references, C functions and headers, environment variables and program commands; man(7) pages indexed by name for `.Xr` | done (`internal/extract/mandoc`) |
| Manual pages in man(7) (`.TH`, `.SH`): sections and `name(section)` references | planned |
| Packaging and build metadata: Automake, pkg-config, RPM spec, Debian, Arch `PKGBUILD`, Gentoo ebuild, Alpine `APKBUILD`, macOS packages and disk images; packages linked to their dependencies, contents and manual pages | proposed (`docs/decisions/packaging-graph.md`) |
| Raster images, PDF | planned |
| Graphviz, Mermaid (files and Markdown fences) | done (`internal/extract/diagram`) |
| CUE, Rego (and Gatekeeper ConstraintTemplates), Cedar | done (`internal/extract/cue`, `internal/extract/rego`, `internal/extract/cedar`) |
| GraphQL (schemas, operations, `gql` templates, gqlgen resolvers and models) | done (`internal/extract/graphql`) |
| x86 assembly: NASM and MASM | done (`internal/extract/x86asm`) |
| Prometheus metrics: definitions in Go, Python and JavaScript; alerting and recording rules; Grafana dashboards | done (`internal/extract/metrics.go`, with the Go, YAML and JSON extractors) |
| Kubernetes CRDs (schemas, custom resources, Go types), Helm templates and values | done (`internal/extract/yaml`, with the Go extractor) |
| kustomize generators, patches and replacements; Gateway API, selector, webhook and GitOps links | done (`internal/extract/yaml`) |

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

- **The graph carries no source code** (`code-embeddings.md`). For
  documents, prose bodies count as source. Node text is limited to what code
  nodes already carry: names, signatures, short summaries, paths and lines,
  after credential redaction. Files themselves may reach the server
  separately, per scope, once `source-on-server.md` (accepted, not yet
  built) is in place; extraction does not change for it.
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
| C | `.c`, `.h` | tree-sitter-c 0.24.2 (WebAssembly) | `c` |
| C++ | `.cc`, `.cpp`, `.cxx`, `.hh`, `.hpp`, `.hxx`, `.ipp`; `.h` (see below) | tree-sitter-cpp 0.23.4 | `cpp` |
| Flex | `.l`, `.lex`; `.ll`, `.lpp`, `.lxx`, `.l++` as C++; only with a `%%` line | section scanner, C through tree-sitter-c or -cpp (see Flex and Bison) | `flex` |
| Bison (and yacc) | `.y`; `.yy`, `.ypp`, `.yxx`, `.y++` as C++; only with a `%%` line | section scanner, C through tree-sitter-c or -cpp | `bison` |
| Bash | `.sh`, `.bash`; extensionless files with an `sh`/`bash` shebang | tree-sitter-bash 0.25.1 | `bash` |
| Perl | `.pl`, `.pm`, `.t`; extensionless files with a `perl` shebang | tree-sitter-perl (community) | `perl` |
| CSS | `.css` | tree-sitter-css | `css` |
| HTML | `.html`, `.htm` | tree-sitter-html | `html` |
| Markdown | `.md`, `.markdown` | goldmark (pure Go, CommonMark + GFM) | `markdown` |
| Protocol Buffers | `.proto` | `bufbuild/protocompile` v0.14.1 parser (pure Go) | `protobuf` |
| ASN.1 | `.asn`, `.asn1` | small hand-written parser of module notation | `asn1` |
| OpenAPI | `.yaml`, `.yml`, `.json` with a top-level `openapi` or `swagger` key | `go.yaml.in/yaml/v3` nodes (JSON is YAML) | `openapi` |
| JSON | `.json` | `encoding/json` token stream | `json` |
| XML | `.xml` and recognised manifests | `encoding/xml` | `xml` |
| PDF | `.pdf` | pure-Go reader, to be chosen (see Open questions) | `pdf` |
| Images | `.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.svg` | `image.DecodeConfig`, `x/image/webp`, `encoding/xml` | `image` |
| Java | `.java` | tree-sitter-java 0.23.5 (WebAssembly) | `java` |
| C# | `.cs` | tree-sitter-c-sharp 0.24.0 | `csharp` |
| Swift | `.swift` | tree-sitter-swift 0.7.4 (community, `alex-pinkus`) | `swift` |
| SQL | `.sql` | hand-written statement scanner (PostgreSQL first) | `sql` |
| Terraform | `.tf` | `hashicorp/hcl/v2` `hclsyntax` (pure Go, MPL-2.0) | `terraform` |
| YAML | `.yaml`, `.yml` (recognised kinds) | `go.yaml.in/yaml/v3` nodes | `yaml` |
| Lua | `.lua`, `.rockspec`; extensionless files with a `lua` or `luajit` shebang | tree-sitter-lua 0.5.0 (`tree-sitter-grammars`, MIT) | `lua` |
| Vue | `.vue` | a block scanner (`internal/extract/sfc`); scripts parsed in place by the TypeScript grammars, template and styles by the HTML and CSS ones | `vue` |
| Zig | `.zig`, `.zon` | tree-sitter-zig 1.1.2 (`tree-sitter-grammars`, MIT) | `zig` |
| PowerShell | `.ps1`, `.psm1`, `.psd1` | tree-sitter-powershell (`airbus-cert`, MIT) | `powershell` |
| Kotlin | `.kt`, `.kts` | tree-sitter-kotlin (`fwcd`, MIT, main branch at 2026-10-31; see Kotlin) | `kotlin` |
| R | `.R`, `.r`, `{r}` chunks in `.Rmd` and `.qmd`; extensionless files with an `Rscript` shebang | tree-sitter-r 1.3.0 (`r-lib`, MIT) | `r` |
| Julia | `.jl`; extensionless files with a `julia` shebang; `Project.toml` | tree-sitter-julia 0.25.0 (MIT) | `julia` |
| Go assembly | `.s` in a directory that holds Go files | hand-written line scanner | `goasm` |
| Dockerfile | `Dockerfile`, `Dockerfile.*`, `*.Dockerfile`, `Containerfile` | BuildKit's `frontend/dockerfile/parser` v0.33.0 (pure Go, Apache-2.0) | `dockerfile` |
| Make | `Makefile`, `makefile`, `GNUmakefile`, `*.mk`, `Kbuild` | hand-written line scanner | `make` |
| Just | `justfile`, `Justfile`, `.justfile`, `*.just` | hand-written line scanner | `just` |
| Kconfig | `Kconfig`, `Kconfig.*`; `*_defconfig` and `prj.conf` fragments | hand-written line scanner | `kconfig` |
| draw.io | `.drawio`, `.dio`, `.drawio.svg`, `.drawio.png` | `encoding/xml`, `compress/flate`, PNG chunk reader | `drawio` |
| CUE | `.cue` | `cuelang.org/go/cue/parser` and `cue/ast` (pure Go, Apache-2.0), with no evaluation | `cue` |
| Cedar | `.cedar`, `.cedarschema`, `.cedarschema.json` | hand-written scanner (cedar-go's schema AST is experimental and has no positions); `encoding/json` for the JSON schema form | `cedar` |
| Rego | `.rego`; Rego embedded in Gatekeeper `ConstraintTemplate`s | hand-written scanner (OPA's `v1/ast` adds 5.9 MB to the binary) | `rego` |
| CMake | `CMakeLists.txt`, `*.cmake` | hand-written scanner of command invocations | `cmake` |
| GraphQL | `.graphql`, `.graphqls`, `.gql` | `vektah/gqlparser/v2` (pure Go, MIT) | `graphql` |
| NASM and MASM | `.asm`, `.nasm`; `.inc` and `.mac` beside them or included | hand-written line scanner | `nasm`, `masm` |
| Graphviz | `.dot`, `.gv`; `dot` and `graphviz` fences in Markdown | hand-written recursive-descent parser | `dot` |
| Mermaid | `.mmd`, `.mermaid`; `mermaid` fences in Markdown | hand-written parser for a subset of diagram types | `mermaid` |
| Helm templates and values | a chart's `templates/*`, `values.yaml` | `text/template/parse` with `SkipFuncCheck`; `go.yaml.in/yaml/v3` | `helm` |

- **`.h` is C unless it is C++ by one of these rules,** first match wins:
  it uses C++ syntax (`namespace x {`, `template <`, `class X {` or
  `class X :`, an access specifier, `extern "C++"`); else C++ files
  include it, transitively, and C files do not; else, when nothing
  includes it, its directory holds C++ sources and no C sources, or the
  corpus has no C sources at all. The planned path-only rule (the
  directory rule alone) parsed header-only C++ libraries and `include/`
  trees kept apart from `src/` as C. These rules read only paths and file
  contents, so they stay deterministic.
- **Shebang detection** reads at most the first 128 bytes of extensionless
  files. It never reads the file mode, which git trees and checkouts can
  disagree on.
- **Why goldmark and not tree-sitter-markdown:** the tree-sitter grammar is
  split into block and inline grammars that must be stitched together, and
  is not CommonMark-exact. goldmark is, and needs no module.
- **Why scanners for Go assembly, Make, Just and Kconfig:** all four are
  line-oriented, and only names, dependencies and commands are needed. Go
  assembly has no tree-sitter grammar. Make's community grammar struggles
  with GNU make's context-sensitive parts (conditionals, `define`, the
  recipe prefix), and the Just and Kconfig grammars are small community
  ones. A scanner adds no WebAssembly to the binary.
- **Why scanners for CMake and NASM:** CMake is a sequence of command
  invocations with a one-page grammar. NASM is line-oriented, and its
  tree-sitter grammar is a small community one.
- **Why hand-written parsers for Graphviz and Mermaid:** DOT's grammar is
  small. Mermaid has no Go parser, and only a few of its diagram types say
  anything about structure (see Graphviz and Mermaid).
- **Why the reference parsers for Dockerfile and CUE (and for Cedar, Rego
  and GraphQL):** each is pure Go, maintained by the language's owners or
  its main Go implementation, and exact. They handle parser
  directives, escape characters, heredocs and CUE's grammar, which
  community tree-sitter grammars do only roughly.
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
- **Keys collide across extractors only by accident** (a Terraform
  directory's `infra::module` beside a Go declaration `module`, a
  single-segment proto package beside a Go name). `extract.Extract` keeps
  the earlier extractor's node and drops the later one's, with the edges
  into and out of it and its refs, and a warning, so one clash cannot get
  a whole ingest rejected.
- **Link targets that no extractor handles** (a `.yaml`, `.txt` or `.sql`
  file) get a bare file node, so the edge survives instead of being dropped
  as unresolved. Only targets get one: it is not a catch-all file walk,
  which would press on `codegraph.MaxFiles`.
- External URLs (`http:`, `https:`, `mailto:`) are not edges. Neither are
  paths that leave the repository.
- **Comments name documents** (`// See docs/decisions/rls.md`, `# design
  in docs/arch.drawio`). After every extractor has run, `Extract` scans the
  comments of every code and configuration file, choosing the comment
  syntax by file name (`//` and `/* */`, `#`, `--`; Python docstrings
  count), skipping string literals. Implemented in
  `internal/extract/comments.go`:
  - **Mentions:** a relative path with a slash, an explicit `./` or `../`
    path, or a bare document or diagram file name (`README.md`,
    `arch.drawio`), with an optional `#fragment`. URLs are not matched.
  - **Resolution:** `./` and `../` against the file's directory; other
    paths against the repository root, then the directory; bare names the
    other way round. Only paths that exist count, so `and/or` and
    `TCP/IP` vanish; a directory resolves when it is a package's key (Go).
    Fragments resolve as for Markdown links (`#storage`, `#L40`).
  - **Source:** the declaration the comment documents (starting on the
    next line), else the innermost one spanning it, else the file. Each
    edge is `references`, `extracted`.
  - **Measured** on this repository: 369 links from code and
    configuration into documents, scripts, schemas and package
    directories, in Go, SQL, YAML, TypeScript, shell and Make, no false
    positives in a sample of 30.
- **A directory's README describes its package:** `README.md` (or
  `.markdown`, `.rst`, bare `README`) references each package declared
  in its directory (Go, Java, CUE, Rego; a package declared in every file
  counts once), `inferred`. Directories with more than three packages
  are skipped. 41 links on this repository.
- **Bare names in prose** (2026-11-28; `link.go`, `comments.go`). A
  document often names code without a path or a qualified name:
  `` `ShortestPath` ``, `` `CodePathEdgesFrom` ``, `` `mixedpath.go` ``,
  or a Rust port's "the Go `inspect` package's scan.go". Code spans in
  Markdown, and code file names in comments, are prose spans (`Ref.Prose`),
  and resolve further than spans code builds:
  - **A bare file name** (`mixedpath.go`, `co-change.md`) links to the one
    corpus file of that name, else the one in a directory the comment's
    line names (`inspect` picks `inspect/scan.go`), else the nearest. More
    than one left links none. In comments, a file beside the commenting
    file, or at the root, is still an `extracted` path first.
  - **A single identifier shaped like code** (a case change inside it, as
    in `ShortestPath` and `memoryCreate`, or an underscore between
    letters, as in `graph_path`; at least four characters) links to the
    declaration of that name. Only code and schema kinds count
    (functions, methods, types, constants, variables, macros, queries,
    rpcs, messages, services, operations, schemas, tables, components,
    tests, alerts, modules), not fields, parameters, values or sections,
    whose names repeat. Hand-written declarations win over generated ones,
    so a sqlc query beats its generated method. Then the nearest wins; two
    or three left are `ambiguous`, more link none.
  - **Not fixtures:** example code in a comment or document
    (`@import("item.zig")`) does not name a `testdata` or `fixtures` file.
    A test, or another fixture, may.
  - **Link text:** a code span inside a link's text defers to the link's
    destination (`` [`CLAUDE.md`](../CLAUDE.md) `` is the root one).
  - Each edge is `references`, `inferred` at confidence 60, or `ambiguous`
    at 25.
  - **Measured** (new edges over the extractor before, same trees):
    codeboard 1,091, voucher 1,198, utopia 985. On codeboard and voucher,
    55% and 66% come from Markdown spans naming declarations, 33% and 21%
    from file names in documents, and 12% from file names in comments. In samples of about 25 per
    repository, read by hand, only the fixture cases were wrong, and those
    are now left out. All seven of voucher's Rust ports that describe
    themselves as "the Go `inspect` package's X.go" now link to their Go
    file. On utopia, 11 history pairs between a document and code
    disappeared, since the document now names that code (`co-change.md`
    leaves out connected pairs).
  - **Comment lines:** the comment scanner skipped the newline that ends
    a string left open on its line (a Rust `'"'`, an apostrophe), and
    escaped newlines, so every later comment's line was off: by 10 lines
    in one utopia file. Fixed, which corrects existing comment links'
    lines too.
  - **MCP tool names** (`graph_path`) resolve to tool nodes (below).
- **MCP tools** (2026-11-28; `internal/extract/golang/mcptools.go`,
  `extract.ToolKind`). A tool a Model Context Protocol server registers is
  what agents call and documents name, but it was only a string. Each is a
  `tool` node, keyed `<package>::tool:<name>`, with the first sentence of
  its description as the summary and attrs `protocol: mcp`:
  - **go-sdk** (`github.com/modelcontextprotocol/go-sdk/mcp`): a `Tool`
    literal with a constant `Name` (named constants and concatenations
    count), including the elided elements of `[]*mcp.Tool{{...}}`. A
    function building a `Tool` whose `Name` is one of its parameters is a
    factory: each call to it with a constant there is a tool. This
    repository's `add("graph_path", desc)` is one.
  - **mcp-go** (`github.com/mark3labs/mcp-go/mcp`): `mcp.NewTool("x",
    mcp.WithDescription("..."))`.
  - **Handlers:** in `mcp.AddTool(server, tool, handler)` or
    `server.AddTool(tool, handler)`, the tool `references` the handler,
    `extracted`: a named function or method, else the declaration holding
    the function literal.
  - **Copies:** a literal never registered is still a tool, because servers
    register lists in loops. The exception is when a tool of the same name
    is registered elsewhere: then it is a copy, such as the client's
    override of the schema of `graph_impact`, which it forwards. Tests'
    tools are left out.
  - Found by syntax and the import name, as cobra commands are: the SDKs
    are outside the corpus.
  - **Measured** on this repository: 38 tools, each with its handler (the
    server's 32 and the client's 6, `doc_section` in both). 407 mentions
    in documents now resolve to them, 24 of them `ambiguous`: the two
    `doc_section` tools.
  - **Not done:** TypeScript (`server.tool("x", ...)`,
    `server.registerTool("x", ...)`) and Python's low-level `types.Tool`.
    Python FastMCP and Rust rmcp tools are functions named like the tool,
    and bare names already resolve to them.
- **Remote calls join caller and handler** (`internal/extract/remote.go`,
  after linking). A client calls an rpc, operation or route, or a
  generated stub that refers to one, and a handler implements it. Both
  edges point at the contract, so impact on a handler never reached its
  callers. Each caller now `calls` each handler, `inferred`, at the lower
  confidence of the two edges. Handlers include a route's handler, the
  handlers of routes serving an operation, and, for a route without one
  (Twirp), the rpc's. Handlers outside generated code and tests win; more
  than eight is ambiguous and links none. Of several, a caller keeps those
  sharing the most leading directories with it (a repository of examples
  each serving the same rpc), `ambiguous` when still more than one.
  Covers Go (gRPC, Connect, Twirp), Java, C#, Python, TypeScript, Rust,
  Swift and C++ clients, and HTTP clients of OpenAPI operations and server
  routes. Measured: tonic 7 links, each example's client to its own server;
  grpc-dotnet 7; grpc-java 21 plus 2 ambiguous; grpc-node 11 plus 10;
  grpc 4 plus 10 (a C++ client reaching the only server, in Python). No
  wrong `inferred` link in those samples.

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
  variable. Reads are `references`. See Environment variables. Kconfig's
  `select` and `imply`, and defconfig lines, also use it (see Kconfig).
- **`generated_from`** (new kind): a generated file → the file it is
  generated from. A dependency, so impact on a `.proto`, an sqlc query
  file or a BPF C program reaches its generated code. See Generated
  files.
- **`connects`** (new kind): an arrow between two shapes in a diagram (see
  draw.io, Graphviz and Mermaid). It records what a document draws, not what code does, so
  degrees, communities and surprising connections should skip it.

### C and C++

Implemented in `internal/extract/cfamily` (one extractor, languages `c`
and `cpp`), with tree-sitter-c 0.24.2 and tree-sitter-cpp 0.23.4. The
plan below holds, with these additions and changes:

- **Unexpanded macros** are the main cause of misparses. Before parsing,
  three shapes are blanked with spaces, which keeps every byte offset and
  line: runs of ALL-CAPS macros before `type name(` (`LUA_API int
  (lua_gettop)(...)`, `ABSL_DEPRECATED("x") static inline int f(`),
  macros between `class` and the class name (`class LEVELDB_EXPORT DB`),
  and lines holding only a `*BEGIN*`, `*END*`, `*NAMESPACE*` or `*DECLS*`
  macro (`FMT_BEGIN_NAMESPACE`). On Lua, calls inferred by name fell from
  1,002 to 21. Names that error recovery still mangles are dropped.
- **`int (f)(void)` declares a function;** `int (*f)(void)` a pointer
  variable.
- **Stated types:** a parameter or local declared with a class, struct or
  typedef type (not `auto`, not `std::`) resolves `x.m()`, `x->m()` and
  `x.field` through that type, `extracted`. So do fields and variables
  (`Def.Type`) and functions' return types: `this->status_->ok()`,
  `compact->builder->FileSize()`, `Env::Default()->NewFile()` and C's
  `c->ops->close(c)` (a function-pointer field) all resolve through the
  chain. A path element `resolve.Call` (`()`) takes a call's result. When
  a receiver's type is unknown, the method falls back to the 50/25 name
  tiers (`Use.Method`), except standard-library names (`push_back`,
  `size`). On LevelDB, typed locals raised extracted calls from 1,524 to
  2,432; typed fields and returns, fixtures and ERROR recovery (below)
  to 3,811, with ambiguous calls down from 949 to 145.
- **gtest fixtures:** a `TEST_F`, `TEST_P`, `TYPED_TEST` or
  `TYPED_TEST_P` body is attached to its fixture class, so its members
  resolve through implicit `this`.
- **Nested types defined out of line** (`struct DBImpl::CompactionState
  { ... }`) are members of their class.
- **ERROR recovery:** when one line defeats the grammar, tree-sitter
  often wraps the rest of the file in an ERROR node that still holds
  well-formed declarations. Those are read as declarations, and a
  `namespace x {` whose structure was lost scopes the rest of the node.
  On {fmt} this recovered 2,000 nodes; a few are noise (a doubled
  namespace in a key).
- **Locals never match globals or members:** parameters, declarations,
  loop and condition variables, structured bindings and lambda parameters.
- **C++ name lookup:** a name inside a namespace is looked up there and in
  each enclosing namespace, then in `using namespace` namespaces, then
  globally. A member defined out of line (`int shop::Cart::total()`) also
  searches the namespaces around its class, and implicit `this` covers the
  class, its bases and nested types. `using a::B;` aliases `B`.
- **Kinds:** `typedef` covers C++ `using X = T` too. A typedef naming an
  anonymous struct names the struct; `typedef struct x x` adds nothing.
  Unscoped enumerators are qualified in the enclosing scope (`RED`,
  `net::RED`), `enum class` ones in the enum's. Include guards are not
  macros. C11 anonymous struct and union members' fields belong to the
  enclosing struct. Anonymous-namespace and `static` functions have
  internal linkage: the unique-name fallback skips them.
- **gtest-style tests:** `TEST(Suite, Name) { ... }` is a function named
  `TEST(Suite, Name)` rather than many merged `TEST` nodes. Test files
  are those under `test`, `tests`, `testing` or `unittest(s)` directories,
  or named `*_test.*`, `*_unittest.*`, `test_*.*`, `*Test.*` or `*Tests.*`.
- **The unique-name fallback** (`inferred` 60) applies to unresolved free
  calls in C++ as well as C.
- **Environment:** `getenv`, `secure_getenv` and `std::getenv` read;
  `setenv`, `unsetenv` and `putenv("X=...")` write.
- **Resolver support** (`internal/extract/resolve`): `Module.IncludeScope`
  and `Includes` (qualified-name lookup across a file's transitive include
  closure, nearest first), `Using`, `Def.Decl` with the `defines` pass,
  `Def.Lookup` (extra namespace prefixes), out-of-line definitions that
  stay off their class's member list and out of method-name fallbacks, and
  `Use.Strict`.
- **Measured** (this extractor only, 8 workers):

  | Corpus | Files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | `defines` | Warnings |
  | --- | --- | --- | --- | --- | --- | --- | --- |
  | Lua (C) | 68 | 0.17 s | 3,655 | 19,522 | 7,130 / 21 / 0 | 358 | 0 |
  | Redis with its deps (C, some C++) | 856 | 1.75 s | 32,271 | 161,673 | 42,625 / 797 / 0 | 3,782 | 0 |
  | LevelDB (C++) | 133 | 0.14 s | 3,467 | 16,710 | 3,811 / 100 / 145 | 323 | 0 |
  | {fmt} (C++, header-heavy) | 75 | 0.60 s | 7,486 | 24,395 | 4,245 / 464 / 936 | 89 | 0 |

  Redis's inferred calls are mostly into its vendored jemalloc and Lua,
  whose headers are generated or reached through include paths the
  suffix rule does not find. C++'s remaining ambiguous calls are on
  receivers whose type is `auto`, a template parameter or a standard
  container's element; {fmt}, a template library, keeps the most.

The plan as accepted:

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

### Flex and Bison

Implemented in `internal/extract/cfamily/lexyacc.go` and `lexyacc_link.go`,
inside the C and C++ extractor, since a grammar file is mostly C with a
grammar around it. lex, yacc and byacc files are read the same way.

- **A C view.** A scanner splits the file at its `%%` lines and builds a
  copy of the same length and lines: the prologue (`%{ %}`, `%code`,
  `%top`), Flex's indented lines, actions and the epilogue are kept;
  directives, patterns and rule syntax are blanked; `$$`, `$1`, `$<t>2`,
  `$name` and `@1` become identifiers (`__`, `_1`); Flex's bare
  `BEGIN NAME;` loses the `BEGIN`. tree-sitter-c (or -cpp) parses the view
  as any C file, macros masked as usual. An action is a top-level
  compound statement (or, unbraced in Flex, a top-level statement), which
  tree-sitter-c accepts, so no wrapper text is needed and positions stay
  the file's.
- **Bison nodes:** each rule (`rule`, keyed `parser.y::expr`, its first
  alternative as signature, the comment above it as summary), each
  `%token` (`token`; a symbol only `%left`/`%right`/`%nonassoc`/
  `%precedence` names is one unless a rule defines it), and the parser
  function, `yyparse` (`%define api.prefix` or `%name-prefix` renames it),
  spanning the rules section. A rule `references` the rules and tokens on
  its right-hand sides, a token also by its `"alias"`, and `%prec`'s
  token; `yyparse` references the start symbol (`%start`, else the first
  rule). Named references (`expr[left]`) are not symbols, nor is
  `error`.
- **Flex nodes:** the scanner function, `yylex` (`%option prefix`
  renames it), spanning the rules section; start conditions
  (`start_condition`, `%s` and `%x`); named definitions (`pattern`).
  `yylex` references the start conditions and definitions its rules use
  (`<COMMENT>`, `{NUM}`, `BEGIN(COMMENT)`); a definition references the
  definitions it uses.
- **Actions belong to their rule** (Flex: to `yylex`): their calls and
  references are the rule's, resolved as C through the grammar's
  includes. `%printer`, `%destructor` and `%initial-action` code is the
  file's. Locals declared in actions are not nodes.
- **The lexer reaches the parser's tokens** through the header Bison
  writes. When the corpus does not hold it, an include of
  `parser.tab.h`, `.tab.hh`, `parser.h`, `parser.hh`, `y.tab.h`, a name
  `%defines`/`%header`/`api.header.include` gives, or a header in the
  grammar's directory named after it with a suffix such as `-bison` or
  `.yacc` (perf's `expr-bison.h`, `bpf_exp.yacc.h`) `imports` the
  grammar, inferred. `return NUMBER;` in an action then references the
  Bison token, and `yylex`'s prototype in the grammar gets `defines` from
  the Flex `yylex`. C that includes the header calls `yyparse`.
- **`yyparse` calls `yylex`**: the Flex file with the same prefix, in the
  grammar's directory when there are several, inferred.
- **Generated parsers and scanners** (Bison's, byacc's, Flex's, by their
  banners) are generated, and `generated_from` the grammar their `#line`
  directives name, else, by name, the one beside them (`parser.tab.c`,
  `parser.tab.h`, `lexer.lex.c`, `y.tab.c`, `lex.yy.c`), inferred.
- **LLVM IR** shares `.ll`: a file without a `%%` line is neither, and is
  skipped.
- **Measured** on 10 Bison and 10 Flex files from Linux 7.3.6 (kconfig,
  dtc, genksyms, perf, bpf_exp, aic7xxx's assembler): 253 rules, 274
  tokens, 18 start conditions and 56 definitions; 487 calls from actions
  and C; every lexer reaches its parser's tokens (261 references), and
  the kernel's built `.tab.c`, `.tab.h` and `.lex.c` files link to their
  grammars. The remaining tree-sitter errors in the C views are the
  unexpanded macros plain C has (`__maybe_unused`, `PRINTF(1, 2)`).
- **Not done:** C++ parsers' qualified token names (`yy::parser::token::
  NUMBER`, `parser::make_NUMBER`) do not resolve to tokens, `%union`
  members are not fields, and Flex patterns are not nodes.

### Bash

Implemented in `internal/extract/bash`, on the shared resolver: each
script is a module, `source` a star import, so calls reach functions
sourced transitively. As planned, with these details:

- **Paths are evaluated:** `$0`, `${BASH_SOURCE[0]}`, `dirname`,
  `$(cd X && pwd)`, `realpath`, `${0%/*}`, `git rev-parse
  --show-toplevel` and variables assigned from them. So
  `source "$DIR/lib.sh"` and `"$ROOT/hack/gen.sh"` resolve. A literal
  relative path is taken from the script's directory when that file
  exists, else from the repository root.
- **What a script runs** goes through `extract.CommandTargets`, as for
  Make: scripts (directly or through an interpreter), Go packages and
  Dockerfiles, `references`.
- **Name fallback:** scripts often call functions of the script that
  sources them (acme.sh's DNS plugins call `_info` from `acme.sh`). A
  call that resolves to nothing matches the corpus's only function of that
  name outside test scripts, `inferred` 60 (`resolve.Module.NameFallback`).
  Common commands (`git`, `docker`, `echo`) never fall back, so a mock or
  wrapper elsewhere does not capture them.
- **Environment:** `export` and `NAME=value cmd` configure. An upper-case
  variable the script reads but never assigns is a read; lower-case names
  and shell variables (`IFS`, `PWD`, `BASH_*`) are not the environment.
- **Test scripts** are under `test` or `tests`, or named `*_test.sh`,
  `test_*` or `*.bats`.
- **Not yet:** Make and Just recipes, Actions `run:` blocks and Dockerfile
  `RUN` lines still use only the command recogniser; parsing them as Bash
  is the next step.
- **Measured** (Bash extractor only): nvm, 426 files, 1,241 functions and
  1,822 calls in 0.13 s; acme.sh, 304 files, 1,761 functions and 8,770
  calls (5,900 of them plugins into `acme.sh` by name) in 0.24 s;
  bats-core, 69 files in 0.03 s. All valid for ingest, no warnings.

The plan as accepted:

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
- **Inline `<script>` bodies are not parsed yet** in HTML pages. Vue,
  Svelte and Astro components parse theirs in place (see Vue, and Svelte
  and Astro); pages could do the same.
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
  - `.vue`, `.svelte` and `.astro` components have their own sections.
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
  - **Policy and configuration names** have their own forms: a CUE
    definition (`` `#Service` ``) and a Kconfig symbol (`` `CONFIG_FOO` ``,
    which is also an environment-variable mention) match by name, the
    single match `inferred`, two or three `ambiguous`; a Cedar action UID
    (`` `App::Action::"view"` ``) matches by qualified name, nearest copy
    first. Rego paths (`data.authz.allow`) and Cedar types (`App::User`)
    are dotted or `::` paths already.
- **Front matter** (YAML or TOML) is blanked before parsing, keeping line
  numbers, so it never parses as a heading.
- **Rationale markers** in prose (`NOTE:`, `WHY:`) are not rationale nodes.
  They are aimed at code comments, and a document's whole text is already
  rationale.

### JSON and XML

Implemented in `internal/extract/jsondoc` and `internal/extract/xmldoc`,
as planned:

- **Which JSON:** every `.json` file the YAML extractor does not claim
  (OpenAPI and Swagger documents, `yaml.ClaimsJSON`) gets a file node;
  files over 4 MiB get only that. A small parser keeps each value's line
  and accepts JSONC (comments and trailing commas) everywhere.
- **package.json** also references what its `scripts` run, through
  `extract.CommandTargets`, and `browser`.
- **tsconfig** includes `tsconfig.*.json`; `extends` without `.json`
  gains it, and a reference to a directory names its `tsconfig.json`.
  Package-name `extends` (`@tsconfig/node20`) are outside the corpus.
- **JSON Schema:** `$defs` and `definitions` entries are `schema` nodes,
  with their `type` as signature and `description` (else `title`) as
  summary; the document's own description summarises the file. A `$ref`
  is attributed to the innermost definition holding it.
- **XML:** MSBuild paths use `\`, which becomes `/`; paths with
  `$(...)` are dropped. Any XML whose root is `mxfile` or
  `mxGraphModel` is read as a draw.io diagram (draw.io saves `.xml` too).
- **Measured:** on Newtonsoft.Json, 25 JSON and 8 XML files, with its
  `ProjectReference`s; nothing claimed twice across all extractors on the
  corpora above.

The plan as accepted:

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
  `pom.xml`. Dependencies and `<parent>`: `package-manifests.md`.
- **MSBuild (`.csproj`, `.fsproj`, `.vbproj`, `.props`, `.targets`):**
  `ProjectReference` and `Import` are `imports`. `PackageReference` and
  central package versions: `package-manifests.md`.
- **XSD and XSLT:** `include` / `import` with a relative location, and
  XInclude `href`, are `imports`.
- OpenAPI documents have their own section below.

### Protocol Buffers

Implemented in `internal/extract/protobuf` with protocompile's parser
(v0.14.1) and our own name resolution.

- **Nodes:**
  - The file node, and one `package` node per proto package, in the first
    file (by path) declaring it. It is keyed by that file's directory and
    the package (`proto/codeboard/v1::codeboard.v1`) and contains every
    file of the package.
  - `message`, `enum`, `service` and `rpc`, nested by name. A proto2 group
    gives a message and a lower-cased field.
  - `field` for message fields, oneof members (attr `oneof`), map fields
    and extension fields (attr `extension`), and `enum_member` for enum
    values, keyed as members as for code (`...::IngestRequest.files`,
    `...::Kind.KIND_FILE`).
  - Keys are file-based with proto names inside:
    `proto/codeboard/v1/graph.proto::GraphService.Ingest`. Qualified names
    are full proto names; enum values are qualified through their enum
    (`codeboard.v1.Kind.KIND_FILE`), not protoc's sibling scope.
  - Signatures: `rpc Watch(stream A) returns (stream B)`,
    `repeated File files = 3`, `map<string, Money> totals = 4`,
    `KIND_FILE = 1`, `extend Legacy: optional Order order = 100`.
  - Summaries are the comment block directly above a node; fields, values
    and rpcs fall back to a comment trailing on their line.
- **Edges:**
  - `import` is `imports`. Paths resolve under the include roots of
    `buf.yaml` (v2 `modules[].path`, v1 `build.roots`, else its directory)
    and `buf.work.yaml` (`directories`), read by a small line scanner:
    `extracted`. Otherwise a unique path-segment suffix is `inferred` (60)
    and two or three are `ambiguous` (25). Unresolved imports, including
    `google/protobuf/*`, give no edge.
  - Field, map value, rpc request/response and extendee types are
    `references`. Names resolve by protobuf scoping (first component in
    the innermost scope outwards, then the rest within what it found)
    among the file, its imports and their public imports, with the tier
    of the import they came through. A name defined only elsewhere in the
    corpus is `inferred`, or `ambiguous` for two or three definitions.
  - `service -method-> rpc`; the file and the enclosing message or enum
    `contains` each declaration.
  - Extension fields belong to the scope of their `extend` block and
    reference the extended message.
- **Robustness:** syntax errors keep what parsed, with one warning per
  file. Editions 2023 parse; 2024's `import option` does not yet (newer
  protocompile is untagged).
- **Measured:** protobuf-go (80 files, 44 ms), buf (40 files, 24 ms, every
  import extracted through its `buf.yaml`), grpc-ecosystem (151) and gogo
  (153, no buf configuration, so imports are inferred), with one warning in
  all, for edition 2024 syntax.
- **Generated code is not linked to its schema yet.** An edge from
  `GraphService.Ingest` to the Go handler that implements it
  (`internal/rpc::graphService.Ingest`) would be valuable. It needs per-
  plugin naming rules (connect-go, grpc-go, protoc-gen-go), so it is an
  open question.

### ASN.1

- **Parser:** a hand-written lexer and structural parser
  (`internal/extract/asn1`). Module headers are found at `DEFINITIONS`;
  each body is split into assignments at `::=`, taking as left-hand side
  the leftmost `name [{params}] [Governor]` that fits the right-hand side's
  start, so the cost is linear. Unknown constructs are absorbed into the
  preceding assignment. X.208 macro definitions are skipped. Files without
  a header (the Linux kernel's dialect) are one module-less list;
  libtasn1's lower-case type names and redefined built-ins are accepted.
- **Nodes:**
  - `module` per module definition
    (`specs/pkix.asn::PKIX1Explicit88`), with its OID in dotted form in
    `attrs.oid` and its tag default in `attrs.tags`.
  - `type`, `value`, `value_set`, `class`, `object` and `object_set` per
    assignment, keyed under the module
    (`specs/pkix.asn::PKIX1Explicit88.Certificate`), or under the file when
    headerless. A class is `CLASS`, `TYPE-IDENTIFIER`, `ABSTRACT-SYNTAX` or
    an alias of one; a class governor makes an object or object set.
    Parameterised assignments list their dummies in `attrs.parameters`.
  - Signatures: the left-hand side and right-hand side up to its first
    `{`, e.g. `Certificate ::= SEQUENCE`. The comment block (`--` or
    `/* */`) directly above is the summary.
- **Edges:**
  - `IMPORTS a, b FROM OtherModule` is `imports` from module to module,
    found by name across the corpus, narrowed to an equal OID when both
    sides state one, then to modules defining every imported symbol:
    `extracted` if one remains, `ambiguous` 25 for two or three.
  - Type and value references in an assignment's parameters, governor and
    body (component types, `SEQUENCE OF X`, parameterised instances,
    `ALGORITHM.&id`, `Mod.Name`, constraint bounds, OID arcs) are
    `references`: to a local assignment or, through its import and any
    re-exports, to the defining module's (`extracted`, or `ambiguous` when
    the import is); otherwise not at all. Built-in types never are.
  - `file -contains-> module -contains-> assignment`.
- **Measured:** the Linux kernel's 15 `.asn1` files (all 106 assignments)
  and gnome-keyring's libtasn1 modules (423 of 425; the two misses are
  verbatim duplicates, where the first wins), with no warnings. A 60-second
  fuzz run found nothing, and pathological 4 MiB inputs take under 0.5 s.
  None of these corpora use IMPORTS, classes or objects, which only the
  test fixture covers.
- **Out of scope:** X.208 macro instances (SNMP `OBJECT-TYPE` text is
  absorbed into the preceding assignment), and deeper semantics (tagging,
  constraints, value checking). The extractor reads structure, not
  encodings.

### OpenAPI

Implemented in the YAML extractor (`internal/extract/yaml`).

- **Detection:** a `.yaml`, `.yml` or `.json` file whose top-level mapping
  has an `openapi` (3.x) or `swagger` (2.0) key. Its language is `openapi`.
  Other JSON is left to the JSON extractor (below), which must skip files
  this one claims.
- **Nodes keyed by JSON Pointer** (RFC 6901 escapes), like JSON Schema, so
  `$ref`s resolve without special cases:
  - **`operation`** per path and method, and per 3.1 webhook:
    `api/openapi.yaml::/paths/~1users~1{id}/get`. Its name is the
    `operationId`, or `GET /users/{id}` without one. The qualified name is
    `GET /users/{id}`, and the summary is `summary`, else the first
    paragraph of `description`. Parameters (path-level and own, through
    local `$ref`s) and response codes form the signature
    (`GET /users/{id}(id) -> 200, 404`). `tags` stay in `attrs.tags`.
  - **Components:** a node per `components` entry, by section: `schema`,
    `parameter`, `response`, `request_body`, `header`, `security_scheme`,
    `example`, `link`, `callback` and `path_item`. Swagger 2.0's
    `definitions`, `parameters`, `responses` and `securityDefinitions` are
    nodes too. Summaries come from `description` or `title`. Schema
    signatures give the type and property names (`object {id, name}`,
    `array of User`, `oneOf(A, B)`).
  - **`field`** per schema property, contained by its schema
    (`::/components/schemas/User/properties/email`).
  - **File node:** its summary is `info.title` and `info.summary` (or the
    first paragraph of `info.description`). Its signature is
    `openapi 3.1.0`.
- **Edges:** every `$ref` is a `references` edge from the innermost
  enclosing operation, component or field, else the file. Path-level
  parameters count for each operation. Local and relative-file refs both
  go through `extract.LocalLink` and the linker, `extracted`. A pointer
  into an extracted document is cut back to its nearest node. A
  relative-file target that is not OpenAPI resolves to its file node.
- **Links to code** (done; see OpenAPI to code below).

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
- **SVG links:** `<a href>` (or `xlink:href`) with a relative path is a
  `references` edge, as in HTML. An SVG whose root element carries a
  draw.io `content` attribute, and a PNG with an `mxfile` text chunk, are
  handled as draw.io diagrams (below).
- **Only headers are read:** `image.DecodeConfig` and the SVG root element.
  Images over 32 MiB get a file node with no attributes.
- **No OCR and no vision model.** Images matter mainly as targets: Markdown
  and HTML references to them now resolve instead of being dropped.

### Java

Implemented in `internal/extract/java`, on the shared resolver, as
planned:

- **Keys** are package-qualified (`com.shop.Cart.add`), and nested types
  continue the path (`com.shop.Cart.Line`). Constructors are `<init>`, the
  JVM's name: a constructor named like its class would capture `Cart.x`
  inside `Cart` through implicit this. Classes in the default package are
  keyed by file (`examples/Hello.java::Hello`), since example code repeats
  such names. Two source trees with the same fully qualified names (Guava's
  `android/` flavour) share keys, and the first file wins.
- **Packages** are `package` nodes keyed `com.shop.*`, so a one-segment
  package cannot collide with a Go package directory, containing their
  files and summarised by `package-info.java`'s Javadoc. A package is a
  shared scope (`resolve.Module.Package`), so same-package names need no
  import.
- **Imports:** `import a.b.C` binds `C` (the package is the prefix up to
  the first capitalised segment, so nested classes import too),
  `import a.b.*` star-imports the package, and `import static a.b.C.m`
  binds `m`. `imports` edges go from the file to the class or package
  node. Static wildcard imports bind nothing.
- **Kinds:** `class`, `interface` (also annotation types), `enum` with
  `enum_member`s, `record` with its components as `field`s, `method`,
  `field`. `extends` is `inherits`, `implements` and an interface's
  `extends` are `implements` and `inherits`. Annotations are references to
  their types.
- **Resolution** reuses what Swift and C++ added: implicit this, stated
  types of parameters, locals, fields and return values (`resolve.Def.Type`
  and `Call` paths), `var x = new T()` typed by `T`, `this.x`, `super.m()`
  and method references (`Cart::add`). JDK method names on receivers of
  unknown type are not matched by name. `System.getenv("X")` reads.
- **Summaries:** the Javadoc above, up to its block tags (`@param`).
- **Measured** (Java extractor only):

  | Corpus | Files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | Warnings |
  | --- | --- | --- | --- | --- | --- | --- |
  | spring-petclinic | 50 | 0.02 s | 372 | 1,360 | 268 / 8 / 4 | 0 |
  | Apache Commons Lang | 649 | 0.92 s | 14,254 | 60,404 | 15,861 / 1,119 / 1,938 | 0 |
  | Guava | 3,258 | 2.29 s | 41,217 | 200,438 | 48,428 / 6,653 / 2,383 | 0 |

The plan as accepted:

`package`, `class`, `interface`, `enum`, `record`, `method`,
`field`. Keys use the package (`com.shop.Cart.add`), as Go's do, because
Java's package and directory agree by convention. `import` and
`extends` / `implements` resolve by fully qualified name (`extracted`);
wildcard imports and same-package names by lookup in the package.

### C#

Implemented in `internal/extract/csharp`, on the shared resolver, as
planned:

- **Keys** are file-based (`src/Cart.cs::Shop.Orders.Cart.Add`), and each
  file's namespace (block or file-scoped) is a `namespace` node.
- **Namespaces are scopes** shared by every file that declares them, as
  Java packages are: a namespace's types need no `using` within it, and a
  file also sees its enclosing namespaces' types (`Shop.Orders` sees
  `Shop`). `using X.Y;` imports a namespace, `using A = X.Y.Z;` aliases a
  type; `using static` and fully qualified names in code are not yet
  resolved.
- **Partial types:** each part is a node in its file. The canonical part
  is the one in the file named after the type (`Cart.cs`), else the first
  by path; the other parts `define` it, every part's members (and bases)
  belong to it, and implicit this reaches across parts
  (`resolve.Def.Partial`).
- **Kinds:** `class`, `struct`, `interface`, `enum` with `enum_member`s,
  `record` (positional parameters are properties), `method` (constructors
  `.ctor`), `property` (also indexers and events), `field`, `delegate`. A
  base list does not say class or interface, so the edge kind is the
  target's. Attributes reference their types (`[Audited]` names
  `AuditedAttribute`).
- **Resolution** as for Java: implicit this, stated types of parameters,
  locals, fields, properties and return values, `var x = new T()`,
  `this.`, `base.`. `.NET` method names on receivers of unknown type are not
  matched by name. `Environment.Get/SetEnvironmentVariable` link variables.
  `*.g.cs` and `*.Designer.cs` are generated.
- **Summaries:** the `///` XML documentation's `<summary>`, tags dropped
  (`<see cref="X"/>` keeps `X`).
- **Binary size:** tree-sitter-c-sharp is the largest grammar so far: a
  7.3 MB module, 7.4 MB of binary. Its size is the parse tables.
- **Measured** (C# extractor only):

  | Corpus | Files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | Warnings |
  | --- | --- | --- | --- | --- | --- | --- |
  | MediatR | 160 | 0.10 s | 2,110 | 8,009 | 625 / 259 / 224 | 0 |
  | AutoMapper | 520 | 0.39 s | 19,134 | 61,545 | 3,123 / 1,674 / 4,116 | 0 |
  | Newtonsoft.Json | 951 | 0.71 s | 9,981 | 42,406 | 7,991 / 544 / 206 | 0 |

  AutoMapper's ambiguous calls are 93% in its tests, on its fluent API
  through lambda parameters (`cfg => cfg.CreateMap<A, B>()`), whose types
  come from the delegate and are not inferred.

The plan as accepted:

`namespace`, `class`, `struct`, `interface`, `enum`, `record`,
`method`, `property`. Namespaces do not follow directories, so keys are
file-based (`src/Cart.cs::Shop.Cart.Add`). `using` plus the project's
namespaces resolve types; `partial` classes merge by qualified name with a
`defines`-style edge per part. `.csproj` `ProjectReference` is already
planned under XML.

### Kotlin

Planned 2026-11-29, from `graphify-parity.md`, and implemented in
`internal/extract/java/kotlin.go`, `kotlin_http.go` and `kotlin_grpc.go`,
inside the Java extractor, so that both languages resolve in one pass (as
Flex and Bison live in `cfamily`). Gradle builds are read by the manifest
extractor (`package-manifests.md`, "Gradle").

- **Grammar:** fwcd/tree-sitter-kotlin at its main branch
  (`v0.0.0-20261031170920-d6af96d2e23e`, 0.4.0 in its metadata; no release
  has been tagged since 0.3.8 in August 2024), pinned by pseudo-version as
  Swift is. It is tested against JetBrains' parser fixtures. Both
  candidates were parsed over 1,947 `.kt` files of OkHttp,
  kotlinx.coroutines, ktor-samples and spring-petclinic-kotlin. fwcd's
  parsed every file without an ERROR or MISSING node, while
  `tree-sitter-grammars` v1.1.0 left 97.1% to 98.7% of each corpus's
  files clean. fwcd's module is 6.2 MB to the other's 3.5 MB, and the
  client binary grows by 6.3 MB. `.kts` scripts parse with the same
  grammar.
- **Keys share Java's scheme** (`com.shop.Cart.add`, constructors
  `<init>`), because Kotlin's packages are Java's. Java and Kotlin
  modules go through one `resolve.Resolve` call, so a Kotlin call to a
  Java method (and back) is `extracted` like a same-language call.
  Packages are the same `package` nodes (`com.shop.*`) whichever language
  declares them. Files without a package are keyed by file.
- **Kinds:**
  - `class` (also `data`, `sealed`, `value` and `object` declarations),
    `interface` (also `fun interface` and annotation classes, as Java's
    annotation types), and `enum` with `enum_member`s. Objects are
    classes, because the resolver walks a class's members.
  - A companion object's members are keyed under the class (`Cart.empty`),
    as Kotlin code calls them. The companion is also a `field` of the
    class (`Cart.Companion`, or its own name), typed as the class, so
    Java's `Cart.Companion.empty()` reaches the same method.
  - `function`: top-level functions, keyed by package (`com.shop.checkout`).
    Top-level properties are `variable`s, or `constant`s with `const`.
  - `method`, and `field` for properties, including a primary
    constructor's `val` and `var` parameters. The primary and secondary
    constructors and `init` blocks are one `<init>`.
  - Extension functions and properties (`fun Cart.discount()`) are
    `method`s and `field`s keyed under their receiver's type name
    (`com.shop.Cart.discount`), with a `receiver` attribute, and attached
    to the type when the corpus declares it (`resolve.Def.ImplOf`). So a
    call through a value of that type reaches the extension, and inside
    the extension `this` is the receiver.
  - `typealias` is a `type` that `references` its target.
- **Imports:** `import a.b.C`, `import a.b.*` and `import a.b.C as D`
  bind as in Java. A path with no capitalised segment imports a
  top-level function or property (`import com.shop.util.format`). The
  default imports (`kotlin.*`, `kotlin.collections.*` and so on) are
  external.
- **Inheritance:** in the supertype list (`class A : B(), I`), a
  constructor call is `inherits`, and a bare type is left to the
  resolver (`implements` when it names an interface). An interface's
  supertypes are `inherits`. `override` methods take part in
  `indirect_call` dispatch as Java's do.
- **Resolution** follows Java's: implicit `this`, stated types of
  parameters, properties and return values, `this.x`, `super.m()` and
  callable references (`::f`, `Cart::add`). Kotlin has no `new`, so a
  call of a capitalised name constructs that type (`val p = Pricer()`),
  and a local without a stated type carries the path of its initialiser
  (`val q = pricer.quote(x)` is what `quote` returns). Inside the lambda
  of `apply`, `run` and `with`, a bare name may also be a member of the
  receiver (a strict use, which links only when the member exists); in
  `let`, `also`, `use` and `takeIf`, `it` is the receiver. `apply`,
  `also` and `takeIf` return their receiver, so calls chain through them.
  Standard-library names (`listOf`, `map`, `forEach`, `compareAndSet`,
  Ktor's `respond` and `post`) on receivers of unknown type are not
  matched to corpus methods by name, unless the file declares or imports
  a function of that name. Smart casts and inferred lambda parameter
  types are not attempted.
- **Summaries:** KDoc (`/** */`) up to its first block tag.
- **Environment variables:** `System.getenv("X")`.
- **Tests:** files under `src/test/`, `src/androidTest/` and the
  multiplatform test source sets, and files named `*Test`, `*Tests` or
  `*Spec`. JUnit 4 and 5 and TestNG annotations mark test and setup
  functions as in Java, with the framework from the imports. `test_id`
  is `com.shop.CartTest#adds items`, the name without backticks.
- **kotest** (`kotlin_tests.go`): a class extending `FunSpec`,
  `StringSpec`, `DescribeSpec`, `ShouldSpec`, `BehaviorSpec`, `WordSpec`,
  `FreeSpec`, `FeatureSpec` or `ExpectSpec` declares tests in the lambda
  it passes its superclass, or in `init` blocks.
  - Containers (`context`, `describe`, `given`/`Given`, `when`/`When`,
    `and`, `feature`, their `x` forms, FreeSpec's `"x" - { }` and
    WordSpec's `"x" should { }`) are `test` nodes of kind `suite`.
  - Tests (`test`, `it`, `should`, `then`, `scenario`, `expect`, and a
    string with a lambda, `"adds items" { }`) are kind `test`.
  - Hooks (`beforeTest`, `afterEach`, `beforeSpec` and the like) are
    kind `setup`.

  Each node is nested under the spec or its container
  (`com.shop.CartSpec.cart.adds items`), and its lambda's calls are its
  own; the spec's and containers' locals are visible in the tests inside
  them. Framework `kotest`, and `test_id` is the spec and the titles
  joined by ` -- ` (`com.shop.CartSpec -- cart -- adds items`), as kotest
  prints a test's path. `AnnotationSpec`'s `@Test` functions are marked
  as JUnit's are, with framework `kotest` from the imports. Affected
  kotest tests run as `./gradlew test --tests <spec>`, which runs whole
  specs. On kotest's own repository: 6,315 tests, 1,486 containers and
  422 hooks.
- **HTTP** (`kotlin_http.go`):
  - Annotations are read into Java's form, so Spring, JAX-RS and
    Micronaut routes, Feign, Spring HTTP interface and Micronaut
    clients, and OpenAPI operation and schema links work as in Java
    (`[...]` and `arrayOf(...)` are arrays).
  - Retrofit's `@GET("pets/{id}")` and the other verbs with a path, and
    `@HTTP(method, path)`, are requests relative to the base URL, in
    Kotlin and Java alike. JAX-RS's verbs take no argument, so the two
    are told apart.
  - Ktor's routing DSL: `get`, `post`, `put`, `patch`, `delete`, `head`
    and `options` with a path, or with none inside a `route("/p") { }`,
    and a trailing lambda are routes, under the `route` blocks around
    them. They count inside `routing { }`, `authenticate { }` and
    `rateLimit { }`, and anywhere in an extension of `Route`, `Routing`
    or `Application`. A route node belongs to the function that declares
    it, and the calls in its lambda are the route's own. Routes mounted
    by calling another `Route` extension inside a `route` block do not
    take that block's prefix yet.
  - Ktor's client: `client.get("url")` and the other verbs with a URL
    first, and `client.request("url") { method = HttpMethod.Post }`, are
    requests. A string template's computed parts are `*`, and a leading
    base URL (`$baseUrl/...`) is dropped.
  - On ktor-samples, 114 routes, and 149 requests (mostly tests'
    `client.get`) linked to them; on spring-petclinic-kotlin, 18 routes.
- **gRPC and Connect** (`kotlin_grpc.go`): a class extending grpc-kotlin's
  `PetServiceGrpcKt.PetServiceCoroutineImplBase` (or grpc-java's
  `PetServiceImplBase`) implements the rpcs its methods are named after.
  A property, constructor parameter or local holding a stub calls the rpc
  of each method called on it, through `withDeadlineAfter(...)` and the
  other `with...` builders. Stubs are grpc-kotlin's
  `PetServiceCoroutineStub(channel)`, grpc-java's
  `PetServiceGrpc.newBlockingStub(channel)` and the like, and values of
  the `...CoroutineStub`, `...BlockingStub` and `...FutureStub` types.
  In files that import Connect-Kotlin (`com.connectrpc`), so are
  `PetServiceClient(client)` and values of `PetServiceClient` or
  `PetServiceClientInterface`. The links find the rpc by name, inferred.
- **Measured** (Kotlin files only; Java extractor run alone):

  | Corpus | Files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | Warnings |
  | --- | --- | --- | --- | --- | --- | --- |
  | spring-petclinic-kotlin | 40 | 0.05 s | 275 | 852 | 119 / 7 / 4 | 0 |
  | ktor-samples | 204 | 0.07 s | 1,276 | 2,881 | 372 / 91 / 16 | 0 |
  | OkHttp | 621 | 0.50 s | 12,256 | 70,546 | 20,516 / 2,222 / 3,772 | 0 |
  | kotlinx.coroutines | 1,082 | 0.38 s | 12,111 | 53,252 | 10,547 / 5,700 / 2,113 | 0 |

  OkHttp's ambiguous calls are mostly okio and response methods on values
  whose type comes from a dependency (`body.string()`), and extension
  overloads on several receivers (`toRequestBody`). kotlinx.coroutines'
  inferred calls are mostly `TestBase` members its tests inherit
  (`runTest`, `expect`, `finish`). In the whole-repository extraction,
  10 calls in OkHttp and 90 in kotlinx.coroutines go from Kotlin to
  Java.

Still planned:

- **`@file:JvmName` and `CartKt` facades,** so Java callers of
  `CartKt.checkout` reach the top-level function.
- **Ktor route prefixes across functions:** `route("/api") {
  petRoutes() }` should prefix the routes `fun Route.petRoutes()`
  declares, as axum's `.nest` does in Rust.
- **SQL in string literals** (and string templates without their `${}`
  parts), and Exposed tables and JPA entities to their tables once
  Java's JPA support lands (`orm-table-links.md`).
- **Out of scope for now:** Android resources and `AndroidManifest.xml`
  activities (XML is extracted generally), Kotlin Multiplatform
  `expect` and `actual` pairing (each side is a node; linking them is a
  follow-up), and compiler plugins (kapt, KSP) beyond marking generated
  files.

### Swift

Implemented in `internal/extract/swift`, with tree-sitter-swift 0.7.4.
The grammar's repository commits generated sources only on its
`with-generated-files` branch, so `csrc/build.sh` pins that branch's commit
for the release.

- **Modules come first.** Every file of a Swift module sees the module's
  top-level declarations without an import, so files are grouped before
  resolution, by path only:
  - **SwiftPM targets:** each `Package.swift` (and `Package@swift-*.swift`)
    names its targets with literal `name:` and `path:` arguments. Targets
    without a path use SwiftPM's defaults (`Sources/`, `Source/`, `src/`,
    `srcs/`, `Tests/`, `Plugins/`). Undeclared directories under those are
    targets too, since manifests often build their target lists in code.
  - **Xcode projects:** a file outside every target belongs to the
    directory beside the nearest enclosing `*.xcodeproj` that holds it
    (`App/App`, `App/AppTests`). `project.pbxproj` is not parsed.
  - **Otherwise,** the file's top-level directory.
  - Each module is a `module` node keyed by its directory, with the target
    or directory name, and `contains` edges to its files.
- **Nodes:** `class` (also actors), `struct`, `enum`, `protocol`, `method`
  (including `init`, `deinit` and `subscript`), `function`, `field` for
  stored and computed properties and protocol property requirements,
  `enum_member` for each case, `type_alias` for typealiases and associated
  types, `macro`, and top-level `constant` (`let`) and `variable` (`var`).
  Keys are file-based (`Sources/Shop/Cart.swift::Cart.add`). Qualified names
  start with the module (`Shop.Cart.add`). Signatures drop attributes and
  bodies; summaries are the `///` or `/** */` block above.
- **Extensions:** an extension's members are keyed like the type's members
  in the extension's file (`Sources/Shop/Cart+Codable.swift::Cart.encode`)
  and attached to the extended type wherever it is declared. Its
  conformances are edges from that type.
- **Supertypes:** a stated supertype that resolves to a protocol is
  `implements`; to a class, `inherits`. Swift's syntax cannot tell a
  superclass from a protocol, so the target decides. A protocol extension's
  defaults are members of the protocol, reached by conforming types as
  inherited members (`inferred` 80).
- **Imports:** `import M` of a corpus module is `imports` from the file to
  the module node, and makes its top-level declarations visible, below
  the file's own module. `import struct M.T` binds `T` alone, and `M.T`
  works as a qualified name. Imports of modules outside the corpus (the SDK
  and dependencies) bind the name, so paths through it get no fallback.
- **Resolution:** a bare name inside a type is first a member of the type,
  its supertypes or its extensions (implicit `self`), then a nested type or
  static member of an enclosing type, then a top-level name of the file,
  the module and the imported modules. Parameters, `let`/`var`, pattern,
  `for`, `catch` and closure bindings are locals, never members.
  `private`/`fileprivate` top-level declarations stay in their file.
- **Calls:** `f()`, `T()` (initializers call the type), `T.m()`,
  `self.m()`, `super.m()` and macro expansions (`#m()`) are `extracted`.
  Methods on values of unknown type use the 50/25 tiers, except standard
  library and Foundation names (`append`, `map`, `sink` and the like).
  Implicit member expressions (`.red`) are skipped: their type is inferred.
- **Attributes:** the types an attribute names (property wrappers, result
  builders, global actors, attached macros) are `references`.
- **Environment:** `getenv`, `setenv`, `unsetenv` and
  `ProcessInfo.processInfo.environment["X"]` with a literal name.
- **Resolver support** (`internal/extract/resolve`), which other languages
  can reuse: `Module.Package` (a shared top-level scope), `Import.Package`
  (importing such a scope), `Module.ImplicitSelf`, `Def.FilePrivate`,
  extension members of any kind through `ImplOf`, and `Module.Extensions`
  for conformances. A base with no stated kind takes it from its target.
- **Not modelled:** overload selection (overloads merge into one node by
  key), conditional compilation (both branches contribute), result
  builder and macro expansion, `@_exported` re-exports, and the types of
  values, so `x.m()` on a stored value of known type still uses the
  name tiers.
- **Measured** (Swift extractor only, 8 workers):

  | Corpus | Swift files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | Files with parse errors |
  | --- | --- | --- | --- | --- | --- | --- |
  | Alamofire | 101 | 0.24 s | 3,369 | 14,724 | 1,837 / 713 / 1,524 | 5 |
  | swift-argument-parser | 171 | 0.15 s | 4,176 | 12,779 | 1,245 / 176 / 138 | 1 |
  | swift-composable-architecture | 798 | 0.35 s | 10,142 | 29,638 | 3,826 / 482 / 264 | 48 |

  Alamofire's ambiguous calls are mostly `response`, `download` and
  `publishDecodable` on request chains: each is declared on two or three
  request types, and the receiver's type is not known. A file that parses
  with errors still contributes what parsed.

### SQL

Implemented in `internal/extract/sql`: a statement-level scanner, not a
parser. No pure-Go PostgreSQL parser exists (pg_query needs cgo), and the
community tree-sitter grammar would add a module for less than the
scanner gives. PostgreSQL first; other dialects do not fail but give fewer
nodes.

- **Scanning:** strings (`''`, `E''`), quoted identifiers, dollar quoting
  and nested comments are lexed exactly, so statements split correctly.
  goose, sql-migrate and dbmate Down sections are skipped; StatementEnd
  ends a statement. `COPY ... FROM stdin` data and psql meta-commands are
  dropped. Function and `DO` bodies (SQL, PL/pgSQL) are scanned too.
- **Nodes:**
  - `table`, `view` (materialized as an attribute), `function`,
    `procedure`, `type` (enum, composite, domain), `index`, `sequence`,
    keyed by schema-qualified name in the file
    (`migrations/00010_code_graph.sql::public.code_nodes`); unqualified
    names are `public`'s. Overloads and re-creations in a file merge. Two
    kinds that share a name in one file (a function and a view) get a
    `#kind` suffix.
  - Columns are `field` nodes (`::public.code_nodes.graph_id`), contained
    by their table; enum labels are `enum_member` nodes of their type.
    Policies and triggers are keyed under their table
    (`public.memories.app_select`), since trigger names repeat across
    tables.
  - sqlc `-- name: GetMemory :one` blocks are `query` nodes.
  - Summaries are the comment block above, or `COMMENT ON` text in the
    same file. Signatures (`TABLE users (id, email, state)`,
    `FUNCTION f(a uuid) RETURNS int`) never include bodies or query text.
- **Edges:**
  - `references` from views, functions, queries, policies, triggers,
    indexes and `ALTER TABLE` (from the file) to the tables in table
    positions, and to columns written `table.column` or listed in INSERT
    and index column lists. CTE names, aliases and PL/pgSQL variables are
    not tables. `calls` for `name(` and trigger functions. Columns
    reference their type or domain, and `%ROWTYPE`, `%TYPE`,
    `sqlc.embed(t)` and sequence `OWNED BY` are references too.
  - Foreign keys: column to the referenced column, else the table's
    primary key, else the table. `ALTER TABLE ... ADD COLUMN` in a later
    migration keys the column in that file; the table contains it.
  - A query `references` its sqlc-generated method: `extracted` through
    `sqlc.yaml` / `.yml` / `.json` (v1 `packages[].path`, v2
    `gen.go.out`), as `internal/postgres/db::Queries.GetMemory`, else by
    name (`inferred`).
- **Resolution:** an unqualified name binds to `public`; otherwise one
  other schema is `inferred`, two or three `ambiguous`. A name defined in
  several files resolves to the same file's definition, else the
  lexically last file's (migrations are ordered by name), even when the
  reference comes from an earlier migration.
- **Measured:** this repository's 27 SQL files give 211 queries, every one
  linked to its generated method; `/usr/share/postgresql-18` (368
  extension and PostGIS scripts, 28 MB) takes 1.0 s for 28,491 nodes and
  60,898 edges, with four files over 4 MiB skipped.
- **SQL in code** (`internal/extract/sql/embedded.go`): string constants in
  Go (literals and concatenations the type checker folds), Python (with
  implicit concatenation) and TypeScript/JavaScript (quoted and template
  literals, tagged `sql\`...\`` or not) that read as a statement
  `references` the tables and views it names in table positions, from the
  enclosing declaration, `inferred`. A literal reads as SQL when it starts
  with SELECT, INSERT, UPDATE, DELETE, WITH or MERGE, has a clause such a
  statement needs (FROM, INTO, SET, WHERE, VALUES, JOIN, RETURNING, USING)
  and none of the words that give a sentence away ("delete the file from
  disk"). The SQL scanner's own table positions apply, so CTE names and
  aliases are not tables. Interpolations (`${t}`, f-string fields) are left
  out rather than guessed. A schema-qualified name needs that schema; an
  unqualified one matches by name, two or three schemas `ambiguous`, and a
  table or view re-created by a later migration is the lexically last
  file's (`Ref.Latest`), as in SQL. sqlc's generated constants
  (`-- name: ...`) are skipped: their query nodes already link the tables
  and the generated method.
- **Measured:** this repository gets 247 code-to-table edges (the
  integration tests, the portal's sessions, memory browsing, vector search,
  the load test), with none wrong in a review of all of them;
  issue-tracker (hand-written Go SQL over goose migrations) 128, its two
  re-created views resolved to the later migration. Extraction time is
  unchanged within noise (0.93 s here).
- **ORMs:** models of Entity Framework, Django, SQLAlchemy, SQLModel,
  Flask-SQLAlchemy, Drizzle, TypeORM, Prisma and GORM reference the tables
  they map, and stand in for tables no SQL defines; see
  `orm-table-links.md`.
- **Not covered:** dynamic SQL (`EXECUTE format(...)`), operators,
  aggregates, rules and casts; SQL in other languages' strings (Java, C#,
  Rust, Ruby); query builders without models (Kysely, Knex), and JPA and
  Hibernate.

### Terraform

- **Files:** `.tf`, parsed with `hashicorp/hcl/v2` (`hclsyntax`, pure Go,
  MPL-2.0). Language `terraform`. `.tf.json`, `.tfvars` and other HCL
  (Terragrunt, Packer) are out of scope.
- **A module is a directory,** like a Go package, so keys are
  `<dir>::<address>` with Terraform addresses: `infra::aws_s3_bucket.logs`,
  `infra::data.aws_ami.base`, `infra::module.vpc`, `infra::var.region`,
  `infra::local.name`, `infra::output.vpc_id`, `infra::provider.aws.west`.
  The root directory is `.`. Each directory has a `terraform_module` node
  (`infra::module`) in its first file, containing its files. The earlier
  plan keyed blocks by file; Terraform scopes names by directory, so a
  block moved between a module's files keeps its key and edges.
- **Node text:** the block header as signature, plus a variable's type.
  The summary is the `description` of variables, outputs and module calls,
  else the comment block above. Attribute values are never sent; a module
  `source` is kept only when local or a registry address (git, HTTP and S3
  sources can carry credentials).
- **Edges are traversals, not text:** `references` from each block to the
  variables, locals, resources, data sources, module calls and providers
  its expressions and `depends_on` name. `each`, `count`, `self`, `path`,
  `terraform`, dynamic iterators and `ignore_changes` give none;
  `count`/`for_each` expressions do, since they are dependencies. All are
  `extracted`.
- **Local modules:** a call whose `source` is `./` or `../` `imports` the
  callee's module node, and `module.x.out` also references the callee's
  `output.out`. Registry and git sources give no edge.
- **Files:** `file()`, `templatefile()` and friends with a literal or
  `path.module`/`path.root`-relative path, and a `helm_release`'s local
  `chart` (its `Chart.yaml`), are path references resolved by `Link`.
- **Duplicates:** the first declaration wins; override files are read last.
  `terraform`, `moved`, `import`, `check`, `removed` and `ephemeral` blocks
  are not nodes.
- **Measured:** vault's 148 `.tf` files take 90 ms (2,198 references, every
  module call resolved); four other local corpora gave one warning, a real
  syntax error.
- **Not yet:** module call arguments are not linked to the callee's
  variables.

### YAML

Implemented in `internal/extract/yaml` with `go.yaml.in/yaml/v3` node
trees. Every `.yaml` and `.yml` file gets a file node, so links into it
resolve. Recognised documents get more, and only names, kinds, keys and
documentation leave the client, never values: env values, data,
annotations and labels stay local. Files that do not parse get a file
node only, with no warning; Helm chart `templates/` are Go templates (see
Kubernetes, Helm and kustomize below). Aliases are never
expanded, and merge keys are followed to a bounded depth.

- **GitHub Actions** (`.github/workflows/*`, `action.yml`): the file
  node's summary is `name`, its signature the triggers (`on push`).
  - `job` nodes (`path::jobs.<id>`), and `step` nodes for steps with an
    `id` (`path::jobs.<job>.steps.<id>`). Steps without an id have no
    stable key, so their edges come from the job.
  - `needs` is `references` between jobs. Local `uses: ./path` is
    `imports`, to the action's `action.yml` or the reusable workflow.
    External `uses:` gives no edge.
  - A `run:` line that starts with `./script`, or runs an interpreter on a
    repository path (`bash hack/gen.sh`), is `references` to the script.
    Paths respect `working-directory`.
  - The root `.github` directory is exempt from `SkipDir` (only the root
    one: GitHub reads no other), so its Markdown templates are in the
    graph too.
- **Compose** (`compose*.yaml`, `docker-compose*.yml`): `service` nodes
  (`path::services.<name>`), signed `image postgres:18` for plain image
  references.
  - `depends_on` and `extends.service` link services: `extracted` within
    the file. Across the directory's other Compose files, which `-f`
    merges, the link is `inferred`.
  - The build Dockerfile, `env_file`, relative bind-mount sources,
    `extends.file` and `include` are path references.
  - **Build contexts** may be the repository root (`context: ../..` from
    `deploy/lan`). Unlike file paths, a context resolving to `.` is kept.
    Merge keys (`<<: *anchor`) apply throughout, so a build shared through
    an anchor reaches its Dockerfile.
  - **Top-level objects:** `networks`, `volumes`, `secrets` and `configs`
    entries are `network`, `volume`, `secret` and `config` nodes
    (`path::networks.backend`), signed with `(external)` when they are.
    Services reference the ones they use, `extracted`. These are network
    names, named volumes (not bind mounts), and secrets and configs by
    name or `source`. A secret's or config's `file` is a path reference.
  - **Interpolation:** `${NAME}`, `${NAME:-default}`, `${NAME:?error}` and
    `$NAME` anywhere in the file are reads (`references`) of the host's
    variable, from the service they are in or the file. `$$` is a literal
    dollar sign. Defaults and messages never leave the client.
  - **Service hosts:** a service name, network alias, `hostname` or
    `container_name` that a service's `environment`, `command`,
    `entrypoint` or `healthcheck` uses as a host is an `inferred`
    reference to that service. That covers a URL's host
    (`postgres://u@db:5432/x`, `http://api:8080`) and `name:port`. Most such
    links repeat a `depends_on`, whose `extracted` edge wins.
  - **Not linked:** `command` and `entrypoint` to the code they run. A
    container's paths and arguments do not map onto repository paths, and
    a CLI's subcommands (`codeboard graph worker`) would need its dispatch
    understood.
  - **Measured** on docker/awesome-compose, 39 Compose files:
    - 81 services;
    - 44 networks, volumes and secrets, with 111 references to them;
    - 55 Dockerfile links;
    - 16 interpolated variables;
    - 107 service links from `depends_on` and `extends`, and 4 more from
      hosts only, all correct (for example Gitea's database URL naming
      `db`).
- **Environment files** (`internal/extract/dotenv`: `.env`, `.env.*`,
  `*.env`): each assigned name, optionally after `export`, is a
  `configures` edge to its variable, once per file. Only names leave the
  client. A project's `.env`, and committed examples such as
  `.env.example`, are what Compose interpolation and `env_file` read, so
  the variable nodes join them to the services.
- **Kubernetes manifests** (`apiVersion`, `kind`, `metadata.name`; `List`
  items too): a `k8s_resource` node per object
  (`path::Deployment/prod/app`, without the namespace segment when it has
  none), signed `apps/v1 Deployment`. One kind for all objects, because
  `Kind` values from custom resources are unbounded and can exceed the
  32-character kind limit.
  - **What is linked:** `configMapRef`, `secretKeyRef`, volumes, claims,
    `imagePullSecrets`, `serviceAccountName`, RoleBinding `roleRef` and
    `subjects`, Ingress backends, `serviceName` and `scaleTargetRef` are
    `references` by name.
  - **Resolution:** a unique match in the same file and namespace, else in
    the same namespace, is `extracted`. A unique match anywhere is
    `inferred`. Two or three are `ambiguous`, preferring the referrer's
    directory.
  - **Selectors:** a Service's selector links to the workloads whose pod
    labels it matches, `inferred`.
  - `kustomization.yaml` `resources`, `bases`, `components` and patches
    are `imports`, to a directory's own kustomization.
- **Environment variables:** Compose `environment`, Actions `env:` (on the
  workflow, a job or a step) and container `env` entries in Kubernetes
  workloads are `configures` edges to the variables they set (see
  Environment variables), names only.
- **Helm `Chart.yaml`:** a `chart` node (`path::<name>`) summarised by
  `description`. `file://` dependencies are `imports` of that chart.
- **CRDs and Helm templates and values:** see Kubernetes, Helm and
  kustomize: next steps.
- Any other YAML file gets a file node only.
- **Measured:** this repository's 34 YAML files in 4.5 ms; argo-cd's 329
  in 157 ms (450 Kubernetes objects, 87 operations, 221 schemas, 661
  extracted references), with no warnings.

### Lua

Implemented in `internal/extract/lua`, on the shared resolver, with
tree-sitter-lua 0.5.0 (a 0.13 MB module, with an external scanner for
long strings and comments). The grammar parses Lua 5.1 to 5.4, LuaJIT
and Lua 5.5's `global` declarations.

- **A module is the value its file returns,** usually a table (`local M =
  {} ... return M`, or `return setmetatable(M, mt)`), and `require` is
  that value. When a file returns a table constructor (`return { quote =
  quote, round = function() end }`), the fields' functions are top-level
  names, so the module's members are its top-level declarations.
- **Nodes:**
  - the file;
  - tables: a `module` (the one the file returns), a `class` (a table
    with colon methods, an assigned `__index` field, or used as a
    metatable by `setmetatable(x, T)` or `{__index = T}`), or an
    `object` (any other top-level table);
  - `function`: global, `local function`, `local f = function`,
    `function M.f`, `M.f = function`, and a constructor's function
    fields;
  - `method`: `function M:m`;
  - top-level `constant`s: string, number and boolean literals.

  Details:
  - Keys follow files (`src/shop/cart.lua::Cart.add`). Qualified names
    use `.` for `:`, and signatures keep the colon.
  - Nested tables are nodes only when they hold functions, as namespaces
    do (`M.Picker = {}` with `function M.Picker:new()`). Data tables are
    not nodes, and neither are table fields that are not functions.
  - `local` declarations are file-private, so name fallbacks from other
    files skip them.
  - `function X.f` on a table the file does not declare (a required
    module it extends) is a member of that table, wherever the table
    resolves (`resolve.Def.ImplOf`).
- **Bindings are not nodes.** A local that only names something is a
  binding: `local utils = require("telescope.utils")`, `local insert =
  table.insert`, `local log = require("plenary.log").new(...)` or `local
  p = Picker:new()`. Calls through it resolve as through what it names.
- **require** (`require("a.b")`, `require "a.b"`) resolves to the first
  of:
  - the file that a rockspec's `build.modules` (or `build.install.lua`)
    maps the name to. The rockspec is parsed as Lua and never run. Paths
    are taken from the rockspec's directory, else from the repository
    root. When several rockspecs map a name (older releases under
    `rockspecs/`), the first by path wins;
  - `a/b.lua` or `a/b/init.lua` under the `lua/` (Neovim plugins) and
    `src/` of each directory enclosing the requiring file, nearest
    first. The directory itself is tried too when it is the repository
    root or a LuaRocks root: a rockspec's directory, or the root its
    modules sit under (`lua/` for `["pl.utils"] = "lua/pl/utils.lua"`).

  `package.path` is not read. An unresolved module (a dependency outside
  the corpus) still binds its name, so nothing falls back by name. A
  rockspec `references` each module file it maps.
- **Calls:**
  - Names are lexically scoped: a function's parameters, locals and loop
    variables, then the file's locals and declarations, then globals.
    `self` in a method is its table.
  - Locals carry the path of the value they are initialised from: a
    required module, a table, a call's result through the function's
    return type, or the metatable `setmetatable` gives. A function's
    return type is what its first `return` with a value returns. So when
    `Picker:new()` returns `setmetatable(obj, self)`, `local p =
    pickers.new(...)` is a `Picker`, and `p:find()` resolves.
  - Calls through bindings, tables and typed values are `extracted`.
  - `obj:m()` on a receiver of unknown type, or of a method missing from
    the table the receiver names (inherited from outside the file),
    matches a unique method of that name (`inferred`), or up to three
    (`ambiguous`). String and file method names (`format`, `gsub`,
    `close`) and common container names (`add`, `get`, `insert`) are not
    matched.
  - A bare call of a global that nothing in scope declares matches the
    corpus's only global function of that name outside tests
    (`inferred` 60, `resolve.Module.NameFallback`). penlight's
    `utils.import` puts module functions into globals that tests call
    this way. Lua's builtins (`print`, `pairs`, `setmetatable`) never
    match, nor do dotted paths from unbound globals (`vim.api.x`,
    `string.format`).
- **Environment:** `os.getenv`, `vim.fn.getenv` and `vim.uv.os_getenv`
  (or `vim.loop`'s) with a literal name read it; `vim.fn.setenv` and
  `os_setenv` write it. `vim.env.X` reads, and assigning to it writes.
- **Summaries:** a `---` block (LuaDoc, LDoc or EmmyLua) directly above a
  declaration, up to its first tag (`@param`, `---@return`). LDoc's
  `---` first line with `--` continuation lines counts. The file's
  summary is a `---` block at its top, up to its first blank line, when
  a blank line separates it from the first statement or it has a
  `@module`, `@classmod` or `@submodule` tag. Plain `--` comments are
  rationale candidates, not summaries.
- **Tests:** see "Lua" under "Test frameworks".
- **Measured** (Lua extractor only, through `extract.Extract`, 32
  threads; `.rockspec` files count as files):

  | Corpus | Files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | Warnings |
  | --- | --- | --- | --- | --- | --- | --- |
  | nvim-telescope/telescope.nvim (1e1bab7, Nov 2026) | 77 | 0.12 s | 961 | 3,304 | 1,150 / 126 / 4 | 0 |
  | lunarmodules/penlight (44007e5, Nov 2026) | 142 (117 Lua, 25 rockspecs) | 0.13 s | 1,445 | 5,690 | 1,332 / 114 / 89 | 0 |

  - telescope's 47 unresolved requires are its dependencies (plenary,
    nvim-web-devicons, luassert) and `telescope._extensions`, whose
    directory the walk skips: `extract.SkipDir` skips every directory
    whose name starts with `_`.
  - Sampled inferred calls were right. For example, `picker:set_prompt()`
    on `action_state.get_current_picker(prompt_bufnr)` reaches
    `Picker.set_prompt`, and `self.manager:num_results()` reaches
    `EntryManager.num_results`.
  - 68 of penlight's 89 ambiguous call edges go to its three `tostring`
    methods, mostly from `doc:tostring()` in its XML specs. 954 of its
    1,637 references are its rockspecs' module maps.
- **Not handled:**
  - Inheritance in class libraries (`class(Base)`, middleclass,
    `Object:extend()`). A base's methods are reached only by the name
    fallback. The classes themselves are nodes, because their tables get
    methods.
  - Values assigned after their declaration (a busted suite's `local
    cart` set in `before_each`, `M.field = require("x")`), the types of
    table fields (`self.manager`), and the element types of `ipairs`
    loops.
  - A member that aliases a local function (`M.apply = apply`) is a
    reference, not a member.
  - Modules loaded other than by a literal `require` (`pcall(require,
    "x")`, `package.loaded`, Neovim's `runtimepath` lookups outside
    `lua/`), and `.luarc.json` or `package.path` settings.

The plan as accepted:

- **Nodes:** the file node, `function` (global and `local function`,
  `M.name` / `M:name` on a module table) and `table` for a module's
  returned table. Keys are file-based (`lua/cart.lua::M.add`).
- **`require("a.b")`** resolves to `a/b.lua` or `a/b/init.lua` under the
  repository's Lua roots (`package.path` is not read; `lua/` and the
  repository root are tried), `extracted` when unique, else `ambiguous`.
- **Calls:** to locals and to `M.name` of a required module are
  `extracted`; other names resolve by unique name (`inferred`).
- **Summaries:** the `--` or `---` (LuaLS annotation) block above a
  function.

What changed from the plan:

- Tables are `module`, `class` or `object`, not `table`. `table` is
  SQL's kind, which ORM models and diagram labels link to by name.
- A require resolves to the nearest root rather than being `ambiguous`
  among several.
- Only `---` blocks are summaries.

### Vue

Implemented by two extractors over one block scanner
(`internal/extract/sfc`):

- The TypeScript extractor (`internal/extract/typescript/vue.go`) reads
  the scripts and the template's component tags.
- The web extractor reads the template's HTML and the `<style>` blocks.
- Both give the file the language `vue`, and `extract.Extract` merges two
  extractors' output for one path only when their languages agree. The
  first extractor's file node stands for the file, and any other overlap
  is still an error.

- **Blocks:** a component is split into its top-level blocks as Vue's
  compiler does.
  - Comments are skipped. Script, style and custom blocks end at their
    first closing tag. The template ends at the `</template>` that
    balances nested `<template>` elements (slots, `v-if` groups).
  - The first template without a `lang` (or with `lang="html"`) is used,
    so Pug templates are skipped.
- **Each extractor parses the file in place.**
  - Everything it does not read is blanked to spaces, keeping newlines,
    and the file is parsed whole. So lines and byte offsets are the
    `.vue` file's, with no offset bookkeeping.
  - The TypeScript extractor keeps the `<script>` and `<script setup>`
    contents.
  - The web extractor keeps the HTML `<template>` and the CSS
    `<style>` elements (no `lang`, `css`, `postcss` or `scss`; SCSS
    blocks go to the SCSS scanner). Indented Sass, Less and Stylus
    blocks are blanked, as are custom blocks.
  - `lang="ts"` uses the TypeScript grammar. Anything else uses TSX,
    which also parses JavaScript.
  - Both blocks parse as one program, so imports in either are visible to
    the template.
  - No new grammar is needed; tree-sitter-vue was planned and is not
    used.
- **Nodes:**
  - The file node, with language `vue`.
  - A `component` node keyed by the file's name in PascalCase
    (`src/cart-item.vue::CartItem`), spanning the file. It is the file's
    default export, so `import X from './X.vue'` binds to it.
  - The script's declarations, as for TypeScript.
- **Edges:**
  - **Imports** of `.vue` files, modules, stylesheets and assets, as for
    TypeScript (below).
  - **Component code:** `<script setup>` top-level code and options-API
    objects (`export default {...}`, `defineComponent({...})`) have their
    calls and references on the component node.
  - **Template tags:** a PascalCase tag (`<CartItem>`), a kebab-case one
    (`<cart-item>`, as `CartItem`) or a dotted one (`<Form.Input>`) is a
    `references` edge from the component to what the name binds in the
    script, `extracted`.
    - Vue's and vue-router's global components (`Transition`,
      `RouterView` and others) are skipped.
    - Globally registered components (`app.component(...)`) give no edge
      yet.
    - Plain HTML elements are lowercase without a dash, so they never
      match.
- **Styles and classes** (web extractor):
  - `<style>` blocks give selector, variable and keyframes nodes, as a
    page's `<style>` does.
  - Template `class` attributes, and the names a `:class` binding states,
    reference selectors. Stated names are quoted strings in arrays and
    ternaries, and the keys of an object (`{ active: on, 'text-red':
    err }`).
  - Resolution, in order, each `extracted`:
    1. The component's own blocks, and the stylesheets its script imports
       (`import './card.css'`; a bundler injects them).
    2. In a Vite project, the app's global stylesheets: those the static
       import graph of the project's page's entry script imports
       (`index.html` loads `/src/main.ts`, which imports
       `./styles/app.css`, or a module or component that does), through
       aliases and `@import`. The walk follows `import … from` and
       `export … from` through local modules and components, with
       TypeScript's `.js`-for-`.ts` specifiers and directory index files,
       reading at most 5,000 modules per corpus; dynamic `import()` is not
       followed, as those styles load later and on some routes only.
       Every component of the project is drawn on that
       page. With several entry pages, only the stylesheets all of them
       load count. App-global stylesheets see each other too, so
       `var(--accent)` in one resolves to another's `:root`.
    - Otherwise a name unique in the corpus is `inferred`, and two or
      three are `ambiguous`.
    - Only static imports of `.css` and `.scss` count (`?url`, `?raw` and
      `?inline` give a URL or text). Imported components' unscoped
      `<style>` blocks are global at run time too, but still resolve by
      name.
    - On Codeboard's web UI, every one of `web/src`'s 328 class and
      variable references is `extracted`. Before, there were 494: 380
      `ambiguous` (`.card` at 25), 45 `inferred` and 69 `extracted`,
      because the global stylesheets are imported once, in `main.ts`.
  - **`<style scoped>`:** classes and keyframes defined only in scoped
    blocks apply only to their component, so no other file resolves to
    them by name.
  - Template ids are anchors, and static `src`/`href` attributes are
    references, as in HTML.
  - Class uses and template references come from the component node
    (`App.vue::App`), which both extractors key by `sfc.ComponentName`;
    `extract.Extract` merges the two nodes of a shared file that have the
    same key and kind. Inside an element with an id they come from its
    anchor, as in HTML.
- **CSS modules:**
  - **In the component:** `<style module>` and `<style module="name">`
    blocks are local like scoped ones. In the template, `:class`
    bindings that read `$style.btn`, `$style['btn']` or `name.btn`
    reference the block's selector, `extracted`.
  - **In the script:** `this.$style.btn` (options API) and the object
    `useCssModule()` returns reference the component's own selectors.
    The TypeScript extractor emits these as refs to `App.vue#.btn`, and
    `extract.Link` resolves them to the web extractor's node.
  - **Imported modules:** an import of a `*.module.css` file (also
    `.scss`, `.less` and the other stylesheet extensions) binds its
    default or namespace import to the module. `styles.btn` and
    `styles['btn']` reference `x.module.css::.btn` from the innermost
    declaration, and a named import (`import { btn } from
    './x.module.css'`) references the class.
  - **Not followed:** camelCased names for kebab-case classes (Vite's
    `css.modules.localsConvention`), and names computed at run time.
- **Template expressions** (TypeScript extractor):
  - The values of `:x`/`v-bind`, `@x`/`v-on` (with arguments and
    modifiers), `v-if`, `v-else-if`, `v-show`, `v-model`, `v-html`,
    `v-text` and `v-memo`, the source of a `v-for` (`items` in `(item, i)
    in items`) and `{{ }}` interpolations are copied into the parsed view
    at their own offsets.
  - Each becomes a statement the script grammar parses: `="add(1)"` turns
    into `;(add(1));`, and only the delimiters and the `=` before a value
    are overwritten. So no expression parser is needed, and positions are
    the template's.
  - Their calls and references are the component's, resolved through the
    script's bindings, `extracted`. Names the script does not bind
    (`v-for` aliases, slot props, `$event`, options-API members) are
    strict, so they never fall back to a name match elsewhere.
  - Slot props (`#x="{ a }"`, `v-slot`) are patterns and are skipped, as
    are expressions in HTML comments.
  - **Measured:** on Gitea 1.25.4, 34 new edges, all `extracted`, and none
    lost; 0.27 s, unchanged.
- **Options API** (TypeScript extractor, `options.go`):
  - **What becomes a member:** a component whose default export is an
    options object (`export default {...}`, or wrapped in
    `defineComponent`, `Vue.extend` or `defineNuxtComponent`) declares
    members under its component node.
    - `methods` and `computed` entries (a get/set computed is one),
      lifecycle hooks and other function options are `method`s.
    - `props`, `inject` and the keys `data()` returns are `field`s
      (`CartItem.vue::CartItem.count`).
    - Other options (`components`, `watch`, `emits`, spreads like
      `...mapGetters`) stay uses of the component.
  - **Resolution:**
    - `this.x` inside a member resolves to the component's members, as
      in a class.
    - In a component without `<script setup>`, template names that are
      members resolve to them, because an options-API template sees the
      instance, not the module scope.
  - **Kept out of name matches:** members are file-private, so the
    resolver's method-name fallback from other files skips them. Without
    this, GitLab's tests calling vue-test-utils' `wrapper.attributes()`
    or `wrapper.classes()` matched computed members with those names:
    3,000 and 1,026 false ambiguous calls. The fallback now skips
    file-private methods from other files in every language, which also
    suits C++ internal linkage and Swift `fileprivate`.
  - **Measured:** GitLab, against the previous version:
    - 22,630 methods and 17,401 fields in its 3,700 components;
    - 36,675 new extracted references and 4,689 extracted calls;
    - 520 new ambiguous calls, all on receivers of unknown type inside
      components (`this.$refs.modal.hide()`);
    - most removed edges moved to the member that makes them;
    - 12.1 s, peak RSS 1.7 GB.
- **Not yet:** classes from global stylesheets a component's
  script imports are not followed: the import is the TypeScript
  extractor's edge, not a sheet the web extractor sees.
- **Measured:** Gitea 1.25.4's `web_src`: 292 files, 16 components, 3,840
  nodes and 7,461 edges in 0.25 s, with no warnings.
  - 97 selectors come from its 12 `<style>` blocks (11 of them scoped).
  - 185 template class names reference selectors: 82 `extracted` from a
    component's own styles, 47 `inferred` and 56 `ambiguous` among
    Gitea's global stylesheets.
  - Its `<svg-icon>` and `<SvgIcon>` tags both resolve to
    `js/svg.ts::SvgIcon`.
  - Child components resolve: `RepoActionView` → `ActionRunStatus`,
    `DiffFileTree` → `DiffFileTreeItem`.

### Svelte and Astro

Implemented in the same shape as Vue: one markup scanner
(`internal/extract/sfc/markup.go`) and two extractors that each parse the
file in place with what they do not read blanked. Both give the file the
language `svelte` or `astro`, so `extract.Extract` merges them. No new
grammar is needed.

- **Scanning:** neither format has a `<template>` block; the markup is the
  file, around `<script>` and `<style>` elements, and in Astro after a
  frontmatter script between `---` fences. `sfc.ScanMarkup` finds those
  elements wherever they are, the tags and attribute names, and every
  `{...}` expression, skipping JavaScript strings, template literals and
  comments.
  - Svelte also reads `{...}` inside quoted attribute values
    (`class="a {b}"`); Astro does not (`x-data="{ open: false }"` is text).
  - Astro expressions may hold markup (`{items.map(i => <li>...</li>)}`),
    scanned again as markup, by the usual JSX heuristic: a `<` after an
    operator, bracket, arrow or `return`.
  - `<script>` elements with a `src`, or a type that is not a script (JSON-LD), are not
    code.
- **Scripts** (TypeScript extractor, `typescript/markup.go`): `<script>`,
  `<script context="module">` and `<script module>` (Svelte), the
  frontmatter and `<script>` elements (Astro) parse as one program.
  Svelte uses the TypeScript grammar when a script has `lang="ts"`, else
  TSX; Astro always uses TSX, since its expressions are JSX.
- **Markup expressions** are copied into the parsed view as statements,
  as Vue's are: `{#if open}` becomes `;    open;`. Svelte's block keywords
  are left out with the aliases they bind (`{#each list as x}` keeps
  `list`, `{#await p then v}` keeps `p`, `{@const x = v}` keeps `v`, and
  `{@html}`, `{@render}`, `{#key}`, `{@debug}`, `{:else if}` keep their
  argument). Astro expressions are copied whole and parse as JSX. Names
  the scripts do not bind are strict, as in Vue templates.
- **Nodes:** the file; a `component` node named for the file
  (`Cart.svelte::Cart`; SvelteKit's `+page.svelte` is `Page`, Astro's
  `[slug].astro` is `Slug`), the default export, which script code and
  markup belong to; the scripts' declarations.
- **Edges:**
  - Imports of `.svelte`, `.astro`, `.vue` and `.tsx` components,
    modules, stylesheets and assets, as for TypeScript.
  - A PascalCase or dotted tag (`<Cart />`, `<Form.Input>`) references
    what the name binds, `extracted`; `<svelte:component this={Cart}>` is
    an expression. Custom elements (with a dash) and Astro's `Fragment`
    are skipped. Tags inside Astro expressions are JSX, read by the parse.
  - Svelte directives `use:`, `transition:`, `in:`, `out:` and `animate:`
    reference the function they name; `on:click={h}` and `bind:x={v}`
    are expressions.
- **Aliases:** a `svelte.config.*` adds `$lib` (`kit.files.lib`,
  `src/lib` by default) and literal `kit.alias` entries (`'$utils/*':
  'src/utils/*'`, relative to the project, as SvelteKit reads them) to
  its directory's Vite project; `kit.files.assets` (`static/`) is served
  at the root. An `astro.config.*` is read as a Vite config (its `vite`
  aliases, `root`, `publicDir`, `outDir`); Astro's own aliases are
  tsconfig `paths`, already understood. `$app/*` and `$env/*` are
  virtual and stay external.
- **Styles and classes** (web extractor, `web/markup.go`): expressions are
  blanked for the HTML grammar (`={x}` becomes `="   "`), keeping the tags
  of markup inside Astro expressions.
  - `<style>` blocks are **scoped by default**; `<style global>` (Svelte),
    `<style is:global>` and `is:inline` (Astro), and `:global(.x)`
    selectors (also in Vue scoped blocks) are visible to other files.
  - Class uses: static `class` attributes, quoted strings and object keys
    in `class={...}` and Svelte's `class="a {b ? 'c' : ''}"`, Astro's
    `class:list={[...]}`, and Svelte's `class:name` directives.
- **Routes** (`typescript/fileroutes.go`): files under SvelteKit's routes
  directory (`kit.files.routes`, `src/routes` by default) and Astro's
  `src/pages` (`srcDir`) are route nodes. Without a config, `+` files
  under `src/routes` and `.astro` files under `src/pages` still route.
  - **URLs:** the directory (SvelteKit) or the file path without its
    extension and `index` (Astro). `[id]` and `[id=matcher]` are `{id}`,
    a final `[...rest]` is `{rest...}` (a subtree), `[[lang]]` gives two
    routes (with and without the segment), `(group)` directories are
    dropped, and a segment mixing text and a parameter (`@[user]`,
    `[slug].json`) is a parameter. Astro skips `_` files and directories.
  - **Endpoints** are server routes keyed `<file>::route:<METHOD> <path>`,
    as in Go and Python, each referencing its handler: SvelteKit
    `+server.ts` exports `GET`, `POST`, `PUT`, `PATCH`, `DELETE`,
    `OPTIONS`, `HEAD` and `fallback` (any method); Astro `.ts`/`.js`
    pages export the same and `ALL` (and Astro 1's lower-case `get`,
    `post`, `del`, `all`).
  - **Pages:** `GET` from `+page.svelte` (else `+page.ts`), referencing
    the component and the `load` of `+page.ts` and `+page.server.ts`;
    `POST` from `+page.server.ts` when it exports `actions`; `GET` for
    each Astro `.astro` page.
  - **Layouts:** `+layout.svelte::layout`, kind `route` but not a server
    route, referencing the layout component and its loads. A page
    references its nearest layout, and a layout its parent's.
  - **Form actions:** a Svelte `<form method="POST">` is a request to its
    `action` path, or, when the action is a query (`?/login`) or absent,
    to the page it is (or sits beside, as `CommentInput.svelte` beside
    `article/[slug]/+page.svelte`).
  - **Requests** (`fetch`, `load({ fetch })`, helpers) link through
    `extract.Link`'s route matching, so `fetch('/api/items')` in a
    component reaches `+server.ts::GET` and its flow. Two changes to the
    matching, which apply to every language:
    - Equally good routes keep those nearest the request
      (`extract.Link`'s `nearest`), so the many test apps of a monorepo
      do not make every request ambiguous.
    - A file route that is a catch-all at the root (`[...slug].astro`)
      matches no request: any path fits it, and on astro.build the only
      requests it took were to other hosts (`http://api.npmjs.org/...`,
      `${THEMES_API_URL}/api/...`).
- **Tests:** a `Cart.test.ts` tests `Cart.svelte` or `Cart.astro` by name
  (`extract.LinkTests`), and its imports and calls of the component are
  edges as for any module.
- **Underscore directories** under `src/pages` and `src/routes` are now
  part of the corpus (`extract.SkipDir`), since Astro colocates
  components there (`src/pages/_components`); other underscore
  directories are still skipped.
- **Not yet:**
  - `<a href>` and `goto()` navigations to page routes (as vue-router
    navigations are), and `bind:x` / `class:x` shorthands naming a
    variable.
  - Svelte 5 `{#snippet}` declarations, which are not nodes; `{@render
    s()}` of one is strict and gives no edge.
  - `:global { ... }` blocks and `:global .x` without parentheses.
  - Mixed segments match as a bare parameter, so `[path].json` and
    `[path]` are ambiguous for `/encoding/x.json`.
  - Astro fixtures fetched by tests through a server chosen at run time
    (`loadFixture({ root })`) are ambiguous among fixtures with the route.
  - Layout resets (`+page@.svelte`) are read as plain pages.
- **Measured** (32-thread x86-64; before is the previous version, which
  read neither format):

| Corpus | Files | Components | Time | Peak RSS | Nodes | Edges |
| --- | --- | --- | --- | --- | --- | --- |
| sveltejs/realworld `df79670` | 54 (29 before) | 24 `.svelte` | 0.09 s | 158 MB | 249 (167) | 553 (192) |
| sveltejs/kit `eca36e9` | 3,150 (2,109) | 1,039 `.svelte` | 1.9 s (1.6) | 518 MB | 18,134 (14,100) | 31,847 (25,669) |
| withastro/astro `d5af08b` `examples/` | 342 (215) | 92 `.astro` | 0.5 s | 276 MB | 1,133 (554) | 1,816 (510) |
| withastro/astro.build `3e4a5fa` | 4,166 | 133 `.astro` | 0.8 s | 265 MB | 4,972 | 1,976 |
| withastro/astro `d5af08b` (all) | 6,816 (4,998) | 1,667 `.astro`, 81 `.svelte` | 4.0 s (3.4–4.5) | 475 MB | 44,580 (37,407) | 101,794 (91,396) |

  - Warnings: none, except withastro/astro's deliberately invalid
    `tsconfig-handling/invalid/tsconfig.json` fixture, as before.
  - Extraction alone (every extractor, in process) takes 3.5 s on all of
    withastro/astro, as before; its hundreds of fixture configs made
    `vite.For` a cost until the TypeScript extractor cached it by
    directory.
  - **realworld:** 19 routes (17 server routes, 2 layouts) and 17
    component uses, all `extracted`. It calls an external API through a
    computed URL, so its requests are its forms: 7 of its 10 `<form
    method="POST">`s link to their page's actions, `inferred`. The rest
    are in `$lib` (no page) or a layout.
  - **sveltejs/kit:** 1,084 routes (983 server routes, 95 layouts); 177
    request edges, 166 `inferred` and 11 `ambiguous`. A sample of 12 was
    right (tests' `fetch('/answer.json')`, loads' `fetch('/x.json')`,
    forms to actions). The ambiguous ones are content negotiation (a
    `+page.server.js` action and a `+server.js` `POST` on one path,
    genuinely both), mixed segments (`[dynamic].json` and `[dynamic]`),
    and apps at equal distance.
  - **withastro/astro:** 1,308 routes; 622 component uses; 95 request
    edges (50 `inferred`, 45 `ambiguous`, the latter tests fetching a
    fixture server chosen at run time). In `examples/`, the ssr example's
    cart and login requests link; its other requests pass the path as a
    helper's second argument, which request helpers do not follow.
  - **astro.build:** 30 routes and 199 component uses; 60 more of its
    components are read now that `src/pages/_components` is in the corpus
    (73 `.astro` files before). Its only literal requests are to other
    hosts and link to nothing.

### Vite front ends and the Go server

These gaps came up when planning an embedded Vue and Vite UI
(`web-ui.md`). They apply to any Vite or Vue front end that a Go server
embeds and serves.

**Already covered:**
- TypeScript and JavaScript, with static and dynamic `import()`.
- tsconfig `paths` and `baseUrl`, so `@/` aliases work when they are
  mirrored in tsconfig, as create-vue does.
- Workspace packages by `package.json` name.
- `import.meta.env` reads.
- `index.html`, CSS, and HTML class names to CSS selectors.
- `vite.config.ts`, as ordinary TypeScript.

**Planned:**

- ~~**Imports of files that are not scripts.**~~ Done. `.vue` files are
  modules of the TypeScript extractor. A stylesheet or asset import is an
  `extract.Ref` that `extract.Link` resolves to the other extractor's file
  node (or a bare one), so the TypeScript extractor is now a Linker.
  - They resolve to the corpus file: the Vue component's file node, the
    CSS file or the image. The import is `imports` for `.vue` and CSS,
    `references` for assets.
  - Vite query suffixes (`?url`, `?raw`, `?inline`, `?worker`) are
    stripped before lookup.
  - Bare imports of CSS from packages (`import 'pkg/dist/x.css'`) stay
    external.
- ~~**The Vite root**~~ and ~~**Vite aliases**~~ are done
  (`internal/extract/vite`). Configs are read as text, not evaluated,
  and both the TypeScript and web extractors use the result.
  - **Aliases understood:** string `find`s with targets made by
    `path.resolve` or `path.join` from `__dirname` (or `process.cwd()`),
    `fileURLToPath(new URL('./x', import.meta.url))`, or root-relative
    strings (`'/src'`). Vite's aliases are tried before tsconfig paths,
    as Vite does.
  - **Not understood:** regular-expression finds, relative-string
    targets (Vite uses them as written), and aliases computed at run
    time. GitLab builds its aliases from its webpack config, so its
    3,700 components resolve their relative `.vue` imports but not
    `~/…` and `ee/…`.
  - **Root-absolute paths:** in TypeScript imports, `index.html` and
    Vue templates, these resolve from the root, then the public
    directory (`publicDir`, default `public/`, `false` to disable),
    before falling back to the repository root.
  - **Measured:** GitLab's 26,072 files in 12.8 s (1 GB peak RSS), with
    no warnings: 3,700 components and 3,427 references from components
    to the components they use.

  The original plan:
- **The Vite root.**
  - A directory holding `vite.config.{ts,js,mjs,mts}` is a Vite project.
    Its root is the config's literal `root` option, else that directory.
  - In the project's `index.html`, and in `src`/`href` attributes Vite
    rewrites, a path starting with `/` resolves from the Vite root, not
    the repository root (`internal/extract/url.go`).
  - `publicDir` (default `public/`) is also tried for `/` paths, since
    Vite serves it at the root.
- **Vite aliases.** Literal `resolve.alias` entries in the config, in
  object or array form with string `find` values, join the resolver's
  path rules for files under that project. They use the same mechanism
  as tsconfig `paths`. Computed aliases (`fileURLToPath(new URL(...))`)
  are recognised in the two forms create-vue and the Vite documentation
  generate. Others are skipped with no warning.
- ~~**Vue template expressions.**~~ Done; see Vue. The plan was:
  - Event handlers (`@click`, `v-on:`), bindings (`:prop`, `v-bind:`),
    `v-if`/`v-show`/`v-for` and `{{ }}` interpolations are parsed as
    TypeScript expressions, by wrapping each in parentheses for the
    existing grammar.
  - Identifiers that resolve to `<script setup>` bindings or
    options-API members are `calls` or `references` from the component,
    `extracted`.
  - The expression text itself never leaves the client.
- ~~**`//go:embed` → embedded files.**~~ Done
  (`internal/extract/golang/embed.go`).
  - **Matching:** each pattern on a variable's `//go:embed` lines (a
    spec's own, else its declaration's; quoted patterns may hold spaces)
    is matched from the package directory, as the go command matches.
    - A matched file, and every file of a matched directory (without
      `.` and `_` names unless the pattern starts with `all:`), is a
      `references` edge from the variable, `extracted`, through
      `extract.Link`.
    - Files the corpus excludes (gitignored) do not count.
    - At most 256 files per variable, with a warning beyond.
  - **Vite build output:** a pattern that matches no corpus file, and
    whose leading directories are inside a Vite project's
    `build.outDir` (literal, relative to the root; `dist` by default),
    references that project's `index.html` and config instead,
    `inferred` (`extract.Ref.Inferred`).
  - **Measured on this repository:** `internal/portal::assets` links its
    14 templates and static files, `migrations::FS` its 22 migrations,
    and `internal/extract/treesitter::modules` its 12 WebAssembly
    grammars.
- ~~**rpcs to their clients and handlers.**~~ Done. Both sides emit
  `extract.Ref`s with a `Qualified` name, which `extract.Link` resolves to
  the node of that kind with that qualified name (the protobuf rpc,
  service, message or enum), `extracted`.
  - **Go** (`internal/extract/golang/rpc.go`): the anchors are the
    procedure constants connect-go and grpc-go generate per rpc
    (`GraphServiceIngestProcedure`, `GraphService_Ingest_FullMethodName`),
    whose value `/codeboard.v1.GraphService/Ingest` names the rpc.
    - The constant references the rpc.
    - The serving interface's method (`GraphServiceHandler`,
      `GraphServiceServer`) implements it, and so does the method of
      every corpus type that satisfies that interface, by method set.
    - The client interface's method (`GraphServiceClient`) references
      it, and so does the generated client struct's
      (`graphServiceClient`). connect-go gives that struct the handler's
      signatures, so it would otherwise count as a handler.
    - Callers already reach the client interface through `go/types`.
  - **TypeScript** (`internal/extract/typescript/rpc.go`): protobuf-es
    (v1 and v2) and connect-es mark what they generate with
    `@generated from service|rpc|message|enum <full name>` comments.
    - A declaration under such a comment references the protobuf node.
    - A member under an rpc comment inside a generated service (`add:
      {...}`) maps its local name to the rpc.
    - A client made with `createClient`, `createPromiseClient` or
      `createCallbackClient`, as a variable or a class field, calls the
      rpc wherever a method is called on it. The service is found
      through the caller's named or namespace import.
    - `Service.method.add` (connect-query v2's descriptors) references
      the rpc.
  - The chain a UI action follows is now in the graph: Vue component →
    client call → proto rpc → Go handler method.
  - **Measured:**
    - This repository: all 10 rpcs have their handler (`internal/rpc`)
      implementing them.
    - connect-go v1.21.1: 6 of 6 rpcs implemented, in 0.28 s.
    - grpc-go v1.85.0: 6 of 6 rpcs whose protos are in the repository,
      in 3.05 s. Most of its generated code (health, channelz,
      reflection) comes from protos kept elsewhere, which reference
      graphs (`reference-graphs.md`) would supply.
  - **Not linked:** grpc-web, twirp and oapi-codegen; and TypeScript
    clients passed around through untyped variables.
- ~~**vue-router routes**~~ are done (`internal/extract/typescript/routes.go`).
  - **Route records:** an object with a string `path` and a `component`,
    `components`, `children`, `redirect` or `name` is a route record,
    wherever its array is (a `routes` constant or inline in
    `createRouter`). Each record is a `route` node keyed by its full path
    (`web/src/router.ts::/items/:id`), contained by its parent route.
    A route references its components, including lazy ones (`() =>
    import('./X.vue')`, through the module's default export), and the
    names in its other options (guards, props).
  - **Navigations:** `router.push`, `router.replace` and `<RouterLink to>`
    or `:to` (also `router-link`) with a literal path or `{ name }`
    reference the route they open.
    - **By name:** `extracted`, or `inferred` when several routers share
      the name.
    - **By path:** the best match is `inferred`. Literal segments score,
      `:params` match any one segment, and a catch-all
      (`:pathMatch(.*)*`) matches only when nothing else does.
    - Only receivers named `router` or `$router`, or `useRouter()`,
      count.
  - **Not followed:** routes built at run time, and nested route arrays
    reached through spreads or imports.
- ~~**REST routes**~~ are done.
  - **Server** (`internal/extract/golang/routes.go`): a call with a
    literal pattern registers a `route` node, keyed by package and
    pattern (`server::route:GET /api/items/{id}`). That covers net/http's
    `Handle`/`HandleFunc` with Go 1.22 patterns (method, host, `{x}`,
    `{x...}`, `{$}`), chi's, echo's, gin's and fiber's verb methods
    (`Get`, `GET`, …, `Any`), and chi's `Method`/`MethodFunc`.
    - The registering function references the route, and the route
      references its handler.
    - A pattern registered again (another mux, a test) reuses the node.
    - On this repository: 19 routes.
  - **Client** (`internal/extract/typescript/routes.go`): the request is
    an `extract.Ref` `Route` (`POST /api/items`). Requests come from
    `fetch(url, { method })` (also `$fetch` and `ofetch`), and from calls
    of an HTTP verb method (`axios.get`, `api.post`, `ky.delete`) whose
    URL is a literal path.
    - In template literals, each `${}` becomes `*`.
    - A leading computed base (`${API}/x`), a scheme and host, and the
      query are dropped.
  - **Matching** (`extract.Link`): against Go route nodes and OpenAPI
    operations, by method (a GET route also serves HEAD) and path
    pattern, preferring the most literal segments. One best match is
    `inferred`, and two or three are `ambiguous`. A route ending in `/`
    or `{x...}` matches its subtree.
  - **Route prefixes** (`internal/extract/golang/routes.go`):
    - **Lexical groups:** a `Group`, `Route` or `PathGroup` call whose
      function, a literal or a local closure variable, registers under the
      prefix. That covers chi's `Route("/x", func(r) {...})` and Gitea's
      `m.Group("/x", func() {...})` and `m.Group("/x", addRoutes)`.
    - **Router variables:** `g := r.Group("/api")` (gin, echo, fiber),
      nesting.
    - **Local route closures:** `addRoutes := func() {...}` is walked
      where it is called, with the caller's prefix. One never called
      registers where it is defined.
    - **Chains:** `Combo("/x").Get(h).Post(h)` registers each verb, and
      `Methods("GET,POST", "/x", h)` each method.
    - **Mounts:** `r.Mount("/api/v1", pkg.Routes())` gives the mounted
      function's registrations the prefix (a pre-pass over every parsed
      file, `findMounts`).
    - **Registration helpers:** a local closure that registers its own
      parameters (`h := func(pattern string, fn http.HandlerFunc) {
      mux.Handle(pattern, p.wrap(fn)) }`) registers each call's
      arguments: `h("GET "+b+"/m/{id}", p.authed(p.memoryPage))` is `GET
      /m/{id}`, referencing `memoryPage` and calling `authed` and `wrap`.
      Before, this repository's 27 portal routes had no nodes.
    - **Computed bases:** a pattern whose start is computed (`b+"/login"`,
      oapi-codegen's `options.BaseURL+"/pets"`) keeps its literal path and
      is marked `computed_base`; a request may then match it below
      leading segments the route does not name (`/portal/login`), each
      skipped segment costing a little, as for OpenAPI operations.
  - **Middleware** (`internal/extract/golang/middleware.go`): a
    `middleware` edge (`inferred`, confidence 80) runs from each route to
    each function its requests pass through, so a route reaches the
    request metrics its middleware records, and `graph_affected` on a
    middleware lists its routes (the kind is a dependency). It is not
    `references`, so remote-call linking does not take a middleware for
    the route's handler.
    - **Routers by use:** imports outside the corpus are not
      type-checked, so a router is what receives a registration (`Handle`,
      `Get`, `Use`, `Mount`, `Group`, ...), what a registration is given
      as a handler (a mux mounted on another), or a variable assigned from
      either. It is identified by its field or package variable, its
      function's parameter, or its local variable.
    - **Flows within a function:** a router mounted on another, or
      wrapped and assigned (`h := wrap(mux)`), serves its routes through
      it; a router passed to a corpus function (`pt.Register(pm)`) serves
      the routes that function registers on that parameter; a lexical
      group's function registers on its parameter.
    - **Middleware:** a corpus function given a router that returns one
      value other than an `error` (`withRequestContext(proxies, mux)`,
      `m.HTTPMiddleware(base, h)`), and each corpus function `r.Use`
      names, or whose call it is given (`m.Use(context.APIContexter())`).
      At most 2,000 routes per middleware.
    - **Measured:** this repository, the API server's 36 routes reach
      its middlewares (`readiness.gate` for the 29 behind it; the ops
      server's three routes have none, rightly), so
      `route:GET /m/{id} → telemetry.Metrics.HTTPMiddleware →
      Metrics.httpRequests → metric:codeboard_http_requests_total` is a
      path, and `CodeboardHighErrorRate` references that metric. Gitea:
      1,305 edges to 12 middlewares (`apiAuth`, `securityHeaders`,
      `APIContexter` and the rest for its 208 API routes), none wrong in
      a check against `routers/api/v1/api.go`. Middleware from outside
      the corpus (`cors.Handler`) has no node.
    - **Not followed:** routers held in a struct passed between
      functions other than as a parameter, routes registered on the
      result of a call (`r.With(mw).Get(...)`), and middleware chosen at
      run time.
  - **Request helpers** (`internal/extract/typescript/routes.go`): a
    function whose first parameter flows into `fetch`, or into another
    helper, is a request helper, found to a fixed point across the corpus.
    - Its method is fixed when the call it makes states one (`POST =
      (url) => request(url, {method: 'POST'})`), else it is the caller's
      `{method}`, GET by default.
    - Calls of a helper with a literal URL are requests.
  - **Computed starts:** a leading `${}` that names a base URL
    (`appSubUrl`, `baseUrl`, `API`, `origin`, `prefix`) is dropped. Any
    other (`${repoLink}/issues`) becomes `**`, which matches any number of
    leading route segments.
  - **Weak matches are refused:** a request with no literal segment
    (`${url}/${x}`) is not a request, and a route that agrees on no
    literal segment (`/{owner}/{repo}` for `/api/nowhere`) is not a
    match.
  - **Measured on Gitea 1.25.4:**
    - 1,517 routes (560 before groups, closures and mounts were
      followed), in about 3.5 s.
    - Its front end makes 29 requests with a literal URL, and 26 link:
      20 `inferred`, 6 `ambiguous`. The ambiguous ones are genuine, such
      as `{type:issues}` and `{type:pulls}` sharing routes.
    - The other 3 match more than three routes (`${run.link}/cancel`) and
      stay unlinked.
    - Its other helper calls pass URLs computed at run time, often read
      from `data-*` attributes the server rendered, which static
      extraction cannot follow.
  - **Not followed:** prefixes through routers passed to other functions,
    mounts of variables, and `http.StripPrefix`.
- ~~**SCSS**~~ is done (`internal/extract/web/scss.go`), as a scanner in
  the web extractor for `.scss` files and `<style lang="scss">` blocks.
  The CSS grammar does not parse nesting, and tree-sitter-scss is a
  community grammar.
  - **Selectors:** rule headers resolve against their parents, as Sass
    does: `&` is the parent selector (`.block { &__elem {} }` is
    `.block__elem`), and anything else descends from it. Class and id
    selectors become selector nodes. A rule's uses come from its subject,
    the last class or id of its first selector.
  - **Variables and mixins:** `$variables`, custom properties and
    `@mixin`s are nodes. `$x`, `var(--x)` and `@include x` (or a
    namespaced `ns.x`) are uses, resolved like CSS names: the file and
    the sheets it loads, then by unique name.
  - **Imports:** `@use`, `@forward` and `@import` resolve as Sass does,
    to the path, its partial (`_x.scss`) and then its index
    (`x/_index.scss`). `sass:` modules and load paths (`~pkg`) are not
    followed.
  - **Kept as in CSS:** scoped Vue blocks stay local, and `url()`
    references its file.
  - **Measured:** GitLab's 256 `.scss` files give 8,341 selectors, 1,175
    variables and 68 mixins, with 229 imports and 1,261 extracted
    references, and no warnings.
  - **Not handled:** Less, Stylus and indented Sass (`.sass`), as well
    as `%placeholder` selectors and `@extend`.

### Zig

Implemented in `internal/extract/zig`, on the shared resolver, with
tree-sitter-zig 1.1.2 (a 0.76 MB module, no external scanner).

- **A file is a struct.** Its top-level fields and declarations are the
  struct's, and `@import("Cart.zig")` is that struct. The resolver learned
  this as `resolve.Module.FileType`: a path that names a module through
  an import of it is a type whose members are the module's top-level
  declarations. So a value of an imported file's type carries calls:
  `self.cart.add()` with a `cart: Cart` field, or `var c = Cart.init();
  c.add()`. References to the type itself point at the file node.
- **Nodes:** the file, `struct` (also `opaque`), `enum` with
  `enum_member`s, `union`, `error_set`, `field`, `constant` and
  `variable` at container level, `function`, `method`, and `test`.
  - Keys follow files (`src/pricing.zig::Pricer.Mode.label`).
  - A function inside a container is a `method`, and so is a top-level
    function of a file with top-level fields.
  - A function returning a type (`fn List(comptime T: type) type { return
    struct {...}; }`) keeps the returned struct's members as its own
    (`List.first`), and `List(u8).first()` resolves through it.
  - Non-`pub` declarations are file-private, so name fallbacks from other
    files skip them.
- **Bindings are not nodes.** A constant that only names something is an
  import binding (at file level) or a scoped alias (inside a container):
  `const std = @import("std")`, `const Item = @import("item.zig").Item`,
  `const Pricer = pricing.Pricer`, `const mem = std.mem` and `const Self =
  @This()`. Re-exports therefore resolve through to their targets.
- **Imports:**
  - `@import` of a relative `.zig` or `.zon` path imports that file,
    wherever it appears. `usingnamespace @import(...)` star-imports it.
    `std`, `builtin` and `root` are outside the corpus.
  - A package name resolves through the nearest `build.zig` at or above
    the importing file that names it. Modules are named by
    `b.addModule("name", ...)`, `x.addImport("name", m)` and `.imports =
    &.{ .{ .name = "name", .module = m } }`. `m` is a variable holding
    `b.createModule(...)` or `b.addModule(...)` (a field is matched by its
    last name, `options.stdx_module`), one of those calls in place, or a
    dependency's module, `dep.module("name")`.
  - A dependency is one of `build.zig.zon`'s `.path` dependencies, which
    places its `build.zig` in the corpus. A package name that no build
    names, but that is such a dependency, is the dependency's module of
    that name, or its only module.
  - Anything else is dropped. `build.zig` is read, not run.
- **File edges:** `build.zig` `references` each `root_source_file` it
  names (`b.path("src/main.zig")`), `build.zig.zon` `imports` each path
  dependency's `build.zig`, and `@embedFile` `references` its file, of
  any type, through `extract.Link`.
- **Calls:**
  - Names are lexically scoped, as Zig's are: a bare name inside a
    container is the innermost enclosing container's declaration, else the
    file's. Containers' bodies see every declaration of the container, in
    any order.
  - Parameters and locals carry the type they state, or the value they
    are initialised from: a struct literal's type (`Cart{...}`), a call's
    result through the function's stated return type, a field chain.
    Pointers, optionals and error unions are seen through.
  - Calls through an import, a type or a typed value are `extracted`.
  - A method called on a receiver of unknown type (an `anytype`
    parameter, a `for` capture) is matched by unique name (`inferred`), or
    among up to three (`ambiguous`). Common standard library names
    (`append`, `deinit`, `put`, `get` and the like) are not matched.
  - The fields a typed struct literal sets (`Pricer{ .rate = 1 }`)
    reference those fields. An anonymous literal (`.{ .rate = 1 }`) takes
    its type from where it goes, which is not followed.
- **Environment:** `std.posix.getenv`, `std.process.getEnvVarOwned`,
  `hasEnvVar` and `hasEnvVarConstant` with a literal name.
- **Summaries:** `///` doc comments; `//!` at the top of a file or
  container is its summary.
- **Tests:** see "Zig" under "Test frameworks".
- **Measured** (Zig extractor only; nodes and edges are the Zig files' in
  `codeboard graph extract`):

  | Corpus | Files | Time | Nodes | Edges | Calls extracted / inferred / ambiguous | Warnings |
  | --- | --- | --- | --- | --- | --- | --- |
  | zigtools/zls (eab2be0, Oct 2026) | 91 | 0.78 s | 3,935 | 14,016 | 2,835 / 273 / 324 | 0 |
  | tigerbeetle (1a90d33, Oct 2026) | 246 | 1.33 s | 12,584 | 59,812 | 9,106 / 1,049 / 1,299 | 0 |

  - All 141 of tigerbeetle's files that `@import("stdx")` resolve it
    through `build.zig`'s `addModule` and `addImport`.
  - Two thirds of zls's ambiguous call edges are 111 `tracy_zone.end()`
    calls. The type of `tracy.trace()` is `pub const Ctx = if (enable) A
    else B`, which is not followed, so `end` matches both structs'
    methods.
  - zls builds with Zig 0.17. Two of its files have parse errors with
    grammar 1.1.2: `async` (a keyword the grammar still has) as a field
    name, and inline assembly's newer clobber syntax (`::: .{ .memory =
    true }`). The rest of each file still extracts.
- **Not handled:**
  - Types computed at compile time: `if` and `switch` expressions,
    `@TypeOf`, `@field`, and generic parameters (`comptime T: type`) other
    than through a type function's own struct.
  - The element types of slices, arrays and `for` captures.
  - Modules named in `build.zig` helper functions that return them under
    another name, `b.lazyDependency` results bound by `if`, and URL
    (fetched) dependencies, whose sources are outside the corpus.
  - `extern` and `export` linkage to C. A C caller of an `export fn`
    does not link to it.

The plan as accepted:

- **Nodes:** the file node (a Zig file is a struct), `struct`, `enum`,
  `union`, `error_set`, `function`, `const` / `var` at container level,
  and `test` blocks marked `{"test": true}`. Keys follow files
  (`src/cart.zig::Cart.add`).
- **`@import("x.zig")`** with a relative path is `imports`; a package name
  resolves through `build.zig.zon` `.path` dependencies and
  `b.addModule` / `createModule` names in `build.zig`, else is dropped.
  `std` and `builtin` are external.
- **Calls:** through an imported file's constant (`cart.add()` after
  `const cart = @import("cart.zig")`) are `extracted`; other names resolve
  within the file, then by unique name (`inferred`).
- **Summaries:** `///` doc comments; `//!` is the file's summary.

### R

Planned 2026-11-29, from `graphify-parity.md`.

- **Grammar:** r-lib/tree-sitter-r v1.3.0 (MIT, C scanner, June 2026). Its
  one documented deviation is that `]]` is a single token. R 4.1's native
  pipe `|>` and `\(x)` lambdas are checked in the measurement corpora.
- **Files:** `.R`, `.r` and extensionless files with an `Rscript`
  shebang. R Markdown and Quarto (`.Rmd`, `.qmd`) are Markdown whose
  `{r}` chunks are parsed as R in place (as Vue scripts are), under the
  document's file node.
- **A package is a directory with a `DESCRIPTION` file.** It gives a
  `package` node named by its `Package:` field, which `contains` the files
  under `R/`. `Imports:` and `Depends:` are `depends_on` to other corpus
  packages; the rest are external. Code outside a package (scripts and
  analyses) is keyed by file.
- **Keys** are package-qualified (`dplyr::filter`) inside a package and
  file-based outside one (`analysis/clean.R::load_data`). R has one
  namespace per package, so this matches how R code names things.
- **Nodes:**
  - `function`: `name <- function(...)`, `name = function`, and
    `name <- \(x)` at the top level.
  - S3 methods are functions named `generic.class` that a `NAMESPACE`
    `S3method(generic, class)` declares, or a roxygen `@method` or
    `@export` tag marks. They also get a `method` relation to the class.
    A generic is a function whose body calls `UseMethod("generic")`.
  - S4: `setClass("Cart", ...)` is a `class` with its `contains` parent
    as `inherits`; `setGeneric("total", ...)` is a function, and
    `setMethod("total", "Cart", ...)` a `method` of that class.
  - R6 and Reference Classes: `Cart <- R6Class("Cart", public = list(add
    = function() ...), inherit = Base)` is a `class` with `method`s and
    `inherits`. `setRefClass` likewise.
  - Top-level constants (literal assignments).
- **Imports:** `NAMESPACE` `import(pkg)` and `importFrom(pkg, f)` bind
  names for the whole package. In scripts, `library(pkg)` and
  `require(pkg)` bind a package's exports. `pkg::f` and `pkg:::f`
  resolve directly (`extracted`). `source("helpers.R")` is `imports` to
  the file, relative to the sourcing file, then to the repository root.
- **Calls:**
  - Names are lexically scoped: function locals, then the package or
    file, then imported packages. Calls by name within a package are
    `extracted`; calls to a name several imported packages export are
    `ambiguous`.
  - A call to an S3 generic gets `indirect_call` to each corpus method
    of it (`print` to `print.cart`), like the dispatch other languages
    have. S4 generics reach their `setMethod`s the same way.
  - R6 `self$add()` resolves within the class, and `Cart$new()` calls
    its `initialize` as a constructor.
  - `do.call("f", ...)`, `match.fun("f")` and `get("f")` with a literal
    name are `inferred` calls.
  - Non-standard evaluation (dplyr column names, formulas) is not
    resolved: bare names inside `filter()` are data, not calls.
- **Summaries:** roxygen2 blocks (`#'`) above a function, up to the first
  tag. The title line is the summary. `@export` marks exports, along with
  `NAMESPACE` `export()` and `exportPattern()`.
- **Cross-language links:**
  - Environment variables: `Sys.getenv("X")` reads and `Sys.setenv(X =
    ...)` writes.
  - SQL in code: DBI's `dbGetQuery`, `dbExecute` and `dbSendQuery`
    string arguments, and `glue_sql`.
  - HTTP routes: plumber's `#* @get /pets/<id>` annotations above a
    function (`<id>` becomes `{id}`), with `@plumber` router functions.
    httr and httr2 requests (`GET("...")`, `request("...")`) reach them
    by URL, as other clients do.
  - C, C++ and Fortran: `.Call("C_name", ...)` and `.External` with a
    native routine named in `useDynLib` link to the C function of that
    name in `src/`. Rcpp's `// [[Rcpp::export]]` functions are called by
    their R name.
  - Shiny: `input$x` and `output$y` are not linked across files in this
    round.
- **Tests:** testthat. `test_that("adds items", { ... })` in
  `tests/testthat/test-*.R` is a test case (framework `testthat`, `test_id`
  the file plus the description). `setup-*.R` and `helper-*.R` files are
  setup. `tests` edges follow testthat's convention (`test-cart.R` tests
  `R/cart.R`) as well as the calls. tinytest `expect_*` files are
  framework `tinytest`.
- **Measure** on dplyr, ggplot2 (S3 and ggproto), data.table (R with C)
  and plumber.

### Julia

Planned 2026-11-29, from `graphify-parity.md`.

- **Grammar:** tree-sitter/tree-sitter-julia v0.25.0 (MIT, C scanner,
  November 2025). Its README lists no known gaps; macro-heavy code and
  string macros are checked during measurement.
- **Files:** `.jl`, extensionless files with a `julia` shebang, and
  `Project.toml`, read the way the manifest extractor reads
  `Cargo.toml` (`internal/extract/manifest/cargo.go`).
- **Modules, not files, are the namespace.** `include("cart.jl")` pastes
  a file into the module that includes it, so declarations are keyed by
  the module path (`Shop.Orders.Cart`), and the file node `contains` its
  declarations as usual. An `include` is `imports` from the including
  file to the included one. A file that no corpus file includes, outside
  a package's `src/`, is a script keyed by file.
- **A package** is a directory with a `Project.toml` that has a `name`.
  It gives a `package` node, whose `src/<Name>.jl` defines its top
  module. `[deps]` entries are `depends_on` to corpus packages and
  external otherwise. `[extensions]` and `ext/` package extensions are
  modules that `depends_on` their trigger packages.
- **Nodes:**
  - `module` (also `baremodule`).
  - `struct` (`mutable struct` too) with `field`s, and `abstract type`
    and `primitive type` as `type`s. `struct A <: B` is `inherits`.
  - Functions: Julia functions are generic, and each `function f(x::Cart)`
    or short form `f(x::Cart) = ...` adds a method to `f`. A `function`
    node per name per module (`Shop.total`) stands for the generic. Each
    definition is a `method` node under it, keyed by its signature's
    argument types (`Shop.total(::Cart,::Int)`), so the key survives
    edits to the body. A method of another module's function
    (`Base.show(io::IO, c::Cart)`) is a method of that function, which is
    external when the module is not in the corpus.
  - `macro` definitions are `macro` nodes. `const` bindings are
    `constant`s.
- **Imports:** `using M`, `using M: f, g`, `import M.f`, and relative
  `using ..Sibling` bind names. `export` and `public` mark a module's
  interface.
- **Calls:**
  - A call `f(x)` is a `calls` edge to the generic `f` (`extracted` when
    the name resolves). The generic has `indirect_call` to each corpus
    method. When the arguments' types are stated or constructed in the
    caller (`total(Cart(), 1)`), the edge also goes to the method whose
    signature matches by arity and declared types, `inferred`. Full
    dispatch (type parameters, `Union`s, specificity) is not computed.
  - `T(...)` calls a struct's constructors: its inner constructors, the
    outer methods named like it, and the default constructor.
  - `x.f` is a field reference when `x`'s type is known, not a call.
  - `@m` and `@m(...)` reference the macro. Code a macro generates is not
    expanded, so `@kwdef`-style and DSL macros (JuMP's `@variable`) give
    no extra nodes.
- **Summaries:** docstrings, the string literal directly above a
  definition (`"""..."""`). The first paragraph is the summary.
- **Cross-language links:**
  - Environment variables: `ENV["X"]`, `get(ENV, "X", ...)` and
    `haskey(ENV, "X")` read; assignment to `ENV["X"]` writes.
  - C: `ccall((:name, lib), ...)` and `@ccall lib.name(...)::T` call the C
    function `name` when the corpus has one.
  - HTTP routes: HTTP.jl `HTTP.register!(router, "GET", "/pets/{id}",
    h)`, Oxygen's `@get "/pets/{id}" function ... end`, and Genie's
    `route("/pets/:id", h)`. HTTP.jl requests (`HTTP.get("...")`) reach
    them by URL.
- **Tests:** the standard library's `Test`. A top-level `@testset
  "name"` is a test case (framework `julia-test`), nested `@testset`s are
  cases under it, and `test/runtests.jl` is the runner, as setup.
  `Pkg.test()` cannot select one testset, so `test_id` is the testset
  name and the run command is the package's whole suite. TestItems'
  `@testitem "name"` can be run alone and is framework `testitems`.
- **Measure** on DataFrames.jl, Flux.jl, JuMP.jl (heavy macros) and
  Genie.jl, and check how many calls resolve to one method versus only
  the generic.

### PowerShell

- **Nodes:** the file node, `function` (including `filter` and advanced
  functions), `class`, `enum` and class `method` / `property`. A module
  manifest (`.psd1`) gets a `module` node.
- **Edges:**
  - Dot-sourcing (`. $PSScriptRoot/lib.ps1`) and `Import-Module` with a
    relative path are `imports`. A manifest's `RootModule` and
    `NestedModules` import their files, and `FunctionsToExport` names
    reference the functions.
  - Commands that name a corpus function are `calls`, `extracted` when the
    function is in the file or a dot-sourced or imported one, else by
    unique name (`inferred`). Cmdlets are external.
  - `class A : B` is `inherits`.
- **Summaries:** comment-based help (`<# .SYNOPSIS #>`) inside or above a
  function; the synopsis is the summary.
- **Environment variables:** `$env:NAME` reads and writes join the
  environment-variable links below.

### Go assembly

Implemented in `internal/extract/goasm`, a line scanner, as planned:

- **Symbols:** `·f`, `pkg·f` and full paths with `∕`; `<>` marks a
  file-local symbol, and ABI selectors (`·f<ABIInternal>`) are dropped from
  names. A symbol of another package (`runtime·memmove`) resolves through
  the corpus's `go.mod` files to that package's directory, else is
  external.
- **Resolution:** a call or reference to `·name` prefers the same file's
  symbol, then the package's other assembly files, then the package's Go
  declaration. Links into Go use `extract.Ref.Exact`, which drops a ref
  whose fragment names no node instead of falling back to the package
  node, so a declaration outside the Go extractor's build context gives no
  edge, as planned.
- **Measured on the Go standard library** (Go and assembly extractors,
  10 s): 500 assembly files, 4,030 exported TEXT symbols, 2,114 `defines`
  edges, 926 calls and 706 references, valid for ingest. amd64 files
  define 343 of their 788 symbols' Go declarations; the rest have no Go
  declaration (runtime entry points called from assembly) or one behind
  build tags (windows, race, asan, msan, libfuzzer).

The plan as accepted:

Go's assembler files (`sum_amd64.s`) implement functions that Go declares
without a body (`func Sum(xs []int) int`). Today the declaration is a dead
end in the graph.

- **Detection:** a `.s` file in a directory that holds Go files. `.S` files
  and assembly outside Go packages (GAS, NASM) are not this extractor; see
  Open questions.
- **Nodes:**
  - The file node, with `attrs.goarch` taken from the `_GOARCH` file name
    suffix or the `//go:build` line.
  - A `function` per `TEXT` symbol, keyed by file
    (`internal/simd/sum_amd64.s::Sum`). The symbol syntax is
    `·Sum(SB)`, `pkg·Sum(SB)`, or a full path with `∕` (U+2215) for `/`.
    The frame and argument sizes (`$0-32`) and flags (`NOSPLIT`) go in
    the signature. File-local symbols (`·helper<>(SB)`) are marked
    `{"static": true}`.
  - A `var` per `GLOBL` symbol. `DATA` lines are not read, so table
    contents never leave the client.
- **Edges:**
  - **`defines`:** from the `TEXT` function to the bodyless Go declaration
    of the same name in the package, `extracted`. This is the same kind as
    a C definition to its declaration. Each architecture's file gets its
    own edge. The Go extractor uses a fixed build context, so a declaration
    in a Go file for another architecture may not be in the graph, and then
    the edge is dropped.
  - **`calls`:** `CALL` and `JMP` (tail calls) to `·name(SB)` resolve to
    the package's Go functions or its other assembly symbols, `extracted`.
    Symbols in other packages (`runtime·memmove`) resolve by full path
    when the package is in the corpus, and are otherwise external.
  - **`references`:** operands naming `·name(SB)` data symbols.
  - **`imports`:** `#include` of a header in the package directory.
    `textflag.h`, `funcdata.h` and the generated `go_asm.h` are external.
- **Summaries:** the `//` comment block above a `TEXT` line.

### Dockerfile

Implemented in `internal/extract/dockerfile` with BuildKit's parser, as
planned:

- **The dependency** (the open question below): `moby/buildkit` v0.33.0
  adds 86 KB to the binary and three small indirect modules
  (`containerd/typeurl`, `pkg/errors`, `vtprotobuf`). v0.35 would have
  forced upgrades of grpc, `x/sys` and `x/time`; v0.33.0 only bumps
  `go-crypto` (which go-git uses) and `levenshtein`.
- **Build contexts:** `extract.Ref` gained `Context` (with no kind: "this
  Dockerfile is built with this directory", no edge) and `Dockerfile` (a
  path relative to that Dockerfile's contexts). Compose `build.context`,
  and `docker build` in Make recipes, Just recipes and shell scripts,
  declare contexts; `extract.CommandTargets` now reads the context, and
  `docker build ctx` without `-f` builds `ctx/Dockerfile`. COPY and ADD
  sources and what RUN, CMD and ENTRYPOINT run resolve against every
  declared context, `extracted`, else the Dockerfile's directory and then
  the repository root, `inferred`.
- **Summaries** drop linter and parser directives (`checkov:skip=`,
  `hadolint ignore=`, `syntax=`).
- **Not yet:** contexts named in Actions steps (`docker/build-push-action`
  `context:` and `file:`), and RUN lines parsed as Bash.
- **On this repository:** the root Dockerfile resolves against the context
  `compose.local.yaml` declares: `go.mod`, `go.sum`, `migrations` and the
  `cmd/codeboard` package, `extracted`.

The plan as accepted:

- **Nodes:**
  - The file node.
  - A `stage` per `FROM`, keyed by its `AS` name (`Dockerfile::builder`),
    or by its index (`::stage0`) when unnamed. The base image reference
    (`golang:1.25`, with any digest) is the signature, and the stage's
    preceding comment block is its summary.
- **Edges:**
  - **Between stages:** `FROM <stage>`, `COPY --from=<stage>` and
    `RUN --mount=from=<stage>` are `imports` of that stage. External
    images are not edges.
  - **Sources:** `COPY` and `ADD` sources are `references` to corpus files,
    or to the Go package (or other module) node of a directory. Sources
    are relative to the build context, not the Dockerfile:
    - When Compose (`build.context`), a Make or Just recipe
      (`docker build -f`), or an Actions step names the context, the
      linker resolves against it, `extracted`.
    - Otherwise the Dockerfile's directory and then the repository root
      are tried, `inferred`.
    - Globs and URLs are not edges.
  - **Commands:** `RUN`, `ENTRYPOINT` and `CMD` that run a repository
    script (`./scripts/x.sh`, `sh scripts/x.sh`) or build a Go package
    (`go build ./cmd/codeboard`) are `references` to it, as Bash's are.
    The same command recogniser serves Make and Just recipes.
  - **Environment:** `ENV` is `configures` and `ARG` is not an edge. Only
    names are kept, never values.
  - **Compose:** a Compose service's `build.target` gains a `references`
    edge to the stage it names.

### Make

Implemented in `internal/extract/makefile`, a line scanner (Makefile,
makefile, GNUmakefile, Kbuild, `*.mk`, `*.make`). As planned, with these
details:

- **Shared pieces:** recipe lines go through `extract.CommandTargets`,
  which Just, Dockerfile and Actions can share: scripts run directly or
  through an interpreter, `go build|run|test|install|generate|vet ./pkg`
  (a `references` edge to the Go package node), and `docker build -f`. File
  and package targets are `extract.Ref`s, resolved by the linker.
- **Sub-makes:** `$(MAKE) x` calls a target of the same file;
  `$(MAKE) -C dir x` and `-f file` call `x` in that Makefile. Targets of
  included files are not followed.
- **Environment reads** are upper-case names only (`$$NAME`, `$${NAME}`,
  `$${NAME:-default}`): lower-case ones are the recipe's shell variables.
- **Kbuild:** every `x-y`, `x-m`, `x-objs` and `x-$(CONFIG_FOO)` list is
  read, so `foo-y := a.o b.o` reaches `a.c` and `b.c`. An object links to
  its `.c`, `.S` or `.rs` source, whichever exists. `CONFIG_FOO` anywhere
  outside a recipe (`ifeq`, `ifdef`, list names) references the symbol.
- **Not done:** the Dockerfile build context (no Dockerfile extractor
  yet), `define` blocks, and `$(eval)`-generated rules.
- **Measured:** this repository's Makefile gives 41 targets, all with
  their `##` help as summaries, 15 prerequisite and sub-make calls, and
  links to 7 scripts and 6 Go packages. On a Linux subset (Intel
  Ethernet drivers, the scheduler, x86 defconfigs and the top-level
  Makefiles): 137 targets and every Kbuild object list linked to its
  sources and symbols.

The plan as accepted:

- **Nodes:** the file node and a `target` per explicit target, keyed by
  file (`Makefile::test`).
  - Targets that use variables are expanded only through simple
    (`:=` or `=`) variables with literal values in the same file.
    Otherwise they are skipped, as are pattern rules (`%.o: %.c`).
  - `.PHONY` targets are marked `{"phony": true}`.
  - **Summaries:** a `## text` comment on the target line (the
    self-documenting `make help` convention), else the comment block
    directly above the rule.
- **Edges:**
  - **`calls`:** a prerequisite that is a target, since making a target
    makes its prerequisites first. Recipe lines that run `$(MAKE) x` or
    `make x` are also `calls`, and `$(MAKE) -C dir x` calls `x` in
    `dir/Makefile`.
  - **`references`:** a prerequisite that is a corpus file, and recipe
    commands that run scripts or Go packages (see Dockerfile).
    `docker build -f path ctx` references the Dockerfile and gives the
    linker its build context.
  - **`imports`:** `include`, `-include` and `sinclude`.
  - **Environment:** `export NAME` (with or without an assignment) is
    `configures`, and `$$NAME` or `$${NAME}` in a recipe is a read.
  - **Kbuild:** `obj-$(CONFIG_FOO) += foo.o` is a `references` edge to the
    Kconfig symbol, and another to `foo.c` (or to the `foo/` directory's
    Makefile).
- **Recipes are shell.** Only the command recogniser runs on them, not the
  Bash extractor. Once Bash lands, recipe lines could go through it with
  their line offsets.

### Just

Implemented in `internal/extract/just`, a line scanner, as planned. Recipe
lines go through `extract.CommandTargets` (scripts, Go packages,
Dockerfiles with their build contexts) and `$NAME` in a recipe reads an
upper-case environment variable unless the justfile exports it.
`{{var}}` interpolations of literal variables are expanded, and
`{{just_executable()}} x` calls `x`. Shebang recipes are read the same
way.

The plan as accepted:

- **Nodes:** the file node and a `recipe` per recipe, keyed by file
  (`justfile::test`).
  - Parameters go in the signature.
  - `[private]` recipes and names starting with `_` are marked
    `{"private": true}`.
  - **Summaries:** a `[doc("...")]` attribute, else the `#` comment line
    above the recipe, which is what `just --list` shows.
- **Edges:**
  - **`calls`:** dependencies (`build: lint (test "unit")`) and
    subsequent dependencies (`&& cleanup`). Recipe lines that run
    `just x` are also `calls`.
  - **`imports`:** `import 'path'` and `import? 'path'`. `mod name` imports
    `name.just`, `name/mod.just` or `name/justfile`, and `mod name 'path'`
    imports the named path.
  - **`references`:** recipe commands, as for Make.
  - **Environment:** `export NAME := ...`, and every assignment under
    `set export`, are `configures`. `env("NAME")` and `env_var("NAME")`
    are reads. Values are never kept.

### Kconfig

Implemented in `internal/extract/kconfig`, a line scanner (Kconfig,
`Kconfig.*`, `defconfig`, `*_defconfig` and Zephyr `prj.conf`). As
planned, with these details:

- **Symbols link by name:** `extract.Ref` gained `NodeKind` and `Name`,
  which the linker resolves to every node of that kind and name,
  `extracted`. Kconfig's own references, Kbuild, defconfigs and C use it,
  so a symbol defined per architecture gets an edge to each definition.
- **Keys:** a named choice is a `section` keyed by its symbol; a menu or
  unnamed choice is keyed by a slug of its prompt
  (`drivers/net/Kconfig::menu-network-device-support`). The same symbol
  defined twice in one file is one node.
- **`# CONFIG_FOO is not set`** in a defconfig also `configures` FOO.
- **C:** the C and C++ extractor is now a `Linker`. Every `CONFIG_FOO`
  identifier, in `#ifdef`, `#if`, `IS_ENABLED()` or plain code (such as
  `CONFIG_NR_CPUS`), references FOO from the innermost declaration
  spanning it, else the file. With no Kconfig in the corpus the refs
  resolve to nothing.
- **Measured:** on a Zephyr subset (serial drivers, kernel, logging):
  142 Kconfig files, 762 symbols, 61 sections, 320 `select` and `imply`
  edges and 1,790 references from C to symbols. On the Linux subset above:
  869 symbols and 386 `configures` edges from `select`, `imply` and the
  x86 defconfigs. Both pass ingest validation with no warnings.

The plan as accepted:

Kconfig is the configuration language of Linux, Zephyr, U-Boot, Buildroot
and others. Its symbols gate C code, much as environment variables gate
services.

- **Nodes:** a `config` node per `config` or `menuconfig` entry, keyed by
  file and symbol (`drivers/net/Kconfig::NET_FOO`).
  - A symbol may be defined in several files (per architecture, for
    example). Each definition is its own node.
  - The type (`bool`, `tristate`, `string`, `int`, `hex`) goes in the
    signature.
  - **Summaries:** the prompt string, else the first sentence of the
    `help` text.
  - `menu` and `choice` blocks are `section` nodes that contain their
    entries.
- **Edges:**
  - **`references`:** `depends on`, `visible if`, enclosing `if` blocks,
    and symbols in `default` and `range` conditions.
  - **`configures`:** `select` and `imply`, because they set another
    symbol. Lines such as `CONFIG_FOO=y` in a defconfig (`*_defconfig`) or
    Zephyr `prj.conf` are also `configures`.
  - **`imports`:** `source`, `rsource`, `osource` and `orsource`. `source`
    paths are relative to the repository root and `rsource` paths to the
    file. A path containing a variable (`$(SRCARCH)`) is dropped.
- **Links from code:** `CONFIG_FOO` in C (`#ifdef`, `#if defined(...)`,
  `IS_ENABLED()`, `IS_BUILTIN()`, `IS_MODULE()`) and in Kbuild Makefiles
  is a `references` edge to every definition of `FOO`, `extracted`. The C
  side comes with the C extractor. Before that, Kconfig and Kbuild link to
  each other only.

### SAML metadata

Added 2026-11-27 and implemented in `internal/extract/xmldoc` (`saml.go`).
Repositories that implement or integrate single sign-on carry SAML 2.0
metadata: an `EntityDescriptor` per identity or service provider.

- **Detection:** any XML whose root is `EntityDescriptor` or
  `EntitiesDescriptor` in the metadata namespace, whatever the file name.
  Language `saml`.
- **Nodes:** a `saml_entity` per `EntityDescriptor`, keyed by file and
  `entityID` (also its qualified name), with its roles (IdP, SP,
  AttributeAuthority, ...) as signature and `mdui:DisplayName`, else
  `OrganizationDisplayName`, as summary. An `endpoint` per service URL
  (`AssertionConsumerService`, `SingleSignOnService`,
  `SingleLogoutService`, `ArtifactResolutionService` and the rest), keyed
  by its element and `index` or position, with its binding and URL as
  signature, contained by its entity.
- **Edges:** an endpoint references the HTTP route serving its path
  (`extract.Ref.Route`, `inferred`), with the method its binding receives:
  HTTP-Redirect and HTTP-Artifact are `GET`, HTTP-POST, SOAP and PAOS
  `POST`. The host is ignored.
- **Not read:** certificates (`KeyDescriptor`), which are public but noise
  and look like secrets to the server's scanner, and SAML protocol
  messages (`AuthnRequest`, `Response`), which can hold user data and get
  a file node only. Keycloak realm exports (SAML clients in JSON) are not
  read yet.

### draw.io

Implemented in `internal/extract/xmldoc` (`drawio.go`), as planned:
`.drawio`, editable `.drawio.svg` (the root's `content` attribute) and
`.drawio.png` (a `tEXt`, `zTXt` or `iTXt` chunk with keyword `mxfile`,
URI-encoded or not), and draw.io XML saved as `.xml`. Compressed pages
(base64, raw DEFLATE, URI encoding) inflate up to 32 MiB and 100 times
their size; a page past that costs that page with a warning. Shapes
wrapped in `<object>` or `<UserObject>` take its label, tooltip and link.
Compressed pages have no line numbers; inline pages keep the file's. A
`.drawio.png` file node also carries its PNG size. On jgraph's
`drawio-diagrams` examples: 86 diagrams, 115 pages, 2,888 shapes and 621
`connects` edges in 0.1 s, with no warnings.

SVG (from the Images section) is done with it: the file node carries
`{format: "svg", width, height}` from `width`/`height` in user units or
px, else the `viewBox`; `<title>` is the summary; `<a>`, `<image>`,
`<use>` and `<feImage>` links with relative paths are references. Raster
images are still planned.

The plan as accepted:

Architecture diagrams are often draw.io files, saved as plain `.drawio`
files or as an editable `.drawio.svg` or `.drawio.png` that renders in
Markdown. A diagram's boxes and arrows say how its authors think the system
fits together.

- **Reading:**
  - A `.drawio` file is `<mxfile>` XML with one `<diagram>` per page.
  - A page holds an `<mxGraphModel>`, or the same XML compressed: URI
    encoded, raw DEFLATE, then base64.
  - In a `.drawio.svg` the `mxfile` is in the root element's `content`
    attribute. In a `.drawio.png` it is in a text chunk with the keyword
    `mxfile`.
- **Hostile input:**
  - Inflation stops at 32 MiB and at a 100:1 ratio.
  - `encoding/xml` resolves no external entities.
  - A page that fails to decode costs that page, with a warning.
- **Nodes:**
  - The file node, and a `diagram` node per page keyed by page name
    (`docs/arch.drawio::Overview`). The page id is used instead when two
    names clash.
  - A `shape` per vertex with a non-empty label, keyed by page and cell id
    (`docs/arch.drawio::Overview/7`). Cell ids are stable across edits.
  - The label is the shape's name, with HTML stripped, whitespace
    collapsed and truncated to summary length after credential
    redaction. Tooltips are summaries.
  - Containers and groups (a vertex whose cells name it as `parent`)
    `contain` their shapes, and pages contain their top-level shapes.
- **Edges:**
  - **`connects`:** an `edge="1"` cell whose source and target are both
    labelled shapes is one `connects` edge, in the arrow's direction.
    Arrow labels are dropped.
  - **`references`:** a shape's `link` attribute with a relative path is
    `extracted`. A `data:page/id,` link references that page. External
    URLs are not edges, as elsewhere.
  - **Label matches:** a label that is, as a whole, a corpus path or
    symbol name (`internal/codegraph`, `codegraph.Ingest`) is a
    `references` edge, `inferred` or `ambiguous` as for Markdown code
    spans. Partial words never match.

### CUE

Implemented in `internal/extract/cue` with `cuelang.org/go` v0.17.0's
parser (no evaluation), as planned, with these details:

- **The dependency:** v0.17.0 forces no upgrades of other modules (v0.18.0
  upgrades eleven); the parser adds about 0.5 MB to the binary.
- **Package keys** are `<dir>:<name>` (CUE's own `path:name` form), so a
  CUE package never collides with a Go package node in the same
  directory; the qualified name is the import path. Package nodes live in
  the package's first file and contain its files.
- **Fields** nest through `#A & {...}` as well as plain structs. A field
  declared twice in a file (`a: b: 1` and `a: c: 2`) is one node. Hidden
  fields, lets, aliases and pattern constraints are not nodes; at most
  4,000 nodes per file, 12 levels deep.
- **References:** identifiers resolve lexically (enclosing structs, then
  the package scope across its files and ancestor directories);
  comprehension variables and lets shadow. `#A & {...}` and an embedded
  `{#A}` are `inherits`; a plain `x: #A` is `references`. Standard
  library imports are not edges.
- **Go:** `cue get go` output under `cue.mod/gen/<import path>` links each
  definition to the Go type of the same name in the corpus package with
  that import path, through the corpus's `go.mod` files.
- **Newer syntax:** a file using an `@experiment` this parser does not know
  is parsed again with the attribute blanked, so it keeps what parses.
- **Measured:** cue-by-example, 144 files: 929 definitions, 2,121 fields,
  1,141 references and 82 inherits in 75 ms, no warnings. CUE's own
  repository (51 files outside test data): 29 warnings, all syntax newer
  than v0.17.0, each file keeping its declarations.

The plan as accepted:

- **Parsing only:** files are parsed with `cue/parser`, and nothing is
  evaluated. Evaluation can be expensive, depends on dependencies outside
  the corpus, and would surface values.
- **Packages:**
  - A package is the `.cue` files in a directory with the same `package`
    clause, plus those in ancestor directories up to the module root, per
    CUE's instance rule.
  - The module root is the directory holding `cue.mod/`, and its module
    path comes from `cue.mod/module.cue`.
- **Nodes:**
  - The file node and a `package` node per package.
  - A `definition` per `#Name` and a `field` per regular top-level field,
    nested for nested structs. Hidden fields (`_x`) are skipped.
  - Keys are by file (`deploy/cue/svc.cue::#Service.port`). CUE unifies
    a definition declared in several files, so each declaration is its
    own node.
  - **Summaries:** the comment block above a definition or field.
  - **Values never leave the client:** no default values, no constraints
    and no string or number literals. A field's signature is only its
    kind (struct, list or scalar).
- **Edges:**
  - **`imports`:** `import` resolves through the module path to a
    directory under the module root, or under `cue.mod/gen`, `pkg` or
    `usr` for dependencies.
  - **`references`:** identifiers that name a definition in the package
    (every file that declares it) and `pkg.#Def` selectors through an
    import are `extracted`. Embedding a definition (`#A & {...}`) is
    `inherits`.
  - **Go:** definitions generated by `cue get go` under
    `cue.mod/gen/<import path>` carry the Go type's name, and link to the
    corpus Go type with that import path and name, `extracted`.

### Cedar

Implemented in `internal/extract/cedar` with a hand-written scanner
instead of cedar-go: its schema AST is under `x/exp`, keeps no positions
and drops comments. Details:

- **Policies:** keys and signatures as planned; an unconstrained scope
  variable is written by name (`permit (in App::Group, action,
  resource)`). Template slots are kept (`?principal`).
- **Attributes** resolve through a type fixed by `==` or `is` in the scope:
  `.attr`, `has attr` and `["attr"]` on `principal` or `resource`.
- **Schemas:** nested record attributes are fields too
  (`App::User.address.city`), eight levels deep; an action's `context`
  type gives references but no fields. Entity lists (`entity A, B in
  [C]`) declare each; attributes belong to the first.
- **Resolution** is nearest first, as the Rego and draw.io copies taught:
  the referring file, then its directory, then the nearest ancestor. One
  directory's matches are extracted, two or three directories ambiguous,
  more no edge. The JSON extractor leaves `.cedarschema.json` to Cedar.
- **Measured** on cedar-examples (39 files): 138 policies, 86 entities,
  156 actions and 124 fields; 806 references extracted and 30 ambiguous,
  no warnings.

The plan as accepted:

- **Policies** (`.cedar`):
  - A `policy` node per policy, keyed by its `@id("...")` annotation, else
    by position (`authz/policies.cedar::policy0`).
  - The signature is the effect and the scope's entity types and actions:
    `permit (User, Action::"view", Document)`.
  - Entity ids in scopes and conditions (`User::"alice"`) are data, not
    names, and are dropped. They may name people.
  - **Summaries:** an `@description` annotation, else the comment above
    the policy.
- **Schemas** (`.cedarschema`, or the JSON form):
  - `namespace`, `entity` and `action` nodes, common `type`s, and entity
    attributes as `field` nodes, keyed by file and qualified name
    (`authz/app.cedarschema::App::Document.owner`).
- **Edges:**
  - **`references`:** from a policy to the entity types and actions in its
    scope and conditions. Attribute accesses (`resource.owner`) resolve
    through the scope's entity type to the schema field.
  - **Schema `in`** (membership): `entity User in [Group]` and action
    groups are `references`.
  - **Schema `appliesTo`:** references to the principal and resource
    types.
  - Resolution is by qualified name across the corpus's schemas,
    `extracted` when unique.
- **Links from code:** string literals that equal an action's full UID
  (`Action::"view"`) are `references` to that action, `inferred`.

### Rego

Implemented in `internal/extract/rego` with a hand-written scanner
(OPA's `v1/ast` would add 5.9 MB to the binary and 28 lines to
`go.sum`). Details:

- **Statements** split at top-level line starts, unless the line before
  ends in an operator or the line is an `else`. Rule names are the static
  part of the head (`a.b` for a v1 ref head; `a["key with spaces"]` stops
  at `a`). The signature is the head without its value (`deny contains
  msg`, `is_admin(user)`).
- **Locals:** `:=`, `some`, `every` and function parameters shadow rule
  names; other variables do not, as in Rego.
- **Across packages,** `data.` paths (directly or through an import
  alias) are refs by qualified name (`extract.Ref.Qualified` with
  `Nearest`): Gatekeeper's library copies the same `lib` packages into
  some 130 bundles, so the copy nearest the caller wins. Within a package,
  the same file, then the same directory, comes first.
- **Gatekeeper:** the YAML extractor passes `spec.targets[].rego` and
  `libs` to `rego.Embedded`, keyed under the template
  (`template.yaml::ConstraintTemplate/k8srequiredlabels/rego/violation`),
  with lines in the YAML file. Objects of the kind the template declares
  reference it (ambiguous when several templates declare the kind).
- **Links from code:** string literals that are a rule's full path or its
  `/v1/data/...` URL, and Cedar action UIDs, are inferred references
  (`extract.PolicyRefs`): in Go from function bodies, through the AST; in
  every other language with a comment syntax, from the string literals
  the comment pass finds, attributed to the innermost declaration.
- **Measured:** Gatekeeper's library, 142 `.rego` files and 207 templates
  in 0.5 s; Regal, 390 files: 1,717 rules, 362 functions, 1,883 calls and
  2,231 references in 0.46 s. No warnings.

The plan as accepted:

- **Packages and keys:**
  - A package can span files and directories, so the package path is
    resolved globally.
  - Nodes are keyed by file (`policy/authz.rego::allow`), with a
    `package` node per file (`data.authz`).
- **Nodes:**
  - A `rule` per rule name in the file. Incremental and `else`
    definitions of one rule are one node, at its first line.
  - A `function` per function.
  - Test rules (`test_*`) and `*_test.rego` files are marked
    `{"test": true}`.
- **Summaries:** a `# METADATA` annotation's `title` or `description`,
  else the comment above the rule.
- **Edges:**
  - **`imports`:** `import data.x.y` imports that package's files.
  - **References within the package:** rule and function references are
    `references` and `calls`, `extracted`.
  - **References to other packages:** `data.pkg.rule` (directly or
    through an import alias) is a `references` edge to every file that
    defines the rule.
  - `input.*` paths are not edges.
- **Embedded Rego:** a Gatekeeper `ConstraintTemplate`'s
  `spec.targets[].rego` goes to this front end with its line offset in the
  YAML file. Constraints, which are objects of the kind the template
  declares, `reference` the template.
- **Links from code:** a string literal that is a full rule path
  (`"data.authz.allow"`, or the `/v1/data/authz/allow` form) is a
  `references` edge to the rule, `inferred`.

### CMake

Implemented in `internal/extract/cmake`, a scanner of command
invocations, as planned, with these details:

- **Evaluation order:** each top-level `CMakeLists.txt` runs first, and
  `add_subdirectory` runs the child with a copy of its parent's
  variables, as CMake does; `include()` runs in the includer's scope. So
  `set(SRCS a.c b.c)` then `add_library(x ${SRCS})` resolves, as do
  `${CMAKE_CURRENT_SOURCE_DIR}`, `${CMAKE_SOURCE_DIR}`,
  `${PROJECT_SOURCE_DIR}` and `list(APPEND CMAKE_MODULE_PATH ...)`.
  Generator expressions (`$<...>`) and values only known at configure
  time are skipped.
- **Names resolve across the corpus** after every file is read:
  `target_link_libraries` (through `ALIAS` targets such as `Shop::core`),
  calls of functions and macros, and options used in `if()`,
  `target_compile_definitions` and `target_compile_options`. One
  declaration of the name is `extracted`, two or three `ambiguous` 25.
- **Inside a function or macro** only its calls are read: its arguments
  are not known until it is called.
- **`add_custom_target(... COMMAND ...)`** references the scripts its
  commands run.
- **Limits:** targets created inside wrapper functions (googletest's
  `cxx_library()`) are not nodes, and source lists read at configure time
  (curl's `Makefile.inc`) are not followed.
- **Measured** (CMake extractor only): LevelDB, all 116 source
  references resolve to their C++ files; {fmt}, all 37; curl, 34 targets
  and 122 options in 48 files in 13 ms. All valid for ingest, no
  warnings.

The plan as accepted:

- **Scanning:** commands are `name(args)`, with quoted and bracket
  arguments, and line or bracket comments. Variable references expand
  only through `set()` with literal values in the same directory scope,
  as in Make.
- **Nodes:**
  - A `target` per `add_executable`, `add_library` and
    `add_custom_target`, keyed by file (`src/CMakeLists.txt::cart`).
    Target names are global in a CMake project, so references resolve by
    name across the corpus, `extracted` when unique.
  - A `function` per `function()` and `macro()`.
  - An `option` per `option()` or `CACHE` variable, summarised by its
    help string.
- **Edges:**
  - **`imports`:** `add_subdirectory(dir)` imports `dir/CMakeLists.txt`.
    `include(x)` imports `x.cmake` or a module under a literal
    `CMAKE_MODULE_PATH`. `target_link_libraries` imports the linked
    target, and external libraries are no edge.
  - **`references`:** from a target to its sources (`add_*` arguments and
    `target_sources`). This is the link from build to C and C++ files.
  - **`references`:** `configure_file` inputs. Options used in `if()` and
    in `target_compile_definitions`.
  - **`calls`:** invocations of corpus functions and macros.
  - **Environment:** `$ENV{NAME}` is a read and `set(ENV{NAME} ...)` is a
    `configures` edge.

### GraphQL

Implemented in `internal/extract/graphql` with `vektah/gqlparser/v2`'s
parser package (two small modules; the validator is not used), as
planned, with these details:

- **Files:** `.graphql`, `.graphqls` and `.gql` parse as a schema, else as
  operations. Parsing is bounded to 500,000 tokens.
- **Keys:** schema declarations as planned; directives are
  `file::@auth`. Operations are `file::query GetCart` and fragments
  `file::fragment ItemFields`, so an embedded operation never collides
  with a declaration of the same name in its script. Anonymous operations
  are not nodes.
- **Extensions** are nodes in their own file (`extend type Cart`) that
  `inherit` the base type; their fields count as the type's fields when
  operations are walked.
- **Resolution** is nearest first (the operation's file, its directory,
  then the nearest ancestor), so a client resolves against its own
  schema copy and a repository with several services' schemas stays
  apart; one directory's matches are `extracted`, two or three
  directories `ambiguous`. `schema { query: ... }` renames the roots.
- **Embedded operations:** `gql` and `graphql` tags, and `gql(...)` calls
  with a template, in TypeScript, JavaScript and Vue files; `${...}`
  interpolations are blanked, so spreads of the fragments they insert
  still resolve by name. The nodes merge into the script's file.
- **gqlgen:** each `gqlgen.yml`'s schema globs select the schema files it
  covers. Fields link to `<type>Resolver.<Field>` in the resolver
  directory (`resolver.dir` or `resolver.filename`), `extracted`, or,
  without a resolver section (hand-written resolvers), to a method of
  that name anywhere, `inferred`. Types link to the type of their Go name
  in the model package (`model.filename`, default beside the
  configuration) and `autobind` packages, or to the `models:` binding.
  Go names follow gqlgen's rule (words capitalised, initialisms such as
  ID and URL in capitals). Root types have no model.
- **Measured:** gqlgen's own examples (187 schema files, 72
  configurations): 1,229 fields, 757 links to Go, no warnings, in 2.2 s;
  spotify-showcase (Apollo client, 66 scripts with `gql`): 60
  operations and 50 fragments, 1,300 extracted references; EcommerceAPI
  (hand-written resolvers): 12 resolver links.

The plan as accepted:

- **Schemas** (SDL):
  - Nodes are `type`, `interface`, `input`, `enum` (members as
    `enum_member`), `union`, `scalar`, directive definitions, and fields
    as `field` with their arguments in the signature.
  - Keys are by file and name (`schema/cart.graphqls::Cart.items`), as
    for protobuf. `extend type` attaches its fields to the base type
    wherever it is declared.
  - **Summaries:** descriptions (`"""..."""`).
- **Operations and fragments:** named `query`, `mutation` and
  `subscription` operations are `operation` nodes, and fragments are
  `fragment` nodes.
- **Edges:**
  - **Schema:** a field's type, union members, argument types and
    directive uses are `references`. `implements` is `inherits`.
  - **Operations:** selection sets are walked against the schema from the
    root type, so each selected field is a `references` edge to its
    schema field, `extracted` when the schema is in the corpus. Fragment
    spreads reference the fragment, and `on Type` references the type.
- **Embedded operations:** template literals tagged `gql` or `graphql`
  in TypeScript go to this front end with their line offsets.
- **Links to resolvers:** with a `gqlgen.yml`, `Query.cart` links to the
  `queryResolver.Cart` method gqlgen generates, and model types link to
  their Go types, `extracted` by gqlgen's naming rule. This is the same
  shape as sqlc's link. Other server libraries are an open question.

### NASM

- **Detection:** `.asm` and `.nasm` files. An `.inc` file counts only
  when its directory holds them, because `.inc` is also PHP and Pascal.
- **Nodes:**
  - A `function` per non-local label that is `global` or the target of a
    `call`, and a `label` per other non-local label. Local labels
    (`.loop`) belong to the preceding label and are not nodes.
  - A `macro` per `%macro`.
  - Keys are by file (`boot/start.asm::_start`).
  - **Summaries:** the `;` comment block above a label.
- **Edges:**
  - **`calls`:** `call` to a label or `extern`, and `jmp` to a different
    non-local label (a tail call).
  - **`calls`:** macro invocations, to the macro.
  - **`references`:** operands naming data labels (`[table]`).
  - **`imports`:** `%include`.
  - **Externs:** `extern sym` resolves to a `global sym` in another
    assembly file, or, once C lands, to a C function of that name (with
    one leading underscore stripped, for platforms that add it),
    `extracted` when unique.
- GAS (`.S`, and `.s` outside Go packages) would use the same model with
  `.globl` and `.type sym,@function`. See Open questions.
- **Implemented with MASM** (`internal/extract/x86asm`), since both use
  `.asm` and the same Intel instruction syntax:
  - **Dialect** per file, from its directives: `section`, `global`,
    `%macro`, `struc` against `PROC`/`ENDP`, `.MODEL`, `PUBLIC`, `EXTRN`,
    unquoted `INCLUDE`, `IFDEF`/`ENDIF`. A file with neither (an equates
    file) takes the dialect most sources in the corpus state. The file
    language is `nasm` or `masm`.
  - **MASM:** `name PROC` … `ENDP` is a `function` whose signature is the
    PROC line (`Tick PROC C uses ebx, delta:DWORD`), with its labels local
    except `name::`. `MACRO` … `ENDM` (nested `REPT`, `IRP`, `FOR`, `WHILE`
    counted), `STRUCT`/`STRUC`/`UNION` … `ENDS` with fields, `PUBLIC`,
    `EXTRN`/`EXTERN`/`EXTERNDEF`, `PROTO`, `INCLUDE`, `INVOKE` (a call),
    `name LABEL`, data (`DB`, `DWORD`, `REAL8`, struct instances
    `pt POINT <>`), `EQU` and `=` constants, `COMMENT` blocks, and nothing
    after `END`. Names match case-insensitively when no exact match
    exists.
  - **NASM:** also the bracketed `[extern x]` and `[bits 16]` forms, data
    labels without a colon (`msg db 0`), `equ` constants, `struc` fields
    (`point.x`), and x86inc's `cglobal`/`cextern` (FFmpeg, x264, dav1d).
    Labels inside a macro body are per expansion, so not nodes; the
    body's calls are the macro's.
  - Both: `jmp` to another code label is a tail call; conditional
    branches and operands are `references`; a `call` through a data
    symbol is a reference. A code label that is neither global nor
    called stays a `label`. Data values, strings and constants' values
    are never read.
  - **Resolution:** the file, then the files it includes transitively
    (`%include`/`INCLUDE` relative to the file, then the root, then by
    unique path suffix, `inferred`), then an `extern` to another file's
    global, nearest copy first (`extracted` when one, `ambiguous` for two
    or three).
  - **C:** C and C++ prototypes now carry `attrs.declaration`. A global
    assembly function `defines` the prototype of its name and a call to
    an `extern` no assembly defines `calls` the C definition
    (`extract.Ref.CSymbol`), `inferred`, one leading underscore stripped
    for decorated names, nearest copy first.
  - **Measured:**
    - MS-DOS (Microsoft's 1.25, 2.0 and 4.0 sources, 942 files) in 4.7 s:
      4,375 functions, 971 macros, 557 structs, 6,749 extracted calls and
      8,119 macro calls (DOS 2.0's own `procedure`, `invoke` and
      `transfer` macros in `DOSMAC.ASM`). Copies across versions left 403
      `ambiguous` references, from 6,150 before nearest-copy resolution;
      the rest are names two programs in one directory both export.
      Version 1.25 is written for Seattle Computer Products' assembler
      (`FCB: EQU 5CH`), which reads as MASM.
    - cfenollosa/os-tutorial: each chapter's `kernel_entry.asm` calls its
      own `kernel.c::main`, and `interrupt.asm`'s handlers define their
      `isr.h` prototypes: 224 `defines` and 16 calls into C.
    - dav1d: 658 `cglobal` functions, 4,099 macro calls into x86inc.
  - **Declaring macros:** a macro whose body declares one of its
    parameters as a PROC (`name PROC distance`), ends one (`name ENDP`) or,
    in NASM, labels it (`%1:`), declares that procedure at each
    invocation; a `PUBLIC name` or `global %1` in the body exports it.
    DOS's `procedure Foo,NEAR` and `EndProc Foo` are then a PROC. Files
    are read a second time once such a macro is found anywhere in the
    corpus. On MS-DOS this gives 5,247 functions (4,375 before), and
    labels inside those procedures become local (7,995 labels, from
    11,454).
  - **C into assembly:** a C or C++ call to, or reference of, a prototype
    that assembly defines and no C definition does also reaches the
    assembly function, `inferred` (`ambiguous` for two or three). On
    os-tutorial, `isr_install`'s 224 references to the handlers'
    addresses reach `interrupt.asm`.

### Graphviz and Mermaid

Implemented in `internal/extract/diagram` (a DOT parser and a Mermaid
parser feeding one emitter), as planned, with these details:

- **Keys:** a file's diagrams are `file::<graph name>` (DOT) or
  `file::diagram1`, `diagram2`, ...; a Markdown fence's diagram is keyed by
  its section and position, `docs/arch.md::overview/diagram1` (sections
  are `file::slug`, so the plan's `::#overview` became `::overview`), or
  `docs/arch.md::diagram1` before the first heading. Shapes and sections
  are the diagram key plus `/<id>`. Only top-level fences are read; GitHub
  does not render `mermaid-example` fences (a VitePress convention).
- **DOT:** strings with `+` concatenation, HTML labels (tags dropped), and
  `\n`-style escapes; `strict`, ports, `graph`/`node`/`edge` attribute
  statements, `ID = ID` graph attributes; a subgraph used as an edge
  operand stands for every node it mentions. Cluster labels name their
  sections; the graph's label is the diagram's summary.
- **Mermaid:** front matter `title:` is the summary. Flowchart node
  shapes (`[...]`, `(...)`, `{...}`, `[[...]]`, `@{ label: ... }` and the
  rest), quoted labels, labelled links (`-->|x|`, `-- x -->`), `&`
  groups and chains. An arrow to a subgraph or a composite state lands
  on its section. Class members are the class's signature; ER attributes
  the entity's. Class diagram classes match corpus types
  (`class|struct|interface|record|protocol|trait|enum`) and ER entities SQL
  tables (by name and lower-cased), through `extract.Ref.Unique`: one match `inferred`, two or three
  `ambiguous`.
- **One-word labels** (`Cart`, `Invoker`, `orders`) name the single type,
  table, service, component or Cedar entity of that name in the corpus
  (`extract.LabelRefs`, through `Ref.Sole`: two or more matches are no
  edge), `inferred`; a table also matches lower-cased. Flow words (Start,
  Yes, Retry), short all-capital words (API, DB) and protobuf messages
  (which nest, under generic names) are left out. The same applies to
  draw.io. On Temporal's architecture documents, 12 links from 296
  shapes, each to the component the diagram draws.
- **Measured** on Mermaid's own documentation: 54 diagrams of 16 types in
  57 files, 237 shapes and 226 connections, in 0.24 s, no warnings.

The plan as accepted:

These are diagrams as code. They follow draw.io's model: `diagram` and
`shape` nodes, `connects` edges for arrows, and links and whole-label
matches into code.

- **In Markdown:** fenced blocks tagged `mermaid`, `dot` or `graphviz`,
  which GitHub renders, are passed from the Markdown extractor to these
  front ends with their line offsets. Each becomes a `diagram` node
  contained by its section, keyed by section and position
  (`docs/arch.md::#overview/diagram1`).
- **Graphviz** (`.dot`, `.gv`):
  - Each `graph` or `digraph` is a `diagram` node, each DOT node is a
    `shape` (named by its `label`, else its id), and clusters are
    `section`s that contain their shapes.
  - Edge chains (`a -> b -> c`) are `connects` edges.
  - `URL` and `href` attributes with relative paths are `references`.
- **Mermaid:**
  - **Flowcharts** (`graph`, `flowchart`): nodes, `subgraph`s and arrows.
    `click X href "path"` is a reference.
  - **Class diagrams:** classes as shapes, with members in the signature.
    Relations are `connects`. A class whose name matches a corpus type is
    a `references` edge to it, `inferred`.
  - **ER diagrams:** entities as shapes. An entity whose name matches an
    SQL table is a `references` edge to it, `inferred`.
  - **Sequence and state diagrams:** participants and states as shapes,
    and messages and transitions as `connects`.
  - Other diagram types (gantt, pie, journey, mindmap, timeline) give a
    `diagram` node only.

### Kubernetes, Helm and kustomize: next steps

These extend `internal/extract/yaml`. Plain manifests, kustomize
`resources` and patches, and Helm `Chart.yaml` are done (see YAML).

- **CustomResourceDefinitions:**
  - **Schemas go through the OpenAPI walker.** Each version's
    `schema.openAPIV3Schema` is an OpenAPI 3.0 Schema Object, in the
    structural subset. The API server serves it as an OpenAPI v3 document
    at `/openapi/v3/apis/<group>/<version>`. So the CRD reuses
    `openapi.go`'s schema handling rather than a model of its own:
    - The CRD keeps its `k8s_resource` node, and each version's schema is
      a `schema` node it contains.
    - Properties are `field` nodes with the same signatures as OpenAPI
      schemas (`object {spec, status}`), summarised by their
      descriptions.
    - Keys are JSON Pointers, as for OpenAPI:
      `crds/cart.yaml::/spec/versions/0/schema/openAPIV3Schema/properties/spec/properties/items`.
      A version index in the key changes if versions are reordered. That
      is the same trade-off OpenAPI arrays already accept.
  - **Differences from OpenAPI documents:**
    - Structural schemas allow no `$ref`, so there are no reference edges
      inside a CRD.
    - Schemas are fully inlined, so they nest deeper than OpenAPI
      components. The walk recurses into `properties`, `items` and
      `additionalProperties`, down to a depth cap (8 levels), and a
      warning marks a cut.
    - `x-kubernetes-int-or-string`, `x-kubernetes-preserve-unknown-fields`,
      `x-kubernetes-embedded-resource` and `x-kubernetes-list-type` /
      `list-map-keys` go in the signature.
    - CEL rules in `x-kubernetes-validations` are values and are dropped,
      except for their `message`.
  - **Operations are not synthesized.** The API server generates CRUD
    paths for each CRD (`GET /apis/shop.io/v1/namespaces/{namespace}/carts`),
    but nothing in a corpus links to them, so they are not nodes.
  - A custom resource whose `apiVersion` group and `kind` match a CRD in
    the corpus `references` that CRD, `extracted`.
  - **Go:** controller-gen and kubebuilder generate CRDs from Go types. A
    CRD links to the Go type with its `kind` name in the package whose
    `+groupName` marker (or `GroupVersion` variable) names its group,
    `extracted`. The CRD's field descriptions come from those types' doc
    comments.
  - **Implemented** (`internal/extract/yaml/crd.go`,
    `internal/extract/golang/kube.go`, `extract.Ref.APIType`):
    - Each version's schema is a `schema` node of the CRD named by its
      kind, with the qualified name `group/version/Kind`; properties are
      `field` nodes (`group/version/Kind.spec.items`). A v1beta1 CRD's
      shared `spec.validation` schema is one node for every version.
      Properties of `items` and `additionalProperties` schemas belong to
      the field that holds them. The OpenAPI walker's `schemaSig` gives
      the signatures; the four extensions above are appended in brackets.
    - **Go:** a package's `+groupName=` marker (with `+versionName=`, else
      the package name, as the version) makes each exported struct
      declare `group/version/Kind`. A version schema `references` the
      declaring types nearest it, `extracted` when they are in one
      directory, two or three in different directories `ambiguous`. The
      `GroupVersion` variable is not read: kubebuilder writes the marker
      too.
    - Custom resources reference the CRD of their group and kind:
      `extracted` for one, nearest first and `ambiguous` for copies.
    - **Measured** on prometheus-operator: all 21 version schemas link to
      the right type in `pkg/apis/monitoring/{v1,v1alpha1,v1beta1}`;
      26,555 field nodes (the inlined pod templates are most of them),
      and four CRD files cut at the depth cap. Custom resources in
      `example/` link to the CRD, `ambiguous` between the two copies in
      `example/prometheus-operator-crd` and `-crd-full`.
- **Helm templates:**
  - Template files are parsed with `text/template/parse` in
    `SkipFuncCheck` mode, so the Sprig and Helm functions need no stubs.
  - **Nodes:** `{{define "name"}}` blocks (mostly in `_helpers.tpl`) are
    `template` nodes keyed by name within the chart
    (`chart/templates/_helpers.tpl::app.fullname`). A template file whose
    literal text has a top-level `kind:` gets that kind in `attrs.kind`.
  - **Edges:** `include` and `template` are `calls`, resolved within the
    chart, then its subcharts and library charts (from `Chart.yaml`
    dependencies). `.Values.a.b` is a `references` edge to the values
    key. `.Files.Get` and `.Files.Glob` with literal paths reference
    chart files. Literal `name:` entries under a container's `env:` are
    `configures` edges, `inferred`.
- **Helm values:**
  - `values.yaml` keys are `value` nodes keyed by path
    (`chart/values.yaml::image.repository`), never with their values.
  - **Summaries:** the comment above a key, including helm-docs'
    `# --` form.
  - Keys link to `values.schema.json` properties.
  - Keys that no template references and references to missing keys
    become visible through `graph_find`.
- **Helm: implemented** (`internal/extract/yaml/helm.go`). Template files
  (`.yaml`, `.tpl` and `NOTES.txt` under a chart's `templates/`) have the
  file language `helm`:
  - `define` blocks are `template` nodes, summarised by a `{{/* */}}`
    comment just above them; a file's literal `kind:` lines give
    `attrs.kind`.
  - `include` and `template` are `calls`: within the chart, then its
    `charts/` subcharts and `file://` dependencies, `extracted`; failing
    those, a dependency from a repository by chart name (bitnami's
    `common`, in a chart monorepo), `inferred`.
  - `.Values.a.b`, `$.Values.a.b`, `index .Values "a" "b"` and fields of
    `.` inside `with .Values.a` reference the longest key path that
    exists in the chart's `values.yaml` (`podAnnotations` for
    `.Values.podAnnotations.foo` when it is an empty map). Inside `range`,
    `.` is unknown, so only `$.Values` resolves.
  - `.Files.Get` with a literal path references the chart file.
  - Values keys are `value` nodes in every values file, with the YAML type
    (`map`, `list`, `string`) as signature. Summaries are helm-docs'
    `# --` comment, bitnami's `@param key description` lines (wherever
    they are in the file), else the last paragraph of the comment above.
    Keys that cannot be a template field (`example.com/a`) are not nodes.
  - Code spans naming a values key or template (a README's parameter
    table) prefer exact key matches, then the nearest chart, so charts of
    a monorepo that share key names do not make them ambiguous.
  - **Not yet:** `values.schema.json` properties, `.Files.Glob`, `env:`
    names in templates, and parent charts' values for a subchart
    (`subchart.key`).
  - **Measured** on bitnami's nginx, redis and common charts: 975 value
    and 133 template nodes; 1,203 template-to-value references, 147
    extracted calls and 317 inferred ones into `common`; README and
    CHANGELOG code spans give 811 inferred links to values keys (2
    ambiguous, from `common`'s README, which names keys of both charts).
    This repository's `deploy/`: 198 values keys, 12 templates, 73 calls
    and 182 value references.
- **kustomize:**
  - `configMapGenerator` and `secretGenerator` `files` and `envs` are
    path `references`, never contents.
  - A generator also emits the `k8s_resource` it generates
    (`ConfigMap/<name>`), so workloads' references to it resolve,
    `inferred` (kustomize adds a hash suffix).
  - `patches[].target` and a patch file's objects reference the targeted
    base objects by kind and name, `extracted` through the imported base.
    `replacements` sources and targets are references too.
  - `helmCharts` with a local chart imports the chart. `namePrefix` and
    `nameSuffix` are ignored, so references resolve on base names.
  - **Implemented** (`internal/extract/yaml/kustomize.go`):
    - Generators reference their `files` (`key=path` too), `envs` and
      `env` files, and add a `k8s_resource` node (`ConfigMap/<name>`,
      signature `generated ConfigMap`). References to it are `inferred`.
    - A kustomization's base is the files its `resources`, `bases` and
      `components` include, transitively (a directory without a
      kustomization contributes its YAML files). A `kind: Component`'s
      base is that of the kustomizations including it. When nothing
      includes it (microservices-demo's components are commented out of
      the root kustomization), targets resolve to the nearest copy,
      `inferred`.
    - Patch files' objects reference the base object of their kind and
      name, `extracted`, and are then left out of selectors and by-name
      references, so a patch is not a second Deployment. A patch-file
      object with no base object stays an object of its own.
    - `patches[].target`, `patchesJson6902[].target`, inline strategic
      merge patches (`patch:` strings, parsed for their `kind` and
      `metadata.name`) and `replacements` sources and `select` targets are
      references from the kustomization file. Targets with wildcards or
      only label selectors are skipped.
    - `helmCharts` imports `<helmGlobals.chartHome or charts>/<name>/Chart.yaml`
      when it exists and the entry has no remote `repo`.
- **More manifest links:**
  - **Gateway API:** `parentRefs` and `backendRefs` on `HTTPRoute`,
    `GRPCRoute` and `TCPRoute`.
  - **Selectors:** NetworkPolicy `podSelector` and PodDisruptionBudget
    selectors link to workloads, `inferred`, as Service selectors do.
  - **Services named by other objects:** admission webhook configurations
    and `APIService`.
  - **Images:** a container `image:` whose repository part (registry and
    tag stripped) matches an image built in the corpus references its
    Dockerfile, `inferred`. Built images are found from Compose
    `image:` with `build:`, `docker build -t` in Make or Just recipes, and
    `docker/build-push-action` tags. **Implemented** through
    `extract.Ref.Image` (declarations with a Dockerfile `Path`, uses with a
    `Kind`) and `extract.ImageRepo`:
    - **Builders:** `docker build -t`/`--tag` in Make, Just, Bash and
      Actions `run:` blocks (literal tags only); Compose services with
      `build:` and `image:`; `docker/build-push-action` with literal tags
      or `docker/metadata-action`'s `images` through
      `steps.<id>.outputs.tags`; Skaffold `build.artifacts` (and
      profiles').
    - **Uses:** every scalar `image:` in a Kubernetes object, Compose
      `image:` without `build:`, Helm values (`image:` as a string, or
      `registry` and `repository`), and kustomize `images[].newName`.
    - **Matching:** the repository without registry (a first segment with
      a dot, a port or `localhost`), tag, digest or `library/`; failing an
      exact match, a single-segment name matches by last segment
      (`worker:dev` and `registry.local:5000/worker`). One Dockerfile is
      `inferred`, two or three `ambiguous`. Templated values are skipped.
    - **Measured** on microservices-demo: 67 links from 27 manifest files
      (plain, kustomize bases and the registry component), each to its
      service's Dockerfile; on this repository, the Helm values and
      rendered manifests to the root Dockerfile.
  - **GitOps:** Argo CD `Application` and Flux `Kustomization` and
    `HelmRelease` objects with a `path` that exists in the corpus import
    that directory's kustomization or chart, `inferred`, because the
    repository URL cannot be checked against this repository.
  - **Implemented** (`internal/extract/yaml/k8s.go`, `kustomize.go`):
    - `parentRefs` (default kind Gateway) and `backendRefs` (default
      Service) anywhere in an object, with their `namespace`, so
      cert-manager's `gatewayHTTPRoute` solvers and chart values link too.
    - NetworkPolicy `podSelector.matchLabels` and PodDisruptionBudget
      `selector.matchLabels` select workloads as Service selectors do; an
      empty selector selects nothing.
    - `clientConfig.service` (admission webhooks, CRD conversion) and
      `APIService` `spec.service` reference the Service.
    - GitOps: Argo CD `Application` (`source.path`, `sources[].path`) and
      `ApplicationSet` template paths, Flux `Kustomization` `spec.path` and
      `HelmRelease` charts from a `GitRepository` or `Bucket`, relative to
      the repository root. Templated paths are skipped.
    - By-name candidates now resolve nearest up the tree: the referrer's
      file, else the nearest ancestor directory holding any, instead of
      the file, its directory or every copy.
    - **Measured** on microservices-demo: NetworkPolicies 12 `inferred`
      links to `kustomize/base` (36 `ambiguous` across three copies
      before); components' inline patches give 19 Deployment, 5 Service
      and 3 ServiceAccount targets. On envoyproxy/gateway: 31 route to
      Gateway and 20 route to Service links, 36 webhook to Service.
      kustomize's own examples: 6 references to generated ConfigMaps and
      Secrets. The Argo CD and Flux example repositories give no GitOps
      links: their paths are templated or relative to an
      `ExternalArtifact`, so are rightly skipped.

### OpenAPI to code

For a front end, an OpenAPI document and a Go server, the operation and
its schemas are linked to the code on both sides. Implemented in
`internal/extract/golang/openapi.go`, `internal/extract/golang/routes.go`,
`internal/extract/typescript/schemas.go` and `extract.Link`.

- **Generated Go servers.**
  - oapi-codegen documents each method of `ServerInterface` and
    `StrictServerInterface` with its operation: `// (GET /pets/{petId})`.
  - The method `implements` that operation, and so does the method of
    every corpus type that satisfies the interface, by method set. The
    link is `extracted`, resolved by the operation's qualified name (the
    method and path as written in the document).
  - The generated wrapper's methods take different parameters, so they do
    not count.
- **Go routes ↔ operations.** `extract.Link` matches each Go route with a
  method to the operation with the same method and path pattern.
  - Parameters match parameters whatever their names.
  - A route may carry a base path the document leaves to its `servers`
    (`/api/v1/pets` for `/pets`); exact matches win.
  - One best match is `inferred`, two or three `ambiguous`.
  - Generated registrations are read too:
    - `r.Get(options.BaseURL+"/pets", …)`;
    - stdhttp's `http.MethodGet+" "+options.BaseURL+"/pets"`;
    - gorilla's `HandleFunc(…).Methods(http.MethodGet)`.
- **Generated models.** A Go type whose doc names its schema references
  that schema node, `extracted`:
  - `Pet defines model for Pet.` (oapi-codegen);
  - `Ref: #/components/schemas/Pet` (ogen);
  - `swagger:model Pet` (go-swagger).
- **TypeScript.**
  - **openapi-fetch:** `client.GET('/pets/{petId}', …)` is a request.
    Verbs in upper case are recognised, and `{param}` segments are
    wildcards.
  - **openapi-typescript:** `components['schemas']['Pet']` references the
    schema, `extracted`.
  - **Generated model files:** files whose header names orval,
    openapi-generator, swagger-typescript-api, openapi-typescript-codegen
    or @hey-api give each exported interface, type alias, class or enum a
    reference to the schema of its name, `inferred`.
  - orval's request functions (`axios.get('/pets')`) are requests
    already.
- **Requests reach both layers.** A request links to its best Go route
  and its best operation separately, since they are one endpoint at two
  layers, not alternatives.
  - Client-side routes (vue-router, kind `route` without a method) are no
    longer request targets; only Go routes (`::route:` keys) and
    operations are.
- **The chain is in the graph:** Vue component → request → OpenAPI
  operation → Go route → handler, and the operation → the method that
  implements it.
- **Measured:** oapi-codegen's `examples/petstore-expanded`, one document
  served by ten router variants (chi, echo, echo-v5, fiber, fiberv3, gin,
  gorilla, iris, stdhttp, strict):
  - all four operations are implemented in all ten, and their generated
    routes link to them in all ten;
  - all three schemas link from the generated models;
  - the whole `examples` tree takes 1.1 s, with no warnings.
- **Not linked:**
  - openapi-generator's class-based TypeScript clients, which would need
    an operationId rule;
  - schema fields to struct fields.

  Schemas resolve by name across the corpus, so a repository with several
  documents that each define `Pet` links a model to every one.

### HTTP routes and OpenAPI in Python, Java, C# and Rust

Planned 2026-11-27. The linking is already language-neutral, and each
language plugs into three hooks:

- a server route is any node keyed `<scope>::route:METHOD /path`, with
  that qualified name;
- a client request is an `extract.Ref` with `Route`;
- `extract.Link` matches requests to routes and to OpenAPI operations,
  and routes to operations.

So each language needs three recognizers, plus the generator anchors for
the operations and schemas it links:

| | Server routes | Client requests | OpenAPI anchors (exact) | Schemas ↔ types |
| --- | --- | --- | --- | --- |
| Python | FastAPI `@app.get("/x/{id}")`, `APIRouter(prefix=)` and `include_router(prefix=)`; Flask `@app.route("/x/<int:id>", methods=)`, blueprints and `register_blueprint(url_prefix=)`; Django `path()` and `include()` | `requests`, `httpx`, sessions and clients (`TestClient` too) | connexion's dotted `operationId` (`app.api.pets.get_pet`) | pydantic models by name; datamodel-codegen output |
| Java | Spring `@GetMapping`, `@RequestMapping` with a class prefix; JAX-RS `@Path` and `@GET`; Micronaut `@Get` | RestTemplate, WebClient `.uri()`, Feign `@FeignClient` mappings, Retrofit `@GET("x")` | openapi-generator Spring interfaces: `@Operation(operationId =)` with `@RequestMapping(value =)` | `@Schema(name =)`, generated models |
| C# | ASP.NET Core `[Route("api/[controller]")]` and `[HttpGet("{id}")]`, with the `[controller]` and `[action]` tokens; minimal APIs `MapGet`, `MapGroup` | `HttpClient` `GetAsync`, `GetFromJsonAsync`, `PostAsJsonAsync`; Refit `[Get("/x")]` | NSwag and openapi-generator controllers | NSwag and NJsonSchema DTOs |
| Rust | axum `.route("/x", get(h).post(h2))` and `.nest`; actix-web `#[get("/x")]`, `web::scope` and `web::resource`; Rocket `#[get("/x/<id>")]` | `reqwest` (`client.get(url)`, `reqwest::get`) | utoipa `#[utoipa::path(get, path = "/x")]`, poem-openapi `#[oai(path, method)]` | utoipa `#[derive(ToSchema)]`, progenitor output |

- **Shared pieces:**
  - Request URLs normalise in one place (`extract.RequestPath`):
    computed parts become `*`, a leading base URL is dropped, and any
    other computed start becomes `**`.
  - Each extractor converts its framework's parameter syntax to `{name}`:
    `<int:id>` (Flask, Django), `<id>` (Rocket), `{id:int}` (ASP.NET),
    `:id`.
- **Order:** Python, Java, C#, then Rust. All four are done (below).
  - FastAPI is OpenAPI-native and commonly paired with TypeScript front
    ends.
  - Spring's annotations are explicit, and openapi-generator's Spring
    output is the most used generator target.
  - ASP.NET Core needs only token substitution.
  - axum's builder chains need a little data flow, but utoipa gives
    exact anchors.
- **Measure each** on a real project: a FastAPI full-stack template, a
  Spring petstore, an ASP.NET Core sample, and an axum or utoipa example.

#### Python (done)

Implemented in `internal/extract/python/http.go`, with connexion in
`internal/extract/yaml/openapi.go`.

- **FastAPI:** `@app.get` and the other verbs, and `@app.api_route(path,
  methods=)`, on a `FastAPI()` app or an `APIRouter(prefix=)`.
  `include_router(router, prefix=)` and `app.mount` nest routers across
  modules. Routers are found through imports (`from app.routers import
  pets`, then `pets.router`).
- **Flask:** `@app.route(path, methods=)` (GET by default) and Flask 2's
  verbs, on a `Flask()` app or a `Blueprint(url_prefix=)`.
  `register_blueprint(url_prefix=)` replaces the blueprint's own prefix,
  as Flask does.
- **Django:** `path()`, simple `re_path()` (anchors, literals and named
  groups) and `url()` entries of `urlpatterns`, nested across modules by
  `include("blog.urls")`. Django routes take any method. A view is a
  function or `View.as_view()`.
- **Computed prefixes:** a prefix that is a name rather than a string
  (`prefix=settings.API_V1_STR`) reads the string constant of that name,
  module-level or a class attribute (`API_V1_STR: str = "/api/v1"` on a
  pydantic `Settings`), when the corpus defines one value.
- **Path syntax:** paths are written with `{name}` parameters, a leading
  slash and no trailing one. `<int:id>` becomes `{id}`, and FastAPI's
  `{p:path}` becomes `{p...}`, which matches a subtree.
- **Handlers:** a route references its handler.
- **Requests:** HTTP verb calls (`requests`, `httpx`, sessions, clients,
  `TestClient`) and `.request(method, url)` are requests.
  - The URL may be a string, an f-string or a `+` concatenation.
  - A leading base URL (`{BASE_URL}`, `settings.API_URL`) is dropped,
    through `extract.IsBaseURL` and `extract.RequestPath`, which the
    TypeScript extractor now shares.
  - Decorators are not requests.
- **connexion:** an operation whose `operationId` is a dotted path
  (`app.handlers.list_pets`), or a function of the module
  `x-openapi-router-controller` names, is implemented by that function,
  `extracted`. The module is tried from the repository root, the
  document's directory and `src/`.
- **Models:** pydantic models (`BaseModel`, `RootModel`, `SQLModel`), and
  every class of a datamodel-codegen file, reference the schema of their
  name, `inferred`.
- **TypeScript, found on the way:** a call whose object argument carries
  a literal `url` is a request.
  - `client.post({ url })`, as @hey-api/openapi-ts generates, takes its
    method from the verb.
  - `__request(OpenAPI, { method, url })`, as openapi-typescript-codegen
    generates, takes it from `method`.
- **Scoring, found on the way:** a request segment computed at run time
  (`*`) now fits a parameter better than a fixed segment. `/pets/*` is
  `/pets/{id}`, not `/pets/files`. At least one literal segment must still
  agree.
- **Measured:** the FastAPI full-stack template (FastAPI back end, React
  front end with a hey-api client) in 0.34 s, with no warnings.
  - All 23 routes have their `/api/v1` prefix, read from `Settings`, and
    each references its handler.
  - All 23 requests of the generated front-end client link, each to
    exactly one route.
  - 52 requests in the back end's tests link: 49 `inferred`, 3
    `ambiguous`.
- **Not handled:**
  - DRF routers (`router.register`) and class-based method dispatch;
  - prefixes computed other than from a single constant.


#### Java (done)

Implemented in `internal/extract/java/http.go`.

- **Spring:**
  - `@GetMapping`, `@PostMapping`, `@PutMapping`, `@DeleteMapping`,
    `@PatchMapping` and `@RequestMapping(value or path, method)` on
    methods, under the class's `@RequestMapping` prefixes.
  - Controllers and openapi-generator's `*Api` interfaces both count.
  - A `${property:default}` placeholder is its default, `/**` is a
    subtree, and regex parameters (`{id:\d+}`) are `{id}`.
- **JAX-RS** (Jakarta EE, Quarkus): `@GET`, `@POST`, … with `@Path` on the
  method and the class, `{id: [0-9]+}` included.
- **Micronaut:** `@Get` and the other verbs under `@Controller("/x")`.
- **Handlers:** a route is a member of its class and references its
  handler method.
- **Client interfaces declare requests, not routes:** Spring Cloud
  OpenFeign's `@FeignClient` (with `path`), Spring's HTTP interfaces
  (`@GetExchange` under `@HttpExchange`) and Micronaut's `@Client`.
- **Requests:**
  - RestTemplate's `getForObject`, `postForEntity`, `put`, `delete`,
    `exchange(url, HttpMethod.X, …)` and the rest;
  - WebClient, RestClient and WebTestClient's `get().uri(url)` and
    `method(HttpMethod.X).uri(url)`;
  - `get(url)`, `post(url)` and the other verbs, as MockMvc's request
    builders and RestAssured take them.

  URLs may be concatenations (`baseUrl + "/pets/" + id`) and Spring URI
  templates.
- **OpenAPI:**
  - **Operations:** `@Operation(operationId = …)` (springdoc, swagger) and
    `@ApiOperation(nickname = …)` implement that operation, `extracted`.
  - **Generated interfaces outside the repository:** openapi-generator
    writes its `*Api` interfaces at build time, so they are often absent.
    An `@Override` method of a class implementing an `*Api` interface
    implements the operation it is named after, `inferred`, since the
    generator names methods by `operationId`.
  - **Schemas:** `@Schema(name = …)` and `@ApiModel` reference the schema,
    `extracted`, and an openapi-generator `@Generated` class the schema of
    its name, `inferred`.
- **Requests to operations under a base path:** a request may now match
  an operation with extra leading segments, because operation paths are
  relative to the document's `servers` (`/api/owners/1` is
  `/owners/{ownerId}` under `/api`). Each skipped segment costs a little,
  so a full match wins.
- **Measured:** spring-petclinic-rest, whose controllers implement
  build-time generated interfaces, in 0.12 s with no warnings.
  - 36 of its 37 operations link to the controller methods that implement
    them. The other, `failingRequest`, has none.
  - 106 MockMvc requests in its tests link to their operations under
    `/api` and `/api/v2`.
- **Not handled:**
  - routes registered programmatically (`RouterFunction`, `route()`
    builders);
  - prefixes from an implementing class, applied to an interface's
    mappings.

#### C# (done)

Implemented in `internal/extract/csharp/http.go`.

- **ASP.NET Core attribute routing:**
  - Actions with `[HttpGet("…")]` and the other verbs, `[Route]` and
    `[AcceptVerbs]`, under the controller's `[Route]` templates.
  - `[controller]` is the class name without `Controller`, and `[action]`
    the method name without `Async`, as ASP.NET Core trims it.
  - A template starting with `/` or `~/` ignores the controller's.
  - Constraints are dropped (`{id:int}` and `{id?}` are `{id}`), and a
    catch-all (`{**slug}`) is a subtree.
  - A route is a member of its controller and references its action.
- **Minimal APIs:** `MapGet`, `MapPost`, `MapPut`, `MapDelete`,
  `MapPatch` and `MapMethods`, on the app or on `MapGroup` variables and
  chains, nested.
  - The route references what its lambda or method-group handler uses.
  - `.WithName("x")`, which .NET's OpenAPI generators take as the
    operationId, implements that operation, `extracted`.
- **Requests:**
  - Refit interfaces (`[Get("/x")]` and the other verbs);
  - `HttpClient`'s `GetAsync`, `GetFromJsonAsync`, `PostAsJsonAsync` and
    the rest;
  - `new HttpRequestMessage(HttpMethod.X, url)`.

  URLs may be literal, interpolated or concatenated, and are followed:
  - through a variable they were built into (`var uri = $"…"`, then
    `GetFromJsonAsync(uri)`);
  - through names the file binds to a string literal (a
    `remoteServiceBaseUrl = "api/catalog/"` field contributes
    `api/catalog/`).

  A relative URI is relative to the client's `BaseAddress`, so it is
  taken from the root.
- **OpenAPI:**
  - **Operations:** `[SwaggerOperation(OperationId = …)]` implements its
    operation, `extracted`. A route `Name` on an action does too,
    `inferred`, since NSwag writes operationIds there.
  - **Schemas:** classes NSwag or NJsonSchema generated (`[GeneratedCode]`)
    reference the schema of their name, and `[DataContract(Name = …)]` that
    schema, `inferred`.
- **Matching, found on the way:**
  - Route segments now match case-insensitively, as ASP.NET Core routes
    (`/api/Pets` for `/api/pets`).
  - `extract.IsBaseURL` recognises camelCase names by suffix
    (`remoteServiceBaseUrl`, `apiBaseAddress`).
  - In C#, a base URL followed by a path without a slash
    (`{baseUrl}items`) holds path segments itself, so it becomes `**`.
- **Measured:** dotnet/eShop in 0.44 s, with no warnings.
  - 38 routes from its minimal APIs, under versioned `MapGroup`s.
  - 61 requests link: its functional tests' `HttpClient` calls, and 7
    from the web front end's catalog and ordering services.
- **Not handled:**
  - conventional routing (`{controller}/{action}/{id?}` in `MapControllerRoute`);
  - URLs built by helper methods;
  - NSwag- and Kiota-generated client classes.

#### Rust (done)

Implemented in `internal/extract/rust/http.go`.

- **axum:** `.route("/x", get(h).post(h2))` (also `routing::get`, and
  `any`). Prefixes come from the `.nest("/p", …)` calls around a route:
  - nesting a router expression;
  - nesting a variable that holds one (`let v1 = Router::new()…;` then
    `.nest("/v1", v1)`);
  - nesting a function that returns one (`.nest("/api", api::routes())`,
    in any file and to any depth, with functions matched by name).

  axum 0.7's `:id` and `*rest` become `{id}` and a subtree.
- **actix-web:**
  - `#[get("/x")]` and the other verb macros, and `#[route("/x", method =
    "GET", …)]`, mounted by `.service(handler)` under `web::scope("/p")`,
    nested;
  - `web::resource("/x").route(web::get().to(h))` and `.route("/x",
    web::get().to(h))`.
- **Rocket:** `#[get("/pets/<id>")]` and the other verbs; `<id>` is `{id}`
  and `<path..>` a subtree.
- **poem-openapi:** `#[oai(path = "/x", method = "get", operation_id = …)]`.
- **Handlers:** a route references its handler.
- **Rust extractor fix:** route nodes keep their `METHOD /path` qualified
  name when the extractor prefixes declarations with their crate path.
- **Requests:**
  - reqwest's `client.get(url)` and the other verbs, `reqwest::get`, and
    `client.request(Method::X, url)`;
  - test requests built with `.uri("/x")`: http's `Request::builder()`
    with `.method(…)`, and actix's `TestRequest::post()`.

  URLs may be literals or `format!` strings, positional or named, whose
  leading base URL is dropped.
- **OpenAPI:**
  - **Operations:** utoipa's `#[utoipa::path(…, operation_id = "x")]`
    implements operation `x`, `extracted`. utoipa's default operationId is
    the function's name, linked `inferred`. poem-openapi's `operation_id`
    links the same way.
  - **Schemas:** structs and enums deriving utoipa's `ToSchema` or
    poem-openapi's `Object`, and those of files progenitor or
    openapi-generator wrote, reference the schema of their name,
    `inferred`.
- **Measured:**
  - realworld-axum-sqlx: all 19 RealWorld routes, with their `/api`
    prefixes composed across its router modules, each referencing its
    handler, in 0.12 s.
  - utoipa's examples (axum, actix-web, Rocket and others): 29 routes in
    0.16 s, with no warnings.
- **Not handled:**
  - utoipa-axum's `routes!(…)` macro, which `OpenApiRouter` takes;
  - actix's `.configure(f)`, whose `ServiceConfig` scope is the caller's;
  - routers passed into functions as parameters.
### gRPC and protobuf across languages

Planned 2026-11-27. Go (connect-go, grpc-go) and TypeScript (Connect-ES,
protobuf-es) already link rpcs to their implementations and clients (Vite
front ends and the Go server). The other languages follow the same
pattern: generated code leaves either an exact anchor (a full procedure
name) or a naming convention (a base class or trait named after the
service, methods named after the rpc).

| | Server side | Client side | Anchor |
| --- | --- | --- | --- |
| Python (grpcio-tools) | classes subclassing `PetServiceServicer` | `PetServiceStub(channel).GetPet(req)` | exact: `*_pb2_grpc.py` registers `'/shop.v1.PetService/GetPet'` |
| TypeScript/JavaScript | ts-proto and nice-grpc `PetServiceServer` implementations; @grpc/grpc-js `server.addService(PetServiceService, { getPet })` | ts-proto, nice-grpc and grpc-web `PetServiceClient` calls (`getPet`) | naming |
| Java (grpc-java) | `extends PetServiceGrpc.PetServiceImplBase`, `@Override` lowerCamel methods | `PetServiceGrpc.newBlockingStub(ch).getPet(req)` | naming; generated at build time |
| C# (Grpc.Tools) | `: PetService.PetServiceBase`, `override` methods | `PetService.PetServiceClient` `GetPet` / `GetPetAsync` | naming; generated at build time |
| C++ (gRPC C++) | `: public PetService::Service` (also `AsyncService`, `CallbackService`), `override` methods | `PetService::NewStub(ch)` then `stub->GetPet(...)` | naming; generated at build time |
| Rust (tonic) | `impl pet_service_server::PetService for X`, snake_case methods | `PetServiceClient::connect(...)` then `.get_pet(req)` | naming; generated into `OUT_DIR` |
| Swift (grpc-swift, Connect-Swift) | types conforming to `Shop_V1_PetServiceAsyncProvider` | `Shop_V1_PetServiceAsyncClient` calls | naming, with the package in the type name |
| Go (Twirp) | the generated `PetService` interface | `NewPetServiceProtobufClient` | exact: `PetServicePathPrefix`, also an HTTP route |

- **Naming links** resolve the service and rpc (`PetService` and
  `GetPet`, from `getPet` or `get_pet`) against rpc qualified names by
  suffix, `inferred`.
- **REST mappings:** `google.api.http` annotations make an rpc reachable
  over HTTP, which grpc-gateway, Envoy and Connect serve. They become
  route nodes that implement the rpc, so HTTP requests reach gRPC
  implementations.
- **Order:** `google.api.http`, Python, TypeScript/JavaScript, Java and
  C#, C++, Rust, then Swift and Twirp.
- **Kotlin:** grpc-kotlin, grpc-java and Connect-Kotlin (see Kotlin).
- **Blocked:** Dart, Ruby and PHP have no Codeboard extractor.

#### google.api.http (done)

Implemented in `internal/extract/protobuf/http.go`.

- **Bindings:** each binding of `option (google.api.http)` is a route node
  keyed `<file>::route:<METHOD> <path>` that implements its rpc,
  `extracted`. Bindings are `get`, `post`, `put`, `delete`, `patch`,
  `custom { kind, path }` and every `additional_bindings` entry.
- **Path templates** are written as other routes are: `{id}` stays,
  `{name=shelves/*}` is `shelves/{name}`, `{path=**}` is a subtree, and a
  custom verb (`/v1/{name}:cancel`) stays on its segment.
- **The result:** a `fetch('/v1/pets/42')` links to the route and through
  it to the rpc, and from there to every language's implementation.


#### Python, TypeScript/JavaScript, Java, C#, C++ and Rust (done)

- **Python:** grpcio-tools stubs and servicers link exactly through their
  procedure strings. Servicer subclasses and stub calls link by name.
- **TypeScript/JavaScript:** ts-proto descriptors link exactly, through
  `path: "/pkg.Svc/Rpc"`. Also covered:
  - @grpc/grpc-js `addService` objects;
  - classes implementing `PetServiceServer` or `IPetServiceServer`;
  - grpc-js, grpc-web and nice-grpc clients.
- **Java:** `PetServiceImplBase` subclasses, `AsyncService`
  implementations and `PetServiceGrpc.new*Stub` stubs. Committed
  descriptors link exactly through `generateFullMethodName`.
- **C#:** `PetService.PetServiceBase` subclasses, and `PetServiceClient`
  variables, fields, properties and parameters (`GetPetAsync` calls
  `GetPet`).
- **C++:** subclasses of `PetService::Service`, `AsyncService` and
  `CallbackService`, with in-class or out-of-line methods. Stubs from
  `NewStub` or declared `unique_ptr<…::Stub>`, including `async()`,
  `AsyncX` and `PrepareAsyncX`.
- **Rust (tonic):** impls of `…_server` traits, and `…Client` lets and
  fields (`get_pet` calls `GetPet`).
- **D-Bus (Rust zbus):** not protobuf, but the same shape. An
  `#[interface(name = "com.vouchersecurity.Voucher1")]` impl declares an
  `rpc` node per member, qualified by interface and member
  (`com.vouchersecurity.Voucher1.StartLogin`): the method's name in
  PascalCase, a property's without `set_`, or its `#[zbus(name)]`. Each
  method implements its member. The methods of an `#[proxy(interface =
  ...)]` trait call theirs; the generated `VoucherProxy` and
  `VoucherProxyBlocking` are struct nodes implementing the trait, so
  `proxy.start_login()` resolves to the trait method and on to the server
  (remote calls). Signals are left out, and so are proxies of interfaces
  no corpus code serves (NetworkManager). zbus 3's `dbus_interface` and
  `dbus_proxy` are read too. Measured on voucher: 17 members, each proxy
  method linked to `voucherd`'s `Service`, so the GTK client reaches the
  daemon.
- **How naming links resolve:** by the rpc's qualified-name suffix,
  limited to rpc nodes (`extract.Ref` `Span` with `NodeKind`), `inferred`.
- **Swift:** types conforming to grpc-swift 1 providers
  (`Shop_V1_PetServiceAsyncProvider`) or grpc-swift 2 service protocols
  (`Shop_V1_PetService.SimpleServiceProtocol`), directly or in extensions.
  grpc-swift and Connect-Swift clients (`…AsyncClient`, `…ClientInterface`,
  `Shop_V1_PetService.Client`).
- **Twirp (Go):** the `PetServicePathPrefix` constant names the service.
  The service interface's methods reference the rpcs; corpus types
  satisfying it implement them, and the generated protobuf and JSON
  clients reference them. Each rpc is also a route,
  `POST /twirp/shop.v1.PetService/GetPet`, in the generated package,
  implementing the rpc; front-end requests to it link through it.
  Extracted, apart from the request match, which is `inferred`.
- **proto-loader clients** link when the package object comes from
  `grpc.loadPackageDefinition` in the same file, or when the constructor
  is given channel credentials (`new pets.PetService(addr,
  grpc.credentials.createInsecure())`), wherever the package was loaded.
- **Copies of one proto.** Example and monorepo trees copy a proto into
  many directories. A naming link goes to the nearest copy when that is
  unique, and otherwise to every candidate as `ambiguous`: the nearest
  subtree can miss the copy a build compiles. Up to three candidates are
  linked, or up to eight when all are copies of one rpc (the same
  qualified name). tonic links are
  qualified by the file's single `include_proto!` package when it has one.
  Exact links from generated code reach every identical copy.
- **Measurement** (rpc edges from code, by provenance, on each project's
  examples):

  | Corpus | Linked rpcs | Inferred | Ambiguous | Extracted |
  | --- | --- | --- | --- | --- |
  | grpc/grpc (Python, C++) | 19 of 21 | 56 | 312 | 80 |
  | grpc-node | 8 of 13 | 32 | 0 | 5 |
  | grpc-java | 27 of 33 | 93 | 0 | 0 |
  | grpc-dotnet | 49 of 49 | 89 | 0 | 0 |
  | tonic | 12 of 42 | 68 | 21 | 0 |
  | grpc-swift 2 | 9 of 10 | 26 | 0 | 0 |
  | twirp | 1 of 1 | 0 | 0 | 6 |

  tonic's 30 unlinked rpcs are vendored googleapis Pub/Sub protos its
  examples do not use. Before the nearest-copy rule, Java had 24 and C# 34
  ambiguous edges, and both now have none. grpc/grpc copies
  `helloworld.Greeter` into four protos, none nearer to most examples than
  the others, so its Python and C++ greeters link to all four, ambiguous;
  before the eight-copy limit they had no edge.
- **Possible next step:** pick the copy a Python servicer's generated
  module (`helloworld_pb2_grpc`) was compiled from, by the proto path in
  its serialized descriptor, to turn those ambiguous edges into one.
### Test frameworks

A test is recognised by more than its file's path: each test case carries
what it is, which framework runs it and how to select it, and `tests`
edges lead from tests to what they test.

- **Attributes on test declarations:**
  - `test_kind`: `test`, `benchmark`, `fuzz`, `example`, `suite`, `setup`
    or `fixture`;
  - `test_framework`: `go`, `testify`, `pytest`, `unittest`, `vitest`,
    `jest`, `playwright`, `node`, `mocha`;
  - `test_id`: what the framework's runner selects it by.

  The file-level `test: true` is unchanged.

#### Go, Python and TypeScript (done)

- **Go:** `go test`'s rules, by syntax.
  - `TestXxx(*testing.T)`, `BenchmarkXxx(*testing.B)`,
    `FuzzXxx(*testing.F)`, `ExampleXxx()` with no parameters or results,
    and `TestMain(*testing.M)` as setup.
  - `Xxx` must not start with a lower-case letter. `testing` is matched by
    the file's own import name.
  - testify suites: `TestXxx` methods of a type embedding `suite.Suite`
    are framework `testify`.
  - `test_id` is the function name, for `go test -run '^Name$'`.
  - Not yet: `t.Run` subtests.
- **Python:** pytest's default collection.
  - `test*` functions in `test_*.py` and `*_test.py`, and `test*` methods
    of `Test*` classes, nested ones included. `setup_method`,
    `setup_module` and the like are setup.
  - unittest: `test*` methods of classes based on a `...TestCase`, in any
    file, with `setUp`, `tearDown`, `setUpClass` and `asyncSetUp` as setup.
  - `@pytest.fixture` functions (also `fixture` and
    `pytest_asyncio.fixture`) are fixtures, in test files and
    `conftest.py`. `@pytest.mark.parametrize` adds `test_parametrized`.
  - `test_id` is the pytest node id (`tests/test_cart.py::TestCart::test_add`),
    which runs unittest cases too.
- **JavaScript and TypeScript:** test blocks are calls, so each becomes a
  `test` node.
  - `describe`, `suite` and `context` are suites; `it`, `test` and
    `specify` are tests; `beforeEach`, `afterEach`, `beforeAll`,
    `afterAll`, `before` and `after` are setup.
  - Variants count: `.only`, `.skip`, `.todo`, `.concurrent`,
    `.each(table)(title, fn)`, and Playwright's `test.describe` and
    `test.beforeEach`.
  - Only literal titles are kept: strings, and template literals without
    substitutions.
  - A test nests under its suite (`file::Cart.adds items`). The calls in
    its callback are its own, so the test, rather than the file, calls what
    it exercises.
  - `test_id` is the titles joined by spaces, which Jest's and Vitest's
    `-t` and Mocha's `-g` match.
  - The framework comes from the file's imports (`vitest`,
    `@playwright/test`, `@jest/globals`, `node:test`, `mocha`) or a
    `jest.fn` style call. With neither, it is left out.
- **`__tests__` and `__mocks__` are extracted.** The walk used to skip
  every directory starting with `_`, so Jest's conventional test
  directories were missing from the graph.

#### `tests` edges (done)

All are `inferred`, added after linking (`internal/extract/tests.go`).
`graph_affected` follows them backwards along with calls, so a changed
declaration reaches the tests named after it even when they call it
indirectly.

- **File to file.** A test file tests the file its name strips to:
  - `cart_test.go`, `test_cart.py` and `cart_test.py`;
  - `cart.test.ts` and `cart.spec.jsx`;
  - `CartTest.java`, `CartTests.cs`, `CartIT.java` and `TestCart.java`;
  - `CartTests.swift`, `cart_unittest.cc`, `cart_test.rs` and
    `cart_test.zig`;
  - `cart_spec.lua`, `cart_test.lua`, `test_cart.lua` and
    `test-cart.lua`.

  When several files match:
  - a file the test imports beats one it does not;
  - then the same directory wins;
  - then the most matching trailing directories, with test directories
    ignored (`src/test/java/com/x` and `src/main/java/com/x`);
  - then the longest common prefix.

  A tie is no edge.
- **Test to declaration.** A test whose name names a declaration tests it:
  - Go: `TestCart_Add` → `Cart.Add` and then `Cart`; `TestParse` →
    `Parse`.
  - Python: `test_total_empty` → `total_empty`, then `total`; a method
    `test_add` of class `TestCart` → `Cart.add`.
  - TypeScript: `describe("Cart")` → `Cart`; `it("add")` inside it →
    `Cart.add`; `describe("total()")` → `total`.

  The declaration is looked for in four places: the test's own file, its
  subject file, the files it imports, and, for Go, its package. Only
  functions, methods and types count, never fields, variables or
  constants, which short names collide with. A bare name prefers top-level
  declarations; when only members match, one is a match and several are no
  edge.
- **Not done:** `tests` edges from calls. Calls from tests are already
  edges, and duplicating them adds nothing.
- **Measured:**

  | Corpus | Test files linked to a subject | Symbol links | Test cases |
  | --- | --- | --- | --- |
  | this repository | 118 of 185 | 31 | 474 Go tests, 1 benchmark, 1 fuzz target, 6 Playwright, 1 unittest |
  | pallets/flask | 11 of 48 | 47 | 391 pytest tests, 23 fixtures |
  | pmndrs/zustand | 4 of 16 | 1 | 261 Vitest tests, 57 suites, 15 hooks |

  Sampled links were all correct. Before fields and variables were
  excluded, short names produced 20 ambiguous links in Flask
  (`test_app_tearing_down` → an `app` attribute). Most tests in these
  projects are named for behaviour (`"updates state"`, `TestComposeMore`),
  so symbol links stay few by design.

#### Java, C#, Rust, Swift and C++ (done)

- **Java:** JUnit 4 and 5 and TestNG annotations.
  - `@Test`, `@ParameterizedTest`, `@RepeatedTest`, `@TestFactory` and
    `@TestTemplate` are tests.
  - The `@Before…` and `@After…` families of all three frameworks are
    setup.
  - The framework comes from the imports (`org.junit.jupiter`,
    `org.junit`, `org.testng`).
  - `test_id` is `com.shop.CartTest#add`, with nested classes joined by
    `$`.
- **C#:** the attribute names the framework.
  - xUnit: `[Fact]` and `[Theory]`.
  - NUnit: `[Test]`, `[TestCase]` and `[TestCaseSource]`, with `[SetUp]`,
    `[TearDown]`, `[OneTimeSetUp]` and `[OneTimeTearDown]` as setup.
  - MSTest: `[TestMethod]` and `[DataTestMethod]`, with
    `[TestInitialize]`, `[ClassInitialize]` and the like as setup.
  - `test_id` is the fully qualified name, for
    `dotnet test --filter FullyQualifiedName=…`.
- **Rust:** `#[test]`, the test attributes of tokio, async-std, actix,
  rstest, test-case, quickcheck, wasm-bindgen and sqlx, and `#[bench]` as
  a benchmark. `test_id` is the crate-relative path (`tests::parse_works`)
  that `cargo test` matches.
- **Swift:**
  - XCTest: `test*` methods of `…TestCase` subclasses, with `setUp`,
    `tearDown` and the `WithError` forms as setup.
  - Swift Testing: `@Test` functions and `@Suite` types.
  - `test_id` is `Type/name`, for `swift test --filter`.
- **C++:**
  - GoogleTest: `TEST`, `TEST_F`, `TEST_P`, `TYPED_TEST` and
    `TYPED_TEST_P`, with `test_id` `Suite.Name` for `--gtest_filter`.
  - Catch2 and doctest: `TEST_CASE`, `SCENARIO` and `TEST_CASE_METHOD`
    become `test` nodes over their braces. They do not parse as
    declarations, so their calls stay the file's.
- **Naming links** for these languages:
  - `CartTest.testAdd` and `CartTest.add` → `Cart.add`;
  - C#'s `Add_IncreasesCount` → `Cart.Add`;
  - a Rust `parse_url_works` → `parse_url` beside it;
  - XCTest's `CartTests.testAdd` → `Cart.add`;
  - GoogleTest's `TEST(CartTest, Add)` → `Cart.Add`, then `Cart`.

  Declarations in test files never count as subjects: they are fixtures
  and helpers. That removed nine links from GoogleTest's samples, where a
  test pointed at its own fixture class.
- **Measured:**

  | Corpus | Test cases | Test files linked | Symbol links |
  | --- | --- | --- | --- |
  | grpc-java examples | 43 JUnit 4 tests, 9 setup | 10 of 10 | 43 |
  | grpc-dotnet examples | 12 NUnit tests, 4 setup | 1 of 13 | 2 |
  | googletest samples | 35 GoogleTest tests | 3 of 10 | 19 |
  | apple/swift-argument-parser | 575 Swift Testing tests, 56 suites | 5 of 65 | 0 |

  Sampled links were correct, for example `RouteGuideClientTest.getFeature_error`
  → `RouteGuideClient.getFeature` and `TEST(IsPrimeTest, Positive)` →
  `IsPrime`. swift-argument-parser's tests are named for scenarios
  (`parsing_Optional`), and tonic's examples have no tests.

#### Zig (done)

- **`test` blocks are `test` nodes.** `test "name" {}` and a decltest,
  `test add {}`, are keyed `test.name` in their container, as Zig names
  them (`src/Cart.zig::test.add updates the total`), with `test: true`,
  framework `zig`, and the name as `test_id`. An unnamed `test {}`, which
  usually pulls in other files' tests, is its container's. A decltest
  references its declaration.
- **A file of inline tests is not a test file.** Only files under `test/`
  or `tests/`, and `*_test.zig`, `*_tests.zig` and `test_*.zig`, are
  marked `test: true`. A file with inline tests stays a subject for test
  files named after it.
- **Naming links:** a title that is a name (`test "Cart.add"`, `test add`)
  tests that declaration, and a sentence (`test "add updates the
  total"`) its first word, `add`, when the scope has one.
- **Runs:** `zig test file.zig --test-filter 'name' ...`, one command per
  file. Filters match substrings of the full test names. A file that
  imports modules `build.zig` names compiles only through its build, with
  the same filters passed however that build accepts them
  (`zig build test -Dtest-filter=...` by convention).
- **Measured:** 584 test blocks in zls and 389 in tigerbeetle, with 57 and
  97 `tests` edges.

#### Lua (done)

- **busted blocks are `test` nodes** in test files: `*_spec.lua`,
  `*_test.lua`, `test_*.lua`, and files under `spec/`, `test/` or
  `tests/`.
  - `describe`, `context`, `insulate` and `expose` are suites.
  - `it`, `test` and `spec` are tests.
  - `before_each`, `after_each`, `setup`, `teardown` and their `lazy_`
    and `strict_` forms are setup.

  Only literal titles count, and a call to a local of the same name is
  not a block. Plenary's test harness (Neovim plugins) runs the same
  blocks, so telescope's specs are busted too.
- **A test nests under its suite** (`spec/cart_spec.lua::Cart.add`), and
  the calls in its callback are its own. Locals a suite declares (`local
  Cart = require("shop.cart")`) are in scope in its tests. The framework
  is `busted`, and `test_id` is the titles joined by spaces: the full
  name that busted's `--filter` matches. A test's title is never a name
  code can use: `resolve` keeps test blocks out of a file's top-level
  names.
- **Naming links:** `describe("Cart")` tests `Cart`, and `it("add")` or
  `it(":add")` inside it tests `Cart.add`, as for JavaScript.
- **Runs:** `busted spec/cart_spec.lua --filter '^Cart add$' ...`, one
  command per file. Each filter is an anchored Lua pattern with its
  magic characters escaped, and busted runs a test that matches any of
  them.
- **Measured:** 189 blocks and 24 `tests` edges in telescope; 336 blocks
  and 106 edges in penlight, whose `tests/test-*.lua` scripts are plain
  asserts.

#### Calls through interfaces and test fixtures (done, Go)

Found by dogfooding: `graph_affected` on `yaml.isComposeName` listed no
tests, though three exercise it. They construct `yaml.Extractor{}` and hand
it to `extracttest.RunAll`, which calls `Extract` through the
`extract.Extractor` interface, and the dependency walk stopped at the
method.

- **An interface method dispatches to each implementation:** for every
  corpus type that satisfies a corpus interface (the `implements` check),
  `Iface.M -indirect_call-> T.M`, inferred (90). Callers of the interface
  method then depend on every implementation. That is correct, but broad:
  every caller of `extract.Extract` reaches every extractor.
- **A conversion names the one type handed over:** a function that turns a
  concrete value into an interface (a call argument, variadic ones
  included; an assignment or declaration; a return) gets
  `F -indirect_call-> T.M` for each method of the interface, inferred.
  Passing a `[]Iface` on, or receiving one, converts nothing. A test that
  passes `yaml.Extractor{}` thereby depends on `yaml.Extractor.Extract`,
  four hops from `isComposeName`, and no other extractor's test does.
- **Tests are looked for beyond the depth listed.** Tests sit at the end of
  call chains, often five or six hops out, past `graph_affected`'s default
  depth of 3 and `graph_impact`'s of 2. Both now search for tests up to 8
  hops (5,000 nodes; `tests_capped` when it stops early) and list them
  nearest first, each with its `depth`, so the 200-test cap keeps the
  tests most likely to exercise the change.
- **Fixtures:** extraction skips `testdata`, so a fixture had no node and
  `graph_affected` on it was `not_found`. A Go test function's string
  literals `"testdata"` and `"testdata/..."`, and `filepath.Join` or
  `path.Join` of literals starting with `"testdata"`, resolved from the
  package directory as `go test` runs, now reference the fixture: a file
  through a bare file node, extracted; a directory through each of its
  files, inferred, unless it holds more than 200 (a whole repository
  copy), which links none. A `Join` with a computed argument links its
  literal prefix. Hidden and skipped directories inside are left out, and
  production code's `testdata` strings are not fixtures.

Not done: calls through interfaces in other languages, fixtures named by
other test frameworks (pytest's `Path(__file__).parent / "data"`), and
conversions through composite literal fields (`Options{Logger: x}`), generics
and channel sends.

#### Affected tests in queries (done)

- **Every node view carries its test attributes,** as `test`: `kind`,
  `framework` and `id`. Any graph tool's result shows which nodes are
  tests.
- **`graph_affected` and `graph_impact` list the affected test cases** as
  `tests`: tests, benchmarks, fuzz targets and examples, not suites,
  fixtures or hooks, at most 200. `graph_impact` counts changed tests too.
  They also give `test_runs`, one command per framework (and per Go
  package or JavaScript file) that runs exactly those tests:

  | Framework | Command |
  | --- | --- |
  | Go | `go test -run '^(?:TestA\|TestB)$' ./pkg`, with benchmarks under `-run '^$' -bench …` |
  | testify | `go test ./pkg -testify.m '^(?:TestA)$'` |
  | pytest, unittest | `pytest` with node ids |
  | Vitest, Jest | `npx vitest run file -t '…'`, `npx jest file -t '…'` |
  | Mocha, Playwright | `npx mocha file -g '…'`, `npx playwright test file -g '…'` |
  | node:test | `node --test --test-name-pattern='…' file` |
  | JUnit, TestNG | `mvn test -Dtest='com.x.CartTest#add,…'` |
  | xUnit, NUnit, MSTest | `dotnet test --filter 'FullyQualifiedName=…\|…'` |
  | Rust | `cargo test -- --exact tests::a tests::b` |
  | XCTest, Swift Testing | `swift test --filter '^(?:CartTests/testAdd)$'` |
  | GoogleTest, Catch2 | `<test binary> --gtest_filter=Suite.A:Suite.B`, `<test binary> 'name'` |
  | Zig | `zig test src/Cart.zig --test-filter 'add updates the total'` |
  | busted | `busted spec/cart_spec.lua --filter '^Cart add$'` |

  Patterns are anchored and escaped, and arguments are quoted for a POSIX
  shell. A command lists at most 500 tests. Tests without an id or
  framework (JavaScript with neither import nor `jest.` call) are listed
  without a command. Maven is assumed for JVM projects; Gradle users run
  `--tests` with the same ids, `.` for `#`.

#### Fixtures, setup and configuration (done)

Fixture and setup links are `references` from the test, `extracted`,
because the rules are the frameworks' own. So `graph_affected` on a
fixture or hook lists the tests that run with it.

- **pytest fixtures.**
  - A test, fixture or setup function requests fixtures by parameter
    name (`self` and `cls` aside) and with `@pytest.mark.usefixtures`.
    The names are kept as `test_fixtures`.
  - A name resolves to the fixture in the requester's class, then its
    module, then each `conftest.py` from its directory up to the root.
    The nearest wins.
  - A fixture requesting its own name gets the next one out, as an
    overriding fixture does.
  - Autouse fixtures (`autouse=True`) apply to every test in their scope:
    their class, their module, or their `conftest.py`'s directory tree.
  - Built-in and plugin fixtures (`tmp_path`, `monkeypatch`) have no node
    and no edge.
- **Setup hooks** reach the tests of their container:
  - JavaScript `beforeEach`, `afterAll` and the like: their suite and its
    nested suites, or the whole file at the top level.
  - Python: `setup_method` and unittest's `setUp` cover their class, and
    `setup_module` its module.
  - Java `@BeforeEach` covers `@Nested` classes too. C# `[SetUp]` and
    Swift `setUp` cover their class.
  - Go's `TestMain` covers every test, benchmark, fuzz target and example
    in its package.
- **Runner configs.** `jest.config.*`, `vitest.config.*`,
  `vitest.workspace.*`, `vite.config.*` and `playwright.config.*`
  reference the files they name:
  - `setupFiles`, `setupFilesAfterEach` and `setupFilesAfterEnv`;
  - `globalSetup` and `globalTeardown`;
  - `snapshotSerializers`.

  Paths resolve relative to the config, with `<rootDir>` its directory.
  Package names are skipped.
- **Not linked: pytest's configuration** (`pytest.ini`, `tox.ini`,
  `setup.cfg`, `[tool.pytest.ini_options]`). It names directories and
  file patterns (`testpaths`, `python_files`), which are not graph nodes.
- **Measured:**
  - **pallets/flask:** 1,296 fixture links from 654 requests. Most come
    from its autouse `_standard_os_environ`, which reaches every test.
  - **pmndrs/zustand:** 257 setup links from `beforeEach` and `afterEach`.
  - **grpc-java examples:** 65 links from `@Before` and `@After`.

#### Next

- Catch2 test cases' calls, which need the C++ extractor to attribute
  calls by range.

### Links from configuration and schemas into code

The new languages add links that cross from configuration and schemas into
code, through the same linking pass:

- **SQL ↔ code.** sqlc query nodes link to the Go functions sqlc generates
  for them (`GetPrincipal` → `internal/postgres/db::Queries.GetPrincipal`),
  `extracted` by sqlc's naming rule. Done: tables and views named by SQL
  in Go, Python and TypeScript/JavaScript string literals are `references`
  to them, `inferred` (see SQL).
- **Generated code ↔ schema.** The same rule shape covers protobuf services
  to connect-go handlers (see Open questions) and
  OpenAPI operations to handlers.
- **Environment variables.** Done for code and documents; deployment
  (Helm templates, Compose, Actions `env:`) comes with YAML. See
  Environment variables below.
- **Infrastructure ↔ code.** Compose and Kubernetes objects reference the
  Dockerfiles and images they build or run; Actions steps that run a
  repository script (`run: ./scripts/x.sh`) reference it, as Bash does.
- **Build files ↔ code.** Dockerfile, Make and Just commands reference the
  scripts and Go packages they run. Make and Just targets call each
  other. Go assembly defines the Go declarations it implements.
- **Kconfig ↔ C and Kbuild.** `CONFIG_*` mentions reference symbol
  definitions (see Kconfig).
- **Diagrams ↔ code.** draw.io, Graphviz and Mermaid links and
  whole-label matches reference paths and symbols. Mermaid class and ER
  diagrams link to types and tables.
- **Policies ↔ code.** Rego rule paths and Cedar action UIDs in code
  reference the rules and actions.
- **Metrics ↔ alerts and dashboards.** See Metrics below.
- **GraphQL ↔ resolvers** through gqlgen's naming rule, and **CRDs ↔ Go
  types** through controller-gen's.
- **Images ↔ Dockerfiles.** Kubernetes `image:` references the Dockerfile
  that builds the image.
- **CMake ↔ C and C++.** Targets reference their sources.
- **Terraform ↔ Helm and Kubernetes.** A `helm_release` with a local
  `chart` path references the chart's `Chart.yaml`.
- Resolution strength is as in Cross-language linking: exact paths and
  naming rules are `extracted`; matches by name are `inferred` (60) or
  `ambiguous` (25).

### Metrics

Renaming a metric silently breaks the alerts and dashboards that query
it, and nothing linked them to the code. Implemented in
`internal/extract/metrics.go`, `internal/extract/golang/metrics.go`,
`internal/extract/yaml/prometheus.go` and
`internal/extract/jsondoc/grafana.go`:

- **Metric nodes** are shared, like environment variables: one `metric`
  node per name (`metric:shop_http_requests_total`) in the synthetic file
  `.codeboard/metrics`, created only for metrics the corpus defines, so
  an exporter's metrics (`up`, `node_cpu_seconds_total`) are no nodes.
- **Definitions** (`defines`, `extracted`), from the declaration that
  holds them:
  - **Go:** client_golang's `CounterOpts`, `GaugeOpts`, `HistogramOpts`
    and `SummaryOpts` (the Vec constructors take the same) with constant
    `Namespace`, `Subsystem` and `Name`; `NewDesc` with a constant name;
    `BuildFQName`. Recognised by import path, since packages outside the
    corpus are not type-checked.
  - **Python:** prometheus_client's `Counter`, `Gauge`, `Histogram`,
    `Summary`, `Info` and `Enum` with `namespace` and `subsystem`, in
    files that import it.
  - **JavaScript and TypeScript:** prom-client's `new Counter({ name })`
    and the other kinds, in files that import it.
  - **OpenTelemetry instruments** (`internal/extract/otelmetrics.go`,
    `golang/otel.go`): Go's `meter.Int64Counter("name",
    metric.WithUnit("s"))` and the other instrument methods, recognised by
    method name in files importing an OpenTelemetry package; Python's
    `meter.create_counter(...)` and JavaScript's `meter.createCounter(...)`
    in files importing the API. The name is the one the Prometheus
    exporter gives by default: invalid characters become `_`, the unit
    adds `_seconds`, `_bytes`, `_milliseconds`, `_bytes_per_second`,
    `_ratio` (not on counters; `{annotations}` add nothing), counters end
    in `_total`, and a constant `prometheus.WithNamespace` of Go's
    exporter prefixes every name. `meter.Float64Histogram("rpc.duration",
    metric.WithUnit("s"))` is `rpc_duration_seconds`, whose `_bucket`
    series dashboards query. An exporter configured with
    `WithoutUnits`, `WithoutCounterSuffixes` or UTF-8 names publishes
    other names, which do not link.
  - **Recording rules** define the metric they record.
  - **Holders:** a metric built into a struct field or a package variable
    (`m.inflight = prometheus.NewGauge(...)`, `&Metrics{requests:
    prometheus.NewCounterVec(...)}`) is defined by that field or variable
    (Go), not by the function building it. The code recording the metric
    references the field, so it reaches the alerts that query the metric;
    before, this repository's metrics hung off `telemetry.New`, which
    registers all of them.
- **Uses** (`references`, `extracted`): the metric names PromQL selects,
  read by a small scanner that skips functions, aggregations (`sum by
  (job) (...)` included), keywords, label lists, label matchers,
  strings, durations and `$` variables, and reads `{__name__="..."}`. A
  derived series (`_bucket`, `_sum`, `_count`, `_total`, `_created`,
  `_info`) resolves to its base when only the base is defined:
  prometheus_client's `Counter("jobs")` serves `jobs_total`.
  - **Prometheus rule files** (`groups` of `rules`) and `PrometheusRule`
    objects: an `alert` (signature with its `for`, summary from
    `annotations.summary` or `description`) or `recording_rule` node per
    rule, keyed `file::alert:Name` or under the object.
  - **Grafana dashboards** (`panels` or the older `rows`, with a
    `schemaVersion`, alone or under `dashboard`): a `panel` node per panel
    with queries, keyed `file::panels.<id>`, referencing what its
    Prometheus `expr` targets select.
- **Tests asserting on a metric** (`references`, `extracted`,
  `internal/extract/metrictests.go`): a string literal in a test case
  naming a defined metric, or one of its derived series, references it:
  a scraped body checked for `codeboard_http_requests_total{code="2xx"}`,
  Python's `REGISTRY.get_sample_value("jobs_total")`. Only whole words of
  at least 8 characters with an `_` or `:` count, inside a test node.
  These tests are a metric's or an alert's nearest
  (`docs/decisions/code-graph-monitors.md`).
- **Not yet:** OpenTelemetry in Java, .NET and Rust, instrument names
  from constants of packages outside the corpus (semantic conventions),
  Micrometer, dashboards
  embedded in ConfigMaps or written in Jsonnet, and Loki or Mimir rules
  in other query languages.
- **Measured:** this repository: 42 metrics, 13 used by 27 alerts.
  Thanos: 290 metrics, 63 used by 110 alerts, recording rules and
  dashboard panels (162 panels in the older row layout).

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
- **Configuration:** the YAML extractor links what Compose `environment`,
  Actions `env:` and Kubernetes container `env` entries set, as
  `configures` (see YAML).
- **For new extractors:** emit an edge to `extract.EnvKey(name)` with kind
  `extract.EnvReads` or `extract.EnvSets`; `Link` creates the node.
  Documents and other weak mentions use `Ref{Env: name}` instead.
- **Measured on this repository:** 88 variables. Go: 99 extracted edges
  (11 of them `configures`, mostly `t.Setenv` in tests) and 12 inferred,
  all real reads through loops over maps of names. TypeScript: 5, from the
  Playwright configuration and specs. Markdown: 163 mentions. Every
  `CODEBOARD_*` string in Go code is linked except name prefixes and an
  `onnx`-tagged test, which the fixed build context excludes.

### Configuration keys

Implemented in `internal/extract/config.go`, `golang/viper.go` and
`yaml/configkeys.go`, on the pattern of environment variables.

- **Nodes:** one `config_key` node per dotted key, keyed
  `cfg:vault.crl_refresh`, in the synthetic file `.codeboard/config`
  (`extract.ConfigPath`). Keys are case-insensitive, as in viper, and
  stored lower case. Only names enter the graph.
- **Go (spf13/viper):** the getters (`GetString`, `GetDuration` and the
  rest), `IsSet`, `InConfig`, `Sub` and `UnmarshalKey` read a key
  (`references`); `Set` and `SetDefault` configure it. All `extracted`,
  with a constant key. Calls count on the viper package or a
  `*viper.Viper`: a variable, field or parameter of that type, one defined
  by `viper.New()`, `GetViper()`, a `Sub` or a function returning one first
  (`v, err := initViper(cmd)`). viper is outside the corpus, so receivers
  are found by syntax, by declaring position (a package is type-checked
  more than once). `v.Sub("log").GetString("level")`, directly or through
  a local, reads `log.level`. A corpus function passing its parameter
  straight to a getter is a wrapper, as for `os.Getenv`. `pflag`'s
  `GetString` and other same-named methods do not count.
- **Environment variables:** with `AutomaticEnv` anywhere in the corpus,
  each read (not `Sub` or `UnmarshalKey`, which viper answers without the
  environment) also references the variable viper consults, `inferred`
  60: `SetEnvPrefix`'s prefix, an underscore, the key upper-cased, through
  `SetEnvKeyReplacer`'s `strings.NewReplacer` pairs when they are
  constants. `BindEnv("db.url", "DATABASE_URL")` names a key's variables
  (`extracted` at the call, `inferred` at each read); with no name it binds
  the automatic one. Settings are corpus-wide: one program per repository
  is the common case.
- **Configuration files:** a YAML document that is not a Kubernetes object
  or another recognised format configures each mapping key's dotted path
  (`vault` and `vault.crl_refresh`), as a `Ref.ConfigKey` from the file. It
  resolves, `inferred`, only to keys code linked, so a file no program
  reads adds nothing. Up to 4,000 keys, 8 levels deep, per file.
- **Documents:** a Markdown code span that is a dotted lower-case name
  (`vault.crl_refresh`) is also a `Ref.ConfigKey`, resolved the same way;
  `config.yaml` resolves only if code reads such a key.
- **Measured** on filebrowser (viper with `SetEnvPrefix("FB")` and
  `AutomaticEnv`): all 24 keys its code reads, 37 edges, no extra, each
  linked to its `FB_*` variable (its replacer is computed, so only the
  prefix applies).
- **Not yet:** `Unmarshal` into structs by `mapstructure` tags, TOML and
  JSON config files, `BindPFlag` to the flag, and other libraries (koanf,
  Python's dynaconf).

### Program commands

Implemented in `internal/extract/golang/cobra.go` and
`internal/extract/commandlink.go`.

- **Nodes:** each `&cobra.Command{Use: "rotate [flags]"}` with a constant
  `Use` is a `command` node keyed `dir::command:<path>`, where the path is
  the command and its parents' first `Use` words, root first
  (`voucher admin rotate`). Name is the last word, summary `Short`.
  Parents come from `AddCommand`, whose receiver and arguments are
  followed through variables, fields, functions returning a command
  (directly or through a local) and inline literals, by declaring
  position, since cobra is outside the corpus.
- **Edges:** a parent `contains` its subcommands; a command `references`
  its handlers (`Run`, `RunE` and the hooks): the named function, or the
  declaration holding a function literal. Changing a handler reaches the
  command, and the Jobs and scripts that run it.
- **Command lines** are `Ref.Command`, resolved after extraction: a line
  starting with a program's name follows subcommand names, skipping
  flags and other words, to the deepest command (`inferred`; ambiguous
  when programs share a name, at most three). Sources:
  - Kubernetes containers (`command` and `args`; `sh -c` scripts) and
    Compose services (`entrypoint` and `command`). With no command or
    entrypoint, the arguments go to the image's entrypoint: they resolve
    to the one program whose subcommands they reach deepest.
  - Go code: a composite literal's `Command` and `Args` string slices (a
    Job spec an operator builds), and `exec.Command` with constant
    arguments.
  - Dockerfile `RUN`, `CMD`, `ENTRYPOINT`; Make and Just recipes; shell
    scripts; Actions `run` blocks; `package.json` scripts.
  - Markdown: code spans with a space, and the lines of shell code blocks
    (`sh`, `bash`, `console`, unlabelled), `$` prompts dropped.
- **Measured** on filebrowser: all 26 commands, 40 command lines linked
  (documentation, an entrypoint script), every one correct. cobra's
  generated `completion` commands are not in the source, so lines running
  them reach the root.
- **Not yet:** aliases, commands whose `Use` is computed, other libraries
  (urfave/cli, Python's click and argparse, clap).

### Generated files

Implemented in `internal/extract/generatedfrom.go`. Generated code must
change with its source; `generated_from` says which source.

- **Headers:** a generated file (`IsGenerated`) naming its source in a
  comment, `source: shop/v1/cart.proto` or `Source:` (protoc-gen-go and
  -go-grpc, connect-go, ts-proto, Python `_pb2`, Swift, sqlc), links to
  it. The path resolves against the repository, then the file's
  directory (`extracted`), then as the only corpus file ending with it,
  since protoc paths are relative to an import root (`inferred`).
- **`//go:generate`:** the directive's file references each corpus file
  it names (`-source=store.go` too), `extracted`. For bpf2go, the files
  beside it named `<ident>_bpfel.go`, `<ident>_bpfeb.go` and the like are
  generated from its C source.
- **Measured:** this repository: all 16 sqlc files and 6 protobuf and
  connect files. twirp's example: both stubs. grpc-node: its 2 static
  stubs, found by suffix.
- **Not yet:** outputs of other `go:generate` tools (their names are the
  tool's), Rust's `OUT_DIR` code (not in the repository), and copies or
  ports between languages, which need history (files that change
  together).

### Versioning and limits

- **`extract.Version` bumps with each type,** since unchanged trees gain
  files and edges: `codeboard/3` with Markdown, `codeboard/4` with HTML and
  CSS (`codeboard/5` came with fields, `code-extraction.md`), `codeboard/6`
  with environment variables, `codeboard/7` with SQL, Terraform, Protocol
  Buffers, ASN.1 and YAML, `codeboard/8` with Swift, `codeboard/10` with C
  and C++ (`codeboard/9` came with similarity edges,
  `code-graph-similarity.md`), `codeboard/11` with Make and Kconfig, `codeboard/12` with C++ stated
  types and ERROR recovery, `codeboard/13` with generated files marked in
  every tree-sitter extractor, `codeboard/14` with Python's
  `imports_deferred` (`code-graph-cycles-and-diff.md`), `codeboard/15` with Bash,
  `codeboard/16` with Vue components (scripts, templates and styles) and
  TypeScript imports of stylesheets and assets, `codeboard/17` with Just and
  Dockerfile, `codeboard/18` with Vite roots and aliases and CSS modules, `codeboard/19` with CMake, `codeboard/20` with Go assembly, `codeboard/21` with Java, `codeboard/22` with rpc links from
  connect-go, grpc-go, Connect-ES and protobuf-es code, `codeboard/23` with Vue template
  expressions, `codeboard/24` with C#, `codeboard/25` with options-API
  members, `codeboard/26` with `go:embed` and SCSS, `codeboard/27` with
  HTTP routes and vue-router, `codeboard/28` with JSON, XML, SVG and draw.io,
  `codeboard/29` with route prefixes and request helpers, `codeboard/30` with SAML metadata,
  `codeboard/31` with OpenAPI links to Go and TypeScript code, `codeboard/32` with
  Graphviz and Mermaid, `codeboard/33` with Python HTTP routes and requests,
  `codeboard/34` with Java HTTP routes and requests, `codeboard/35` with C# HTTP
  routes and requests, `codeboard/36` with Rust HTTP routes and requests, `codeboard/37` with
  CUE, Rego and Cedar, `codeboard/38` with `google.api.http` routes,
  `codeboard/39` with gRPC links in Python, TypeScript, Java, C#, C++ and
  Rust, `codeboard/40` with links from comments to documents and from
  READMEs to packages, `codeboard/41` with Swift and Twirp and nearest-copy
  rpc links, `codeboard/42` with Twirp routes, credential-given
  proto-loader clients and links to up to eight copies of an rpc, `codeboard/43` with policy names in code
  spans, string literals and one-word diagram labels, `codeboard/44` with
  container images linked to the Dockerfiles that build them, `codeboard/45`
  with GraphQL, `codeboard/46` with Prometheus metrics, `codeboard/47` with SQL in
  code, `codeboard/48` with CRDs and Helm templates and values, `codeboard/49`
  with kustomize generators, patches and replacements and Gateway API,
  selector, webhook and GitOps links, `codeboard/50` with NASM and MASM,
  `codeboard/51` with ORM models linked to tables and Prisma schemas,
  `codeboard/52` with assembly macros that declare procedures and C
  references into assembly, `codeboard/53` with Compose objects,
  interpolation, service hosts and root build contexts, and environment
  files, `codeboard/54` with `CLAUDE.md` `@path` imports, `codeboard/55`
  with test cases in Go, Python and TypeScript, `tests` edges and
  `__tests__` directories, `codeboard/56` with test cases in Java, C#,
  Rust, Swift and C++, `codeboard/57` with pytest fixtures, setup hooks
  and runner configs.
- **Generated files are marked** (`attrs.generated` on the file node and
  its declarations) when their leading comments say a tool wrote them:
  `@generated`, or "generated" with "do not edit" or "do not modify"
  (`extract.IsGenerated`; Go uses `ast.IsGenerated`). The report's hubs and
  surprising connections, similarity edges and `graph_query`'s ranking
  treat them like test code.
- **Measure before merging each type.** Every addition is measured on this
  repository and one large public corpus per language, like the tables in
  `code-extraction.md`: time, nodes, edges, warnings and calls by
  provenance.
- **Binary size is reported per grammar.** The first four grammars plus
  wazero added 7.8 MB. Swift added 4.2 MB (a 4.3 MB module: its generated
  parser turns off optimization for itself). C and C++ added 4.3 MB
  (modules of 0.7 MB and 3.5 MB).

## Order

Reordered 2026-11-27, after C, C++, Make and Kconfig landed. On
2026-11-29 Kotlin, R and Julia were added (18 to 20). Kotlin goes next,
ahead of Perl and PowerShell, because it unblocks the gRPC and Connect
links and reuses the Java resolver. R and Julia follow it.

1. ~~Cross-language linking pass and Markdown.~~ Done.
2. ~~HTML and CSS.~~ Done.
3. ~~YAML with the environment-variable links, SQL with the sqlc link,
   Terraform, Protocol Buffers and ASN.1.~~ Done. ~~OpenAPI~~ came with
   YAML.
4. ~~Swift, C, C++, Make (with Kbuild) and Kconfig.~~ Done.
5. ~~Bash, Just and Dockerfile.~~ Done. Bash first, so Make and Just
   recipes, Actions `run:` blocks and Dockerfile `RUN` lines can go
   through it. Dockerfile last, so it can use the build contexts that Make
   and Just recipes name.
6. ~~CMake,~~ whose targets link to the C and C++ sources they build. Done.
7. ~~Java and C#.~~ Done. The resolver already has what Swift and C++ needed:
   implicit `this`, stated types and package scope.
8. ~~Go assembly,~~ for `TEXT ·f(SB)` links to the Go declarations it
   implements. Done.
9. ~~Recognised JSON and XML~~ (done, with SVG), **and raster images,** which are small.
10. ~~**Kubernetes next steps:** Helm templates and values, CRDs,
    kustomize and the extra manifest links.~~ Done.
11. ~~draw.io, Graphviz and Mermaid.~~ Done.
12. **Perl,** the weakest grammar.
13. **PowerShell.** ~~Zig~~ and ~~Lua~~ are done. ~~Vue~~ is done, ahead of order, with
    its scripts, templates and styles. If the embedded UI (`web-ui.md`) is
    accepted, the rest of the Vite front-end work moves ahead of
    everything else still open, in this order:
    1. ~~Vue single-file components, with imports of `.vue`, CSS and
       asset files from TypeScript.~~ Done.
    2. ~~The Vite root and aliases.~~ Done, with CSS modules.
    3. ~~The rpc naming rules for connect-go and Connect-ES.~~ Done,
       with grpc-go.
    4. ~~Vue template expressions.~~ Done.
    5. ~~`go:embed`.~~ Done.
    6. ~~vue-router.~~ Done.
    7. ~~REST routes~~ and ~~SCSS~~. Done: the Vite front-end plan is
       complete.
14. ~~GraphQL.~~ Done.
15. ~~CUE, Rego and Cedar.~~ Done.
16. ~~**NASM,** for the `extern` links into C.~~ Done, with MASM.
17. **PDF,** after the library question is settled.
18. ~~**Kotlin,** with Java in one resolver pass, then Ktor, Retrofit,
    grpc-kotlin, kotest and Gradle.~~ Done.
19. **R,** with `DESCRIPTION` and `NAMESPACE`, S3, S4 and R6, testthat and
    plumber.
20. **Julia,** with modules across `include`, generic functions and their
    methods, `Project.toml` and `@testset`.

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
- **Julia method keys.** Signature keys (`total(::Cart,::Int)`) change
  when a parameter's type changes, which drops the node's history. The
  alternative, the generic's key with an ordinal, changes when methods
  are reordered. Measure which happens more often in the corpora's
  history before building.
- **PDF library.** Candidates are pdfcpu (Apache-2.0) and smaller readers.
  Requirements: pure Go, outline and Info/XMP access, recovers from
  malformed files, and deterministic. To be decided by a spike on a corpus
  of real-world PDFs.
- **tree-sitter-perl** is a community grammar. Check before adopting it
  that a pinned release builds with the current runtime, and how often it
  errors on CPAN code.
- **Schemas to implementations.** connect-go, grpc-go, Connect-ES,
  protobuf-es, oapi-codegen, ogen, go-swagger, openapi-typescript,
  openapi-fetch and orval-style model files are done. Still open:
  - class-based clients from openapi-generator (by operationId);
  - schema fields to struct fields (by `json` tag).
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
- **Swift grammar quality** on modern Swift. tree-sitter-swift 0.7.4 parses
  macros, result builders and `#if` blocks, but 6% of
  swift-composable-architecture's files (48 of 798, mostly macro-heavy
  tests) have a parse error somewhere. Those files still contribute what
  parsed.
- **Vue grammar and Vue 2.** tree-sitter-vue splits blocks reliably, but
  options-API components (Vue 2) register children in `components: {}`
  rather than imports; check how many real repositories need that.
- **BuildKit's Dockerfile parser as a dependency.** The parser package is
  small, but the `moby/buildkit` module brings a large `go.sum`. Measure
  the binary size and the module graph. If either is too large, a
  hand-written scanner covers instructions, continuations, the `escape`
  directive and heredocs.
- ~~**CUE module size.**~~ About 0.5 MB with v0.17.0, which forces no
  upgrades. Adopted.
- **GAS.** NASM and MASM are done. GAS (`.S`, and `.s` outside Go packages)
  fits the same model, but its syntax varies by architecture (`call`,
  `bl`, `jal`) and `.S` files go through the C preprocessor. Decide after
  NASM and C.
- ~~**OPA as a dependency.**~~ 5.9 MB and 28 more `go.sum` lines; a
  hand-written scanner was simpler than tree-sitter-rego.
- ~~**cedar-go's schema parser.**~~ It keeps no positions (and lives under
  `x/exp`), so Cedar has a hand-written scanner.
- **Mermaid's grammar** differs per diagram type and changes between
  releases. Only the listed types are parsed, and a block that fails to
  parse keeps its `diagram` node with a warning.
- **Diagram keys in Markdown.** Keys by section and position change when
  a diagram is inserted above another one in the same section.
- **Helm template output.** Resolving what a template renders (object
  names, ConfigMap references) would need rendering with default values.
  That is possible in pure Go with Helm's engine, but brings a large
  dependency.
- **GraphQL server libraries** other than gqlgen (graphql-go, Apollo,
  Strawberry) each need their own naming rule.
- **Diagram arrows in analysis.** `connects` edges are excluded from
  degrees and communities. It is undecided whether `graph_path` and
  `graph_affected` should follow them.
- **Other line-oriented build and configuration formats** that would fit
  the same scanners: Devicetree (`.dts`, `.dtsi`), Bazel and Starlark
  `BUILD` files, and Nix.
- **Zig is not 1.0.** Syntax still changes between releases. The
  grammar is pinned at tree-sitter-zig 1.1.2, the latest release, which
  parses tigerbeetle without errors but trails newer syntax in two of
  zls's files (`async` as a name, assembly clobbers as a struct). Expect
  to re-pin as releases change syntax.
