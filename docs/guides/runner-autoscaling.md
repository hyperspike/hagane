# Actions: autoscaling runners

A runner registered by hand runs jobs for as long as it lives. To run one
job per runner instead, and only as many runners as there are jobs, a
scaler asks Hagane how much work is waiting and makes a runner for each
job. forge-operator's `HaganeRunnerScaleSet` is one such scaler. This page
covers what any scaler uses. [The design](../design/runner-autoscaling.md)
has the reasons.

## The scaler's credential

Give the scaler a bot of the org and a token that can only do runner
work:

1. Make an org bot, and grant it `org.runners.write`: make it an owner, or
   give it a custom org role that holds only that permission.
2. Mint it a token with the scope `org:runners` (or `repo:runners` for one
   repo's runners). The token can list, make and remove runners and read
   their demand, and nothing else.

Bot tokens expire within 30 days, so rotate the token before then. Agents
can't use any of these operations.

## Demand

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://hagane.example.com/api/v1/orgs/acme/actions/runners/demand?label=ubuntu-latest&label=linux"
```

The answer counts the jobs a runner carrying those labels could take:

| Field | What it counts |
|---|---|
| `queued` | Jobs waiting that a runner could take now. |
| `held` | Jobs waiting on their concurrency group or on a deployment's approval. No new runner helps them. |
| `running` | Jobs running now. |
| `oldest_queued_at` | When the longest-waiting job was queued. |
| `sets` | The same counts by each `runs-on` label set. |
| `runners` | The org's own runners with those labels: `active`, `idle`, `offline`, and `unstarted` (just-in-time runners that haven't connected yet). |

Without `label`, every job is counted. `class=agent` asks about agent
runners. The repo's demand is at
`/repos/{owner}/{repo}/actions/runners/demand`.

Poll it every 15 seconds or so. An org webhook with `workflow_job` events
tells you as soon as a job is queued (`workflow_job.queued`, with its
`labels`), so a scaler can poll at once rather than wait.

## A runner for one job

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  https://hagane.example.com/api/v1/orgs/acme/actions/runners/generate-jitconfig \
  -d '{"name": "pod-abc12", "labels": ["ubuntu-latest:docker://node:24-bookworm"]}'
```

This makes the runner itself, and no registration token is involved. The
runner:

- is ephemeral, so it takes one job;
- keeps the labels it was made with, whatever it declares;
- must connect within `start_within` seconds (ten minutes by default, a
  day at most), or it's refused.

The answer holds the runner's credential, and it is shown only this once.
Give it to the pod.

With **forgejo-runner** (13 or later), put the token in a file and run:

```sh
forgejo-runner one-job --wait --url "$URL" --uuid "$UUID" \
  --token-url file:///runner-token/token --label ubuntu-latest:docker://node:24-bookworm
```

With **gitea-runner**, write `encoded_jit_config`, base64-decoded, to
`.runner` in its working directory and run `gitea-runner daemon`. The file
marks the runner as ephemeral, so the daemon takes one job and exits.

Point the runner at Hagane's cache as usual ([the cache
guide](actions-cache.md)): `cache.enabled: false`, and `ACTIONS_CACHE_URL`
in `runner.envs`.

A runner that has run its job is removed at once. Remove one you no
longer need with `if_idle`, so a runner that took a job a moment ago
keeps it:

```sh
curl -X DELETE -H "Authorization: Bearer $TOKEN" \
  "https://hagane.example.com/api/v1/orgs/acme/actions/runners/42?if_idle=true"
```

That answers 409 if the runner is running a job. An org can have at most
1000 just-in-time runners that haven't connected.

## Metrics

With `HAGANE_METRICS_LISTEN` set, Hagane reports the same demand across
the whole cell, for a scaler that reads Prometheus:

| Metric | Labels |
|---|---|
| `hagane_actions_jobs_queued` | `class`, `runs_on` |
| `hagane_actions_jobs_running` | `class`, `runs_on` |
| `hagane_actions_jobs_oldest_queued_seconds` | `class`, `runs_on` |
| `hagane_actions_runners_busy` | `class` |

`runs_on` is a job's label set, sorted and joined with commas, for
example `linux,ubuntu-latest`. The 50 sets with the most work are named,
and the rest are summed under `(other)`.
