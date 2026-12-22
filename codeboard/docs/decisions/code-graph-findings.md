# Decision: lint and SAST findings in the code graph

Status: accepted in part, 2026-12-20. Built: option 2, SARIF import
(`internal/findings`, migration 00058): `codeboard client findings upload`,
the `UploadFindings` RPC, the `code_findings` table, `graph_findings`,
findings as a todo source (`todos.md`), findings in `graph_node`,
`graph_affected`, `graph_report` and `graph_diff` for writers, history
(migration 00059), the style opt-in (migration 00060), and option 1's Go
analysers in the client (`internal/analyze`) with the standard library's
types (and third-party types from the module cache), tree-sitter security
rules for other languages, and graph rules. See "What was built".

## Context

The graph knows how code fits together, but not what is wrong with it.
Repositories already run linters and static application security testing
(SAST) in CI. This one runs gosec through golangci-lint, and checkov over
its Dockerfiles, workflows and Helm chart. Those findings sit in CI logs,
where agents never see them.

Attached to graph nodes, findings become navigable:

- "What is flagged in what this change touches?" through `graph_affected`.
- Hotspots per community in `graph_report`.
- Findings introduced or fixed between two commits through `graph_diff`.
- A finding is also a starting point for `graph_query`.

## Constraints

These are the constraints from `extraction-coverage.md`, applied to
findings:

- **No source on the server** (`code-embeddings.md`). A finding carries a
  tool, rule id, severity, path, line range and message, never a code
  snippet. Tool messages that quote code are truncated and pass through
  credential redaction. `source-on-server.md` is accepted; once it is
  built, this constraint relaxes along with it for scopes in `full` mode.
- **Determinism.** Findings computed by the client depend only on file
  contents, paths and pinned analyzer versions. The analyzer set gets its
  own version, like `extract.Version`, so a change in the analyzers forces
  a full re-analysis rather than a mix of old and new results.
- **A static `CGO_ENABLED=0` client that runs no external binaries.** This
  is the same reason ctags was rejected.

## Options

1. **In-process analyzers in the client, during extraction.**
   - **Go:** the extractor already type-checks every package. The
     `go/analysis` passes can be driven directly on those packages, since
     `analysis.Pass` is a plain struct. Candidates are vet's passes
     (`golang.org/x/tools`, BSD-3) and staticcheck's analyzers
     (`honnef.co/go/tools`, MIT). gosec (Apache-2.0) has its own runner;
     check whether its current release exposes `go/analysis` analyzers.
     The added cost is analysis time only, not loading.
   - **Other languages:** a small rule set written as tree-sitter queries
     over the trees the extractors already parse. These are pattern rules
     only, such as SQL built by string concatenation, `eval` or shell
     execution with a non-constant argument, or disabled TLS verification.
   - **Graph rules,** which only Codeboard can run. Examples: a path from
     an HTTP handler, or from an environment variable read, to a
     non-sqlc SQL call; a secret-named variable configured in Compose but
     read nowhere.
2. **SARIF import from CI.** A CI step uploads the SARIF that existing
   tools already produce (gosec, semgrep, CodeQL, checkov, trivy). The
   client command would be something like
   `codeboard graph findings upload --sarif out.sarif --commit <sha>`.
   - It covers any language and any tool, and adds nothing to the client
     binary.
   - It is not deterministic from repository contents. Findings are keyed
     by commit and tool, and are replaced per tool and commit.
3. **Analyzers on the server.** This needs source on the server. It
   belongs to `source-on-server.md` and is not considered further here.

**Recommendation:** start with option 2, because it is the cheapest and
reuses what CI already runs. Then add the Go passes from option 1 behind
an opt-in client flag, and measure their time and binary size on this
repository. Tree-sitter query rules and graph rules come later.

## Model

- **Findings are not graph nodes.** As nodes they would distort degrees,
  communities and hubs, and churn on every push. They go in a
  `code_findings` table with forced RLS and the same scope as the graph.
  Its columns:
  - graph, branch and commit;
  - path, line range and the innermost declaration's key, mapped like
    cross-language line fragments;
  - tool and tool version, rule id, severity and category (security,
    correctness or style);
  - message;
  - a stable fingerprint (SARIF `partialFingerprints`, else rule, node key
    and a normalized message) for first-seen tracking and diffs.
