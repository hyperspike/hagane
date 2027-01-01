# Actions: the cache

Hagane serves the cache that `actions/cache` saves to and restores
from, so the trust table decides what a job may restore, whichever
runner takes the job. It's `@actions/cache`'s REST API (the one both
runners' own cache servers speak) at `<url>/api/actions/_apis/artifactcache/`,
and a job's credential is its runtime token (`ACTIONS_RUNTIME_TOKEN`),
good while its task runs.

## Setting it up

Entries are kept in the blob store, as artifacts are: set
`HAGANE_BLOB_URL` ([the artifacts guide](actions-artifacts.md) has the
values). Each repo may keep `HAGANE_ACTIONS_CACHE_QUOTA` bytes of cache
(default 10 GiB). Saving an entry drops the repo's least recently used
ones until it fits, and uploads in progress can't take the repo past the
quota either (they're refused with 413, which `actions/cache` reports as
a warning). Entries no run has restored for 7 days are dropped too.

Then point each runner at Hagane, with its own cache off. The same
configuration works for forgejo-runner and gitea-runner:

```yaml
cache:
  enabled: false
runner:
  envs:
    ACTIONS_CACHE_URL: https://hagane.example.com/api/actions/
```

Keep the trailing slash: the client appends `_apis/artifactcache/`. Don't
use gitea-runner's `cache.external_server` for this. It needs an
`external_secret` and a cache server that takes its registrations, which
Hagane's doesn't.

**A runner left on its own cache still runs jobs, without these
guarantees.** gitea-runner's cache keeps only repositories apart, so on
it a fork's run can save an entry that a `main` build restores later.
Hagane can't tell which cache a job used.

## What a job may restore

An entry belongs to a repo, a ref and a tier. Runs of trust `trusted`
(pushes, and pull requests from inside the repo) and `default`
(`pull_request_target`, `schedule`, `workflow_dispatch`, and so on) write
`trusted` entries. Fork pull requests' runs and agents' runs write
`isolated` ones.

A run saves only at its own ref and tier. It restores from, in order:

1. its own ref and tier;
2. the `trusted` entries of its pull request's base branch;
3. the `trusted` entries of the default branch.

So a fork's pull request starts from `main`'s cache, and what it saves
stays with that pull request (`refs/pull/N/head`). No trusted run
restores an isolated entry, and that includes an agent's push to `main`.
An entry never changes once it's saved: a second save of the same key
and version, in the same scope, is skipped, as on GitHub.

**`pull_request_target` writes `trusted` entries at the default branch**,
as on GitHub. A `pull_request_target` workflow that checks out the pull
request's head and caches what it built lets that pull request poison
the default branch's cache. Don't cache in such a workflow, or give its
keys a prefix no other workflow restores.

## Seeing and purging entries

`GET /api/v1/repos/{owner}/{repo}/actions/caches` lists a repo's entries,
newest first, with their ref and tier; `key` filters by prefix and `ref`
by full ref. It needs `repo.actions.read`.

With `repo.actions.write`, `DELETE …/actions/caches/{cache_id}` deletes
one, and `DELETE …/actions/caches?key=KEY` deletes every entry with that
exact key, at every ref and tier (or only at `ref=`). That's how to purge
an entry you think was poisoned. Each delete is audited
(`workflow.cache.deleted`), and a run that already found the entry can't
download it any more.

## In a workflow

```yaml
steps:
  - uses: actions/checkout@v7
  - uses: actions/cache@v6
    with:
      path: ~/.cache/go-build
      key: go-${{ hashFiles('go.sum') }}
      restore-keys: go-
```

GitHub's actions work as they are; there's no fork to use, unlike
artifacts'. These have run on both stock runners (forgejo-runner and
gitea-runner, jobs on the host) against Hagane's cache
(`TestRealActionsCurrent` and `TestRealActionsCache`, opt-in with
`HAGANE_ACTIONS_NETWORK=1`):

