# The OCI registry

*Design, 2026-12-23. R1 and R2 (§10) are built (00122, 00126); [the guide](../guides/registry.md) says how to run it. It refines architecture §4.8. [The spike](../spikes/registry/README.md) (R0) ran it with real clients and distribution v3.1.5 on MinIO. Other facts about distribution, Zot (v2.1.24), GitLab and Harbor are from their source and documentation.*

Images, Helm charts and anything else OCI, at `{host}/{owner}/{repo}[/{image}]`. Hagane decides who may do what and keeps the record; an existing registry keeps the bytes.

**The main choices:**

1. **CNCF distribution stores the bytes**, on a private network. Clients never reach it.
2. In front is Hagane's **door**: it serves `/v2/`, checks every request against Hagane's own permissions, and passes blobs on.
3. **Manifests, tags and referrers are recorded in Postgres** by the door, in the same transaction as the audit entry. A push that isn't in Postgres didn't happen.
4. Images are stored under the **repo's id**, not its name.
5. Publishing has **permissions of its own**. Being able to push code doesn't mean being able to publish images.

## 1. Why a door, and not only tokens

The first idea was smaller: let clients talk to a stock registry, have Hagane issue its tokens, and learn of pushes from its webhooks. It fails on four points:

| Need | Tokens and webhooks alone |
|---|---|
| Know of every push and delete | distribution queues events in memory and loses them if the instance dies. Zot only logs a failed delivery, and its garbage collector removes images with no event |
| Renames and transfers | Images are stored by name. A renamed repo loses them, and **whoever takes the old name inherits them** |
| Revocation | A token is good until it expires, whatever happened to its owner |
| Immutable tags, quotas, legal holds | distribution has none; Zot's tag rules don't apply to bearer tokens |

GitLab issues tokens and receives webhooks, and had to fork the registry and move its metadata to Postgres. Harbor puts its own core in front of stock distribution. This is Harbor's shape.

**Why distribution and not Zot.** Zot has more built in: referrers, online garbage collection, retention, quotas. But the door needs most of those in Postgres anyway, and Zot has had many authorization advisories in 2026, several in its bearer mode. distribution does less, and what's asked of it here is little: store blobs, check digests, redirect pulls to S3. The price is garbage collection (§8).

**It stays replaceable.** Everything Hagane knows is in Postgres, so the storage behind the door could change without clients noticing.

## 2. Shape

```
docker, helm, oras, a kubelet
   │ 1. GET /v2/…  → 401, "get a token there"
   │ 2. GET /api/registry/token   (Basic: a Hagane credential)
   │ 3. GET /v2/…  (Bearer)
   ▼
 the door ── Postgres (permissions, manifests, tags, audit)
   │ rewritten path, an internal token for that one repo
   ▼
 distribution (private) ── S3
   │
   └─ blob pulls: a redirect to a presigned URL, bytes straight from S3
```

- The door is stateless, in the `hagane` binary: served by the main server in small installs, or alone with `hagane registry` so image pushes scale apart from the API.
- **Pulls** don't carry blobs through Hagane. **Uploads** do pass through the door and distribution, streamed, as in both registries compared.
- `/v2/` is on Hagane's own host, or on `HAGANE_REGISTRY_URL`'s. `v2` becomes a reserved name. If someone has it already, a separate host is needed.
- Without `HAGANE_REGISTRY_STORAGE_URL`, `/v2/` is a 404 and packages aren't shown.

## 3. Names

The first two segments are always the owner and the repo; the rest, if any, is the image: `hagane.example/acme/widgets`, `hagane.example/acme/widgets/api`.

- Behind the door they're `r/{repo id}` and `r/{repo id}/api`. So a rename or a transfer moves nothing, and a new repo under an old name starts empty.
- The door rewrites the path, `from=` on a mount, and the `Location` and `Link` headers. Tag lists it writes itself.
- OCI names are lower case, and Hagane's aren't. The door looks repos up ignoring case. A repo or owner whose name OCI can't express (`widgets-`, `a._b`) can't hold images, and its page says so.
- `_catalog` is refused. The API lists packages, by permission.