- **Replace by file and tool.** A client-computed finding goes away when
  its file is re-extracted. An imported finding goes away when the next
  upload for the same tool and branch arrives.
- **Suppressions are the tools' own:** `//nolint`, `#nosec`, and SARIF
  `suppressions`. A suppressed finding is stored as suppressed, not
  dropped, so that `graph_diff` does not report it as fixed.
- **Lint is noisy.** Security and correctness categories are on by
  default. Style findings are stored only when a scope opts in.

## MCP surface

- **`graph_findings`:** filter by scope, path, node, rule, tool, severity
  and category, with counts per rule.
- **Existing tools:** `graph_node` lists a node's findings. `graph_report`
  adds counts and the communities with the most security findings.
  `graph_diff` adds findings introduced and fixed. `graph_affected` can
  rank affected nodes that have findings first.

## Security

- **A findings table is a map of the repository's weaknesses.** Reading
  it may need more than graph read access, such as a maintainer grant or
  a dedicated permission. That needs adversarial tests in
  `integration/security/`.
- **Messages are untrusted data.** SARIF is attacker-influenced, for
  example through a crafted rule message in a forked pull request's CI
  run. Messages are length-capped and redacted, and MCP results mark them
  as data, as memories are.
- **SARIF upload limits:** 32 MiB per upload and 50,000 results. Only
  locations inside the repository are kept.

## What was built

- **The client parses, the server distrusts.** The client reads SARIF
  (`findings.ParseSARIF`) because only it knows the repository root: file
  URIs and `originalUriBaseIds` become repository-relative paths, and a
  result outside the repository, without a location or rule, or of level
  note without a security tag is skipped. The server checks every field
  again, rejects paths that are absolute or climb out, redacts and
  one-lines messages and caps them at 1,000 characters.
- **Categories.** A rule or result tagged `security`, a CWE, or carrying
  `security-severity` is security; any other error or warning is
  correctness; any other note is style.
- **Style is opt-in** (migration 00060). The client sends style findings;
  the server stores them only for a scope whose `scope_finding_style` row
  says so, and otherwise counts them as `style_skipped`. Like decision
  imports, it is the scope's own setting, not inherited, changed by a
  maintainer with a role on the scope itself through the portal's JSON
  API (`/api/scope/finding-style`, a browser session with CSRF, not a
  bearer token) or by the operator (`codeboard scope findings --scope S
  --style on|off`), and audited. Agents read findings but cannot turn
  style on. Turning it off deletes the scope's stored style findings
  without logging them as fixed. Style findings count towards the 50,000
  per upload.
- **Fingerprints.** The tool's `partialFingerprints` (else
  `fingerprints`), every pair in key order, hashed with the tool and rule.
  Without one, the rule, the declaration the finding is in (else its
  file) and the message with its numbers taken out. A finding that moves
  within its function keeps its key; the first 128 bits of SHA-256, as 32
  hex digits.
- **Declarations.** Each finding is mapped to the innermost declaration
  of the branch's graph containing its start line (smallest span, then
  key), as the graph is at upload.
- **Replacement.** An upload replaces the branch's findings from each tool
  it names, and leaves other tools' alone. Suppressed results are stored,
  marked, and left out of listings unless asked for. Dropping the
  branch's graph drops its findings.
- **Access.** Only writers of the scope read findings (forced RLS: select,
  insert as oneself and delete need rank 2; rows never change in place).
  Readers of the graph cannot see them, nor can a todo check run as a
  reader: it says `unavailable`. `integration/security/findings_test.go`
  tries the forgeries.
- **`graph_findings`** lists a branch's findings, errors first, filtered by
  path (a file or directory), node, rule, tool, severity or category, with
  counts per tool and rule, under an `UNTRUSTED DATA` notice. Each
  finding's `key` (tool and fingerprint) is what `todo_create` cites.

