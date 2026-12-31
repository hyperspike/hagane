# Spike 3: page-shaped gitdb RPCs (2026-12-20)

**Question:** which gitdb calls does each code page need, and how fast are they on single-node gitdb? The pages are the repo home, tree, blob, commit, compare, PR files and blame. The answer sets gitdb M5.R3's RPCs and the latency budgets in M5's exit criteria.

**Answer:** three new gitdb RPCs and seven forge operations, measured on two real repos.
- The three RPCs make up `ViewService`: `GetTreeView`, `GetBlobView` and `GetCompareView`. Every other page is one or two existing calls.
- The seven forge operations were added to the spec-toolchain spike.
- Every page fits in one round trip from the forge to gitdb, with the PR files page as two.
- On llama.cpp (11,711 commits) every page is under 250 ms cold and under 180 ms warm at p95.
- Getting there took three things:
  - a fix to how gitdb finds a directory's last commits;
  - a correctness fix to that same code, for a bug that predates the spike;
  - running git without Apple's `/usr/bin/git` shim, which roughly doubles the cost of each spawn.

The code is in two places:
- **gitdb:** commit `9c48724` on main, shared with [spike 4](../merge-queue/README.md).
- **Hagane:** the `code` tag in [spec-toolchain](../spec-toolchain/README.md).

## Pages, operations and RPCs

| Page | Forge operation | gitdb calls | Cache |
|---|---|---|---|
| Repo home | `getTree` with `count_commits` | `ViewService.GetTreeView` | by generation |
| Tree | `getTree?path=` | `GetTreeView` | by generation |
| Blob | `getBlob` | `ViewService.GetBlobView` | by generation |
| Raw file | `getRawBlob` | `BlobService.GetBlob`, streamed | by generation |
| Commit | `getCommit` | `GetCommit` ∥ `CommitDiff` | immutable |
| Compare, PR overview | `compareCommits` with `mergeable` | `ViewService.GetCompareView` | by generation |
| PR files | `listCompareFiles` | `CompareDiff` for the page's paths | immutable |
| Blame | `getBlame` | `BlameService.Blame` | by generation |

- **`GetTreeView`** returns:
  - the commit and one page of entries, directories first;
  - each entry's last commit, with the commits deduplicated into one list;
  - the README: `README.md`, then `README`, then `README.*`, up to 512 KiB;
  - and, if asked, the number of commits that change the path, capped at 100,000.

  Each of these can be skipped. Inside gitdb they run in parallel.
- **`GetBlobView`** returns:
  - the content, up to 1 MiB by default and 4 MiB at most;
  - whether the file is binary;
  - its line count;
  - a language guessed from the extension;
  - its last commit.
- **`GetCompareView`** returns:
  - the merge base, and how far head is ahead of and behind base;
  - up to 250 commits;
  - the file list with stats;
  - optionally, whether head merges cleanly.

  So the PR overview is one call. Its result includes `diff_base_id`, the commit the diff is taken against, which is the merge base for a three-dot compare. The SPA then pages patches with `listCompareFiles(base_id, head_id)`. Both are commit ids, so those pages are immutable.
- **Fine-grained alternative:** the repo home could be built from the R2 reads alone (`ListTree`, `LastCommitForPaths`, `GetBlob`, `CountCommits`). Measured below, that costs 2–3× as much because the calls run in sequence, which is why the composite RPCs exist.

### The forge side

The operations are in `spec/paths/code-*.yaml` and `spec/components/code.yaml`. All are `repo.contents.read`, `x-surface: both` and `x-agent: allow`, so all seven become MCP tools.