## 4. Permissions

New ones, checked on the repo:

| Permission | Allows | Built-in role |
|---|---|---|
| `repo.packages.read` | Pull, list tags and referrers | read |
| `repo.packages.write` | Push, and move tags | write |
| `repo.packages.delete` | Delete a tag or a manifest | admin |

- **Visibility is the repo's:** a public repo's images can be pulled by anyone, without signing in. A private repo can't publish public images at first (§11).
- Token scopes `packages:read`, `packages:write`, `packages:delete`. Existing tokens and custom roles gain nothing, and `repo:write` doesn't include them.
- An archived repo refuses pushes. A deleted one refuses everything, and restoring it brings its images back. One being imported refuses everything.
- Forks start with no images.

**Workflows.** `packages: read` and `packages: write` in `permissions:` are accepted today and grant nothing; they'll grant the first two. A default job gets `packages: read`, as on GitHub. A job reaches only its own repo's packages. Runs that may not write (forks, untrusted) only read, as with everything else.

This means a workflow that already says `packages: write` **starts to hold it** when this ships. That's what it asked for, but the release notes should say so.

**Agents.** An image tag is what gets deployed, so moving one is publishing, and agents publish releases only with approval. `docker push` can't wait for an approval, so:

- An agent, or an agent's workflow run, may push manifests **by digest** or to tags starting `agent-`.
- Any other tag is refused, with a message that says how to get it.
- A person, or the agent with approval (`x-agent: approve`), then points the real tag at that digest through the API (§7). Nothing is rebuilt, so what was tested is what ships.
- For agent runs, the org's workflow policy must also name `packages`. No existing policy does.

*As built (R2):* a job acts as the Actions bot, not as an agent, so the API's approval step wouldn't stop an agent's run. The database refuses it every tag but `agent-*`, at the door and in `setPackageTag`. An agent's run can't ask for approval, so a person sets its tag.

## 5. Tokens

### What clients get

`GET /api/registry/token?service=…&scope=repository:acme/widgets:pull,push`, with Basic. The username is ignored: people type anything there, and the secret says who they are.

| Credential | Result |
|---|---|
| API token, SVID | Its permissions, its repos |
| Job token (`hgj_`) | The task's repo, until the task ends |
| None | Pulls from public repos |
| Git tokens (`aud: gitdb`), gitdb's own | Refused. They were issued for git, and shouldn't gain the right to publish |

The answer is a JWT from Hagane's issuer (ES256): `aud` the registry, `sub` the principal, the credential's id, and `access` with what was both asked for and allowed. As the protocol expects, what isn't allowed is left out, not an error; bad credentials are a 401.