- **In the other graph tools**, for writers only and computed per call:
  `graph_node` lists the findings inside the node (a file: the whole
  file; a declaration: its lines, so a struct or class holds its
  methods'), `graph_affected` those in the node and its dependents, and
  `graph_report` adds counts, the top rules, the declarations with the
  most and the hotspots that hold some (in Markdown, a `## Findings`
  section before the questions). Each lists at most 20, with the total,
  under `findings_note`. The stored report, which `GRAPH_REPORT.md` and
  every reader get, never has them: it is shared, and an upload does not
  change it. A reader, or another scope's member, gets no `findings` key
  and no error.

- **History** (migration 00059). Each upload is logged per tool:
  `code_finding_uploads` with its commit and counts, and
  `code_finding_changes` with the findings it introduced and fixed
  compared with the tool's previous upload on the branch, their details
  copied so a fixed finding can still be shown. A tool's first upload on
  a branch is its baseline and introduces nothing. A finding's
  `first_seen_commit` carries over while it stays (for findings stored
  before 00059, from the first upload after). The log keeps a tool's last
  100 uploads per branch, is writer-only like the findings, never changes
  in place, and goes with the branch's graph.
- **`graph_diff`** adds `findings`: introduced and fixed (at most 50 each,
  most severe first, with totals), the tools compared and those not.
  Between branches it compares the findings each holds, for the tools
  that uploaded to both. Since a commit, each tool's base is its last
  upload at that commit or one ingested before it, and the changes logged
  after it are netted: introduced then fixed again is neither, and each
  listed change names the upload commit that made it. A tool with no
  such upload, as when the commit is older than its kept history, is
  `not_compared` with the reason. Suppressed findings are neither
  introduced nor fixed.
- **Baselines** (2026-12-21, `docs/roadmap/archify-gaps.md`, section 4).
  - `graph_findings` takes `baseline`: a branch, or `""` for main. Each
    listed finding gains `in_baseline`, and `new` counts the branch's
    unsuppressed findings the baseline lacks. Only tools that uploaded
    to both branches count; the others are `not_compared`.
  - `codeboard client check --base main` fails CI only on new findings.
    It reads the same comparison uncapped, so filtering by level and
    category sees every introduced finding. A reader's check lists no
    findings and says so.

- **The client's Go analysers** (`internal/analyze`, tool `codeboard-go`,
  version 2). They run on the packages the Go extractor parses and
  type-checks, after a sync that ingests a commit in a repository whose
  `.codeboard/config` says `analyze = on` (`CODEBOARD_CLIENT_ANALYZE=off`
  vetoes it), or by `codeboard client findings analyze [--upload]`. The
  upload goes through `UploadFindings` like any tool's, so it replaces
  the branch's previous ones and logs what it introduced and fixed; a
  failure is logged and never fails the sync. A small driver runs each
  pass and what it requires, with facts kept within the package.
  - The extractor knows the standard library's types (embedded export
    data, `code-extraction.md`). For analysis only, required modules'
    types come from the Go module cache (`GOMODCACHE`, else GOPATH's,
    each also from `go env -w`'s file, else `~/go/pkg/mod`; found without
    running the go command, and `CODEBOARD_CLIENT_ANALYZE_DEPS=off` turns
    it off). A module is read only when the cache's `.ziphash` of it is
    the hash the repository's `go.sum` records, so every machine that
    has it reads the same source; versions are the importing module's
    `go.mod` requirements and replacements, or its `vendor` directory.
    Dependency packages are type-checked without function bodies or
    test files, with the same fixed build context. Nothing is fetched:
    a module that is missing (or whose hash differs) stays an empty
    package, with one warning. The graph never uses these types, so it
    does not depend on what a machine has cached; findings do, so two
    machines with different caches can disagree about a finding that
    touches a missing module, and the next upload says it was
    introduced or fixed.
  - Other imports are empty packages. Before vet's passes run, every expression
    go/types could not check is given an invalid type (passes read
    `TypesInfo.Types[e].Type` and would dereference nil), and a
    diagnostic whose expression touches a type that is or contains an
    invalid one is dropped, so an unknown type means silence, not a
    false finding. On this repository 164 `errorsas` reports were
    dropped that way, all on targets of third-party error types.
  - The passes: vet's appends, assign, atomic, bools, copylocks, defers,
    directive, errorsas, hostport, httpresponse, ifaceassert,
    lostcancel, nilfunc, printf, shift, sigchanyzer, slog, stdmethods,
    stringintconv, structtag, testinggoroutine, tests, timeformat,
    unmarshal, unreachable, unsafeptr, unusedresult and waitgroup; and
    gopls's deepequalerrors, nilness, reflectvaluecompare, sortslice and
    sqlrowserr. nilness runs on SSA built without the bodies of the
    functions (and initialisers of package variables) that touch unknown
    types, since go/ssa fails for a whole package when it meets one.
    printf fails in about a quarter of packages with unknown types (its
    interface search requires well-typed code) and sigchanyzer in a few;
    the driver skips a pass where it panics, with a warning.
  - Left out: unusedwrite (unknown code may read the field), the passes
    that read non-Go files (asmdecl, buildtag, cgocall, framepointer) or
    the module's Go version (stdversion, loopclosure), composite (a
    style check), and staticcheck (a large dependency; not tried).
  - Codeboard's own security rules read syntax and a file's imports, so
    they hold without those types: `tls-insecure-skip-verify` (error),
    `sql-string-built` (a statement literal joined with `+` or
    `fmt.Sprintf` to non-constant values, passed to `Query`, `Exec` or
    `Prepare` and their `Context` forms) and `shell-command-built`
    (`exec.Command` of a shell with `-c` and a non-constant script). They
    skip test files, as gosec does by default. All analysers skip
    generated files.
  - `//nolint`, `//nolint:<rule>`, `//nolint:govet` (or `gosec` for the
    security rules) and `#nosec` on the finding's line mark it suppressed.
  - Measured on 2026-12-21: 2.1 seconds for this repository's 109
    packages (1.2 with version 1's seven passes), 2.0 for
    golang.org/x/tools' 331, 1.5 for pgx's 40. The standard library's
    Findings, all real: one here
    (`nilness`: a `nil` check that cannot fail, as a `break` leaves the
    switch before the variable is set), five in x/tools (a deliberate
    nil type assertion, two `reflect.DeepEqual` on errors in tests, two
    shell scripts built at runtime) and pgx's four (three where it turns
    off verification for `sslmode=require`, one shell script); one TLS
    setting in go-git; none in client_golang or the MCP Go SDK.