The handlers are in `internal/server/code.go`, against a `Git` interface with one method per gitdb call shape. `FakeGit` in `fakegit.go` implements it for the tests. The design choices:
- **Paths** are query parameters, not path segments. The spec's pattern refuses a leading or trailing `/`, and the handler refuses `.`, `..` and empty components. That keeps escaped slashes out of routing (the same lesson spike 2 learned about branch names).
- **Content** is UTF-8, or base64 with `encoding: base64` for a binary file or invalid UTF-8. A tree entry whose name isn't UTF-8 also carries `path_raw` (bytes), because git paths are bytes.
- **`getRawBlob`** is `application/octet-stream` with `Content-Disposition: attachment`, `Content-Security-Policy: sandbox; default-src 'none'` and `nosniff`, so a committed HTML file can't run as the forge's origin. Serving raw content from a separate origin is the production answer (architecture §7); these headers are the floor.
- **Caching** is designed into the operations, because most code-page views are repeats.
  - A read that names a branch or tag gets `ETag: "g<generation>.<digest of the request>"` and `Cache-Control: private, no-cache`. To revalidate, the handler reads the repo's generation from PostgreSQL and answers 304 if it still matches, with no gitdb call. The forge already has the generation from the ref event stream.
  - A read that names only commit ids gets `"c.<digest>"` and `private, max-age=31536000, immutable`, and is revalidated without even the PostgreSQL read.
  - Both are `private`, since what a caller may see depends on who they are. Authorization still runs first: a 304 is only sent after the visibility check.
  - The SPA pins a page to a commit: it reads `commit_id` from the first answer and uses that id for the next pages and the files it opens, so everything after the first view is immutable.
- **Paging** uses the usual opaque cursor. The tree page holds an offset, as gitdb's does. The SPA passes `commit_id` so that a push between pages can't shift them.

Tests (`internal/server/code_test.go`) check every response against the spec, as all of spike 2's do. They cover:
- the repo home;
- ETag and 304 by generation;
- a push moving the generation;
- immutable reads and their revalidation;
- tree paging;
- subdirectories, text and binary blobs, and the raw headers;
- the commit, compare and PR-files pages, including paging;
- blame;
- an agent reading, a caller who can't see the repo getting 404, and anonymous access to a public repo;
- eight error cases: `..`, a leading `/`, the wrong object type, an unknown ref, a short commit id, an inverted blame range, and a bad cursor.

Writing these tests exposed a gap in spike 2's validation errors: for a parameter, `field` was empty. It now names the parameter (`problem.go`).

## Measurements

The setup:
- single-node gitdb from `TestPageLatency`: one node, one router and Postgres in a container, on a laptop SSD;
- calls go through the router with a user's token;
- two repos: llama.cpp (11,711 commits, 58 entries at the root) and forge-operator (1,514 commits);
- each page is measured before and after `RunMaintenance(MaintCommitGraph)`;
- "cold" is the first call after the node restarts; "warm" is the p50 and p95 of 20 repeats.

**llama.cpp, with a commit-graph** (ms):

| Page | Cold | Warm p50 | Warm p95 |
|---|---|---|---|
| Repo home (`GetTreeView`, count) | 165 | 41 | 44 |
| Repo home, fine-grained (4 calls) | 260 | 131 | 135 |
| Tree `ggml/src` | 110 | 30 | 32 |
| Blob `src/llama-model.cpp` | 31 | 25 | 26 |
| Commit | 50 | 46 | 48 |
| Compare, 200 commits | 112 | 115 | 117 |
| PR overview (compare plus mergeable) | 111 | 116 | 116 |
| PR files, first 50 patches | 132 | 133 | 176 |
| Blame, 5,000 lines | 238 | 237 | 242 |

- **Without a commit-graph**, the llama.cpp repo home is 310 ms cold and 94 ms warm, and its tree page is 204 ms cold. So gitdb's maintenance needs to keep the commit-graph, with changed-path Bloom filters, current on busy repos.
- **forge-operator**, with a commit-graph, is under 135 ms cold for its repo home. Its other pages are under 60 ms, apart from the cold `internal/controller` tree at 256 ms. That directory's files were last changed long ago, so the walk for them goes deep, and the 300-commit bound saves little.
- **Warm tree and home pages** are served from the last-commit cache added in the spike. Their cold numbers are what a page costs after a push, when the cache is empty for the new commit.

### Latency budgets for M5's exit criteria

These are for a repo up to llama.cpp's size with a commit-graph, on single-node gitdb.