- **The token narrows, it never grants.** On each request the door looks up the credential and the permission again. A revoked token, a finished job or a removed member stops working at once, except for presigned URLs already given out (distribution's last 20 minutes).
- So its lifetime matters little: **15 minutes**, always with `expires_in`. A token is checked when a request starts, so a long upload isn't cut off, and clients fetch a new one between requests.
- A push does outlive its credential if that ends first: a job that times out while pushing leaves no tag.
- **No refresh tokens, and no `POST`** (405) in v1. Docker and Podman use `POST` only once they've been given a refresh token; Docker, containerd and Helm try `POST` first and fall back to `GET` on a 405. Clients then keep the Hagane credential itself, which can be scoped and expires.

- **IP allowlists and single sign-on** (00117) apply here too, for the token and again on every request. Postgres enforces them where permissions are worked out, so the door must run its checks in a transaction that sets `hagane.client_ip`, as the API and LFS do. A presigned URL already given out isn't covered: S3 serves it to any address.

### What distribution gets

The door makes a second token per request, for distribution only: `aud` of its own, one minute, and `access` for exactly one internal repo (and `pull` on the source, for a mount).

Harbor uses one shared password here. A token per repo costs a signature, but a mistake in the door's path handling then hits a 401 at distribution, not another company's images.

- It's signed with a **key of its own**. distribution v3.1.5 reads its JWKS file only at startup, so rotating means publishing both keys, restarting its replicas in turn, then signing with the new one. *As built,* the door signs with the key before the newest, so each rotation publishes the key that the next one starts using. Fetching a JWKS by URL is merged for 3.2.0 but not released.
- distribution's `signingalgorithms` is set to ES256 alone. Its default list includes the symmetric ones.

## 6. Pushing and pulling

**Pushing a manifest** is where a push becomes real:

1. The door reads it (at most 4 MiB), checks its digest and media type, and checks the caller, the tag's rules (§4, §7) and the quota.
2. It puts the manifest into distribution under a **private tag made from its digest** (`m-<digest>`), never the user's tag. distribution checks that the layers are there. The private tag is a safeguard: without it, distribution's own collector can delete every layer (§8).
3. In one transaction: the manifest, its layers, the tag, the audit record and the event.
4. The client gets its 201.

If the door dies between 2 and 3, distribution holds a manifest nobody can see, and the client's retry succeeds. Two pushes to one tag are ordered by the database.

**Pulling:** the door finds a tag's digest in Postgres and fetches the manifest by digest. A manifest that isn't in Postgres is a 404, whatever distribution has.

**Tags exist only in Postgres.** So do **referrers** (signatures, SBOMs, attestations), found by the manifest's `subject`. distribution v3.1.5 has no referrers API; the door serves it, and answers a push that has a subject with `OCI-Subject`, so clients don't fall back to tags for it.

**Blobs** pass straight through once the repo is checked; distribution checks digests. The door records each finished upload's size, for the quota.

**Mounting** a layer from another repo needs `repo.packages.read` there, checked for the caller and the token. If it isn't allowed, or the layer or repo doesn't exist, the answer is the same: an ordinary upload begins. Nobody learns that another repo has a layer, as with LFS.

**Pull addresses.** Clients, kubelets included, must reach the bucket. Where they can't, distribution's redirect is turned off and blobs stream through.

## 7. What Hagane adds

**Provenance.** Each manifest has the server's own record: who pushed it, for whom if an agent, with which credential, and for a job its run, workflow and commit. An image's `org.opencontainers.image.revision` label is a claim by whoever built it; this is a fact, and the pages show them apart. It says which run *pushed* the image. It can't prove what was in it. [Signed attestations](attestations.md) carry the same record, signed, to verifiers outside Hagane.

**Audit and events.** `package.published`, `package.tagged` and `package.deleted` go to the audit log and the outbox. A pull is a log line (`package.pulled`), one per manifest: Hagane has no high-volume audit class yet, and the audit log's records are chained one by one, which kubelets would make a bottleneck.

**API and pages:** list a repo's and an org's packages; an image's tags, digests, sizes, provenance and referrers; point a tag at a digest; delete a tag or a manifest.

**Immutable tags.** A repo setting with patterns (`v*`). A matching tag can be created but not moved, and only deleted with `repo.packages.delete`. Pushing the same digest again is fine.

**Quota.** `HAGANE_PACKAGE_QUOTA` a repo, 50 GiB by default, each layer counted once per repo. It's checked at every request of an upload, whose body is cut off at what's left, and again at the manifest. An image that's already there may be tagged with none left.

**Deleting an image** deletes what only it names: an index's manifest for each platform, and the referrers. Otherwise nothing is freed, since those still name the layers. Deleting a manifest that an index still names is refused. **Legal holds** refuse deletion.

```
packages           id, repo_id, image ('' for the repo's own)            UNIQUE (repo_id, image)
package_manifests  package_id, digest, media_type, artifact_type, subject, size,
                   pushed_by, on_behalf_of, credential_id, task_id, commit_sha, created_at, deleted_at
package_tags       package_id, tag, digest, moved_by, moved_at
package_layers     package_id, manifest_digest, layer_digest
package_blobs      repo_id, digest, size, created_at                     PRIMARY KEY (repo_id, digest)
```

*As built (R1):* the tables have no policies. Definer functions are the only way in, and check the caller's permissions once a call. `package_manifests` also keeps the run's number and workflow, since a run may be gone before its image, the annotations referrers show, and an index's children, which deletion will need.

A layer isn't in a repo until `package_blobs` has it, whatever distribution says, and a manifest may name only those. So each one's size is known, and counted by the door rather than taken from the manifest. A layer no manifest names counts too, as its bytes are there; `hagane registry-forget` drops those, to go with a collection. A purged repo's manifests are queued (`package_garbage`) and deleted from distribution, which R2's deletion uses too.

*As built (R2):*
- **A push racing a deletion.** distribution deletes a manifest whoever pushed it last. So a deleted one is queued for an hour later, a push of the same one takes it off the queue, and the worker holds the row's lock until distribution has answered, so that a push meanwhile waits and stores it again. One that fails is tried again after 10 minutes and doesn't hold up the rest.
- Rows are deleted, not marked (`deleted_at` is dropped from the plan); the audit log keeps what was there.
- Deleting a version also deletes untagged platforms that no other index names, and untagged referrers, and theirs. Layers no manifest in the repo names stop counting at once, and nobody can download them. But a push under way may have been told they're there, so for an hour a pusher still is, and for a day a manifest may name one (`package_blobs.freed_at`). It then counts again; the rest go with `hagane registry-forget`, a day later.
- Immutable tags are `package_settings.immutable_tags`, up to 20 patterns with `*` and `?`.
- An index's platforms are recorded when it's pushed, so its page doesn't ask distribution.
- Only a manifest's annotations are shown as its builder's claims. Labels in the image's config, where Docker puts `org.opencontainers.image.revision`, aren't read.

## 8. Garbage collection

**This was the design's weak point.** distribution collects garbage only while nothing is uploading, and by walking the whole bucket. R4 has Hagane collect while running instead; see below.

- **Never without the private tags.** distribution's `garbage-collect -m` (delete untagged), run on a store with no tags, marks every image's layers for deletion. Operators are often told to use `-m`. With a private tag on each manifest it does no harm, and the door must never store a manifest without one.
- **At first:** a deletion is immediate for users and for the quota, but the bytes stay. An operator can reclaim them in a window: the door answers uploads with 503 while pulls go on, and distribution's collector runs. In a large bucket that may take hours, so many installs won't.
- **Later (R4):** Hagane collects while running, since Postgres knows which layers are used. A layer no manifest names, and untouched for a day, is deleted from the bucket. That ties us to distribution's layout in S3, and needs care where a push reuses a layer as it's being deleted. GitLab and Harbor both ended up here.

Whether R4 is urgent depends on how much CI pushes. Retention rules (R3) don't help the bill without it.

*As built (R3):*
- **Off by default** (Dan, 2026-12-27). A repo's rules are its own (`package_settings.retention`) or, when it has none, its org's default (`org_package_settings`, `org.packages.write`). With neither, nothing goes. A repo can opt out of its org's with rules of its own that delete nothing (`{}`).
- **The rules.** `untagged_days` deletes versions without a tag pushed that long ago. "Versions" means what the API lists: not an index's platforms, nor what refers to another version that's here. Those go with their version, as a deletion takes them, unless they have tags of their own. Up to 10 tag rules (`pattern`, `older_than_days`, `keep`) delete an image's tags matching the pattern that were set that long ago, but its `keep` newest matching ones. An immutable tag never goes. The version a deleted tag named is then untagged, and goes by `untagged_days` in the same round if it's old enough.
- **The worker** (`RunPackageRetention`, hourly in `hagane serve`; `RetainPackages` for tests) calls `hagane_package_retain` with 50 repos at a time until each repo with rules has been looked at once. A round is marked with its start, so a repo isn't looked at twice. It skips repos that are archived, importing, deleted or under a legal hold, each enterprise under its hold lock as chat's expiry does. A deletion is R2's own (`hagane_package_remove`, which the API's deletion now calls after its permission check), so garbage, freed layers and the hour's grace are the same. Each image's batch is one `package.expired` audit record by `hagane` (`system`, operation `retention`) with the tags, the count, the first 100 digests and the rules. Webhooks aren't told.
- **The collection window** is `registry_window`, one row, set by `hagane registry-window open [duration] | close | status` (2 hours by default, 24 at most, so a forgotten window closes by itself). While it's open, every replica's door refuses pushes (uploads and manifest writes, not pulls) with 503 `UNAVAILABLE` and a `Retry-After`. Each replica reads the row at most every 5 seconds. The operator then runs distribution's `garbage-collect` (docs/guides/registry.md).
- **Checked** with the real binary in the tests, distribution v3.1.5 on a directory: a month-old untagged image and two of three old `agent-*` tags gone, with what they named; an immutable tag, the newest agent tag, a tagged index's platform and a new image kept; nothing gone with no rules, with the repo's empty rules over the org's, or under a hold. A push refused in the window, and a pull let through. **Not checked:** many repos, and S3.