- **The client's rules for other languages** (`internal/analyze/source.go`
  and `src_*.go`, tool `codeboard-source`, version 1), run in the same
  analysis on the commit's Python, JavaScript and TypeScript, Java,
  Kotlin, C#, Rust and shell files. tree-sitter here has no query engine
  (the grammars run as WebAssembly and return flattened trees), so each
  rule is Go code matching the tree.
  - Rules, all category security: `tls-insecure-skip-verify` (error;
    `verify=False`, `rejectUnauthorized: false`,
    `NODE_TLS_REJECT_UNAUTHORIZED = "0"`, an empty `checkServerTrusted`,
    hostname verifiers and certificate callbacks that return true,
    `danger_accept_invalid_certs(true)`), `sql-string-built` (a literal
    that reads as SQL, joined or interpolated with non-constant values,
    passed to the usual query calls; tagged templates like sql`...` are
    safe), `shell-command-built` (`shell=True`, `os.system`,
    `child_process.exec` bound by require or import, `Runtime.exec`,
    `ProcessBuilder("sh", "-c", ...)`), `code-eval` (`eval`, `exec`,
    `new Function`, shell `eval "$var"`), `unsafe-deserialization`
    (PyYAML without a safe loader, pickle and its kin) and
    `pipe-to-shell` (`curl ... | sh`).
  - Constant means a literal without holes, constants joined, a ternary
    of constants, or an ALL_CAPS name; Python resolves callees through
    the file's imports, so a parameter called `yaml` is not the module.
    Test files (each language's conventions), generated, minified and
    `.min.` files, and Gradle and Maven wrappers are skipped.
  - Suppression, on the finding's first or last line (or
    `eslint-disable-next-line` above it): `nosec`, `NOSONAR`, bare
    `nolint`, `noqa` or `eslint-disable-line`, or naming the rule (its id,
    `codeboard`, or Ruff's, Bandit's, Pylint's or ESLint's name for it).
  - Measured on 2026-12-21 over about 33,000 files (node_modules trees,
    Ansible and other virtualenvs, grafana, gitea, argo-cd, OpenRA,
    libkrun): six false-positive patterns found and fixed; about 290
    findings remain, each matching what its rule says, most of them
    deliberate (`code-eval` in template compilers is about 190). On this
    repository: one, an `eval "$var=$pw"` in a dev script; 0.15 seconds
    for 52 files.
