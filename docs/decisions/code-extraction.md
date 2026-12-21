# Decision: client-side code extraction

Status: accepted, 2026-11-26. Code: `internal/extract`,
`internal/extract/{golang,python,typescript,rust}`, shared resolution in
`internal/extract/resolve`, parsing in `internal/extract/treesitter`.
CLI: `codeboard graph extract [--json] [DIR]`. Extractor version
`codeboard/52`. Markdown, HTML, CSS, SQL, Terraform, Protocol Buffers,
ASN.1, YAML, Swift, C, C++, Flex, Bison, Make, Kconfig, Bash, Just, Dockerfile, CMake, Go assembly, Java, C#, Zig, Lua, JSON, XML, SVG, draw.io, SAML metadata, Graphviz, Mermaid, CUE, Rego, Cedar, GraphQL, Prisma, NASM, MASM, Kubernetes CRDs, Helm templates and values, environment variables, ORM models and cross-language
linking:
`docs/decisions/extraction-coverage.md`.

Clients extract the code graph locally and send it to the server
(`docs/code-graph-api.md`). The extractor is a native Go port of
[graphify](https://github.com/Graphify-Labs/graphify)'s model: files and
declarations as nodes; `contains`, `method`, `imports`, `calls`,
`references`, `embeds`, `implements` and `rationale_for` edges; and an
extracted/inferred provenance on every edge.

## Decisions

- **Go source uses `go/parser` and `go/types`, not tree-sitter.**
  - **Precision:** the type checker resolves calls (including method values,
    promoted methods and generic instantiations), embedding and method sets
    exactly. graphify needs about 1,000 lines of name-matching heuristics
    for Go and still marks calls inferred. Here they are `extracted`.
  - **No cgo:** the standard library keeps the client a static binary.
  - **Other languages:** Python, TypeScript/JavaScript, Rust, Swift, C and C++ use
    tree-sitter grammars compiled to WebAssembly, so the binary still needs
    no cgo (`docs/decisions/tree-sitter-runtime.md`). They implement the
    same `extract.Extractor` interface; `internal/extract/languages` lists
    them.
- **Whole-corpus type checking.**
  - Packages are checked from source in dependency order.
  - The standard library's types come from export data embedded in the
    binary (`internal/extract/golang/stdlib.bin.gz`, about 0.9 MB, written
    by `make stdlib` from the toolchain for `linux/amd64` without cgo,
    with positions under a fixed `/goroot`), so every client sees the
    same types whether or not it has Go installed. Calls through
    standard library interfaces (`io.Writer`, `http.Handler`) then
    resolve to the repository's implementations, and signatures name
    the types (`var d time.Duration`). On this repository the graph
    gained 138 edges and lost none, at the same extraction time
    (measured 2026-12-21; x/tools gained 377, pgx 194, go-git 243).
    A test fails when the archive's Go minor version is not `go.mod`'s.
  - Other imports from outside the repository are empty stand-in
    packages. (Analysis, not extraction, may read them from the module
    cache: `code-graph-findings.md`.) No module download, `go` command or network is needed,
    and edges into dependencies are simply not emitted. Uses of third-party symbols the
    syntax names (`pkg.Name`, `pkg.T{Field: v}`) are recorded as
    external references instead (`reference-graphs.md`, step 2).
  - Type errors those stand-ins cause are ignored.
  - In-package tests are checked with their package. External `_test`
    packages are separate units with a `_test` key prefix.
- **Deterministic output on every machine.**
  - Files are selected with a fixed build context (`linux/amd64`, cgo on),
    not the host's. Otherwise OS-specific files would make clients on
    different machines keep replacing each other's graph.
  - Output is sorted, so the same tree gives byte-identical JSON. Clients can
    therefore diff whole extractions to send only changed files.
- **Keys follow Go identity, not files:**

  | Node | Key |
  | --- | --- |
  | Package | `internal/codegraph` (repository-relative directory; `.` for the root) |
  | Declaration | `internal/codegraph::Ingest` |
  | Method | `internal/codegraph::Service.Ingest` |
  | Interface method | `internal/auth::Authenticator.Authenticate` |
  | Struct field | `internal/codegraph::Graph.HeadCommit` |
  | File | `internal/codegraph/ingest.go` |
  | `init` function | `pkg::init@file.go#N` (there may be several) |
  | Rationale comment | `file.go#L<line>` |

  Moving a function between files keeps its key, so its node id and the
  edges into it survive.
- **Edges go with the file that defines their source.** For example, a
  method edge is listed under the file that declares the receiver type. That
  is what ingest's replace-by-file rule needs. Edges to keys that were never
  emitted are dropped before sending.
- **`implements` is computed conservatively and marked `inferred` (90).**
  - `types.Implements` reports true whenever an involved type is invalid,
    and stand-in packages make some types invalid.
  - So a type implements an interface only if its own pointer method set has
    every method with an identical signature.
  - Types whose underlying type is invalid, or whose methods are promoted
    from types outside the corpus, never match.
- **References are what the source names.** A function's `references` edges
  are the corpus declarations its source mentions; types that only flow
  through inference are not edges.
- **Struct fields are nodes** (kind `field`, key `pkg::Type.Field`): the
  named fields of top-level struct types, contained by the type and the
  file.
  - Every use the type checker resolves to a field is a `references` edge:
    selectors (including promoted fields and fields of other packages) and
    composite literal keys. Reads and writes are not told apart.
  - A field's type is referenced by the field and, as before, by the
    struct.
  - Embedded fields stay `embeds` edges. Fields of unnamed or
    function-local structs have no node.
- **Rationale.** `NOTE:`, `WHY:`, `HACK:` and `IMPORTANT:` comments become
  `rationale` nodes, linked to the declaration they sit in or document, as
  in graphify.
- **Corpus.**
  - Hidden, underscore-prefixed, `vendor`, `testdata`, `node_modules` and
    `third_party` directories are skipped. `Options.Include` narrows further
    (the client will pass git's tracked, non-ignored files).
  - A directory with two non-test packages keeps the first and warns.

## Python, TypeScript and Rust

These languages have no type checker in the binary. Calls are resolved by
name, through the bindings the source states, as graphify does.

- **Languages and files.**
  - Python: `.py`. The grammar covers 3.15, including PEP 810 lazy imports.
  - TypeScript: `.ts`, `.mts` and `.cts` with the TypeScript grammar; `.tsx`
    with the TSX grammar.
  - JavaScript: `.js`, `.jsx`, `.mjs` and `.cjs` with the TSX grammar,
    `language: javascript`. `.min.js` is skipped.
  - Rust: `.rs`. Cargo's `target/` beside a manifest is skipped, since it
    holds generated sources.
- **Modules are files, so keys are file-based.**

  | Node | Key |
  | --- | --- |
  | File | `pkg/cart.py` |
  | Declaration | `pkg/cart.py::Cart` |
  | Member | `pkg/cart.py::Cart.add`, `src/a.ts::NS.f` |
  | Rust inline module item | `src/lib.rs::inner.helper` |
  | Rust inherent method | `src/lib.rs::Cart.new` |
  | Rust trait impl method | `src/lib.rs::<Cart as Display>.fmt` |
  | Field, enum member | `pkg/cart.py::Cart.items`, `src/lib.rs::Tag.Plain` |

  - Qualified names follow each language: `pkg.cart.Cart.add` (dotted
    module), `Cart.add`, `shop_cart::item::Item::new` (crate path).
  - Declarations that share a key merge into one node: overloads, property
    setters, conditional or platform variants, TS declaration merging.
  - Python definitions inside module- or class-level compound statements
    (`if TYPE_CHECKING:`, `try`/`except ImportError`, `with`, `for`,
    `match`) are declarations. Definitions inside functions are not
    emitted; their uses count towards the enclosing function.
- **Fields and enum members are nodes** (kinds `field` and `enum_member`),
  contained by their type and file, keyed as members (`src/a.ts::Cart.items`):
  - **Python:** class-body assignments, and attributes a method assigns on
    its first parameter (`self.x = ...`), declared once per class. Dunder
    names are skipped. Class attributes of `Enum`, `IntEnum`, `StrEnum`,
    `Flag`, `IntFlag` and `ReprEnum` subclasses are enum members, except
    `_private` ones.
  - **TypeScript/JavaScript:** class fields, constructor parameter
    properties (`constructor(private x: T)`), `this.x = ...` in a
    constructor (outside nested functions), interface properties that are
    not function-typed, and enum members.
  - **Rust:** named struct and union fields, and enum variants. Tuple-struct
    fields have no node.
  - **Uses:** `self.x`, `this.x`, `Type.attr`, `Enum.Member`,
    `Enum::Variant`, and Rust struct literal field names (`Self { x }`,
    shorthand included) are `references` edges, `extracted`, or `inferred`
    (80) when the field is inherited. A field used as a receiver
    (`self.items.push()`) is referenced too. Fields of receivers of unknown
    type are not matched by name.
  - **Fields are looked up apart from methods,** so a field and a method of
    the same name stay two nodes: `self.len()` calls the method, `self.len`
    reads the field. When their keys would collide (a Rust getter in the
    struct's file), the field's key gets the suffix `#field`
    (`src/lib.rs::Counter.len#field`).
- **Each front end parses files into a language-neutral form.**
  - That form holds declarations, imports, uses and comments.
  - `resolve.Resolve` then binds imports across the corpus and resolves
    every use in one pass.
- **Import resolution.**
  - **Python:** a module's dotted name counts from the top of its chain of
    `__init__.py` directories. That handles src layouts and top-level
    scripts.
    - `from p import x` prefers a submodule `p/x.py`. `import a.b` binds
      both `a.b` and `a`.
    - Star imports, relative imports and `lazy` imports resolve.
  - **TypeScript/JavaScript:**
    - Relative specifiers use TypeScript's rules: extensions, `index`
      files, and `.js` specifiers naming `.ts` sources.
    - The nearest tsconfig/jsconfig's `paths` and `baseUrl` apply (JSON
      with comments).
    - Packages of the same workspace resolve by `package.json` name, through
      `source`, `types`, `module` or `main`, or `src/index`.
    - Also handled: default, namespace and named imports; re-exports
      (`export {a as b} from`, `export *`, `export * as ns`); CommonJS
      `require` (including destructuring); and dynamic `import()`.
  - **Rust:**
    - Module trees come from Cargo targets: lib, main, `src/bin`, tests,
      examples, benches, `[lib]`/`[[bin]]` paths, and build.rs. Without a
      manifest, any lib.rs or main.rs is a root.
    - From the roots, `mod` declarations are followed (`x.rs`, `x/mod.rs`,
      `#[path]`).
    - `crate::`, `self::` and `super::` resolve, through inline modules
      too, and other workspace crates resolve by Cargo name.
    - `use` lists, renames, `self` and globs resolve. `pub use` re-exports
      by binding.
    - impl blocks attach their methods to the type, in whatever file it is
      declared, and `impl Trait for Type` is an `implements` edge.
- **Provenance and confidence.**
  - **`extracted` (100):** through a stated binding: a local declaration, an
    import, a namespace or module member, a `self`/`this` member of the
    enclosing class, or a stated base type.
  - **`inferred`:**
    - 80: a member found on a base class.
    - 60: a base type found by unique name.
    - 50: a method call on a receiver of unknown type, matched to the only
      corpus method of that name.
  - **`ambiguous` (25):** the same, when two or three methods share the
    name. With more candidates, no edge.
  - No fallback applies when a path's head is bound to something outside
    the corpus, or when a bare name is unbound (builtins, locals). Rust
    skips name matching for about 130 common standard-library method
    names (`iter`, `push`, `as_ptr`), whose calls are nearly always the
    standard ones.
- **Uses.**
  - Calls, constructor calls (`new X`, Python `X()`), JSX components,
    decorators and type references are uses.
  - Rust macro bodies are token trees, so `name(`, `a::b::name(` and
    `self.name(` patterns inside them count as calls.
  - Binding positions are not uses: parameters, assignment and `let`
    targets, and pattern bindings.
- **Summaries and rationale.**
  - Docstrings, JSDoc (without tags) and `///`/`//!` comments become
    summaries.
  - Rationale comments work as for Go. Consecutive comment lines form one
    group, and the node links to the innermost declaration around it.

## Measured

Go, on this repository (199 files):

| Measure | Value |
| --- | --- |
| Extraction | 0.4 s |
| Nodes | 6,073 (2,834 fields) |
| Edges | 29,867 |

`integration/extract_test.go` ingests it end to end, with no validation
errors and no unresolved edges. It now runs every extractor, so this
repository's TypeScript (`e2e/`) and Python files are ingested too.

Other languages, with no warnings on any of them:

| Corpus | Files | Time | Nodes | Fields | Enum members | Edges |
| --- | --- | --- | --- | --- | --- | --- |
| Python 3.15 incl. site-packages | 8,172 | 13.3 s | 276,761 | 79,585 | 2,705 | 1,102,411 |
| argo-cd UI (TS/TSX) | 155 | 0.17 s | 2,022 | 881 | 27 | 5,596 |
| libkrun (Rust) | 144 | 0.28 s | 6,489 | 1,250 | 526 | 19,049 |
| rust-libc (Rust) | 234 | 0.96 s | 50,029 | 122 | 154 | 63,738 |

Fields and enum members added about 40% to Python's nodes and edges and
roughly doubled the other corpora's edges. Times were taken on a loaded
machine (load average about 3).

Against universal-ctags' definitions on the same files, the share of ctags
tags that are also nodes rose with fields from 48% to 95% (this
repository's Go), 66% to 91% (libkrun) and 29% to 81% (argo-cd UI, where
ctags parses no `.tsx`). Most of the remainder is ctags' package and impl
entries, which are not declarations here.

Calls by provenance, after the Rust standard-method list:

| Corpus | Extracted | Inferred | Ambiguous |
| --- | --- | --- | --- |
| Python 3.15 | 174,946 | 52,387 | 42,859 |
| argo-cd UI | 615 | 24 | 66 |
| libkrun | 1,346 | 557 | 394 |

Python's extracted calls rose because class attributes (`x = make()`) are
now nodes that own their calls.

## Next

- **The client:** watch `.git`, extract, diff against the last ingested
  extraction, then send changed and removed files with the head as base, or
  a full extraction on conflict.
- **Type-informed resolution** where it pays: receiver types from
  annotations (Python, TypeScript) and `let` bindings (Rust) would turn
  many inferred method calls into extracted ones.
- **Per-file parse caching** by content hash, so incremental extractions
  re-parse only changed files.
- **Calls through interfaces** are done for Go (2026-11-27; see
  `docs/decisions/extraction-coverage.md`, "Calls through interfaces").
  They were needed beyond `implements`: `graph_affected` on most of the
  extraction code listed no tests, because every extractor test reaches it
  through `extract.Extractor`. Other languages are not done.