*As built (R4):*
- **What's collected.** `HAGANE_REGISTRY_BUCKET_URL` names distribution's own storage, its `rootdirectory`: `file:///var/lib/registry`, or `s3://bucket/prefix` with `HAGANE_REGISTRY_BUCKET_S3_ENDPOINT` and `_PATH_STYLE=1` for MinIO. Without it, nothing changes, and distribution's `garbage-collect` frees the bytes. With it, a worker in each `hagane serve` (`RunPackageCollect`, every 6 hours; `CollectStorage` for tests) lists `docker/registry/v2/blobs/sha256/*/*/data`. That is distribution's layout, the same on a disk and in S3, and the tie to it the design expected. Blobs written in the last hour are left alone. The rest are checked against Postgres 500 at a time. A blob goes when no repo's `package_blobs` has it (a freed one counts for a day, plus the backup window, since a push may still name it), no manifest is it, no queued deletion is, and no push holds a lease on it. Only its `data` is deleted: distribution's links to it stay, and answer as a missing blob, and its own collector tidies them when it runs.
- **The race** is a push reusing a blob as it's deleted. distribution finds the bytes there and keeps them, and Hagane records the blob only after distribution answers. So before the door forwards an upload's last request, a mount, or a manifest (whose bytes are a blob too), it takes a lease on the digest (`package_leases`) under a shared lock on it. It drops the lease once it has recorded what distribution did. The collector deletes each digest in a transaction that holds the same lock, exclusively, and checks again under it. Either the lease comes first and the blob stays, or the deletion does and the push stores the bytes anew. A lease a crash left lapses after a day. Every door takes leases, whether or not it collects, so replicas can be mixed.
- **distribution's blob descriptor cache must be off** (no `storage.cache.blobdescriptor`): a cached descriptor says a deleted blob is still there.
- **Checked** in the tests, distribution v3.1.5 on a directory bound from the host: a deleted image's layer and manifest gone from the disk, and everything named kept; the same image pushed again and pulled whole; the collector run inside the door's request, just after distribution answered each request of a push and before Hagane recorded it, collecting nothing of it (with leases off, that push fails: the layer is gone); and 12 rounds of a push racing a collection, each pulled whole. **Not checked:** S3 (MinIO or AWS), and a bucket of millions of blobs, whose listing takes as long as it takes.