- **Graph rules** (`internal/analyze/graph.go`, tool `codeboard-graph`,
  version 3), over the commit's whole extraction across languages (a
  sync passes the one it just made; `findings analyze` extracts again).
  Entry points come in four classes, most exposed first:
  1. requests: HTTP routes (the handlers they call), the implementations
     of protobuf rpcs and OpenAPI operations, and MCP tools;
  2. consumers (`consumer` nodes): queue, topic and event handlers and
     Kubernetes controllers;
  3. schedules (`schedule` nodes), and program commands that a
     Kubernetes CronJob runs;
  4. program commands (`command` nodes).

  None of them may be in tests. The extractors' nodes and the
  frameworks they recognise are described in `code-graph-entry-points.md`.
  A breadth-first walk over `calls`, `invokes` and `indirect_call`
  edges, between functions and methods that are neither tests nor
  generated, runs once per class in that order. So a reached function
  keeps the chain from the most exposed class that reaches it, and
  within that class the shortest chain from the nearest entry, in key
  order, the same on every run. Code that both a route and a nightly job
  reach is reported as reached from the route. Messages name the entry
  ("reached from consumer orders (nats): onOrder → …") and show the
  chain, shortened past six steps. A program's `main` is not an entry,
  because it reaches everything and would add only noise.
  - `entry-reaches-<rule>` for `sql-string-built`, `shell-command-built`,
    `code-eval` and `unsafe-deserialization`: the commit's own finding of
    that rule (Go or source, not suppressed), inside a function an entry
    reaches, again at its level, with the chain. The finding says what
    is wrong; this one says what leads to it.
  - `entry-reaches-raw-sql` (security, warning), only in a repository
    with an `sqlc.yaml`, `sqlc.yml` or `sqlc.json`: a reached function
    whose own SQL names a table or view, so it bypasses the generated
    queries. Without sqlc, hand-written SQL is how a repository works
    and is not reported.
  - `secret-configured-unread` (correctness, warning): a secret-named
    variable (`PASSWORD`, `SECRET`, `TOKEN`, `API_KEY`, ...) that
    deployment configuration sets but no code reads, with the read name
    within two edits when there is one (a misspelling). Configuration
    means compose, Kubernetes, Helm, dotenv files and Dockerfiles, not
    CI workflows (their variables are for actions and tools), tests or
    scripts. A configuring node counts only when it also sets a variable
    the code does read, so a database image's `POSTGRES_PASSWORD` is not
    reported.
  - Measured on 2026-12-21: this repository has eight
    `entry-reaches-raw-sql` findings, all real: portal sessions, login
    states, `IsOrgOwner`, vector search and semantic graph search write
    parameterised SQL by hand. owncast (sqlc) has eight of the same kind.
    forgejo has seven `entry-reaches-sql-string-built` (table names
    formatted into statements, reached from API routes) and memos 73
    (WHERE clauses joined from fragments, reached from its rpcs). The
    first secret rule, before CI workflows, tests and scripts were left
    out, reported argo-cd's registry and signing tokens, owncast's
    `GH_TOKEN` and a memos test's `t.Setenv`; after, it reported nothing
    on those or on 16 other repositories with compose files.
- Third-party types, measured on 2026-12-21 with this machine's module
  cache: 616 dependency packages type-checked for this repository, 1.2
  seconds more (3.3 in all); printf then fails in no package (24
  before) and SSA in one (6). New findings, all real: one in go-git's
  tests (`from == nil && to == nil` after both were checked), two in
  forgejo (`err` checked again after nothing set it). A first version
  counted a named struct with a field of unknown type as unknown, which
  made most of a package unknown; named structs and interfaces now
  count as known, and only the use of the unknown field is.
