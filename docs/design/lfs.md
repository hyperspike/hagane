# Git LFS

*Design, 2026-12-23. All of it is built (migrations 00115, 00119 and 00127, `internal/server/lfs.go`, `lfs_direct.go` and `lfs_ssh.go`). What follows is the whole design; the next section says where what was built differs.*

## As built

- **Direct transfers are on by default only where clients can be expected to reach the bucket:** on AWS, or with `HAGANE_BLOB_S3_PUBLIC_ENDPOINT` set. With only `HAGANE_BLOB_S3_ENDPOINT`, which is often an address inside a cluster, files stream through Hagane, and a log line says so. `HAGANE_LFS_DIRECT` (`on` or `off`) overrides it.
- **Uploads stream until the store has passed its check.** Hagane makes the check in the background at startup, by its own address for the store, and repeats it each minute while the store can't be reached. A store that fails it isn't asked again until a restart.
- **`verify` has a secret of its own**, in a `Hagane-Upload` header, one a batch. git-lfs sends no credential with an action marked `authenticated`, and an SSH clone's token may run out during a long upload. The secret only finds the upload: the API token or SSH key it began with must still be good, and still allowed to push.
- **An upload may be finished for a day**, and `verify` has no `expires_in`: git-lfs would send the whole file again if it ran out during a slow upload.
- **The `lfs_uploads` row stays for that day, finished or not.** When it goes, whatever is under its key that isn't a file's is collected. That covers uploads abandoned, second copies of a file, and a URL used again after its file was deleted.
- **Bots with a JWT-SVID** stream their uploads, because an SVID may expire before `verify`.
- **A file started ten times in a day** in one repo streams after that, so repeated uploads can't fill the bucket past the quota.
- **Downloads through Hagane aren't ranged:** a broken one starts again. S3 resumes direct ones.
- **Quotas** are checked in the batch, before an upload's bytes are read, and again under a lock when it's linked. The batch counts direct uploads under way too, each file once. One that no longer fits is refused by `verify`. `HAGANE_LFS_QUOTA` (50 GiB a repo) and `HAGANE_LFS_MAX_OBJECT` (10 GiB) are in bytes.
- **Links.** A repo's own link and a pull request's are separate rows (`pull_number`), so closing a pull request can't take a file the repo has. Merging adds the repo's own link; it doesn't clear the pull request's.
- **Pull requests from forks** needed no gitdb change. Before the head is mirrored, Hagane greps its tree for pointers and links those the fork has. After it, the same is done for up to 50 of the pull request's earlier commits, so history merged with its commits can be checked out too. It costs one query when the fork has no file the base lacks. A pull request keeps the links of its earlier heads until 30 days after it closes.
- **A fork gets its upstream's files** in the same way when its branch is synced or a pull request's head is updated from the base.
- **Audit:** uploads (`lfs.object.uploaded`), locks and unlocks. Downloads aren't recorded.
- **The importer's function** is `Server.ImportLFS`.
- **SSH clones** need no configuration (§8).
- **The code view** shows a pointer's real size, a download, its lock, and a message when the file was never uploaded. It doesn't show images.

Known limits:

- A signed URL works from any address for its 15 minutes, whatever the org's IP allowlist says. The allowlist is checked when the URL is made, and at `verify`.
- Only MinIO has been tried. Other stores are decided by the check at startup.
- Hagane can't tell that clients don't reach the bucket. If they don't, their transfers fail until `HAGANE_LFS_DIRECT=off`.
- Past 50 commits, or 10,000 pointers in a tree, the rest of a fork's files aren't linked. It's logged, and the pull request doesn't say so.
- If the search for pointers fails (gitdb is busy, say), it's logged and not tried again until the head next moves. The pull request itself isn't held up.
- A commit pushed straight to the base whose files are only in a fork isn't noticed: git-lfs uploads them itself.
- If Hagane dies between storing an upload that streams and linking it, that blob stays in the store with nothing pointing to it.
- A person's locks stay when they lose the repo. An admin removes them with `--force`.

LFS keeps large files out of git: a commit holds a small pointer (a SHA-256 and a size), and the client fetches the file from an LFS server. Hagane is that server. The bytes go in the blob store.

**The main choices:**

1. With S3, files go **straight between the client and the bucket** by presigned URL. Hagane handles only the JSON.
2. That's allowed for uploads only when **the store itself checks the SHA-256**, which Hagane tests. Otherwise uploads stream through Hagane, which hashes them on the way.
3. **An upload never lands on a shared key.** Each has a key of its own, so nobody can claim a file they haven't sent.
4. LFS lives in Hagane, not in a service of its own. With presigned URLs there's little load to scale.