## 9. Running it

- distribution **v3.1.5 or later**: that release fixed several security problems. Its debug port off, and reachable only from the door.
- Several replicas share one bucket and one `http.secret`. The bucket or prefix is its own, apart from `HAGANE_BLOB_URL`'s.
- Small installs: one replica with a directory.
- **Encryption at rest** is the instance's, not each enterprise's: distribution's S3 driver takes `encrypt: true` and `keyid: <KMS key ARN>` for SSE-KMS on its bucket. An enterprise's own key (customer-kms.md) doesn't cover images and packages yet, since distribution shares a layer between every repo that pushes it (customer-kms.md §3.3).
- forge-operator deploys it as a resource of its own. It can also renew clusters' pull secrets, which need a bot's token with `packages:read`: Hagane's tokens always expire.

## 10. Slices

| | What | Done when | Needs |
|---|---|---|---|
| **R0** | A spike: distribution behind a stub that rewrites names | **Done**, [results](../spikes/registry/README.md) | |
| **R1** | **Built** (00122). Permissions, tokens, the door, Postgres records, quota, audit and events, `packages:` in workflows. Agents can't push yet | A job pushes an image; a kubelet pulls it; a rename keeps it; a revoked token stops at the next request | R0; the LFS credential code split so both use it |
| **R2** | **Built** (00126). Pages and API, provenance, deletion, immutable tags, agents' pushes and promotion | An agent's image reaches `v1.2.0` only by approval, with its run shown | R1 |
| **R3** | **Built** (00228). Retention rules, the collection window | Old untagged images go by themselves | R2 |
| **R4** | **Built** (00229). Collecting while running | Bytes are freed with pushes going on, under a race test | R3 |
| **Attestations** | **Built** (00331). Signed SLSA provenance and a job's attest API: [attestations.md](attestations.md) | `cosign verify-attestation --key` passes on a job's image | R2 |
| **Later** | `on: registry_package`, other package formats over the same door. Pull-through caching of images is [the dependency proxy](dependency-proxy.md), P1 built (00332) | | |

