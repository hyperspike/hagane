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

People can't delete packages yet. Purging a deleted repo deletes its images
from distribution, and an upload that never became an image keeps its
bytes. Both are freed by distribution's collector, which may run only while
nothing is uploading:

1. Stop pushes: restart distribution with `maintenance: {readonly: {enabled:
   true}}` under `storage`. Pulls go on.
2. `hagane registry-forget`, so that layers no image has, a day old or more,
   stop counting towards quotas.
3. `registry garbage-collect /etc/distribution/config.yml`. `-m` is safe
   here: Hagane tags each manifest privately.
4. Restart distribution without the read-only setting.

Uploads under way don't count towards the quota until they finish, though
none may pass it alone. distribution drops those abandoned for a week.

## Using it

Sign in with any username, and an API token with `packages:read` or
`packages:write` as the password:

```sh
docker login hagane.example.com -u me
docker push hagane.example.com/acme/widgets/api:v1
helm push widgets-1.0.0.tgz oci://hagane.example.com/acme/widgets
```

- Whoever reads a repo pulls its packages; a public repo's need no login.
  Pushing takes the write role. Agents can't push yet.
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

For Kubernetes, make a pull secret with a bot's token that has
`packages:read`:

```sh
kubectl create secret docker-registry hagane --docker-server=hagane.example.com \
  --docker-username=bot --docker-password="$TOKEN"
```

A push writes `package.published` and `package.tagged` to the audit log and
to webhooks. A pull is a line in Hagane's own log (`package.pulled`).
