# Mounting a repository: hagsd, FUSE and an overlay

Status: design. Dan answered its questions on 2026-12-29 (below). M0 measured the same day (below): it recommends partial clone first and holding the mount. B1 is built on gitdb branch partial-clone; B2 needs no code.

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

**Decided: both** (Dan, 2026-12-29). B also gives a mount its `.git` (point 5 below), and gives agents' runners a lazy checkout with no FUSE (point 6).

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
5. **git in a mount: `git status` works** (decided). The mount's `.git` is a real repository that hagsd keeps: a partial clone (B) of the branch, with commits and trees but no blobs until git needs one.
   - **The index** is written by hagsd at each pin, with the stat data the mount reports for lower files: the commit's time, the size from the tree, a stable inode per path. With `core.checkStat=minimal` and `core.trustctime=false`, git then never reads a lower file to tell it's unchanged.
   - **fsmonitor.** hagsd answers git's fsmonitor hook (`core.fsmonitor`) with the paths written since git last asked, which it knows exactly: they are the upper layer. So `git status` looks only at what changed, not at every file. This is what Scalar and EdenFS do, and it makes `git status` cheap on any backend.
   - **Blobs** come from hagsd's cache when it has them, and from gitdb by partial clone when it doesn't, so `git diff` and `git log -p` work.
   - **`git commit` and `git push` work as usual.** `hags mount commit` stays, for a commit without a push.
   - **Not cheap yet:** commands that rewrite the whole tree (`git checkout` of another branch, `git reset --hard` to another commit) write every changed file through the mount. `hags mount switch BRANCH` re-pins the lower layer instead. Catching those commands so they re-pin is a later step.
6. **Agents.** An agent's runner uses partial clone (B), not a mount: a lazy checkout, with no FUSE in the sandbox ("Agents' runners" below). On a person's machine, an agent host's mount reads as the person or agent whose token hagsd holds. So the hidden-files rule, taint, the repository list and budgets apply with no new code.

## Mounting on each system

- **Linux:** FUSE through go-fuse (`hanwen/go-fuse`, BSD-3). An unprivileged user can mount with `fusermount3`. In a container it needs `/dev/fuse`, which a Kubernetes pod gets only with a device plugin or a privileged pod.
- **macOS** has no FUSE of its own. The options:
  - **A loopback NFS server in hagsd** (`willscott/go-nfs`, Apache-2.0), mounted with `mount_nfs`. This is what Meta's EdenFS does on macOS. It needs no kernel extension and nothing else installed. But NFSv3's AUTH_SYS trusts the uid the client claims, and any local process can reach a loopback port. So another user on the machine could read the mount unless the server can tell the kernel's client from others. That has to be solved before this is safe.
  - **macFUSE**, with its kernel extension or its newer FSKit backend, or **FUSE-T**, which has no kernel extension. Each is installed separately, and each licence needs checking before hags depends on it.
  - **FSKit**, Apple's API for file systems in user space. It needs a signed app extension, which hags isn't today.
- **Windows** isn't a target: hags and hagsd don't build for it.

### macOS: decided by measurement

Dan: whichever performs best (2026-12-29). There is no fair published comparison. What there is, all issue reports and vendor claims, so only indicative:

- **macFUSE's FSKit backend** is the newest and the slowest in these reports: a warm `stat` of 125 µs against 1 µs over NFS (repeated ACCESS calls that aren't cached), writes at about half the kernel extension's speed (two STATFS calls a write), and a sequential read's requests arriving out of order. macFUSE 5.3 claims reads up to 15 times faster than before.
- **macFUSE's kernel extension** has been the fastest, but on Apple silicon it needs reduced security mode, which we can't ask people for.
- **NFS** (FUSE-T, or our own server) leans on macOS's mature NFS client and its attribute cache. But NFS has no "forget", so file handles pile up; the server learns nothing about who asks; and heavy load can bring up "Server connections interrupted". FUSE-T offers a commercial licence for bundling; its terms aren't published.

`git status` with fsmonitor stats only what changed, so the metadata path matters less than it would. The measurement (M4) runs the same work on each backend, on one machine: `git status` on 100,000 files clean and with 100 changes, `rg` over the tree, a build, and reading one large file. Candidates: our loopback NFS server, FUSE-T, macFUSE with FSKit. The NFS server is built first, as it needs nothing installed; it ships only once other local users are shut out:

- The kernel's NFS client is the only peer that should talk to it. The server must refuse any other connection, for one by checking that a loopback connection isn't owned by a user's process. Whether macOS lets it tell that reliably is the first thing M4 finds out. If it can't, the NFS server isn't used, whatever its speed.