- `actions/cache@v4` and `@v6`, and their `restore` and `save` actions;
- `actions/setup-go@v7` and `actions/setup-node@v7` with their own caches
  (`cache: npm`, and setup-go's default);
- `actions/checkout@v7`, and local composite actions with inputs and
  outputs that nest a local action and `actions/cache/restore@v6`.

Downloads are at signed URLs that end with the task. A chunk is at most
128 MiB, the most `CACHE_UPLOAD_CHUNK_SIZE` asks for.

### Which cache service

Hagane serves `@actions/cache`'s v1 REST API only. The toolkit (in
`actions/cache` v4 to v6, and the copies bundled in `setup-go` and
`setup-node`) uses the v2 Twirp service only on github.com, `*.ghe.com`
and `*.localhost`, and there only when `ACTIONS_CACHE_SERVICE_V2` is set.
On any other host it takes the v1 API at `ACTIONS_CACHE_URL`, whatever
that variable says. Neither runner sets it. So don't give Hagane a
`*.localhost` name and set `ACTIONS_CACHE_SERVICE_V2` in a runner's
`envs`: the cache would go unused, with a warning.

## BuildKit's cache (`type=gha`)

`docker/build-push-action` (and `docker buildx build`) with
`cache-from: type=gha` and `cache-to: type=gha,mode=max` uses the same
v1 API, from BuildKit: buildx fills in the URL from `ACTIONS_CACHE_URL`
and the token from `ACTIONS_RUNTIME_TOKEN`, as the action passes them.
It keeps its layers and an index per `scope`, in the job's ref and tier
like any other entry, so a fork's pull request builds from `main`'s
layers and its own stay with it.

```yaml
steps:
  - uses: actions/checkout@v7
  - uses: docker/setup-buildx-action@v4
  - uses: docker/build-push-action@v7
    with:
      context: .
      cache-from: type=gha,scope=image
      cache-to: type=gha,scope=image,mode=max
```

Two things differ from GitHub:

- **BuildKit runs in its own container** (`setup-buildx-action`'s
  docker-container driver), so it dials the cache from there: both
  `ACTIONS_CACHE_URL` and Hagane's own URL, where the entries' signed
  download URLs are. A runner whose `ACTIONS_CACHE_URL` is a name only the
  job's network has (a `localhost` one, say) needs `url=` in `cache-from`
  and `cache-to` with one the builder reaches, or `driver-opts:
  network=host` where that's the same network.
- **Don't set `version=2` or `ACTIONS_CACHE_SERVICE_V2`.** BuildKit then
  wants the v2 service at `ACTIONS_RESULTS_URL`, which Hagane doesn't
  serve.

`TestRealBuildKitCache` runs `docker/setup-buildx-action@v4` and
`docker/build-push-action@v7` on both stock runners: a second build, on
a new builder, takes its layers from the first's cache.
`TestActionsCacheBuildKit` checks go-actions-cache's requests (BuildKit's
client): its token checks (`ac`, `nbf` and `exp`, which Hagane sets to the
longest a task runs), its index saved under `key#1`, `key#2`, and so on
and found by prefix, the 409 it takes as a layer saved already, and its
ranged reads.

When the builder can't reach Hagane's URL, use a registry cache in
Hagane's registry ([the registry guide](registry.md)) instead. The job's
token pushes it, with `permissions: {contents: read, packages: write}`:

```yaml
  - uses: docker/login-action@v4
    with:
      registry: hagane.example.com
      username: job
      password: ${{ github.token }}
  - uses: docker/build-push-action@v7
    with:
      context: .
      cache-from: type=registry,ref=hagane.example.com/acme/widgets/cache:image
      cache-to: type=registry,ref=hagane.example.com/acme/widgets/cache:image,mode=max
```

A registry cache has none of the trust table's scopes: every run that
may push to that image writes it, and every one that may pull reads it.
Forks' pull requests never push, so theirs can only read it.