## 1. Protocol

Served by Hagane at `/{owner}/{repo}(.git)/info/lfs/`, not proxied to gitdb, and not in the OpenAPI spec, since the protocol is git-lfs's.

| Request | Does | Needs |
|---|---|---|
| `POST objects/batch`, `download` | A URL per object, or a 404 on that object | `repo.contents.read` |
| `POST objects/batch`, `upload` | A URL and a `verify` per missing object; no `actions` for one the repo has | `repo.branches.write` |
| `POST objects/verify?upload={id}` | Finishes a direct upload (§3) | the upload's secret, and `repo.branches.write` still |
| `PUT`, `GET objects/{oid}` | The bytes, when they go through Hagane | as batch |
| `locks`, `locks/verify`, `locks/{id}/unlock` | §7 | §7 |

- Only the `basic` transfer and `sha256`; another `hash_algo` is a 409. At most 1000 objects a batch (the client sends 100).
- A repo the caller can't see is a 404 for the whole batch, as elsewhere. An archived repo refuses uploads with 403.
- Every URL has `expires_in`: 15 minutes. The client asks for a new batch when one runs out before its turn, and S3 checks the expiry only when a request starts, so a slow transfer isn't cut off.
- Presigned actions are marked `authenticated: true`, so the client doesn't send Hagane's credentials to the bucket.
- With no blob store, a batch is a 501.

## 2. Credentials

The `Authorization` header only, Basic (the password is the token) or Bearer. Never a cookie. All of them end as a principal and a scope, and row security decides, as for the API.

| Credential | Result |
|---|---|
| Hagane API token, SVID | As in the API |
| Job token (`hgj_`; checkout sends it as Basic) | The task's repo, and uploads only if the job may push |
| Git token Hagane signed (`aud: gitdb`) | Verified against Hagane's own keys. The principal in `sub`, if still active, held to `gitdb_scope`: its repos, and read-only for `max_role: read` |
| gitdb's own tokens (`gdb_`) | **403**, with a message to use a Hagane token |
| None | Public repos' downloads |

**gitdb's own tokens** get a 403 and not a 401 on purpose: on a 401 git-lfs tells the credential helper to forget the password, which would delete a token that works for git. A user whose helper holds one must replace it to use LFS. gitdb could verify them for Hagane later, if anyone needs that.

## 3. Uploads

A row in `lfs_uploads` (repo, principal, oid, size, blob key, expiry) is made for each object in the batch, under a **new random key**: `lfs/{enterprise}/{upload id}`.

### Direct, to S3

1. The batch returns a presigned `PUT` for that key, with `x-amz-checksum-sha256` (the OID in base64) and `Content-Length` **signed**. The client gets the checksum header in the action's `header` and sends it as is.
2. S3 refuses other bytes, or another length.
3. The client calls `verify`. Hagane does a `HEAD` on the upload's key and checks the size, plus the checksum if the store returns one. Then, in one transaction, it links the object to the repo and marks the upload finished.

`verify` may be repeated (git-lfs tries three times): with the object already linked it answers 200.

**The checksum must be a signed header, not a query parameter.** S3 ignores it in the query and accepts any bytes. The Go SDK put it there before core v1.43.7; Hagane has v1.49.1. A test must assert that `SignedHeaders` contains `x-amz-checksum-sha256` and `content-length`, so an SDK change can't silently turn the check off.

### Through Hagane

The `PUT` goes to Hagane, which hashes as it streams into `blobstore.Put`. When the hash or size is wrong the reader returns an error at the end, so `Put` fails and no blob appears. Nothing is spooled to disk, and memory is one 16 MiB part an upload. The link is made in the same request, so there's no `verify`.

This is used when:

- the store is a directory;
- the store failed the check below, or `HAGANE_LFS_DIRECT=off`;
- the object is over **5 GB**, the most S3 takes in one `PUT`. The stock client can't upload in parts, so Hagane does it (`Put` is multipart since L0);
- the object is empty, since the SDK doesn't sign a zero length.

### Which stores can be trusted

At startup Hagane presigns a `PUT` with a checksum, sends **wrong bytes**, and expects a refusal; then sends the right ones and expects success. Only a store that passes both gets direct uploads. Anything else, an error included, means streaming, with a log line saying why. Downloads are presigned either way.

| Store | SHA-256 on a presigned `PUT` | Expected |
|---|---|---|
| AWS S3 | Enforced as a signed header | Direct |
| MinIO, Garage | Checked, from their source | Direct |
| Ceph RGW | Checked on its main branch; first release unknown | The test decides |
| Cloudflare R2 | Supported on `PUT`; presigned not documented | The test decides |
| Google Cloud Storage | Not documented | Probably streamed |
| Backblaze B2 | Probably refuses the header | Probably streamed |

