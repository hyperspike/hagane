# Mounting a repository: hagsd, FUSE and an overlay

Status: design, for Dan's decisions (2026-12-29). Nothing is built.

`hags mount acme/widgets@main ~/w/widgets` would show the repository's files at once, without cloning. hagsd fetches a file the first time something opens it. Writes go into an overlay on this machine until `hags mount commit` makes them a commit on Hagane.

## Why

- **Big repositories.** A clone fetches every blob of the tip, even with `--depth 1`. A mount fetches what is read. A build or `rg` over the whole tree still reads everything, so the mount helps tools that read a part.
- **Agents.** An agent task reads a few dozen files and writes a few. Today its runner clones first. With a mount it starts at once, and many tasks on one machine share one cache of the repository's files.
- **Many worktrees.** People and agents keep a worktree per branch. Mounts of one repository share their files, so ten branches don't cost ten checkouts.

## What exists to build on

- **hagsd** runs per user, holds the session and the token (now renewed by itself, [D13 follow-up](everyday.md)), and keeps the local code graph. It is the natural process to serve a mount.
- **Reads by commit and path.** gitdb's `TreeService` and `BlobService` address objects by revision and path, never by bare object id, so only what a ref reaches can be read. Hagane serves them as `getTree`, `getBlob`, `getRawBlob` and `getArchive`. With the commit pinned, every answer is immutable and can be cached for good.
- **Writes without git.** `commitFiles` makes one commit on a branch from created, updated, moved and deleted files, as the caller. Rulesets apply as to a push.
- **What gitdb refuses.** It doesn't support partial clone. Its upload-pack serves only wants that a ref reaches, and checking that a blob is reachable costs an object walk (gitdb's `docs/design.md`, on protocol v2 and on object storage). So stock git can't fetch lazily from Hagane today.

## Two ways to the same goal

| | A. A mount in hagsd | B. Partial clone in gitdb |
|---|---|---|
| What people run | `hags mount` | `git clone --filter=blob:none --sparse`, then `git sparse-checkout` |
| Laziness | each file, on open | each blob, on checkout or `git` reading it |
| git in the directory | no `.git` at first: `hags mount status` and `diff` | real git, all of it |
| New server work | a batch read (below) | blob wants checked for reachability, cheaply: reachability bitmaps, or only blobs of the tips' trees |
| Needs on the machine | FUSE on Linux; on macOS, see below | nothing |
| Agents' runners | need FUSE in the sandbox | nothing |

Microsoft moved from a file system (VFS for Git) to partial clone with sparse checkout (Scalar), because stock git kept working. That is the strongest argument for B. A still wins when nothing should be checked out at all, as in an agent's task, and it needs no change to gitdb's authorization.

**Recommendation:** build A for agents and big repositories, and keep B as an open question for gitdb. They don't exclude each other.

## The design of A

1. **The lower layer** is the tree at one commit, pinned when the mount starts or syncs.
   - A directory is listed on first `readdir` or `lookup` (`getTree` at the commit and path), and cached by its tree id.
   - A file is fetched whole on first `open` (`getRawBlob` at the commit and path). Most files are small, and a whole file can be checked against its blob id.
   - The cache is content-addressed by blob id, under hagsd's cache directory. Every mount, of every branch, shares it. It is bounded (10 GiB by default) and evicts the least recently used.
   - Lower files never change, so the kernel may cache them for good (FUSE `keep_cache`, long entry and attribute timeouts).
   - Modes come from git (the executable bit, symlinks, submodules as empty directories). Times are the commit's.
   - LFS pointers are resolved through the LFS API on open.
2. **Reading many files.** A walk over 100,000 files can't be 100,000 requests.
   - A new operation reads many files at a commit in one call, from gitdb's `GetBlobs` (up to 16 MiB a call). hagsd uses it when one directory has had several files opened, or when a tool lists a whole subtree.
   - `hags mount --prefetch [PATH]` takes `getArchive` at the commit, once, and fills the cache from the tarball.
   - Lessons from GNU `yes` apply: read a blob into one buffer, write it to the cache once and rename it into place, and serve reads from it with no copy per request.
3. **The upper layer** is the changes on this machine, in hagsd's state directory, one per mount.
   - A write copies the file up first. A delete leaves a whiteout. A rename is a delete and a create.
   - Upper files get short cache timeouts, so changes show at once.
4. **Committing.** `hags mount commit -m MSG [--branch B]` sends the upper layer as one `commitFiles`, based on the pinned commit, then pins the new commit and empties the upper layer.
   - If the branch moved since the pin, Hagane answers 409. `hags mount sync` pins the new tip and keeps the upper layer, and reports the paths changed on both sides.
   - Rulesets, signing and the agent's taint apply as to any `commitFiles`.
5. **git in a mount.** At first a mount has no `.git`. `hags mount status` and `hags mount diff` read the upper layer, and the MCP tools hagsd serves read the mount. A `.git` served by hagsd, so that `git status` works, is a later step, and needs a design of its own.
6. **Agents.** An agent's mount reads as the agent, through the API. So the hidden-files rule, taint, the repository list and the agent's budget apply with no new code. An agent task (`agent/<login>/<n>`) mounts its branch instead of cloning it.

## Mounting on each system

- **Linux:** FUSE through go-fuse (`hanwen/go-fuse`, BSD-3). An unprivileged user can mount with `fusermount3`. In a container it needs `/dev/fuse`, which a Kubernetes pod gets only with a device plugin or a privileged pod.
- **macOS** has no FUSE of its own. The options:
  - **A loopback NFS server in hagsd** (`willscott/go-nfs`, Apache-2.0), mounted with `mount_nfs`. This is what Meta's EdenFS does on macOS. It needs no kernel extension and nothing else installed. But NFSv3's AUTH_SYS trusts the uid the client claims, and any local process can reach a loopback port. So another user on the machine could read the mount unless the server can tell the kernel's client from others. That has to be solved before this is safe.
  - **macFUSE**, with its kernel extension or its newer FSKit backend, or **FUSE-T**, which has no kernel extension. Each is installed separately, and each licence needs checking before hags depends on it.
  - **FSKit**, Apple's API for file systems in user space. It needs a signed app extension, which hags isn't today.
- **Windows** isn't a target: hags and hagsd don't build for it.

## Slices

| | | Needs |
|---|---|---|
| **M0** | Measure. Clone time and size against what a few agent tasks and a few real tools read, on a big repository. If agents read most of the tree anyway, stop here. | – |
| **M1** | Read-only mounts on Linux: the lower layer, the shared cache, `--prefetch`. | the batch read |
| **M2** | The upper layer, `mount commit`, `mount sync`, `mount status` and `mount diff`. | – |
| **M3** | macOS, on whichever backend Dan picks. | question 2 |
| **M4** | Agent tasks mount instead of cloning. | runners with FUSE |

Each slice needs no migration. The batch read is one new operation.

## Questions for Dan

1. **A, B or both?** A mount in hagsd (recommended first), partial clone in gitdb, or both.
2. **macOS:** loopback NFS (no install, but local-user isolation to solve), macFUSE or FUSE-T (installed separately, licences to check), or FSKit (an app extension).
3. **git in a mount:** is `hags mount status` and `diff` enough for a first version, or must `git status` work?
4. **Runners:** may agents' runner pods have `/dev/fuse`? Without it, M4 waits.
