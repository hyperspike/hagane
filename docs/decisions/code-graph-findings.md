# Decision: lint and SAST findings in the code graph

Status: accepted in part, 2026-12-20. Built: option 2, SARIF import
(`internal/findings`, migration 00058): `codeboard client findings upload`,
the `UploadFindings` RPC, the `code_findings` table, `graph_findings`,
findings as a todo source (`todos.md`), findings in `graph_node`,
`graph_affected`, `graph_report` and `graph_diff` for writers, history
(migration 00059), the style opt-in (migration 00060), and option 1's Go
analysers in the client (`internal/analyze`). Not built: tree-sitter rules
for other languages and graph rules. See "What was built".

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

- **The client's Go analysers** (`internal/analyze`, tool `codeboard-go`,
  version 1). They run on the packages the Go extractor parses and
  type-checks, after a sync that ingests a commit in a repository whose
  `.codeboard/config` says `analyze = on` (`CODEBOARD_CLIENT_ANALYZE=off`
  vetoes it), or by `codeboard client findings analyze [--upload]`. The
  upload goes through `UploadFindings` like any tool's, so it replaces
  the branch's previous ones and logs what it introduced and fixed; a
  failure is logged and never fails the sync. A small driver runs each
  pass and what it requires, with facts kept within the package.
  - The extractor gives every import outside the repository, the
    standard library included, an empty package, so only passes that
    report nothing when a type is unknown are used: vet's assign, bools,
    ifaceassert, nilfunc, shift, structtag and unreachable. The SSA
    passes (nilness, unusedwrite) are left out, because building SSA
    fails for a whole package as soon as one composite literal has an
    unknown type, like `&tls.Config{}`. stringintconv is left out because
    it panicked on unknown types in most packages tried. printf, copylock,
    lostcancel and the like need the standard library's types and would
    find nothing. staticcheck was not added.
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
  - Measured on 2026-12-20: 1.2 seconds for this repository's 105
    packages, and 0.8 seconds for golang.org/x/tools' 331. It adds 299
    KB to an 82 MB stripped binary. This repository has no findings,
    since CI already runs vet and gosec. pgx and x/tools have 6 between
    them, all real patterns: three where pgx turns off verification for
    `sslmode=require`, and three that run a shell over a script built at
    runtime.
  - Not built: tree-sitter query rules for other languages, and graph
    rules (a path from a handler to SQL not written with sqlc).

## Open questions

- Whether to give the extractor the standard library's types (embedded
  export data, or `GOROOT` when present), which would let printf,
  copylock, lostcancel, nilness and staticcheck run.
- Whether gosec's rules are reachable as analyzers, or whether its value
  is reached through SARIF import only.
- Whether a finding can become a memory (for example "this rule is a
  known false positive here"). That would go through the usual
  unverified, then approved, trust path, never automatically.
