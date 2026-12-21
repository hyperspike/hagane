# Decision: pull request impact

Status: accepted, 2026-11-27. Code: `internal/codegraph/impact.go`
(`graph_impact`), `internal/client/prs.go` and `internal/client/github.go`
(`pr_list`, `pr_impact`, `pr_triage` in the local MCP server).

graphify's `list_prs`, `get_pr_impact` and `triage_prs` read pull requests
through the `gh` CLI and add a "blast radius": the number of nodes and
communities in the changed files, found by path matching. Its `triage_prs`
leaves the ranking to the agent. Codeboard splits the work by where the
data lives.

## Decisions

- **GitHub stays on the client.** The local MCP server calls GitHub's API
  itself: GraphQL for pull requests with their review decision and check
  rollup, REST for a pull request's files (paginated, up to GitHub's
  3,000, with the old path of renames). The Codeboard server never talks
  to GitHub and never sees the token.
  - **Not through `gh`,** as graphify does: the module never executes
    programs (`git-library.md`, `TestNoProcessExecution`).
  - **The token** comes from `GH_TOKEN` or `GITHUB_TOKEN`, as `gh` and
    GitHub Actions set them; `export GH_TOKEN=$(gh auth token)` reuses a
    `gh` login. The repository is `origin`'s, read with go-git, or
    `github_repo` on each call. `GITHUB_API_URL` selects GitHub
    Enterprise.
  - The tools appear only with a token and a GitHub `origin`. Other
    hosts (GitLab, Gitea) are not supported, as in graphify.
- **Statuses follow graphify,** first match wins: `WRONG-BASE`, `CI-FAIL`
  (a failed, cancelled or timed-out check), `CHANGES-REQ`, `DRAFT`,
  `STALE` (not updated for 14 days), `PENDING` (checks running),
  `APPROVED`, `READY`.
- **`graph_impact` on the server** takes a base branch and either the
  change's head branch or its files.
  - **By graph:** when the head branch has a graph (someone synced it),
    the changed declarations are those `graph_diff` reports changed or
    removed, plus the sources of rewired edges. Added declarations have
    no dependents yet.
  - **By file:** otherwise every declaration in a changed file counts,
    plus the Go packages containing those files, as graphify counts.
    Paths base has no nodes for are counted as unmatched.
  - **Dependents:** a breadth-first walk backwards along dependency edges
    (`DependencyKinds`, as `graph_affected`), one query per level, up to
    `depth` (default 2). Nodes in the changed files are part of the
    change, not dependents. The walk stops at 5,000 nodes.
  - **Reported:** changed declarations (most-connected first), dependents
    by file, **the test files among the dependents** (the tests to run),
    and the communities touched, with how many changed and dependent
    nodes each has.
- **`pr_impact`** fetches one pull request and its files, and calls
  `graph_impact` with its base, head and files through the proxy, so
  scope and repository default as for other tools.
- **`pr_triage` ranks, rather than asking the agent to.** It drops stale
  pull requests and those against another base, attaches each one's
  impact (four at a time), and orders by status, then by dependents
  (blast radius), then oldest first.
- **Architecture diagrams, on request** (2026-12-21,
  `module-diff-diagram.md`): with `diagram: true`, `pr_impact` and
  `pr_triage` add the pull request's module diagram from `graph_diff`,
  with the rule violations it introduces or fixes. The tools stay
  read-only and post nothing.
- **Rule violations without a diagram** (2026-12-21): when the head branch
  is synced and has rules, `graph_impact`, and so each pull request's
  `impact`, carries `rules`, the violations it introduces and fixes.
- **Results are marked untrusted:** titles, branch names and authors come
  from whoever opened the pull request.

## Consequences

- **By-file impact overstates.** A one-line fix in a large file counts
  every declaration in it. The result says so and suggests syncing the
  branch; `graph_impact` with `head` is exact at declaration level.
- **Line-level impact** (which declarations a hunk touches) needs the
  file text at both commits, which the server does not hold
  (`source-on-server.md`).
- **A GitHub token on the developer's machine** is needed for these three
  tools only. Without one the rest of the client works and the tools are
  not offered. `pr_list` reads the 100 most recently updated open pull
  requests at most.
