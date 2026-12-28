# Package registries: the core, and npm

*Design, 2026-12-27. The core and npm (P1) are built (00310); PyPI and Maven come next, on the same core. It follows [the OCI registry](registry.md) wherever a format doesn't force otherwise, and says where one does.*

npm packages, and later PyPI's and Maven's, kept by Hagane, at one address per org per format. Hagane keeps the record in Postgres and the files in the blob store (`HAGANE_BLOB_URL`), as release files and LFS objects are. There's no second server behind it, as there is for images: these formats are documents and files over plain HTTP, and Hagane serves both itself.

**The main choices:**

1. **Each package belongs to a repo** (Dan, 2026-12-27). The repo's permissions, visibility, quota and agents' rules are the package's.
2. **One address per org per format**: npm's `@acme` scope at `{host}/api/packages/acme/npm/`. The repo is found from the package, not from the address.
3. **The first publish links the package to a repo**: the one its own metadata names, or the job's that publishes it. Moving the link needs the org's owners.
4. **Versions are immutable**: a version, or a file, is never replaced, not even after it's deleted.
5. **One quota per repo for all its packages**, images included.
6. **An agent's publish is staged**: it's kept, but not listed, until a person releases it.

## 1. The core

### Tables

```
pkg_packages  id, org_id, repo_id, format, name, created_at, updated_at,
              linked_by, linked_at                            UNIQUE (org_id, format, name)
pkg_versions  id, package_id, version, metadata, released_at, staged_tags, deprecated,
              published_by, on_behalf_of, credential_id, task_id, run_number, workflow,
              commit_sha, created_at                          UNIQUE (package_id, version)
pkg_files     version_id, filename, blob_key, size, sha1, md5, sha256, sha512,
              content_type, created_at                        PRIMARY KEY (version_id, filename)
pkg_tags      package_id, tag, version_id, moved_by, moved_at PRIMARY KEY (package_id, tag)
pkg_retired   org_id, format, name, version, filename         PRIMARY KEY (all five)
```

- **`name`** is the format's own canonical name, within the org: npm's without its scope (`widgets` for `@acme/widgets`, since the scope is the org); PyPI's normalized (PEP 503); Maven's `groupId:artifactId`. So an org's rename renames its npm scope, and nothing moves.
- **`org_id`** is the repo's org, kept here for the unique name. A repo that moves to another org takes its packages along, and the move is refused if the other org already has a package of one of those names.
- **`metadata`** is what the format says of a version, as the client sent it, less what Hagane computes itself: npm's version document without `dist`, PyPI's core metadata fields, Maven's POM summary. Hagane builds each format's index from it.
- **Files** have every digest any client checks: `sha512` (npm's SRI), `sha256` (PyPI), `sha1` and `md5` (Maven, and npm's old `shasum`). All are computed while the file is spooled, never taken from the client. A client's claim is compared with them.
- **Tags** are npm's dist-tags, and the core's generic name for "this version is `latest`". PyPI has none. Maven's `latest` and `release` in `maven-metadata.xml` are computed, not tagged.
- **A version can have more than one file.** PyPI uploads an sdist and each wheel in its own request, and Maven a jar, its POM, sources and javadoc. npm has exactly one tarball a version. So publishing names a version and some files. A version is new only if `fresh` is asked for (npm). Otherwise the files join the version, but a filename that's there already is always refused.
- **`pkg_retired`** remembers each deleted version (`filename` '') and file. Publishing one again is refused, as npm's registry and PyPI refuse it, so that a cache or a lockfile never meets two different files under one name. The row has no key to the package, so deleting a whole package keeps it too.

As everywhere, the tables have RLS and no policies, and `hagane_pkg_*` definer functions are the only way in. Each checks the caller's permissions on the package's repo, once a call.

### The repo link

On a package's first publish, Hagane looks for its repo:

1. **The job's repo**, when the credential is a job token (`hgj_`). A workflow can only publish to its own repo's packages, so the link can't be wrong.
2. **The repo its metadata names**, when that's a repo of this org on this Hagane. For npm, `repository` (a string or `{url}`): `https://host/acme/widgets`, `git+https://host/acme/widgets.git`, `git+ssh://git@host/acme/widgets.git`, and `git@host:acme/widgets.git`.
3. **Otherwise it's refused**, with a message saying what to put in `repository`.