- The whole analysis of this repository took 2.1 seconds with the Go and
  source tools and no module cache; with the cache and the graph rules
  (on the sync's extraction), about 3.5. `findings analyze`, which
  extracts the commit again, took 7.1. The binary grew 2.4 MB (82.0 to
  84.5 MB stripped) for the embedded types, the added passes and the
  source rules.
- With the other entry points (version 2), measured on 2026-12-21:
  forgejo gains three findings, from its urfave/cli `recreate-table`
  command, which formats table names into `ALTER TABLE`. cloudnative-pg's
  14 reconcilers and argo-cd's informers and reconcilers add no
  findings. This repository, owncast and memos are unchanged.
- **Data flow** (graph rules version 3, `internal/analyze/flow.go`). A
  reached finding now says whether the entry's input reaches the value
  at its line, not only the function.
  - **Function summaries.** The Go analysis (`goflow.go`, by `go/types`
    object) and the source analysis (`srcflow.go`, by name, for Python,
    JavaScript and TypeScript, Java and Kotlin) summarise each function:
    - its parameters, the receiver (Go's, `self`, `cls`, `this`) left
      out;
    - for each call, which parameters each argument derives from, by
      position (and by keyword in Python and Kotlin);
    - for each finding of a reachable rule, which parameters the reported
      value derives from (the query or script argument; for a call such
      as `pickle.loads(x)`, its arguments).
  - **Derivation.** Within a function it is flow-insensitive: a
    variable assigned from an expression that mentions a parameter or
    such a variable derives from it, and so do loop variables and
    destructured names.
    - A builder's or list's own writes fill it: `WriteString`, `append`,
      `push`, `add`, `put` and the like.
    - In Go, a pointer passed to a call fills from the call's other
      arguments, and from a decoder's or binder's receiver
      (`json.NewDecoder(r.Body).Decode(&v)`, gin's `ShouldBindJSON`).
    - Other methods do not fill their object. An xorm session that a
      table name was passed to does not taint what it then reads from
      the database: that is what the first measurement on forgejo
      reported falsely.
    - A Flask or Quart module's imported `request` counts as an input of
      the handler that reads it.
  - **The walk.** Every parameter of an entry's handler holds the
    entry's input (the request, the message, the command's arguments).
    The graph rules walk `calls`, `invokes` and `indirect_call` edges,
    class by class as for reach, carrying which parameter holds it. A
    call edge from F to G passes it to G's parameter j when one of F's
    calls named like G passes, at position j (or by G's parameter name),
    an argument derived from the parameter holding it. Arguments past
    G's last parameter go to the last (variadics). Edges carry no
    argument lists, and the extractors keep one edge per caller and
    callee, so calls are matched by the callee's name, not by line.
  - **Messages.** A finding whose value derives from a parameter that
    holds input is reported at level error, with the flow and the
    parameter at each step: "input flows to it from route /items:
    items(r) → list(t)". One whose function has a summary but no input
    reaching it keeps its level and says "reached from …, but no
    entry's input was seen to flow to it". Without a summary (C#, Rust,
    shell, or a function the summaries could not map to a node) the
    message is version 2's.
  - **Limits.**
    - Input carried between functions in fields, globals, channels,
      closures returned to the caller or the database is not followed:
      a handler that stores a value on its receiver and a method that
      reads it are not joined.
    - An inline handler (an entry whose handler is a function literal)
      has no node, so every parameter of the functions it calls is taken
      as input.
    - Names stand for one variable throughout a function in the source
      languages, so a shadowed name derives from both.
    - Sanitisers are not known: an input checked against an allow-list,
      or converted to a number, still flows.
  - **Measured on 2026-12-21:**
    - forgejo: one of its ten reached findings has a flow, from
      `recreate-table`'s arguments, which choose the tables whose names
      `renameTable` formats into `ALTER TABLE`. The other nine are table
      and sequence names the code or the database supplies.
    - memos: none of its 73 has a flow. Each joins constant `WHERE` or
      `SET` fragments and passes the values as parameters, so the rule
      now separates them from real injections.
    - This repository and owncast have no reached findings of those
      rules.

## Open questions

- Whether `code-eval` and `unsafe-deserialization` should be level note:
  most of what they find is deliberate.
- Whether the server should serve dependency source it already fetched
  (`reference-graphs.md`) to clients that lack a module, so every
  client analyses with the same types.
- Whether gosec's rules are reachable as analyzers, or whether its value
  is reached through SARIF import only.
- Whether a finding can become a memory (for example "this rule is a
  known false positive here"). That would go through the usual
  unverified, then approved, trust path, never automatically.
