# The dependency proxy

*Design, 2026-12-27; slice P1 (container images) is built, in 00332–00333, and P2 (npm, PyPI and Maven upstreams, §11) in 00336. It is the "pull-through caching" row of [the registry](registry.md) §10, and Dan's decision of 2026-12-27: container images first, then npm, PyPI and Maven upstreams through [the package registries](packages.md).*

An org's pull-through cache for Docker Hub, GHCR, Quay or any OCI registry. A CI job that pulls `alpine` a thousand times a day reaches Docker Hub once in a while, keeps working when Docker Hub is down or rate-limiting, and pulls only what the org's owners allow.

**The main choices:**

1. The proxy is **in the door**. It is a name space of the registry that exists already, with the same tokens, the same storage and the same records in Postgres.
2. **Manifests are kept in Postgres, and blobs are kept in distribution.** Both are fetched lazily, the first time a client asks for them.
3. **Everything is keyed by its upstream.** Two upstreams can't serve each other's images, and nothing fetched from one is ever served under another's name.
4. Upstream requests go through **the egress client**, with its rules, on every hop.
5. Upstream credentials are **sealed**. They go to the upstream and nowhere else.

## 1. Addressing

```
hagane.example/acme/proxy/docker.io/library/alpine:3.20
               └org┘└────┘└alias──┘└image────────┘
```

- `{org}/proxy/{alias}/{image}`. An alias is the name an org's owners give an upstream: an OCI path component of up to 64 characters (`ghcr.io`, `quay`, `internal-mirror`). The image is the upstream's own name for it.
- **Docker Hub is `docker.io`**, and a one-part name gets `library/` as on Docker Hub itself: `acme/proxy/docker.io/alpine` is `library/alpine`. The two spellings share one cache entry.
- **Why `proxy` can't collide with a repo.** The door's names are `{owner}/{repo}[/{image}]`, and repo names are anything OCI can say, so no second segment is free by the name rules alone. The only names that OCI allows and repo names don't are those ending in `.git`, which nobody would want to type. So `proxy` is reserved **only in orgs that have the proxy on**:
  - An org with a live repo named `proxy` (in any case) can't turn on an upstream. The API answers 409 and says to rename it.
  - In an org with an upstream turned on, a repo can't be created, renamed, transferred or restored as `proxy`. A trigger on `repos` refuses it as the name being taken (`repos_live_name`), which every way of naming a repo already reports as a 409.
  - Both take one advisory lock per org, so they can't race. And if a repo named `proxy` exists anyway, the door treats the name as that repo's. Nothing in another org, and no personal repo, is affected.
- A proxy name needs at least four segments (`org/proxy/alias/image`). OCI's 255-character limit applies to the whole name.

## 2. Who may pull through

A pull through the proxy can cost the org Docker Hub's rate limit and its cache quota. So:

| Caller | Pulls through |
|---|---|
| An org member, or an agent acting for one, whose credential carries `repo.packages.read` (the `packages:read` scope) and meets the org's SSO and IP allowlist | Yes |
| A job token of a running task of one of the org's repos, with `packages: read` (the default) | Yes |
| A token restricted to repos (`repo_ids`) none of which is in the org | No (a 403) |
| Anyone else, signed in or not | No: the name doesn't exist (404), or for nobody signed in, a 401 to sign in |

- **Anonymous pulls never trigger an upstream fetch.** A public repo's images are pullable by anyone, but the proxy isn't a repo and isn't public, even when it has cached something.
- A member whose credential lacks the scope gets a 403 that names it. Outsiders learn nothing about which upstreams exist.
- The check is `hagane_proxy_may` in Postgres. Every cache function calls it, and the token endpoint asks it, as with repos. A token only narrows (`repository:acme/proxy/docker.io/library/alpine:pull`), and the door checks again on every request.
- **The proxy is read-only.** Pushes, deletes, tag lists, referrers and `_catalog` are refused.

## 3. Upstreams

`package_upstreams`, one row per org and alias, set by the org's owners (`org.packages.write`, read with `org.packages.read`):