The caller needs `repo.packages.write` on that repo. From then on the link decides: publishing needs `repo.packages.write` on the linked repo, whatever later metadata says. Moving the link is `movePackage`, with `org.packages.write` (the org's owners), to a repo of the same org. It's audited (`package.moved`).

A rename of the repo keeps its packages: they name its id. A deleted repo's packages can't be read or published until it's restored. A purged repo's packages go with it, and their files go to `blob_garbage`.

### Permissions, tokens and visibility

The same as images' (registry.md §4, §5):

| Permission | Allows |
|---|---|
| `repo.packages.read` | fetch metadata and files, list versions and tags |
| `repo.packages.write` | publish, deprecate, set a tag, release a staged version |
| `repo.packages.delete` | unpublish a version or a package, delete a tag |

- Scopes `packages:read`, `packages:write`, `packages:delete`. A token without them gets nothing here, even with `repo:write`.
- **Visibility is the repo's**: a public repo's packages are fetched by anyone. A private repo's package is a 404 to whoever may not read it, signed in or not, so nobody learns its name exists.
- **Credentials**: API tokens, job tokens and SVIDs, as a bearer token or Basic's password. Sessions, git's tokens and gitdb's are refused (`tokenCaller`).
- **IP allowlists, single sign-on and token policy** apply, through `callerTx`, as for LFS and the registry.
- An archived repo refuses publishes; a deleted or importing one refuses everything.
- **Workflows**: `permissions: {packages: write}` lets a job publish to its own repo's packages. npm reads `NODE_AUTH_TOKEN` (§2).

### Agents: a publish is staged

A tag of an image is what gets deployed, so moving one is promotion (registry.md §4). **A version of a library is what gets deployed**: npm, pip and Maven pick the highest version a range allows, with no tag involved. So an agent publishing a version is promotion, and needs a person's approval. `npm publish` can't wait for one, so:

- **An agent's publish, or an agent's run's, is staged**: kept with its files and provenance, but `released_at` is empty. It isn't in the packument or any index, and no tag moves. The tags it asked for are kept (`staged_tags`).
- Its file can still be fetched by its URL, by whoever may read the package, so the agent's own CI can install and test it: `npm install https://host/api/packages/acme/npm/@acme/widgets/-/widgets-1.2.0.tgz`.
- **Releasing it** is `releasePackageVersion`, `x-agent: approve`: a person, or the agent itself once a person approves, makes it listed and sets the tags it asked for, or the ones named. Nothing is rebuilt, so what was tested is what ships.
- As in R2, an agent's run is the Actions bot to the API, so the database refuses it the release, and refuses it any tag but `agent-*`, through the protocol or the API.
- An agent may deprecate (it's undone as easily), and may set `agent-*` tags on released versions.

Rejected: refusing agents' publishes outright, or letting them publish only prereleases (`1.2.0-agent.1`) for a person to publish again as `1.2.0`. The version is inside the tarball, so that rebuilds what was tested.

### Provenance

Each version records, as each image does: who published it, for whom if an agent, with which credential, and for a job its run's number, workflow and commit. What the metadata claims (npm's `gitHead`, its `repository`) is shown apart as the publisher's claim. The packument also carries `_npmUser` as Hagane knows it, so `npm view` shows who.

### Deleting, legal holds

- **Unpublishing** a version deletes it and its files, with `repo.packages.delete`. Its tags go too. The version and its filenames go into `pkg_retired`. A package with no versions left is deleted.
- **A legal hold** on the repo refuses deletion (`HGHLD`): `hagane_package_deletes`, the images' check, is reused, and a trigger refuses deleting a held repo's packages any other way.
- **Bytes** go through `blob_garbage`, which the blob store's worker deletes after the backup window (`HAGANE_BACKUP_WINDOW`), as release files' do.

### Quota and retention

**One quota for the repo's packages, shared with images**: `HAGANE_PACKAGE_QUOTA`, 50 GiB by default. Dan decided packages use "its quota", the repo's. Two quotas would let a repo hold twice the bytes, and a person setting one would have to know which kind was full. `hagane_package_bytes`, which images' pushes check, counts the files too, and a publish checks the same total. It's set from `HAGANE_PACKAGE_QUOTA` whether or not there's an image registry. The repo's package settings show the one figure.

**Retention: none yet.** R3's rules delete untagged images, and an untagged image is unused. An old library version is not: lockfiles pin it, and deleting it breaks builds that worked. So the images' rules don't touch these. Later, perhaps: delete staged versions nobody released after some days, and prereleases older than some days. Both are left.

### Audit and events

The images' events, with `format`, `name` and `version` in `package`:

| Event | When |
|---|---|
| `package.published` | a version is published; `staged: true` for an agent's |
| `package.released` | a staged version is released |
| `package.tagged`, `package.untagged` | a tag is set or deleted |
| `package.deprecated` | a version's deprecation is set or cleared (`message`) |
| `package.deleted` | a version, or the package, is unpublished |
| `package.moved` | its link moves to another repo |

Protocol requests are audited as the registry's are: `Server.record` in the request's transaction, operation `npmPublish` etc., and the outbox after. A download is a security signal (`registry.pull`, `format: npm`), not an audit record, as an image pull is.

### API and pages

Spec operations, for every format (`{format}` is `npm`, later `pypi` and `maven`):

| Operation | |
|---|---|
| `listRepoLibraries` `GET /repos/{owner}/{repo}/packages/{format}` | the repo's packages of a format, with `q` to search names |
| `listOrgLibraries` `GET /orgs/{org}/packages/{format}` | the org's, that the caller may read |
| `getLibrary` `GET /repos/{owner}/{repo}/packages/{format}/{name}` | the package: its tags, its address, the install command |
| `deleteLibrary` | unpublish all of it |
| `listLibraryVersions` `…/{name}/versions` | versions, staged ones included, the newest first |
| `getLibraryVersion`, `deleteLibraryVersion` `…/versions/{version}` | a version with its files, digests, metadata and provenance |
| `deprecateLibraryVersion` `PUT …/versions/{version}/deprecation` | set or clear its deprecation |
| `releaseLibraryVersion` `POST …/versions/{version}/release` | release a staged version, `x-agent: approve` |
| `setLibraryTag`, `deleteLibraryTag` `…/tags/{tag}` | `x-agent: approve` |
| `moveLibrary` `PUT /orgs/{org}/packages/{format}/{name}/repo` | move the link, for owners |

"Library" names these apart from images, which the API already calls `Package`. A repo's Packages page lists its images and then its npm packages. A package's page shows its versions, staged ones marked, its tags, the install command and each version's provenance.

### The seam for an upstream

The dependency proxy (later, another slice) serves packages that aren't here from an upstream, such as npmjs.org, and keeps what it fetched. Reads that find nothing here go through one function per format, npm's `npmRequest.upstream`. With an `Options.PackageUpstream`, a name that isn't here, or isn't in the org's scope, falls through to it, and today, without one, that's a 404. It is the only place to change. Publishing never reaches an upstream: a name the org has here is always the org's own, so a proxy can't be used to take over a name (dependency confusion).

```go
type PackageUpstream interface {
	// Metadata is the upstream's document for name, rewritten to be served from here; ErrNoUpstream when it has none.
	Metadata(ctx context.Context, org, format, name string, abbreviated bool) ([]byte, error)
	// File is one of its files, as the document named it.
	File(ctx context.Context, org, format, name, filename string) (io.ReadCloser, error)
}
```

### Export

**Left.** Images are an opt-in of org exports (`include: packages`). Packages will be the same opt-in: `repos/<name>/libraries.jsonl`, one line a package with its versions, tags, metadata and provenance, and each file in `blobs/` by its sha256's hex, read from the blob store. An import puts them back linked to the imported repo, and keeps `pkg_retired`. Until then an export doesn't have them, and the export's README should say so.

## 2. npm

At `{host}/api/packages/{org}/npm/`, which is free in the router: `/api/` is the API's, and its own paths are all under `/api/v1/`. It's the address Gitea uses, so what's written for Gitea's works. Clients name it per scope:

```
@acme:registry=https://hagane.example/api/packages/acme/npm/
//hagane.example/api/packages/acme/npm/:_authToken=${NODE_AUTH_TOKEN}
```

### Names

- **Scoped only**, `@{org}/{name}`, and the scope must be the org's login in lower case. An unscoped name, or another scope, can't be published (400). Read, it's a 404, or later the upstream's.
- `{name}` follows npm's rules: at most 214 characters with the scope, lower case, URL-safe, not starting with `.` or `_`.
- npm sends `@acme%2fwidgets` with the slash escaped, and some tools `@acme/widgets`: both are read.

### Reading

| Request | Answer |
|---|---|
| `GET /@acme%2fwidgets` | the packument: `name`, `dist-tags`, `versions`, `time`, `readme`, `description`, `repository`, and each version's document with `dist` and `deprecated` |
| the same with `Accept: application/vnd.npm.install-v1+json` | the abbreviated document (`modified`, and per version only what installing needs) |
| `GET /@acme/widgets/-/widgets-1.0.0.tgz` | the tarball |
| `GET /-/package/@acme%2fwidgets/dist-tags` | the tags |
| `GET /-/v1/search?text=…&size=…&from=…` | the org's packages that the caller may read, whose name has the text; `searchScore` is 1 |
| `GET /-/whoami` | `{username}` |
| `GET /-/ping` | `{}` |

- `dist` is Hagane's: `tarball` on `HAGANE_BASE_URL`, `integrity` (sha512 SRI) and `shasum` (sha1), from the bytes. What the client sent in `dist` isn't kept.
- Staged versions aren't listed (§1). Tags point only at released versions.
- The documents carry `ETag` (a hash of the package's last change) and answer `If-None-Match`.
- The audit endpoints (`/-/npm/v1/security/…`) are a 404: npm warns that it couldn't audit, which is true.

### Publishing

`npm publish` is `PUT /@acme%2fwidgets` with the package document: one version under `versions`, its tags under `dist-tags`, and the tarball under `_attachments`, base64.

1. The caller is found from the bearer token, as above.
2. The document is read, at most 64 MiB of tarball (`maxNpmTarball`), and must have exactly one version and one attachment.
3. The tarball is decoded and spooled to a temporary file, and its digests computed. `dist.integrity` must be its sha512 SRI when given, and `dist.shasum` its sha1, and `length` its size: otherwise 400.
4. Its `package/package.json` must name the same package and version as the document. So what installs is what the page says.
5. The version must be semver 2.0, without build metadata (npm can't tell `1.0.0+a` from `1.0.0+b`).
6. The link is found or made (§1), and the caller checked against it.
7. The tarball goes to the blob store, and then one transaction records the version, its file, its tags (or its staging), the audit record and the events. If it fails, the blob is deleted.

The same version again is a 403, as npm's registry answers, with a message that versions can't be replaced, deleted ones included. Past the quota is a 403 too. `--tag beta` publishes with `beta` instead of `latest`.

### Changing

| Client command | Requests | Needs |
|---|---|---|
| `npm dist-tag add @acme/widgets@1.0.0 beta` | `PUT /-/package/@acme%2fwidgets/dist-tags/beta`, body `"1.0.0"` | write |
| `npm dist-tag rm @acme/widgets beta` | `DELETE …/dist-tags/beta` | delete |
| `npm deprecate @acme/widgets@"<2" "use 2"` | `GET /@acme%2fwidgets?write=true`, then `PUT /@acme%2fwidgets` with every version's `deprecated` | write |
| `npm unpublish @acme/widgets@1.0.0` | `GET ?write=true`, `PUT /@acme%2fwidgets/-rev/{rev}` without the version, `DELETE` of its tarball `/-rev/{rev}` | delete |
| `npm unpublish @acme/widgets --force` | `DELETE /@acme%2fwidgets/-rev/{rev}` | delete |

- A `PUT` of the document without attachments is a change, not a publish. One with `-rev` that leaves out every version is refused: npm deletes a whole package with `DELETE`.
- Hagane compares the document with what it has, and does only what npm does that way: deprecations, and with `-rev`, versions left out (unpublished). A change to anything else is ignored, and a version it doesn't have is a 400.
- `_rev` is a hash of the package's last change. A `-rev` that isn't the current one is a 409, as in CouchDB, so two unpublishes that crossed don't delete what neither saw.
- npm finds the tarball to delete from its URL's path, joined again to the registry's, so the path is doubled (`/api/packages/acme/npm/api/packages/acme/npm/@acme/...`). Hagane takes it either way. The version was deleted by the `PUT` already, so this one only answers 200.

### Signing in

- **A token**: `npm config set //host/api/packages/acme/npm/:_authToken hgt_…`, with `packages:write` to publish.
- **`npm login`** (`--auth-type=legacy`) sends a username and password to `PUT /-/user/org.couchdb.user:{name}`. The password must be a Hagane API token, which is answered as the token, so npm saves it. Nothing else is accepted: Hagane has no passwords. The web flow (`/-/v1/login`) is a 404, and npm then falls back to the legacy one.
- **Actions**: `actions/setup-node` writes the `.npmrc` with `${NODE_AUTH_TOKEN}`. The job sets `NODE_AUTH_TOKEN: ${{ secrets.GITHUB_TOKEN }}`, the job token, and `permissions: {packages: write}`.

```yaml
permissions: {contents: read, packages: write}
steps:
  - uses: actions/setup-node@v4
    with: {registry-url: 'https://hagane.example/api/packages/acme/npm/', scope: '@acme'}
  - run: npm publish
    env: {NODE_AUTH_TOKEN: '${{ secrets.GITHUB_TOKEN }}'}
```

### Not done

- `npm star`, `owner`, `access`, `team` and `org`: 404. Who may publish is the repo's roles.
- Provenance statements (`npm publish --provenance`): the bundle npm sends is kept by no one yet, and `npm audit signatures` finds none. Hagane's own provenance (§1) is shown instead.
- Two-factor (`npm-otp`): ignored. A token is what's checked.

## 3. PyPI and Maven on the core

What each needs, and what it reuses unchanged: the tables, `hagane_pkg_publish`, `hagane_pkg_locate`, `hagane_pkg_versions`, `hagane_pkg_file`, `hagane_pkg_delete`, `hagane_pkg_deprecate`, `hagane_pkg_release`, `hagane_pkg_id`, `hagane_pkg_tags`; the Go side's `Server.Packages` (a case for the format), `pkgRepo` (who may do what on the package's repo, with the 404 and 403 answers), `pkgSpool` (a file to disk with every digest), `pkgStore` and `pkgUnstore` (the blob store), `publishPackage` (the record, audit and tags), `pkgAudit`, and the management API (`libraries.go`) and pages, whose `{format}` gains a value. A format's own code is its paths, its documents, and the names and versions it accepts.

**PyPI** (an index per org, `{host}/api/packages/{org}/pypi/`; built, as [§5](#5-pypi) says):
- Names normalized by PEP 503 (`[-_.]+` to `-`, lower case) into `name`. The name as uploaded is in the version's `metadata.name`.
- Versions are PEP 440. Their order needs a PEP 440 comparison in Go. The table only keeps the text.
- Upload is `twine upload`'s form `POST /legacy/` (`:action=file_upload`, `content`, `sha256_digest`, the core metadata fields). Each file is its own request, with `fresh` false: an sdist and wheels join one version. The form's `sha256_digest` and `md5_digest` are checked against the spooled file.
- `metadata` holds the core metadata fields (`requires_python`, `requires_dist`, `summary`, …). The simple index (PEP 503 HTML, and PEP 691 JSON) is built from the files, with `#sha256=` fragments, `data-requires-python`, and `data-yanked` from `deprecated`.
- Yanking (PEP 592) is `deprecated`: `''` for a yank without a reason. Only the API yanks: PyPI's own yank isn't part of the upload protocol.
- No tags. Basic auth with `__token__` and a Hagane token as the password works already (`headerSecret`).
- First publish: the job's repo, or the `Project-URL` metadata named `Source` or `Repository`, or `Home-page`, that names a repo of the org here.

**Maven** (a repository per org, `{host}/api/packages/{org}/maven/`):
- `name` is `groupId:artifactId`. The path is `group/as/dirs/artifact/version/file`.
- Deploying is a `PUT` per file. Each `PUT` of a jar, POM, sources or javadoc adds a file to its version (`fresh` false). `.sha1`, `.md5`, `.sha256` and `.sha512` `PUT`s aren't kept: they're checked against the digests the file has, and a GET of one is answered from them.
- `maven-metadata.xml` at the artifact's path is built from the released versions (latest, release, the list), and its own checksums computed. One that a client `PUT`s is ignored.
- Release versions are immutable, as everywhere here. **SNAPSHOTs** are the one exception the format forces: `1.0-SNAPSHOT` takes new timestamped files (`app-1.0-20261227.101010-3.jar`), each immutable, and its own `maven-metadata.xml` names the newest. They're one version row that keeps gaining files, and retention for old snapshot files is wanted soon after.
- `metadata` holds the POM's coordinates, packaging, name, description, licences and `scm`. The first publish links to the job's repo, or to the repo the POM's `scm.url` or `scm.connection` names.
- No tags.

## 4. Slices

| | What | Needs |
|---|---|---|
| **P1** | **Built** (00310). The core, npm, the API and pages | |
| **P2** | **Built** (no migration: the core takes it as it is). PyPI, §5 | P1 |
| P3 | Maven, with snapshots | P1 |
| P4 | The upstream proxy, through `PackageUpstream` | P1 |
| P5 | Export and import of packages; retention of staged versions and snapshots | P1 |
| Later | npm provenance bundles, `on: registry_package` for these, the SBOM and the graph's reference tier reading published versions | |

**Checked in P1**, in the Go tests that drive the protocol as npm does: a publish, the packument and the abbreviated one, the tarball and its sha512, dist-tags, deprecation, unpublishing a version and then the package, a version published again after its deletion refused; refused with no token, with a token without `packages:`, for a member without write, for another scope, for the same version again, for an agent's `latest`; a public repo's package fetched anonymously and a private one a 404 to an outsider; a repo's rename keeping its packages; a job's first publish linked to its repo. The real npm CLI (`npm publish`, `npm install`, `npm dist-tag`, `npm deprecate`, `npm unpublish`) is run against the test server when `npm` is on the `PATH`.

## 5. PyPI

*Built, 2026-12-27, on the core as P1 left it: it needed no migration.* An index per org, at `{host}/api/packages/{org}/pypi/`, which is Gitea's address too. Each project belongs to a repo, as every package does (§1).

| Request | |
|---|---|
| `POST /` or `POST /legacy/` | twine's upload (the legacy API), one file a request |
| `GET /simple/` | the org's projects that the caller may read |
| `GET /simple/{name}/` | the project's page: every file of its released versions |
| `GET /files/{name}/{filename}` | a file, a staged version's too, by whoever may read the project |
| `GET /files/{name}/{wheel}.metadata` | the wheel's core metadata (PEP 658) |

`GET /` redirects to `simple/`, and `simple/{name}` (no slash) and a name that isn't normalized redirect to the normalized page (301), as PEP 503 allows. pip normalizes before it asks, so it never meets the redirect.

### Names and versions

- **Names** must be PEP 508's (letters and digits, with `.`, `_` and `-` between them), at most 200 characters, and are kept normalized by PEP 503 (lower case, each run of `-_.` one `-`): `Foo_Bar`, `foo.bar` and `FOO--bar` are one project, `foo-bar`. The name as uploaded is `metadata.name`.
- **Versions** are parsed by PEP 440's whole grammar, the permissive spellings included (`v1.0`, `1.0-RC1`, `1.0.c2`, `1.0-1`, `1.0-dev`), and kept in its normalized form (`1.0`, `1.0rc1`, `1.0rc2`, `1.0.post1`, `1.0.dev0`). Ordering is PEP 440's, done in Go (`comparePyVersions`): epochs, the release with trailing zeros ignored, then dev before pre before final before post.
- **How far that goes**: local versions (`1.0+cpu`) are refused, as PyPI refuses them. Numbers are at most 2^63. `1.0` and `1.0.0` compare equal but are two versions here: PyPI refuses the second, and Hagane doesn't yet.
- The file's own name must be the project and version the form says, read the way pip reads it: a wheel's is PEP 427's `{dist}-{version}(-{build})?-{python}-{abi}-{platform}.whl`, an sdist's `{name}-{version}.tar.gz` (or the old `.zip`). Eggs and other kinds are refused, as PyPI refuses them now. The form's `filetype` must agree.

### Uploading

twine sends a multipart form: `:action=file_upload`, `name`, `version`, `filetype`, `sha256_digest` (and `md5_digest`, sometimes `blake2_256_digest`), the core metadata fields, and the file as `content`.

1. The caller is found from Basic auth's password (twine's `__token__`, or any username) or a bearer token. With none, it's a 401 that asks for Basic.
2. The form is read as it streams, the file straight to disk through `pkgSpool`: at most 1 GiB of file (`maxPypiFile`) and 8 MiB of other fields.
3. `sha256_digest` is required, and must be the file's sha256; `md5_digest` and `blake2_256_digest`, when given, the file's md5 and blake2b-256. Otherwise 400.
4. A wheel must have exactly one top-level `.dist-info/METADATA`, of the same project and version, whose `Name` and `Version` are the form's. That METADATA (at most 4 MiB) is kept as a second file of the version, `{wheel}.metadata`, the address PEP 658 serves it at, with its own sha256. An sdist's core metadata isn't extracted: PEP 658 is for wheels, as pip uses it.
5. The repo is found or the link made (below), and the caller checked against it, as for npm (§2, steps 6 and 7): the files go to the blob store, then one transaction records them with their audit record and events, and the blobs are deleted if it fails.

**Several files a version.** `hagane_pkg_publish` with `fresh` false already does what PyPI needs, so the core is unchanged: the first file of a version makes it, with the form's metadata; each later one, an sdist or another platform's wheel, joins it. Every file stays immutable: a filename the package has, or had, is refused, whatever its bytes. Consequences, all as on PyPI:

- The version's metadata is the first upload's. Later files' forms aren't compared with it. `requires_python` is the version's, so every file of it shows the same `data-requires-python` (warehouse keeps it on the release too).
- Who uploaded each later file is in its `package.published` audit record; the version's provenance is its first file's.
- What's spent is filenames. A deleted version's files can never be uploaded again, but the version can be made again with new ones (another build tag, or another wheel), as PyPI allows. pip's `--require-hashes` lockfiles pin a file's hash, so they still never meet two files under one name.

Answers: a file that's there already is `409 File already exists`, which `twine upload --skip-existing` takes as "skip"; a deleted file's name is `400`, as PyPI answers; the quota, the link and an agent adding to a released version are `403`, as for npm. Success is `200 OK`, with a line saying so when it was staged.

**Metadata** is the form's core metadata fields under their form names (`summary`, `requires_python`, `requires_dist`, `classifiers`, `project_urls`, `license_expression`, …), the repeating ones as lists. Two are moved so that the core reads them as it does for npm: the long `description` is kept as `readme`, and `description` holds `summary`, which the pages and `hagane_pkg_list` show as the one-line description. Digests, signatures (`gpg_signature`) and attestations (PEP 740) aren't kept.

### The repo link

On a project's first upload, as §1 says: the job's repo when the token is a job's; otherwise the first of these that names a repo of this org here: `Project-URL` labelled `Source`, `Source Code`, `Repository` or `Homepage` (labels compared as PEP 753 normalizes them), then `Home-page`. In `pyproject.toml` that's `[project.urls] Source = "https://hagane.example/acme/widgets"`. With none, the upload is a 400 saying what to set. The link then decides, whatever later metadata says.

### The index

- **Both forms, by `Accept`**: PEP 691 JSON (`application/vnd.pypi.simple.v1+json`), PEP 503 HTML as `application/vnd.pypi.simple.v1+html` when that's asked for, and `text/html` otherwise, `q` values weighed. pip asks for JSON first. API version `1.1` (PEP 700): files have `size` and `upload-time`, the project its `versions`.
- **Each file** has its sha256 (`#sha256=` in HTML, `hashes` in JSON), `data-requires-python` / `requires-python` from the version, and for a wheel `data-dist-info-metadata` and `data-core-metadata` (`sha256=…`), or `core-metadata` and `dist-info-metadata` in JSON (PEP 714 names both). pip reads the metadata before it downloads a wheel (seen in the real-tool test below).
- **URLs are relative** (`../../files/{name}/{filename}`), so the index works at whatever address it was reached by, a proxy's or a test server's, without a host to rewrite as npm's `replace-registry-host` does.
- **Staged versions aren't listed** (§1), and their files are fetched by URL only.
- **Yanks** (PEP 592) are `deprecated`: a yanked version's files carry `data-yanked="reason"` and `"yanked": "reason"` (`true` with none). pip then skips it unless it's pinned with `==`, and warns when it is. Yanking is `deprecateLibraryVersion` with the reason; an empty message un-yanks, so a yank through the API always has one. The upload protocol has no yank, as PyPI's hasn't.
- Pages carry an `ETag` from the project's last change and the form, and answer `If-None-Match`; `Vary: Accept, Authorization`. A file's `ETag` is its sha256.
- A download is a `registry.pull` signal with `format: pypi`; a `.metadata` fetch isn't.

### Signing in, and visibility

- **twine**: `TWINE_USERNAME=__token__`, `TWINE_PASSWORD=` a token with `packages:write`, `--repository-url https://hagane.example/api/packages/acme/pypi/`. uv: `uv publish --publish-url … --username __token__`.
- **pip**: a public repo's projects need nothing. A private one's are a 404 to whoever may not read them, signed in or not, as everywhere here (§1). So pip must send its token up front: in the index's URL (`https://__token__:TOKEN@hagane.example/api/packages/acme/pypi/simple/`, which pip also sends to the files, on the same host) or `.netrc`. A keyring, which pip asks only after a 401, finds nothing to answer. Use `index-url`, not `extra-index-url`: with an extra index, pip takes the highest version from either, which is how dependency confusion works.
- **Actions**: `permissions: {packages: write}`, and the job's token as the password:

```yaml
permissions: {contents: read, packages: write}
steps:
  - run: python -m build && twine upload --repository-url https://hagane.example/api/packages/acme/pypi/ dist/*
    env: {TWINE_USERNAME: __token__, TWINE_PASSWORD: '${{ secrets.GITHUB_TOKEN }}'}
```

- **Agents**: an agent's upload is staged as npm's is (§1). Its later files join the staged version; adding a file to a released version is refused it. A person releases it with `releaseLibraryVersion`.

### The API and pages

The management API (§1) takes `pypi` as `{format}`, with the normalized name. `getLibrary`'s `install` is `pip install {name}`; a file's `url` is its `files/` address. A version's claims are the metadata's source URL (`repository`), `license`, `license_expression` and `requires_python`. A repo's Packages page lists its Python projects after its npm packages, with twine's and pip's lines; a project's page shows `pip install --index-url …`, the `pip.conf` line with a token, and `twine upload`, and calls deprecated versions yanked.

### Not done

- The upload API 2.0 (PEP 694), and attestations (PEP 740): twine and uv use the legacy API, which is what's served.
- `1.0` and `1.0.0` as one version (above).
- The upstream seam: a file that isn't here falls through to `PackageUpstream.File`, but a project's page doesn't yet call `Metadata`; P4 adds it, with the pages' rewriting.
- The JSON API (`/pypi/{name}/json`) and XML-RPC search: pip uses neither; `pip search` is gone.

**Checked**, in Go tests that drive the protocols (`TestPypi*`): an sdist and two wheels uploaded to one version; the page in JSON and HTML, with hashes, `requires-python`, the core metadata's hash and the API version, by `Accept` (pip's own header too), and its `ETag`; the files downloaded and hashed, a wheel's `.metadata` and none for an sdist; a yank showing on every file of the version and not on the next; `Foo_Bar`, `foo.bar` and `FOO--bar` as one project, uploads included; refused with no token, a token that isn't one, a token without `packages:write`, an outsider's, a reader's, a wrong sha256, md5 or blake2_256, no sha256, a form whose version isn't the file's, a wheel that isn't a zip, a local version, a version that isn't PEP 440's, no repo or another host's in the metadata, an egg, the same filename again (409) and a deleted one's (400); a public repo's project read anonymously and a private one's a 404 to anyone, an outsider and a member without the repo; the API's view and URLs; deleting a version; an agent's upload staged, its sdist joining it, its file fetched by URL, adding to a released version refused, and released by a person; a job's token linking a new project to its repo, and a reader job's refused; PEP 440's forms and order. **The real tools** (`TestPypiCLI`, skipped without `python3` and pip): the wheel and sdist are built by a script of python3's standard library; uploaded with `twine upload`, or `uv publish`, or where neither is on the `PATH` with twine's form from Go; and installed with `pip install --index-url … --no-deps` into a new venv, with `PIP_CONFIG_FILE=/dev/null` and a proxy that goes nowhere, so nothing reaches pypi.org: a pinned version, an upgrade by another spelling of the name, a yanked version skipped unless pinned, and nothing without the token.

## 6. Maven (P3)

*Built (00320).* Where this and §3's sketch differ, this is what was built.

At `{host}/api/packages/{org}/maven/`, one repository per org, in Maven 2's layout: `com/acme/widgets/1.0/widgets-1.0[-classifier].jar`. It's the address Gitea uses too. Clients name it in `settings.xml` and the POM, or in Gradle:

```xml
<!-- pom.xml -->
<repositories><repository><id>hagane-acme</id><url>https://hagane.example/api/packages/acme/maven/</url></repository></repositories>
<distributionManagement><repository><id>hagane-acme</id><url>https://hagane.example/api/packages/acme/maven/</url></repository></distributionManagement>
<!-- ~/.m2/settings.xml: any username, a Hagane token as the password -->
<servers><server><id>hagane-acme</id><username>token</username><password>${env.HAGANE_TOKEN}</password></server></servers>
```

```kotlin
repositories { maven { url = uri("https://hagane.example/api/packages/acme/maven/"); credentials { username = "token"; password = System.getenv("HAGANE_TOKEN") } } }
```

### Names: any groupId

- A package is `groupId:artifactId` (the core's `name`), and the path is the groupId's parts as directories, then the artifactId. Each part is `[A-Za-z0-9_-]+`; an artifactId is `[A-Za-z0-9_][A-Za-z0-9_.-]*`; a version is `[A-Za-z0-9_][A-Za-z0-9_.+-]*`, at most 128 characters.
- **Any groupId may be deployed, with no prefix tied to the org.** The address is the org's, so two orgs' `com.example:lib` never meet, and within the org the first deploy links the name to a repo, whose writers alone deploy it after (§1). A required prefix, such as the org's login or a domain the org proved, would protect nothing more here: it can't stop Maven Central having the same coordinates (that's the resolver's order, and the mirror's), and Hagane can't check that an org owns a reverse domain without a DNS proof nobody asked for. It would cost every project its existing coordinates, which jars, POMs and `module-info` name: moving `com.acme.widgets` to Hagane must not rename it.
- Dependency confusion is the client's to close: the snippets above put Hagane's repository first, and `<mirrorOf>` or Gradle's `content { includeGroup(...) }` keep a group to one repository. The upstream proxy (P4), when it comes, never shadows a name the org has here (§1).

### Deploying

Maven's resolver and Gradle deploy a version a `PUT` at a time: the jar and its checksums, the POM and its checksums, then sources, javadoc, `.asc` signatures, Gradle's `.module`, and last the `maven-metadata.xml` they merged.

- **The POM makes the version.** It's the one file that says what the version is and where its code is, and Maven sends it after the jar. So a file whose build has no POM yet **waits** (`pkg_pending`): stored, but not listed or fetchable. The POM's `PUT` checks it, finds the repo (below), and in one `hagane_pkg_publish` (with `fresh` false) records the version with the POM's summary as `metadata` and the POM, joined by the uploader's waiting files of the same build. Files after the POM join the version straight away. A version without a POM never appears; its waiting files go an hour later.
- **Who may make a file wait**: for a package that exists, or a job's deploy, whoever may publish to its repo. For a new package from a person, a member of the org: the POM's repo decides at once after, and one caller's waiting files are capped at 2 GiB.
- **`hagane_pkg_publish` already took files into an existing version** (`fresh` false, for PyPI and Maven), refusing any filename the package has or had. So the core's tables and its publish are unchanged. 00320 adds `pkg_pending` with `hagane_pkg_pend`, `hagane_pkg_pending` and `hagane_pkg_unpend`, and `hagane_pkg_prune` for SNAPSHOTs (below).
- **The repo, on a new package's POM**: the job's, for a job token; otherwise the first of `<scm><url>`, `<scm><connection>`, `<scm><developerConnection>` and `<url>` (less `scm:git:`) that names a repo of this org here, in any of the forms npm's `repository` may take. Otherwise it's a 400 saying what to set. The link then decides, as for npm.
- **The POM must be the path's**: its `groupId`, `artifactId` and `version` (or its parent's) must be the path's, unless they're still properties (`${revision}`), which Maven 3 deploys unflattened. At most 4 MiB.
- **A file is immutable once it's the version's.** The same bytes again are a 200 (a retried deploy); other bytes are a 409, as are a deleted version's files. A file is at most 1 GiB, and the repo's quota counts it.
- **Checksum `PUT`s** (`.sha1`, `.md5`, `.sha256`, `.sha512`) aren't stored: each is checked against the digests Hagane computed of the file it names, the version's or the uploader's waiting one, and a match is a 201. A mismatch is a 400 that says both, so a corrupted upload fails the deploy. A checksum `GET` is answered from the digests.
- **`maven-metadata.xml` `PUT`s**, and their checksums, are drained and ignored with a 201, for whoever may write to the package: the client's merge is no record. The GETs are Hagane's own.
- **Agents**: as npm's (§1), an agent's new version is staged until a person releases it (`releaseLibraryVersion`), and an agent can't add files to a released version. Staged versions are in no `maven-metadata.xml`; their files are fetched by path.

### SNAPSHOTs

`1.0-SNAPSHOT` is one version row, and each build adds files named by its timestamp and build number: `widgets-1.0-20261227.101010-3.jar` and `.pom`. Maven reads the SNAPSHOT's `maven-metadata.xml` for the last build number, and deploys the next.

- **How it fits "versions never change"**: every file is still immutable, and its name is never reused, since the timestamp and number are in it. What a SNAPSHOT changes is which build is newest, which the metadata says. So releases are immutable sets of files, and a SNAPSHOT is a version whose set grows a build at a time and loses its oldest builds. The database allows that only for a Maven version ending in `-SNAPSHOT` (`hagane_pkg_prune` refuses any other).
- A SNAPSHOT file without a timestamp (`widgets-1.0-SNAPSHOT.jar`, Maven 2's `uniqueVersion=false`) is refused as a deploy. As a `GET`, it's the newest build's file of that classifier and extension.
- **Retention**: when a build's POM is deployed, builds past the newest `HAGANE_MAVEN_SNAPSHOT_BUILDS` (10 by default) are deleted: their files into `blob_garbage` and `pkg_retired`, audited as `package.deleted` with `pruned: true`. It's done at the deploy, in its transaction, so no worker is needed and a SNAPSHOT nobody deploys keeps what it has. A legal hold on the repo keeps every build. Deleting a whole SNAPSHOT version (the API) lets it be deployed again, from new builds.
- The newest build is the highest build number, then the latest timestamp: not when it arrived.

### Reading

| Request | Answer |
|---|---|
| `GET {group}/{artifact}/maven-metadata.xml` | `groupId`, `artifactId`, and `versioning`: the released versions in Maven's order, `latest` (the highest), `release` (the highest that isn't a SNAPSHOT), `lastUpdated` (the package's last change) |
| `GET {group}/{artifact}/{v}-SNAPSHOT/maven-metadata.xml` | `modelVersion="1.1.0"`, `snapshot` (the newest build's `timestamp` and `buildNumber`), `lastUpdated`, and `snapshotVersions`: each classifier's and extension's newest build |
| either, `.sha1` `.md5` `.sha256` `.sha512` | computed from the document served, so they always match it |
| `GET`/`HEAD {group}/{artifact}/{version}/{file}` | the file; `ETag` its sha256, `X-Checksum-Sha1`, `Content-Disposition: attachment`, `Content-Security-Policy: sandbox` |
| a file's `.sha1` etc. | from its digests |

- The metadata is built from Postgres at each request, so it's never stale and needs no lock against concurrent deploys. Maven's version order is `ComparableVersion`'s, near enough: numbers by value, `alpha < beta < milestone < rc < snapshot < release < sp`, `1.0` equal to `1`.
- **Visibility**: a public repo's packages are anyone's. A private one's is a 404 to a signed-in caller who mayn't read it. **To someone not signed in, any miss is a 401** with `WWW-Authenticate: Basic`, whether or not the package exists: Maven and Gradle send their credentials only when challenged, so a 404 would leave a private package unreachable to them. The answer is the same for a private package and for none, so it says nothing of names.
- **Auth**: Basic with any username and a Hagane token (API, job or SVID) as the password, as `settings.xml` and Gradle's `credentials` send it; or Bearer. Scopes and permissions are §1's: `packages:write` to deploy, `packages:read` to read a private repo's.
- **Actions**: a job with `permissions: {packages: write}` deploys with its token, `${{ secrets.GITHUB_TOKEN }}`, through `actions/setup-java`'s `server-password` or Gradle's credentials; a new package links to the job's repo.
- A miss falls through to `Options.PackageUpstream`, when there is one (the seam of §1): `Metadata(org, "maven", "g:a")` for an artifact's `maven-metadata.xml`, `File(org, "maven", "g:a", "{version}/{file}")` for a file.

### API and pages

The management API is the core's, with `{format}` `maven` and `{name}` `groupId:artifactId`: `GET /repos/acme/widgets/packages/maven/com.acme:widgets`. Each file's `url` is its path in the repository; `install` is the Gradle coordinate with the latest version. Deleting a version deletes its files, which can't be deployed again (a SNAPSHOT's can, as new builds). The package's page shows the `<dependency>`, the Gradle line, and the `<repository>` and `<server>` to add; the repo's Packages page lists its Maven packages after npm's.

### Not done

- Group-level `maven-metadata.xml` (Maven plugin prefixes): a 404, so `mvn acme:goal` needs the plugin's full coordinates.
- Relocation, and Gradle's `.module` read as more than a file.
- Signature checking: `.asc` files are kept and served; nothing verifies them.
- Export (P5), as for npm.

**Checked**, in Go tests that drive the protocol as Maven does (`TestMaven*`): a release deployed jar first, with its checksums, POM, sources and signature, the jar waiting until its POM; the artifact's metadata listing it, in Maven's order with `latest` and `release`, and its checksums; downloads with all four checksums matching; the same bytes again taken, other bytes, a second POM and a timestamp-less SNAPSHOT refused; two SNAPSHOT builds with the metadata naming the newer and the plain name serving it; retention keeping the newest builds, refusing a pruned one again, and keeping all under a legal hold; refused with no token (with a Basic challenge), a bad token, a token without `packages:write`, an outsider, a member who may only read, a POM naming no repo or another forge's, a bad checksum; an agent's deploy staged and released by a person; a job's deploy linked to its repo; a public package read anonymously, a private one a 401 to no one, the same as a missing one, and a 404 to an outsider; the API's package, version and files, and deleting a version for good. `TestMavenCLI` runs the real `mvn deploy:deploy-file` and `mvn dependency:get` against the test server, offline from Central, when `mvn` and a JDK are on the `PATH`, and `gradle` likewise.
