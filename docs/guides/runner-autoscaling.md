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

Agents can't use any of these operations.

### Rotating it

The token rotates itself, so nobody needs to rotate it by hand. With the
token:

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  https://hagane.example.com/api/v1/orgs/acme/actions/runners/scaler-token/rotate \
  -d '{"expires_in": 604800}'
```

The answer holds the new token, shown this once, and when the old one
stops working: an hour from now. Store the new token, then revoke the old
one with it:

```sh
curl -X DELETE -H "Authorization: Bearer $NEW_TOKEN" \
  https://hagane.example.com/api/v1/orgs/acme/actions/runners/scaler-token/previous
```

- The new token has the old one's name, scopes and repositories.
  `expires_in` defaults to the old one's lifetime, and is cut to 30 days
  and to the org's token policy.
- If you lose the new token before storing it, rotate again with the old
  one while it still works: the lost one is revoked.
- Once the new token has been used, the old one can't rotate again (409
  `superseded`).
- Only a bot's token rotates (409 `not_rotatable`).
- Both are audited, as `runner.scaler.token.rotated` and
  `runner.scaler.token.revoked`.

Rotate well before the token expires, so a failure leaves time to notice.
forge-operator rotates daily, with tokens that live 30 days (or what the
org's token policy allows), and warns 7 days before one expires. A CronJob
beside each scale set rotates it too, with its own narrow permissions, so
the token doesn't run out while the operator is stopped.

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

### Registering a scale set

If more than one scale set could fit the same job, whether you run them
all or another team, operator or cluster runs some, register each with
Hagane, so each job is counted for one of them:

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  https://hagane.example.com/api/v1/orgs/acme/actions/runner-scale-sets \
  -d '{"name": "ci/gpu", "labels": ["linux", "gpu"], "lease_seconds": 120}'
```

The answer (201, or 200 when it was registered already) has its `id` and
when its lease runs out. While the scaler runs, renew the lease well
before then, every third of it or more often:

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" \
  https://hagane.example.com/api/v1/orgs/acme/actions/runner-scale-sets/7/heartbeat
```

Then ask for the scale set's share of the demand by its name:

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://hagane.example.com/api/v1/orgs/acme/actions/runners/demand?scale_set=ci/gpu"
```

Each job goes to the live scale set that fits it most specifically: a
repository's before the org's, then the one with the fewest labels, then
the lowest name. The jobs given to another aren't in `queued`; they're in
`ceded`. A runner still takes any job its labels fit.

- The name is unique in the org (or the repository). Another token
  registering a name whose lease is live gets 409 `taken`; register under
  another name, and don't scale while refused, or you'd count the other's
  jobs. A token rotated from the one that registered it manages it too.
- Only the token that manages a scale set may ask for its share (409
  `not_manager`).
- If the lease runs out, the scale set isn't counted: its jobs go to the
  others, and asking for itself it gets nothing (all `ceded`). Its runners
  are left to finish. A heartbeat brings it back, and another token may
  take its name over. It is removed a week after.
- In maintenance, heartbeats go on. While Hagane is read-only the answer
  says `lease_frozen`, and every lease holds until a lease after writes
  resume. Registering waits until maintenance ends.
- Remove a scale set when you're done with it, so its jobs go to the
  others at once:

  ```sh
  curl -X DELETE -H "Authorization: Bearer $TOKEN" \
    https://hagane.example.com/api/v1/orgs/acme/actions/runner-scale-sets/7
  ```

  Admins see the scale sets, and remove those whose scaler is gone, in
  the org's (or repository's) settings › Runners.

All of these are audited: `runner.scaleset.registered` (not for a
renewal), `runner.scaleset.resumed` (a lease that had run out) and
`runner.scaleset.deleted`.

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