This is from documentation and source, not from trying each store. Our tests run MinIO only.

**Why not read the object back to hash it?** It costs a full download through Hagane for every upload, and makes the client wait for it. Streaming costs the same traffic once and needs no second step. For multipart uploads S3 has no whole-object SHA-256 either, only a hash of the parts' hashes.

### Never "we already have it"

If the repo has no link to an object, the client must send the bytes, **even when another repo in the enterprise has them**. Otherwise anyone who learns a hash could claim the file and download it.

This is also why an upload has its own key. If uploads went to `lfs/{oid}`, a client could skip the `PUT`, call `verify`, and be linked to a blob someone else put there. With its own key, `verify` finds nothing.

When the enterprise already has the object, the verified upload is linked to the existing blob. Its own copy is collected as an abandoned upload is, once its URL has long expired, so a repeated `PUT` can't bring it back. So content is stored once, and the cost is the extra upload.

### Abandoned uploads

A row past its expiry by a day goes to `blob_garbage`, which housekeeping empties. The day is longer than any URL lives and than a slow transfer should take, so a late `PUT` can't leave a blob nobody knows of. The bucket also needs the lifecycle rule for incomplete multipart uploads (in the [artifacts guide](../guides/actions-artifacts.md)).

## 4. Downloads

A presigned `GET` for S3, otherwise Hagane streams it, with `Range` support so git-lfs can resume (`blobstore.Store` gains a ranged `Get`).

- **Access is checked when the URL is made.** Someone who loses access can use a URL they already hold for up to 15 minutes. Releases check every time; LFS trades that for not carrying the bytes. An install that can't accept it sets `HAGANE_LFS_DIRECT=off`, which streams everything.
- Responses are attachments (`response-content-disposition`), from the bucket's host and not Hagane's.
- Downloads aren't audited yet, direct or not. That comes with auditing clones and fetches, which would record each batch with its OIDs, because Hagane doesn't see the transfer itself.

**The bucket must be reachable by clients,** runners included. Where Hagane reaches it by an internal name, `HAGANE_BLOB_S3_PUBLIC_ENDPOINT` names the one to sign URLs for (the host is part of the signature). An install whose bucket is private to the cluster uses `HAGANE_LFS_DIRECT=off`.

## 5. Data

```
lfs_objects   id, enterprise_id, oid, size, blob_key UNIQUE   UNIQUE (enterprise_id, oid)
lfs_links     repo_id, object_id, pull_id NULL, inherited, added_by, created_at   PRIMARY KEY (repo_id, object_id)
lfs_uploads   id, repo_id, principal_id, credential_id, ssh_key, secret_hash, oid, size, blob_key, expires_at, result
lfs_locks     id, repo_id, path, ref, owner_id, created_at   UNIQUE (repo_id, path)
```

- **Access is by link, never by object.** Row security on `lfs_links` follows `repo.contents.read`. `lfs_objects` has no policy: only definer functions reach it.
- **The last link going** deletes the object and puts its key in `blob_garbage`. The trigger locks the object row before it counts links, so a link added at the same moment either keeps the object or makes a new one. Since a key is never reused, a file uploaded again can't be deleted by an old garbage row.
- **A legal hold** refuses a link's deletion (409 `held`), as for releases.
- **Moving a repo** needs nothing: transfers stay within an enterprise. A fork into another enterprise, if one is ever allowed, would need its objects copied.

**Quota.** `HAGANE_LFS_QUOTA` a repo, and `HAGANE_LFS_MAX_OBJECT` an object. The batch counts links plus unexpired uploads under a lock, because with direct uploads there's no later chance to refuse. Over it, the objects get a 507, and one that's too large a 422. Links that are inherited or from a pull request don't count: those bytes were counted where they were uploaded.

**Not collected in v1:** objects no commit names any more, after a force-push for instance. Finding them means scanning all history for pointers. They go when the repo does.

## 6. Forks and pull requests

**A fork** gets links to all its source's objects, marked `inherited`, in the transaction that makes it. Whoever forks can already read them all.

**A pull request from a fork** has pointers whose files only the fork has. The first idea was to let the base read any object of the head repo. That's too wide: readers of the base could fetch any file of a private fork whose hash they know, on branches never proposed.

Instead, when the head is mirrored into the base as `refs/pull/N/head`, Hagane reads the **new commits' pointers** and links to the base those the head repo has, with `pull_id` set.