**Checked in R1,** with the real binary, distribution v3.1.5 on MinIO, and TLS before it: Docker 29.10, Helm and ORAS; BuildKit's own push of two platforms with provenance, an SBOM and a registry cache; a k3s 1.34 kubelet with a pull secret, and refused without; a workflow's job on forgejo-runner pushing, and one without `packages: write` refused; Hagane killed twice during a 400 MB push, which left no tag, and a retry that worked; `garbage-collect -m`, after which every image was still pulled; and each recorded size against the bucket's. **Not checked:** AWS's own S3.

**Checked in R2,** with the real binary, distribution v3.1.5 on a directory, and skopeo: an agent's `v1.1` refused and its `agent-fix` pushed; `v1.2.0` refused before approval, set after it, and refused for another digest; an immutable tag not moved; an image of eight platforms deleted (17 manifests), pushed again within the hour, deleted again, collected from distribution, pushed once more and pulled whole. **Not checked:** an agent's run on a real runner (tests cover it), and S3 again.

**Tests that matter most:**
- A repo that takes a renamed or deleted repo's name sees none of its images.
- No path (encoded, `..`, odd case) reaches another repo, with the door's check removed, so that distribution's own is tested too.
- A mount the caller may not make looks the same as one of a layer that doesn't exist.
- A fork's job, a read-only job and an agent can't move a tag.
- A token fetched from an allowed address is refused from one that isn't.
- `garbage-collect -m` on the bucket leaves every recorded image pullable.
- Killing the door at each step of a push never leaves a tag without a manifest, or a push without an audit record.

## 11. Decided (Dan, 2026-12-23)

1. **Public images from a private repo:** no by default, and not in R1. Later a per-image setting that only admins may change, and that is audited.
2. **Agents' tags:** `agent-*` freely, anything else by promotion with approval (§4).
3. **Quota:** 50 GiB a repo, for now.
4. **Reclaiming storage late** is acceptable for the first releases (§8), so R3 comes before R4.
