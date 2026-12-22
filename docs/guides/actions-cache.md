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
  - uses: actions/checkout@v4
  - uses: actions/cache@v4
    with:
      path: ~/.cache/go-build
      key: go-${{ hashFiles('go.sum') }}
      restore-keys: go-
```

The toolkit talks to the REST API on any host other than github.com and
`*.ghe.com`. GitHub's `actions/cache@v4` (and its `save` and `restore`
actions) works as it is; there's no fork to use, unlike artifacts'. The v2 cache service (`ACTIONS_CACHE_SERVICE_V2`) isn't
served. Downloads are at signed URLs that end with the task.
