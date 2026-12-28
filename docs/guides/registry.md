# The OCI registry

Hagane serves container images, Helm charts and other OCI artifacts at
`{host}/{owner}/{repo}[/{image}]`, with each repo's own permissions
([design](../design/registry.md)). A private
[CNCF distribution](https://distribution.github.io/distribution/) keeps
the bytes; clients never reach it.

## Setting it up

1. Run distribution **3.1.5 or later**, reachable from Hagane only, with a
   bucket (or a prefix) of its own:

   ```yaml
   version: 0.1
   storage:
     s3: {region: us-east-1, bucket: acme-packages}
     delete: {enabled: true}
   http:
     addr: ":5000"
     relativeurls: true
     secret: a-long-random-string # the same on every replica
   auth:
     token:
       realm: http://unused.invalid/
       service: distribution
       issuer: hagane-registry
       jwks: /etc/distribution/jwks.json
       signingalgorithms: [ES256]
   ```

   Pulls are redirected to the bucket, so clients, kubelets included, must
   reach it. Where they can't, add `redirect: {disable: true}` under
   `storage`, and the bytes stream through Hagane.

2. Write `jwks.json` with the keys Hagane signs with, and start
   distribution (it reads the file only then):

   ```sh
   hagane registry-jwks > jwks.json
   ```

3. Start Hagane with `HAGANE_REGISTRY_STORAGE_URL=http://distribution:5000`.

Clients need HTTPS, and a proxy before Hagane mustn't limit a request's
size or buffer it (nginx: `client_max_body_size 0` and
`proxy_request_buffering off`).

| Variable | |
|---|---|
| `HAGANE_REGISTRY_STORAGE_URL` | distribution's address; unset, there's no registry |
| `HAGANE_REGISTRY_URL` | the registry's own host, if it has one: `/v2/` is then served there only. Needed if someone already has the name `v2` |
| `HAGANE_PACKAGE_QUOTA` | bytes a repo's packages may take (default 50 GiB), manifests included. Each layer counts once, also one whose image was never finished |
| `HAGANE_BAO_REGISTRY_KEY` | with OpenBao, the Transit key (`ecdsa-p256`, default `hagane-registry`) |

`hagane registry` serves the registry alone, so that pushes scale apart
from the API. Send it `/v2/` and `/api/registry/token`.

### Rotating the key

distribution learns of a new key only when it's restarted, so a new key is
published one rotation before it signs:

1. `hagane rotate-signing-key registry`
2. `hagane registry-jwks > jwks.json`, and restart distribution's replicas
   in turn.

To stop trusting a key at once, do both steps twice.

### Collecting garbage

With `HAGANE_REGISTRY_BUCKET_URL` set to distribution's own storage
(`file:///var/lib/registry`, or `s3://bucket/prefix` with
`HAGANE_REGISTRY_BUCKET_S3_ENDPOINT` and `HAGANE_REGISTRY_BUCKET_S3_PATH_STYLE=1`
for MinIO), Hagane deletes the bytes nothing names every six hours while
pushes go on, and nothing below is needed. Hagane must be able to list and
delete there. Leave distribution's blob descriptor cache off
(`storage.cache.blobdescriptor` unset). Without the bucket URL, the bytes
wait for distribution's collector:

What people delete is gone for them at once, and stops counting towards the
quota. Hagane deletes it from distribution an hour later (a purged repo's
images at once), so that a push of the same image meanwhile finds it whole.
The bytes stay, as do those of an upload that never became an image, until
distribution's collector runs, which it may only while nothing is uploading:

1. Stop pushes: `hagane registry-window open 3h`. Within five seconds every
   replica's door answers pushes with 503 and a `Retry-After`, which Docker,
   BuildKit and ORAS retry; pulls go on. The window closes by itself when
   its time is up, 24 hours at most, so a forgotten one doesn't stop CI for
   good. (Restarting distribution with `maintenance: {readonly: {enabled:
   true}}` under `storage` does the same, if you'd rather.)
2. `hagane registry-forget`, so that layers no image has, a day old or more,
   stop counting towards quotas.
3. `registry garbage-collect /etc/distribution/config.yml`. `-m` is safe
   here: Hagane tags each manifest privately.
4. `hagane registry-window close`. `hagane registry-window status` says
   whether it's open.

Uploads under way don't count towards the quota until they finish, though
none may pass it alone. distribution drops those abandoned for a week.

### Retention

Nothing is deleted by itself until someone sets rules. A repo's admins set
its rules under Settings › Packages; an org's owners set a default for the
repos that have none of their own under the org's Settings › Packages
(`org.packages.write`). A rule can delete untagged versions some days after
they were pushed, and tags matching a pattern some days after they were set,
but an image's newest few: `agent-* 7 3` keeps agents' tags a week, and the
newest three whatever their age. Immutable tags never go. A worker in each
`hagane serve` applies the rules hourly, skips repos a legal hold covers,
archived ones and imports, and records each image's deletions in the audit
log as `package.expired` by Hagane. What it deletes is freed as any
deletion is, at the next collection.

### The dependency proxy

Each org has a pull-through cache of other registries' images
([the design](../design/dependency-proxy.md)). Its owners turn on Docker Hub,
or add any OCI registry, under the org's Settings › Packages. Upstreams are
reached through the egress rules: public addresses only, and the private
ranges `HAGANE_UPSTREAM_ALLOW` names (CIDRs, comma-separated). The cache of
each org may hold `HAGANE_PROXY_QUOTA` bytes (50 GiB by default). Past that,
pulls pass through uncached. `HAGANE_PROXY_DOCKER_HUB` points `docker.io` at a
mirror. An upstream's password needs a secret store (`HAGANE_BAO_ADDR` or
`HAGANE_SECRETS_KEY_FILE`).

Its blobs are in distribution under `p/{upstream id}`. distribution's own
`garbage-collect` deletes them, since no manifest there names them. The
proxy then fetches them again, so prefer Hagane's own collection
(`HAGANE_REGISTRY_BUCKET_URL`). `hagane_upstream_requests_total` and
`hagane_proxy_cache_total` count its work.

Members pull with a token that has `packages:read`, and jobs with their own
token:

```sh
docker pull hagane.example.com/acme/proxy/docker.io/alpine:3.20
```

## Using it

Sign in with any username, and an API token with `packages:read` or
`packages:write` as the password:

```sh
docker login hagane.example.com -u me
docker push hagane.example.com/acme/widgets/api:v1
helm push widgets-1.0.0.tgz oci://hagane.example.com/acme/widgets
```

- Whoever reads a repo pulls its packages; a public repo's need no login.
  Pushing takes the write role, and deleting the admin role.
- `repo:write` doesn't include packages, and tokens made before this gained
  nothing.
- The repo and its owner must have names OCI can spell: letters and
  digits, with single `.`, `_` or `-` between them. Case is ignored.
- Renaming a repo keeps its packages, under the new name.

In a workflow, the job's token pushes to its own repo:

```yaml
jobs:
  image:
    runs-on: ubuntu-latest
    permissions: {contents: read, packages: write}
    steps:
      - run: echo "$TOKEN" | docker login hagane.example.com -u job --password-stdin
        env: {TOKEN: "${{ github.token }}"}
      - run: docker build -t hagane.example.com/acme/widgets:${{ github.sha }} . && docker push hagane.example.com/acme/widgets:${{ github.sha }}
```

Without `permissions:`, a job may pull. Runs of forks' pull requests never
push.

### Tags, versions and deleting

A repo's **Packages** tab lists its images, and an org's lists those of all
its repos. A version's page shows who pushed it, and from which run and
commit, as the server saw it. The annotations below that are its builder's
own words.

- **Immutable tags** (the repo's settings): patterns such as `v*`. A tag that
  matches can be made but not moved, by anyone. Someone who may delete
  packages can delete it.
- **Deleting a version** deletes its tags, the platforms no other version
  uses, and the signatures and SBOMs that refer to it. A version that an
  index names can't be deleted alone, nor anything under legal hold.

### Agents

An agent pushes by digest, or to tags that start with `agent-`. Any other tag
is refused. It then asks for the real tag, and the person it acts for
approves it:

```sh
docker push hagane.example.com/acme/widgets/api:agent-fix
curl -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"digest": "sha256:…"}' \
  'https://hagane.example.com/api/v1/repos/acme/widgets/packages/tags/v1.2.0?image=api'
```

Once it's approved, the agent repeats the call with the approval's id in
`Approval-Id`. Nothing is built again, so what was tested is what ships.

An agent's workflow run can't ask, so a person sets its tag. It pushes only
if the org's workflow policy grants it `packages: write` too.

For Kubernetes, make a pull secret with a bot's token that has
`packages:read`:

```sh
kubectl create secret docker-registry hagane --docker-server=hagane.example.com \
  --docker-username=bot --docker-password="$TOKEN"
```

Pushes, tags and deletions go to the audit log and to webhooks
(`package.published`, `.tagged`, `.untagged`, `.deleted`). A pull is a line in Hagane's own log (`package.pulled`).

## Signed attestations

Every manifest an Actions job or an agent pushes gets SLSA v1 provenance, written by Hagane from its own records of the run and signed with Hagane's key ([the design](../design/attestations.md)). It's stored as a Sigstore bundle referring to the image.

- **The key.** With a secret store (`HAGANE_BAO_ADDR` or `HAGANE_SECRETS_KEY_FILE`), Hagane makes one on first start and keeps it sealed in the database. To keep it in a file instead: `hagane attest-key generate /etc/hagane/attest.pem`, then `HAGANE_ATTEST_KEY=/etc/hagane/attest.pem`. With neither, nothing is signed, and pushes' attestations wait.
- **Rotating:** `hagane attest-key rotate` (or a new `HAGANE_ATTEST_KEY` file). Old keys stay published, so what they signed still verifies. `hagane attest-key revoke <key id>` is for a key that leaked. `hagane attest-key list` shows them; `hagane attest-key public` prints the signing key.
- **Checking an image:**

  ```sh
  curl -fsSO https://hagane.example/.well-known/hagane/attestation.pub
  cosign verify-attestation --key attestation.pub --type slsaprovenance1 \
    --rekor-threshold=0 --timestamp-threshold=0 hagane.example/acme/widgets@sha256:…
  ```

- **Jobs** with `permissions: {attestations: write}` attest other files with `POST /api/v1/repos/{owner}/{repo}/attestations` and their `GITHUB_TOKEN`.
