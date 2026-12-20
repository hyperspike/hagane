# Forgejo internals for a remote-storage fork: research notes

> **Superseded direction (draft 3):** the forge is now new code, with Forgejo as the reference, not a fork. These notes still describe Forgejo's internals accurately. See `forge-rewrite.md`.

Checked against forgejo `main` @2e26657 on 2026-12-19. Web claims are as reported by the research agent and are not all independently verified.

## Git access
- Forgejo reaches git only through the `git` binary, on a local path. go-git was removed. Long-lived `cat-file --batch` processes do the reads (`modules/git/batch*.go`).
- `modules/gitrepo` is thin: `Repository` has just `GetName()` and `GetOwnerName()`, and `repoPath()` = RepoRootPath/owner/name.git. Gitea has gone further with path hiding (#28937, #33874, #33890, #33892, #33924), and that work can be ported.
- Non-test call-site counts:

| Call site | Count |
|---|---|
| Files importing `modules/git` | ~210 |
| Files importing `gitrepo` | ~72 |
| `git.NewCommand` outside `modules/git` | ~139, in 52 files (`services/pull` has 12) |
| `RepoPath()` uses | ~180 |
| `WikiPath()` uses | ~22 |
| `setting.RepoRootPath` uses | ~46 |
| Repository opens | ~130 |

- How git traffic is served:
  - SSH: `cmd/serv.go` execs upload-pack and receive-pack.
  - HTTP: `routers/web/repo/githttp.go` runs them with `--stateless-rpc`.
  - Hooks: these call back to `routers/private/hook_{pre,post,proc}_receive.go`.
  - AGit: `services/agit`.

## Hard parts
- **PR merge:** `services/pull/temp_repo.go` makes a temp clone that uses `objects/info/alternates`. Each strategy has its own file (`merge_*.go`).
- **Conflict check:** `services/pull/patch.go` runs `git merge-tree --write-tree`, falling back to read-tree plus merge-file.
- **Other temp-repo users:** web edits (`services/repository/files/temp_repo.go`), the wiki, and compare. Diffs, forks, mirrors and migrations also depend on local paths.
- **Storage-agnostic already:**
  - Actions: `forgejo-runner` polls over connect-rpc and clones over HTTP.
  - Packages, LFS and attachments: these use `[storage]` (local or minio).
  - The OAuth2 provider and most of the API: they live in the DB.
  - ForgeFed: only partial today.

## Prior art
- **Gitaly** groups its RPCs into services: Repository, Ref, Commit, Blob/Tree, Diff, **Operation** (merge, commit-files, rebase, squash), **Conflicts**, SmartHTTP/SSH, Remote, ObjectPool, Hook and Cleanup. **Praefect** is a router plus Postgres metadata, with transactional voting. Operation and Conflicts took GitLab years. https://docs.gitlab.com/administration/gitaly/
- **Gitea and Forgejo** have no Gitaly-style proposal. Their HA setup is shared RWX storage (NFS or CephFS) plus Redis.
- **GitHub** built DGit/Spokes. A 2026-10-21 blog post on "agent-scale git infrastructure" (per-ref quorum, virtual replicas, Azure Blob) has not been verified.
- **Sourcegraph** runs gitserver: shards by name hash, with exec behind an RPC.

## Licensing
- Forgejo is GPLv3+ from v9 onward (https://forgejo.org/2024-08-gpl/). Many files are still MIT. It is GPL, **not AGPL**.
- Running a modified fork as SaaS does not trigger source disclosure.
- Distributing images or binaries does.
- Code statically linked into the binary becomes part of the work. A separate gitdb process over gRPC stays a separate work.
- Check the trademark policy before rebranding.

## Cadence
Forgejo releases quarterly, and the first release each year is LTS.

| Release | Date | End of life |
|---|---|---|
| v15 LTS | 2026-04-16 | 2027-07-15 |
| v17 (current) | 2026-10-15 | 2027-01-28 |
| v18 | 2027-01-14 | |
| v19 LTS | 2027-04-15 | 2028-07-13 |

Forgejo takes Gitea changes as hand ports. A fork that rewrites `modules/git` and `services/pull` will conflict on most upstream changes. To limit that: base on an LTS, upstream the path-hiding work, and rebase once per LTS.

A Forgejo source checkout (read-only, untrusted) is at `/private/tmp/claude-501/s/442257822259/scratchpad/forgejo-src`. That location is ephemeral.