| Field | |
|---|---|
| `alias` | as in §1 |
| `format` | `oci`, `npm`, `pypi` or `maven` (§11). An alias is one upstream's per format |
| `url` | `https://…` (http only in tests). Docker Hub's is fixed |
| `enabled` | off until an owner turns it on |
| `username`, password | optional; the password is sealed, write-only, and never shown (`has_password`) |
| `images` | glob patterns (`*`, `?`) of upstream image names, or package names (§11), that may be pulled; none means every name |
| `blocked` | glob patterns of names never pulled from it, whatever `images` says (00336) |
| `tag_ttl_seconds` | how long a tag, or a package's document (§11), is trusted before it is checked again; 10 minutes by default |
| `cache_days` | how long an entry nobody pulls is kept; 30 by default |

- **Docker Hub is preconfigured but off.** Every org has a `docker.io` entry, listed with `enabled: false` until an owner turns it on. Its URL is `https://registry-1.docker.io` (`ProxyOptions.DockerHub` can name a mirror, and the tests' fake). Deleting it resets it to the default.
- **Credentials are sealed** with `internal/secrets`, bound to `package_upstreams.password.{id}`. Without a secret store, credentials are refused, and an upstream without them still works. Audit records name the upstream and whether it has a password, never the password.
- **Changing an upstream's host forgets its password,** unless a new one comes in the same request. Otherwise an owner, or a stolen owner token, could point the URL at a host of their own and receive the credential.
- Deleting an upstream deletes its credential and its cache entries (their bytes are collected, §5).
- **Egress.** Every upstream request uses the egress client: a 10-second dial timeout, no proxy, and no private, loopback, link-local or CGNAT addresses, checked on the address actually dialled. `HAGANE_UPSTREAM_ALLOW` names private networks that may be reached, as `HAGANE_IMPORT_ALLOW` does for importers. The egress client follows no redirects itself. The upstream client follows up to five, because Docker Hub and GHCR serve blobs from a CDN:
  - each hop is dialled through the same checks;
  - no hop may go from https to http;
  - `Authorization` is dropped when the host changes.
- **Token auth as Docker Hub does it.** On a 401 with a `Bearer` challenge, the client fetches a token from the realm (with Basic credentials if the upstream has them) and retries once. The realm is an address the upstream chose, so it goes through egress too, must be https (outside tests), and its answer is capped at 64 KiB. Tokens are kept in the process's memory, per upstream and scope, until 30 seconds before they expire. They are never put in Valkey (caching.md, rule 5). On a `Basic` challenge, the credentials are sent to the upstream's own host only.

## 4. Caching

```
proxy_manifests  upstream_id, image, digest, media_type, body (≤ 4 MiB), size, fetched_at, pulled_at   PK (upstream_id, image, digest)
proxy_tags       upstream_id, image, tag, digest, checked_at, pulled_at                                PK (upstream_id, image, tag)
proxy_blobs      upstream_id, digest, size, fetched_at, pulled_at                                      PK (upstream_id, digest)
```

**Manifests by digest are immutable** and kept until they go unpulled for `cache_days`. A manifest is pinned to its upstream and its image: `library/alpine@sha256:…` is served only if that upstream gave it for that image.

**Tags** are trusted for `tag_ttl_seconds`. After that, the next pull checks the tag upstream with a `HEAD`, which Docker Hub doesn't count against its rate limit:
- the same digest: `checked_at` moves on, and the cached manifest is served;
- another digest: the manifest is fetched with `GET`, stored, and the tag moved;
- a 404: the tag is gone upstream, so it's dropped here, and the client gets a 404;
- anything else (no answer, a 5xx, a 401, a 429): **the cached tag is served**, and the failure is counted and logged.

A pull of a tag that was never cached needs the upstream. If the upstream can't be reached, the client gets `UNAVAILABLE` (a 503) saying so.

**Blobs** are fetched the first time a client asks for one:
- The upstream's bytes are streamed to the client and, at the same time, into distribution under `p/{upstream id}`. That is one storage name per upstream, so a layer shared by many images of an upstream is stored once. distribution keeps every blob once by digest anyway, whichever names link it.
- The fetch carries on if the client goes away, so a cancelled pull still fills the cache.
- **Digests are checked by Hagane while streaming, and by distribution when the upload ends.** A blob whose bytes don't match is never recorded. The client's connection is cut, and clients check the digest too.
- **Deduplication across upstreams.** If another upstream's cache has the digest, the upstream is asked with a `HEAD` whether this image has it, and if it does, distribution mounts the blob from the other name instead of fetching it. Without that `HEAD`, a caller could name a digest that only another org has and receive it.
- A blob recorded in Postgres that distribution no longer has, after distribution's own `garbage-collect` (which deletes every blob no stored manifest names) or a lost bucket, is fetched again. The proxy never stores manifests in distribution, so that is a cache miss, not a fault.
- The write is leased as a push's is (registry.md §8, R4), so Hagane's own collector can't delete a blob that is being stored.

**While the collection window is open,** and when the org's cache quota is used up, misses are **passed through without being stored**. Pulls go on working, and they just aren't cached.

`pulled_at` moves on a pull at most once an hour, so a busy cache doesn't write a row per pull.

## 5. Quota, retention and collection

- **Quota per org:** `HAGANE_PROXY_QUOTA` bytes (50 GiB by default) across all of an org's upstreams, manifests and blobs. A miss that would pass it is passed through without being stored, not refused.
- **Retention:** an entry not pulled for its upstream's `cache_days` is deleted by `hagane_proxy_expire`. It runs in each round of the package retention worker (R3, `RunPackageRetention`, hourly). Tags go first, then manifests that no remaining tag names, then blobs.
  - Unlike repo retention, this one is **on by default**: it is a cache, and what it deletes can be fetched again.
  - Legal holds don't apply, since a cache entry is a copy of someone else's image, not the org's record.
  - Each round is one log line with what went. It isn't audited, as nobody chose it.
- **Collection:** a blob no row of `proxy_blobs` or `package_blobs` names is garbage for R4's collector (`hagane_package_unnamed` now also looks at `proxy_blobs`). Without R4, distribution's `garbage-collect` frees the bytes, and §4's re-fetch covers what it took.

## 6. Audit and metrics

- **Pulls are log lines**, as repo pulls are (`registry: proxy pull`, with the org, upstream, image, ref and digest). They aren't audit records, for the reason in registry.md §7.
- **Upstream requests are counted:** `hagane_upstream_requests_total{format, kind, result}`, where `kind` is `manifest`, `manifest_head`, `blob`, `blob_head` or `token` for images, and `metadata`, `metadata_check` (a conditional GET past the TTL), `file` or `checksum` (Maven's `.sha1`) for packages; `result` is `ok`, `not_found`, `refused` (egress or a redirect rule), `error` or `digest` (bytes that didn't match). Also `hagane_proxy_cache_total{format, kind, result}`, where `kind` is `manifest` or `blob` for images and `metadata` or `file` for packages, and `result` is `hit`, `miss` (fetched and cached), `stale` (served from the cache because the upstream failed) or `passthrough` (fetched and not cached).
- **Changes to upstreams are audited:** `org.package.upstream.updated` (`setPackageUpstream`) and `org.package.upstream.deleted` (`deletePackageUpstream`). The detail has the format, alias, URL, whether it's enabled, the patterns and the blocklist, the TTLs, and whether a password was set, kept or removed. It never has the password.

## 7. Security

- **Digests are checked:** a manifest's is computed from its bytes, and one asked for by digest must match it. A blob's is checked while streaming and again by distribution.
- **No upstream credential reaches a client.** Only a fixed list of the upstream's headers is copied to the client (`Content-Type`, `Content-Length`, `Docker-Content-Digest`). Upstream bearer tokens stay in the process, and the API never returns a password.
- **No fetch reaches a private address** that isn't allowed, through the URL, a token realm or a redirect. The check is made on the dialled IP, so DNS can't get round it.
- **No poisoning between upstreams:** every row is keyed by the upstream's id, and storage names are per upstream, so a manifest, tag or blob from one is never served as another's. Content-addressed blobs are shared between upstreams only by a mount that the upstream has confirmed with a `HEAD` (§4).
- **The allowlist is checked before any upstream request,** on the upstream's name for the image (after `library/`).

## 8. What it doesn't do

- **Signing and scanning.** It caches what the upstream serves, checked by digest only. Signatures travel as referrers and aren't cached in P1 (the referrers API is refused on proxy names). Scanning a cached image is [the SBOM work](sbom.md) and the security findings, once they read packages. The proxy adds no claim of its own.
- **Pushes**, and the tag list and catalog of an upstream.
- Pre-fetching, and keeping a tag pinned when the upstream moves it.
- **Org export** leaves upstreams out: their credentials are sealed to this installation. They are counted as left out.

## 9. For package upstreams

These parts are reused by npm, PyPI and Maven upstreams (§11):

- **`package_upstreams`**, with `format`: configuration, the alias, the allowlist, and the two TTLs. Its SQL functions take the format already. The settings API is the OCI one for now; npm's would be the same three operations for another format.
- **Sealing** (`SetPackageUpstream` in `internal/server/package_upstreams.go`): AAD on the row, the rule that a host change forgets the password, and the audit detail that never names it (`hagane_package_upstream_json`).
- **`internal/upstream`**: the upstream client. It does egress on each hop, the redirect rules, Basic and Docker-style bearer auth with an in-process token cache, size limits, and the metrics. Only the bearer challenge is OCI's; npm and PyPI would use Basic or a bearer token as configured.
- **The cache policy:** immutable content kept until unpulled for `cache_days`, mutable names (tags here, dist-tags and simple-index pages there) re-checked after a TTL with the cheapest request the upstream has, served stale when the upstream fails, and passed through when the quota is used up.
- **`hagane_proxy_caller` and `hagane_proxy_may`:** who may pull through an org's upstreams.

## 10. Slices

| | What | Status |
|---|---|---|
| **P1** | Images: upstreams API and SPA section, the door's proxy names, manifests and tags in Postgres, blobs in distribution, TTLs, serve-stale, quota, retention and collection, metrics | **Built** (00332–00333) |
| **P2** | npm, PyPI and Maven upstreams on the same table, behind the package registries (§11) | **Built** (00336) |
| later | Referrers through the proxy; a per-org rate limit on upstream fetches; one fetch for concurrent misses of the same blob across replicas | |

**Checked in P1,** in `internal/server/registry_proxy_test.go`, against real distribution v3.1.5 as storage and a fake upstream (an `httptest` server speaking the OCI distribution API, with bearer-token auth like Docker Hub's and a CDN redirect for blobs):
- pulls fetch a manifest and its blobs once, then serve them from the cache;
- the tag TTL is honoured with `HEAD`;
- a down upstream still serves the cache;
- credentials are sealed and never shown;
- private addresses are refused in the URL, the realm and a redirect;
- a non-member is refused;
- retention collects stale entries;
- two upstreams with the same image name stay apart;
- the reserved name.

**Not checked:** the real Docker Hub, GHCR or Quay (the tests never reach the internet), Docker or containerd as the client, S3 storage, and many replicas filling the same blob at once.

## 11. Package upstreams: npm, PyPI and Maven

*Built, 2026-12-27, in 00336, on [the package registries](packages.md) and on this proxy's table, client and cache policy (§9).*

An org's registries of npm, PyPI and Maven packages (`{host}/api/packages/{org}/{format}/`, packages.md) also serve the public packages a build needs. A name the org's registry doesn't have is fetched from one of the org's upstreams of the format, cached, and served from the cache from then on. So one address in `.npmrc`, `pip.conf` or `settings.xml` serves the org's private packages and the public ones, and a build keeps working when npmjs.org, PyPI or Maven Central is down.

### The rule: local names are never an upstream's

Dependency confusion is the main risk of a registry that serves both: an attacker publishes a package under the name of one of the org's own, with a higher version, and a build that asks for the name gets theirs. **Local wins by name, not by version:**

- **A name the org's registry has is never served from an upstream.** Not a version that only the upstream has, not a file the org's version lacks, and not to someone who can't read the org's package (they get the same 404 as for a name that isn't anywhere). Whoever asks, and whatever they may read.
- **A name the org had** (every version deleted, kept in `pkg_retired`), and a Maven artifact being deployed (`pkg_pending`), **count as the org's.** Deleting a package doesn't hand its name to an upstream.
- **npm's `@{org}` scope never goes upstream at all,** whether or not the org has the name. Only the org can publish there (packages.md §2), so nothing else in it is anyone's.
- Each upstream can have an **allowlist** (`images`) and a **blocklist** (`blocked`) of name patterns: `@corp/*` and `left-*` for npm, `org.apache.*` for Maven (`group:artifact`). A name is fetched only from an upstream whose allowlist lets it through and whose blocklist doesn't. An owner who names an internal group or scope that isn't published here yet blocks it on every public upstream.
- **Several upstreams of one format:** those with an allowlist are tried first, then the rest, by alias. **Only the first one whose patterns let a name through is asked.** A 404 there is the answer: the next upstream isn't tried, so a private Nexus's miss can't fall through to npmjs.org.

The rule is `hagane_pkg_is_local` in Postgres. `hagane_pkg_upstream`, which picks the upstream, answers `local` for such a name before it looks at who's asking. And **every cache function checks it again** (`hagane_proxy_pkg_check`), so a cached document or file of a name the org has since published is never served, and no Go path can store one.

### Upstreams

- **npmjs.org, pypi.org and maven-central are every org's,** listed with `enabled: false`, as `docker.io` is. Their addresses are fixed (`https://registry.npmjs.org`, `https://pypi.org`, `https://repo.maven.apache.org/maven2`); `HAGANE_PROXY_NPMJS`, `HAGANE_PROXY_PYPI` and `HAGANE_PROXY_MAVEN_CENTRAL` can name mirrors, and the tests' fakes.
- **Owners add others** with a URL and credentials: a private Nexus, Artifactory or Verdaccio. A PyPI upstream's URL is the index's, above `simple/` (one given with `/simple` is taken without it).
- **Credentials** are sealed as in §3, and sent up front, as npm, pip and Maven send theirs: Basic with a username, or the password as a bearer token without one. Only to the upstream's own host: PyPI's files on another host (`files.pythonhosted.org`) and a redirect elsewhere get none.
- **The settings API** is §3's, with `format`: `GET /orgs/{org}/package-upstreams[?format=]` lists every format this forge serves (images with a registry, packages with a blob store), `PUT` and `DELETE …/{alias}?format=npm` set and delete one (`oci` by default). No operation was added.
- **Only an image upstream reserves the repo name `proxy`** (§1). Package registries' addresses don't use it.

### Documents

| Format | Document | Fetched from | Kept |
|---|---|---|---|
| npm | the packument, full or abbreviated (by `Accept`), two entries | `{url}/{name}`, `@scope%2fname` for a scoped one | as given |
| PyPI | the project's page | `{url}/simple/{name}/`, PEP 691 JSON preferred, PEP 503 HTML otherwise | read into its files: name, absolute URL, sha256, size, `requires-python`, yank, core metadata's sha256 |
| Maven | an artifact's `maven-metadata.xml` | `{url}/{group/as/dirs}/{artifact}/maven-metadata.xml` | as given, once its `groupId` and `artifactId` are the ones asked for |

- A document is cached in `proxy_pkg_docs` (at most 32 MiB), with the upstream's `ETag` and `Last-Modified`.
- **The TTL** is the upstream's `tag_ttl_seconds`. Past it, the next read is a **conditional GET**, the cheapest request these registries have:
  - a 304 moves `checked_at` on, and the cached document is served;
  - a 200 replaces it;
  - a 404 or 410 drops the name's documents, and the client gets a 404;
  - anything else (no answer, a 5xx, a 401, a 429) **serves the cached document, stale**, counted and logged.
- **Rewritten as it's served, so files are fetched from here:**
  - npm's `dist.tarball` becomes `{base}/api/packages/{org}/npm/{name}/-/{file}`, and `integrity` and `shasum` stay the upstream's;
  - PyPI's page is Hagane's own (packages.md §5), JSON or HTML by `Accept`, its links relative (`../../files/{name}/{file}`), its `#sha256=` the upstream's;
  - Maven's has no addresses, and its checksums are computed from it, as for the org's own.
- PyPI's files the upstream gives no sha256 for aren't listed. A name that isn't normalized redirects to the one that is, as for the org's own.

### Files

- **Hashes are kept as the upstream gives them, and checked when a file is fetched,** before a byte of it reaches the client:
  - npm: `dist.integrity`'s sha512, and `dist.shasum`'s sha1, from the packument;
  - PyPI: the page's sha256; a wheel's core metadata (PEP 658, `{wheel}.metadata`) against the page's `core-metadata` sha256;
  - Maven: the upstream's `.sha1`, or its `.sha256` where there's no `.sha1`. A file with neither is missing.
- The file is spooled to disk (at most 2 GiB) and digested. **A file whose bytes don't match is refused (502) and not cached**, counted as `digest`, and logged. The fetch carries on if the client goes away, so the cache still fills.
- **A file is immutable once fetched.** It's kept in the blob store under `proxy/{format}/{upstream id}/…`, recorded in `proxy_pkg_files` with every digest, and never fetched again while it's cached. A blob the store has lost is fetched again.
- Maven's checksum requests (`.sha1`, `.md5`, `.sha256`, `.sha512`) are answered from the cached file's digests. **SNAPSHOTs aren't fetched:** a SNAPSHOT's plain name moves, and Maven Central has none.

### Who may pull through

As for images (§2), `hagane_proxy_caller`:

- **Allowed:** the org's members with `packages:read`, under its SSO and IP rules; and its repos' running jobs with `packages: read`.
- A member's token without the scope gets a 403 that names it.
- **Nobody signed in never makes Hagane fetch**, not even through the address of an org whose repos are public, and isn't served what's cached either. npm and PyPI answer them a 404, and Maven a 401, as for any miss (packages.md §6).
- Anyone else gets a 404.
- An upstream that's off serves nothing, its cache included.

### Caching, quota and expiry

§4 and §5's, with packages in them:

- **Quota.** The org's quota (`HAGANE_PROXY_QUOTA`) counts images, documents and files together (`hagane_proxy_used`). Past it, documents and files are served and not kept (`passthrough`), as are fetches while writes are refused.
- **Expiry.** A document or file nobody has read for its upstream's `cache_days` goes in the retention worker's round (`hagane_proxy_pkg_expire`). A file's bytes go to `blob_garbage`, collected as deleted packages' are, once the backup window has passed. The worker runs when the forge has a blob store, with or without a registry.
- **Busy caches.** `pulled_at` moves at most hourly.

### Audit and metrics

§6's: changes to upstreams are audited, with the format; pulls are log lines (`packages: proxy pull`, with the org, format, upstream, name, file and sha256); requests and cache results are counted, with `format` `npm`, `pypi` or `maven`.

### The SPA

Org settings › Packages › Dependency proxy lists the upstreams by format, says the rule above, and sets an upstream's format, address, credentials, allowlist, blocklist and TTLs (`ProxyUpstreams.vue`).

### Not done

- SNAPSHOTs from an upstream, and Maven's group-level metadata (plugin prefixes).
- npm's search and dist-tags endpoints for upstream names (`npm view` and `npm install` read the packument, which is served).
- A per-org rate limit on fetches, and one fetch for concurrent misses of the same file across replicas.
- Signatures: npm's registry signatures and attestations stay in the packument as the upstream gave them, and nothing here verifies them.

**Checked,** in `internal/server/package_proxy_test.go`, against fake npm, PyPI and Maven registries on `httptest`, with PyPI's files on another host. No test reaches registry.npmjs.org, pypi.org or Maven Central.

- For each format:
  - fetched once, then served from the cache, with the documents' links Hagane's and the upstream's hashes;
  - the TTL, with a 304, then a new version showing;
  - a tampered file refused (502) and not cached;
  - a down upstream serving its stale document and cached files, and a 503 for what was never fetched.
- The upstream's credentials go to it, and not to PyPI's files host. PEP 658's core metadata, and an upstream whose pages are HTML only.
- **Dependency confusion, in every format:**
  - the org's name served only from here, a version only upstream has a 404, and a member who can't read the org's package a 404, with the upstream never asked;
  - npm's `@acme` scope never asked for, with or without a local package;
  - a deleted PyPI project's name still the org's;
  - a blocklisted name;
  - `hagane_proxy_put_doc` refusing the org's name to a member, past the door.
- Nobody signed in, an outsider, and a token without `packages:read`, none of which makes the upstream be asked; the cache not served to nobody; an upstream turned off.
- Expiry by `cache_days`, its blob sent for collection, and passing through past the quota.
- The settings API: the public registries listed off at their fixed addresses, credentials never shown or audited, and a package upstream not reserving `proxy`.
- **Real tools** (`package_proxy_cli_test.go`, skipped without them): `npm install` of a package only the fake has, and `pip install` of a wheel from the fake's index (built by python3's standard library), both through Hagane. `mvn` isn't run.