| Page | Cold | Warm p95 |
|---|---|---|
| Repo home | 400 ms | 100 ms |
| Tree | 400 ms | 100 ms |
| Blob | 100 ms | 50 ms |
| Commit | 150 ms | 100 ms |
| Compare, PR overview | 250 ms | 200 ms |
| PR files (50 patches) | 300 ms | 250 ms |
| Blame (5,000 lines) | 500 ms | 500 ms |

The budgets leave headroom of about 1.5–2× over what was measured. They are now in gitdb's M5.R3 as-built section, together with the test that measures them.

## Findings

1. **One spawn of git is the unit of cost.**
   - Each git process costs about 4 ms when the binary is run directly. Through Apple's `/usr/bin/git` shim it costs about 9.5 ms, which made the first measurements 50–100% slower than these: the llama.cpp repo home was 706 ms with the shim.
   - Linux has no shim, but the lesson holds: an RPC should spawn as few processes as it can, and run in parallel the ones it needs.
   - `GetTreeView` spawns 5–7 processes, mostly in parallel.
   - A long-lived `git cat-file --batch` per repo is the next step if the budgets tighten.
2. **The last-commit walk has to be bounded.**
   - `LastCommitForPaths` walked history once, limited to all the paths. Changed-path Bloom filters skip commits that change none of the paths, but at a big directory's root almost every commit changes one of them.
   - On llama.cpp the walk went 9,322 commits deep to reach the last change to `mypy.ini`, which took 494 ms.
   - Now the combined walk stops after 300 commits, which answered 26 of 58 root paths. Each remaining path gets its own walk, and there the Bloom filters do their job.
   - The result is about 40 ms for the walk and 165 ms for the whole cold repo home, down from 756 ms. (Part of that drop is the shim, finding 1.)
3. **The combined walk had a correctness bug, now fixed in gitdb.**
   - A walk limited to paths {p, q} decides which side of a merge to follow by looking at both paths together. Take a merge that kept main's p but changed q: it doesn't match either parent for {p, q}, so the walk goes down both sides. A newer change to p on the discarded side can then come out first, where `git log -1 -- p` would give the merge's main side.
   - gitdb had a guard for this, but the guard missed the case whenever that merge sat below another path's newer answer.
   - The fix checks each distinct answer for a merge between the start and that answer, and walks any path that crosses one on its own.
   - The repro is now the test `TestLastCommitAcrossDiscardingMerge`. It predates the spike: it would have shown wrong "last commit" lines on any repo with evil merges.
4. **Caching by generation makes repeat views nearly free.** Revalidating is one PostgreSQL read, and an immutable read needs nothing at all. Reloads, back-navigation and agents reading the same file twice all revalidate this way, so the forge pays for gitdb only when a push changed something.
5. **Blame is the slowest page and needs its own cost control.**
   - It costs 240 ms for 5,000 lines of a file with deep history.
   - `getBlame` takes a line range, and the SPA should ask for the visible window first.
   - gitdb's `Blame` caps its work. Incremental blame and caching blame per (commit, path) are the next levers.
6. **gitdb has no published Go client.** Its generated code is under `internal/`. Before the forge can call gitdb outside a spike, the generated packages need to move to an importable path, or into a separate module. *Resolved 2026-12-20:* gitdb publishes the separate module `github.com/hyperspike/gitdb/api`, which depends only on gRPC and protobuf. It holds the public protos (`gen/gitdb/{git,authz,hook}/v1`) and `client`, a thin dialer with bearer credentials and `client.ActingFor`.

## Not done

- **The forge's gitdb client.** The `Git` interface is implemented only by the fake. The mapping onto gRPC is written out in the comment on `Git`, and depends on finding 6 above.
- **Multi-node latency.** Reads go to one replica either way, so a cluster should add little, but this is unmeasured. That measurement is gitdb's M5.T2.
- **Large repos.** The Linux kernel (1.3M commits) is the next size to try. The 100,000 cap on commit counts and the 300-commit bound on the walk were chosen with it in mind.