## Agents' runners: no FUSE

Dan asked for the security to be looked into (2026-12-29). Findings:

- **`/dev/fuse` in an agent's container** lets code the agent runs, which may be a hostile repository's, open a FUSE connection and mount, so it can play the FUSE server to the kernel. The kernel's FUSE code had several flaws in 2026 that an unprivileged local user with a FUSE server could reach: use-after-frees in folio handling (CVE-2026-53388, CVE-2026-64266), dentry cache corruption by a malicious daemon (CVE-2026-53168), and file seals bypassed by passthrough (CVE-2026-146245).
- **User namespaces** (`hostUsers: false`) map the container's root to an unprivileged host user, which limits an escape. But they open more of the kernel: one test reached 27 of 40 kernel operations with them, against 8 without. They don't change that the kernel is shared.
- **A CSI driver** can keep the privileged part out of the pod. Its node plugin opens `/dev/fuse` and mounts, and hands the descriptor to an unprivileged FUSE server, as Google's Cloud Storage FUSE driver and `meta-fuse-csi-plugin` do. The agent's container sees only a volume. The FUSE server would run in a sidecar that the agent's code can't control.

**Decided** (Dan, 2026-12-29): no `/dev/fuse` in agents' containers. Runners use partial clone (B), which needs nothing from the kernel. If measurements later show runners need a mount, it comes through a CSI driver and a sidecar, never the device in the agent's container. Runners in micro-VMs (Kata) would change this, and would be their own design.

## Slices

| | | Needs |
|---|---|---|
| **M0** | Measure. Clone time and size against what a few agent tasks and a few real tools read, on a big repository. If agents read most of the tree anyway, stop here. | – |
| **B1** | Partial clone in gitdb: `--filter=blob:none`, with blob wants allowed when a ref tip's tree reaches them, checked cheaply (reachability bitmaps, or a walk bounded to the tips' trees). Hagane's git proxy passes filters through. | gitdb |
| **B2** | Agents' runners clone with `--filter=blob:none --sparse`. | B1 |
| **M1** | Read-only mounts on Linux: the lower layer, the shared cache, `--prefetch`, the batch read. | – |
| **M2** | The upper layer, `mount commit`, `mount sync`, `mount switch`. | M1 |
| **M3** | `.git` in a mount: the partial clone, the index, fsmonitor. | B1, M2 |
| **M4** | macOS: our NFS server first, local users shut out, then the measurement against FUSE-T and macFUSE with FSKit; the fastest that is safe ships. | M3 |

No slice needs a migration. The batch read is one new operation; gitdb's partial clone is its own change.

## M0: what was measured (2026-12-29)

Traced with `strace` in a Linux container (Go 1.27.5): files a command opened in the checkout, outside `.git`, each counted once.

**Agents on Hagane.** 152 recorded Claude Code sessions on this repository (114 of them subagents), counting files read, edited and searched (a search counts every file it could have read):

| | median share of the tree touched | p90 | ran a build or the tests |
|---|---|---|---|
| Subagents | 13% | 28% | 75% |
| Main sessions | 66% | 90% | 95% |

**Tools on Hagane** (4,874 files, 86.6 MB):

| | files opened | share |
|---|---|---|
| `git status`, index up to date | 4 | 0% |
| `rg TODO`, whole tree | 4,862 | 100% |
| `go build ./cmd/hagane`, cold cache | 1,899 | 66% |
| `go build ./cmd/hagane`, warm cache | 1,321 | 61% |
| `go vet ./internal/hags` | 1,750 | 74% |
| compiling `./internal/server`'s tests | 1,489 | 73% |

**Tools on kubernetes** (32,133 files, 290 MB, vendored dependencies included):

| | files opened | share | time |
|---|---|---|---|
| `git status`, index up to date | 38 | 0% | 6 s |
| `rg TODO pkg/kubelet` | 819 | 4% | 0.2 s |
| `rg TODO`, whole tree | 31,901 | 100% | 10 s |
| `go build ./cmd/kubelet`, cold cache | 7,521 | 30% | 183 s |
| `go build ./cmd/kubelet`, warm cache | 7,164 | 28% | 12 s |
| compiling `./pkg/kubelet/kuberuntime`'s tests | 6,674 | 26% | 52 s |

**Cloning kubernetes** from GitHub: `--depth 1` with a checkout 25 s (53 MB of `.git`, 360 MB on disk); `--filter=blob:none --no-checkout` 21 s (259 MB, all history, no files); then a sparse checkout of `pkg/kubelet` 2 s.

What it says:

