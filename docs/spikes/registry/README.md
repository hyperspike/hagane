# Spike: a door in front of distribution (R0)

*2026-12-23, for [the registry design](../../design/registry.md). The code was thrown away.*

**The design holds.** Every client tried pushes and pulls through a door that serves tags and referrers itself, renames repos on the way, and leaves distribution only blobs and manifests. Garbage collection turned up two things the design had missed.

**Setup.** A 500-line Go door with its records in memory, distribution v3.1.5, and MinIO, on one Docker network over plain HTTP. The token endpoint answers `GET` only.

## Clients

| Client | Did | Notes |
|---|---|---|
| Docker 29.10 | login, build, push, pull, mount across repos | Tries `POST` for a token, takes the 405, uses `GET` |
| Podman 6.2 | login, pull, push, mount, zstd layers | |
| k3s 1.34 (containerd 2.1) | A pod pulled with an `imagePullSecret`; one from a repo its secret can't read failed | `POST`, 405, `GET` |
| Helm 4.3 | login, push, pull, newest version from the tag list | `POST`, 405, `GET` |
| ORAS 1.5 | login, push, attach, discover, copy between repos with referrers | |
| cosign 3.1 | sign, verify, attest, verify-attestation, with a key | Uses the referrers API. It made no fallback tags |

## Security

- A token for one repo reached no other, by name, `..`, encoded slashes, doubled slashes, upper case or the internal name.
- **With the door's own check removed, distribution refused** both a read and an upload, since the internal token names one repo.
- A mount from a repo the caller can't read, from one that doesn't exist, and of an unknown layer all began an ordinary upload. The first two answers were the same but for their random ids.
- After a rename, the images were at the new name, and a new repo with the old name had neither tags nor layers.
- A revoked reader's token, still in date, was refused at once.
- distribution's upload `_state` shows the client the internal name, so the repo's id. Harmless, since the id isn't a secret.

## Behaviour

- **An upload outlives its tokens.** One `PUT` took 80 seconds with a 5-second client token and a 60-second internal one, and succeeded. The next request was refused.
- Chunked uploads, upload status and a wrong digest behave through the door.
- **Speed:** 1 GiB took 7.7 s through the door and 7.2 s without it, on average over three runs that varied by more than that. The door used 14 MB of memory.
- S3 redirects last 1200 seconds.
- Two distributions on one bucket saw each other's blobs.
- **Key rotation:** with both keys in its JWKS file, distribution took tokens signed by either. With only the old one, it refused the new.

## Garbage collection

1. **`garbage-collect` keeps manifests that have no tag.** An image still pulled afterwards, and unused blobs went (3.2 GB to 116 MB).
2. **`garbage-collect -m` would have destroyed every image.** `-m` means "delete untagged". Where a repo has no tags at all, distribution v3.1.5 skips its manifests *without marking their layers as used*, so a dry run listed all layers of all images for deletion. The option is commonly recommended.
   - **The fix:** the door stores each manifest under a tag of its own (`m-<digest>`) and not only by digest. `-m` then removed nothing, and the image still pulled.
3. **Deleting an image must delete its children.** Docker pushes an index naming a manifest per platform. With only the index deleted, collection freed nothing, with or without `-m`.

## Not tried

- Real S3, or any store but MinIO. TLS.
- Older clients, BuildKit's own push, keyless signing.
- Many clients at once, or killing the door in the middle of a push.
- How long collection takes on a large bucket.