- It must finish **before the pull request's event is emitted**. Otherwise CI starts and its checkout finds no files.
- Merging clears `pull_id`. The merge queue needs nothing more: its candidates are in the base, which has the links.
- 30 days after a pull request closes unmerged, its links go.
- A pointer whose file the head repo lacks shows as a warning on the pull request.
- At most 10,000 new pointers a push. Past that the rest aren't linked, and the pull request says so.

**To check while building:** whether gitdb can list a commit range's small blobs cheaply. If not, it needs an RPC, and that is the one gitdb change the design needs.

## 7. Locks

Advisory, as on GitHub: git-lfs checks them before a push and stops on someone else's, but Hagane doesn't refuse the push. Refusing it would need a check in gitdb.

- Locking and unlocking need `repo.branches.write`, listing `repo.contents.read`.
- Someone else's lock is removed with `force`, which needs `repo.rulesets.write`, so repo admins, and is audited.
- A lock covers its path on every branch. The `ref` is kept but not used.
- A person's locks go when they lose the repo or the account is purged.

## 8. SSH remotes

git-lfs runs `git-lfs-authenticate` over SSH to get an HTTPS address and a header to send there. The files themselves go over HTTPS.

1. gitdb's SSH door checks the key and that it may read the repo, or push to it for an upload, as for a clone or push.
2. It asks Hagane's AuthzProvider (`LFSAuthenticate`), which decides again with `Check` and signs a token.
3. The client gets Hagane's LFS address and the token, good for 15 minutes. It runs the command again when that's up.

**The token** has an audience of its own, `hagane-lfs`, so it isn't good for git or the API. It's for one repo, and for fetching only unless the client asked to upload. Each request checks that its SSH key is still there and what it may do now, so removing a key stops its tokens at once. The IP allowlist applies too. An SSH certificate has no key to check; its user's access still is.

**Deploy keys** work too. They're no Hagane principal, so their requests name the key in the transaction (`hagane.lfs_deploy_key`), which only LFS's own functions read. Their uploads are audited as the key's (`deploy_key`). They see others' locks and can't take any.

`git-lfs-transfer`, which is LFS wholly over SSH, isn't offered. gitdb answers that there's no such command (exit status 127), and git-lfs goes on to `git-lfs-authenticate`. A gitdb with no forge, or a Hagane with no signing key, answers the same to that. git-lfs 3.8.1 then guesses the HTTPS address and asks for a password.

Hagane must know its own address (`HAGANE_BASE_URL`), and people's machines must reach it over HTTPS.

## 9. Elsewhere in Hagane

- **Importers (M4)** store objects by a function, not over HTTP: `Server.ImportLFS`, for the worker only, with no signed-in user and while the repo is `importing`. It's the streamed path: hashed on the way, then linked. The files' total is compared with the quota before the first is downloaded ([as built](importers.md#3-how-an-import-runs)).
- **The code view** recognises a pointer and shows the file's size and a download, or the image. Its bytes come through Hagane, because the page's CSP doesn't allow the bucket.
- **Editing in the browser** refuses LFS files at first.
- **Agents** upload as they push, with no approval of its own.

## 10. Slices

| | What | Done when | Needs |
|---|---|---|---|
| **L0** | Multipart `Put` | Built: 70 MiB to MinIO, whole or not at all | |
| **L1** (built) | Batch, credentials, streamed transfers, quota, garbage, holds, fork links | Stock git-lfs pushes and clones through a directory store and MinIO; checkout with `lfs: true` works in a job | L0 |
| **L2** (built) | Direct transfers: presigning, the store test, `verify`, abandoned uploads | A push to MinIO sends no file bytes through Hagane, and wrong bytes are refused | L1 |
| **L3** (built) | Pull requests from forks | CI on a fork's pull request finds its files | L1, perhaps gitdb |
| **L4** (built) | Locks, the code view, `lfs.Import` | Importers M4 can start | L1 |
| **L5** (built) | SSH | An SSH clone needs no configuration | gitdb |

L1 comes first because it's correct on every store, and direct transfers only make it faster.

**Tests that matter most:**

- `verify` with no `PUT`, for an object another repo has, links nothing.
- Wrong bytes, a short body and a missing checksum header leave no link, on both paths.
- A read-only job, a `max_role: read` token, and a token for another repo can't upload.
- A base reader can't fetch a private fork's object that no pull request proposes.
- Removing the last link while another repo adds one never leaves a link without a blob.

## 11. Decided (2026-12-23)

1. **Limits:** 50 GiB a repo and 10 GiB an object by default.
2. **15 minutes of access** after it's revoked, with direct downloads: accepted, with the setting to turn it off.
3. **Pushes whose LFS files are missing** are accepted in v1. GitHub refuses them; that needs a check in gitdb's push path.