- **A Go build reads its sources even with a warm cache**, to check that its cached results still hold. So anything an agent builds is read whole, mount or not.
- **On a repository of Hagane's size, a mount saves agents nothing**: the build and tests that four in five sessions run read two thirds of the tree. This is M0's stop condition.
- **On kubernetes, a build reads under a third of the tree**, so a lazy checkout saves the rest. But a clone of the whole tree costs 25 s, against a cold build's 183 s, and one whole-tree search reads everything.
- **Partial clone with a sparse checkout** (B) gets most of that saving with no FUSE, when the task's directories are known. A mount adds only the case where they aren't.

**Recommendation from M0:** build B1 and B2 (partial clone in gitdb, and lazy, sparse clones on runners) next. Hold M1–M4, the mount itself, until a repository much bigger than kubernetes needs it, and measure again on that repository then.

## B1 as built (gitdb branch partial-clone)

- **Filters:** client upload-packs offer `blob:none`, `blob:limit` and `tree:<depth>`. `sparse:oid` and `combine` stay off: the first makes the server read a file from the repo and match every path against it.
- **Lazy fetches:** a v2 want that isn't a ref tip may now be a tree, blob or tag, as well as a commit, when a ref reaches it. gitdb looks in the branch tips' trees first, then walks every ref with the reachability bitmaps, stopping at the last want. Objects no ref reaches, such as a crashed push's (F5), stay refused.
- **Cost:** on kubernetes (1.86M objects, 1,329 refs) the tips' trees take 0.6 s and the full walk 1.3 s. A checkout sends its missing blobs in one request, so that is paid once a checkout.
- **Protocol v0** serves a filtered clone, but refuses its lazy fetches, because v0 allows only tips as wants. Git uses v2 unless told otherwise.
- **Hagane** needs no change: its HTTP git proxy passes requests through as they are, and agents are already refused git on a repository that hides files from them (agent-hidden-files), so a blob fetched by id shows them nothing new.
- Tested with real git against a gitdb cluster, over HTTP and SSH: a blobless clone and its lazy checkout, a blob from history, `blob:limit`, `tree:0`, the refusal of `sparse:oid`, and of a crashed push's blob.

## B2: agents' runners

An agent task runs the repository's own `on: agent_task` workflow, so its checkout is that workflow's. Hagane changes nothing here: `actions/checkout` already takes the inputs.

```yaml
- uses: actions/checkout@v4
  with:
    filter: blob:none        # history and trees now, file contents when read
    sparse-checkout: |       # optional: only these directories in the work tree
      pkg/kubelet
```

M0 says when it pays: on a large repository where a task builds or reads part of the tree. On one of Hagane's size, a plain clone costs little more.

## Decisions (Dan, 2026-12-29)

1. **Both** A and B.
2. **macOS:** whichever performs best, measured (M4).
3. **`git status` must work** in a mount (point 5).
4. **Runners: no FUSE in agents' containers.** They use partial clone (B2). Confirmed after the security findings above.

## Sources

- macOS backends: [macFUSE 5.3.0](https://macfuse.github.io/2026/06/08/macfuse-5.3.0.html); macFUSE issues [#1209](https://github.com/macfuse/macfuse/issues/1209) and [#1215](https://github.com/macfuse/macfuse/issues/1215); [turnkey #25](https://github.com/firefly-engineering/turnkey/issues/25); [Apple's FSKit thread](https://developer.apple.com/forums/thread/766793); [FUSE-T](https://github.com/macos-fuse-t/fuse-t) and [its site](https://fuse-t-org.pages.dev/).
- Runners: [CVE-2026-53388](https://access.redhat.com/security/cve/CVE-2026-53388), [CVE-2026-64266](https://access.redhat.com/security/cve/CVE-2026-64266), [CVE-2026-53168](https://www.sentinelone.com/vulnerability-database/cve-2026-53168/), [CVE-2026-146245](https://access.redhat.com/security/cve/CVE-2026-146245); [Edera on user namespaces](https://edera.dev/stories/kubernetes-finally-has-user-namespace-support-the-shared-kernel-problem-remains); [CNCF on user namespaces](https://www.cncf.io/blog/2025/07/16/securing-kubernetes-1-33-pods-the-impact-of-user-namespace-isolation/); [OKD on /dev/fuse](https://docs.okd.io/latest/nodes/containers/nodes-containers-dev-fuse.html); [meta-fuse-csi-plugin](https://www.github.com/pfnet-research/meta-fuse-csi-plugin); [GCS FUSE CSI driver](https://github.com/GoogleCloudPlatform/gcs-fuse-csi-driver/blob/main/README.md).
