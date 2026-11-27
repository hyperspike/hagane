# Decision: lint and SAST findings in the code graph

Status: proposed, 2026-11-27. Nothing is built.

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

## Open questions

- Which vet and staticcheck analyzers to run by default, and what they
  add to the client binary and to extraction time on large repositories.
- Whether gosec's rules are reachable as analyzers, or whether its value
  is reached through SARIF import only.
- Retention: findings per commit or only per branch head. `graph_diff`
  over a range needs either history (like the ingest change log) or two
  uploads.
- Whether a finding can become a memory (for example "this rule is a
  known false positive here"). That would go through the usual
  unverified, then approved, trust path, never automatically.
