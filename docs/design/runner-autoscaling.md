# Runner autoscaling

Status: built (00292), 2026-12-27. Roadmap: "Runner autoscaling", with the forge-operator driver (#3).

Today runners are registered by hand with a registration token, and each runs as many jobs as it lives for. A scaler, such as forge-operator's, needs three things from Hagane to run one-job runners on demand instead:

1. **Demand:** how many jobs are waiting for runners like the ones it makes.
2. **Runners just in time:** a runner for one job, made by the scaler, whose pod gets only that runner's credential.
3. **Safe scale-down:** removing a runner it no longer needs, without cancelling a job the runner took a moment before.

This page settles how Hagane provides them. The scaler itself is forge-operator's `HaganeRunnerScaleSet` ([its guide](https://github.com/hyperspike/forge-operator/blob/main/docs/resources/hagane-runner-scale-set.md)).

## Decisions

1. **Hagane's runner groups are its scopes, classes and label sets.** It has no runner groups of its own, as GitHub has. A runner belongs to a repo or an org (enterprise runners can't be registered through the API yet). It is `standard` or `agent`. It takes a job whose `runs-on` labels it all carries. A scale set is one scope, one class and one label set, and demand is reported in those terms.

2. **Demand is a read, by the scope's runners permission.**
   - `GET /orgs/{org}/actions/runners/demand` and `GET /repos/{owner}/{repo}/actions/runners/demand` (`getOrgRunnerDemand`, `getRepoRunnerDemand`). They take `org.runners.write` and `repo.runners.write`, scopes `org:runners` and `repo:runners`. Agents are denied.
   - The query takes `class` (standard by default) and `label`, repeated. With labels, only the jobs a runner carrying them could take (`runs_on <@ labels`), and only the scope's own runners that carry them.
   - The answer counts the scope's jobs, an org's being its repos':
     - `queued`: queued and takeable now;
     - `held`: queued, but kept from every runner by a concurrency group or a deployment waiting for approval (the same tests `hagane_runner_take` makes, in `hagane_job_takeable`);
     - `running`.
   - It gives the oldest takeable job's `queued_at`, and the same counts by `runs-on` set (sorted, at most 100 sets).
   - It also counts the scope's runners: `active` (running a task), `idle` (seen in the last minute), `offline`, and `unstarted` (just-in-time runners that never connected, counted in offline too).
   - A scaler polls it. `workflow_job.queued` events already exist (A8, 00065), with the job's `labels`, and an org webhook delivers them. A scaler can use them to poll at once instead of waiting. forge-operator polls only for now; receiving webhooks needs an ingress to the operator.

3. **A just-in-time runner is made by the scaler, not registered by the pod.**
   - `POST /orgs/{org}/actions/runners/generate-jitconfig` and `POST /repos/{owner}/{repo}/actions/runners/generate-jitconfig` (`createOrgJitRunner`, `createRepoJitRunner`; the path is GitHub's). They take the same permission, are audited as `runner.jit.created`, and are refused while in maintenance, as `Register` is.
   - The runner made is:
     - ephemeral: it takes one task, as `Register --ephemeral` does today;
     - marked `jit`, with its labels pinned (`hagane_runner_declare` keeps them, whatever the runner declares later), since the scaler counted demand by them;
     - refused at authentication unless it first connects before `start_by`. That's `start_within` seconds, ten minutes by default and a day at most.
   - **No registration token leaves Hagane.** The answer carries the runner's own credential (uuid and token), this once. Each stock runner runs with it unpatched, which `TestRealRunnersJit` checks on both:
     - forgejo-runner 13: `one-job --wait --url <url> --uuid <uuid> --token-url file://<token> --label <label>`. Its daemon refuses an ephemeral runner.
     - gitea-runner: `encoded_jit_config`, base64 of a `.runner` file with `ephemeral: true`. Its `daemon` takes one task and exits.
   - A scope has at most 1000 unstarted just-in-time runners at a time (409 beyond that). That bounds a runaway scaler.
   - Housekeeping is unchanged. A just-in-time runner that has run its task goes at once, as every ephemeral runner does. One that never started is refused after `start_by`, and removed by the offline rule (14 days, 00278), or sooner by its scaler.

4. **Removing a runner can be made conditional.** `deleteOrgRunner` and `deleteRepoRunner` take `if_idle`: then a runner running a task isn't removed, and the answer is 409. Without it, removal still cancels the runner's tasks, as before.
   - The race between "idle" and "takes a job" is closed in the database. `hagane_runner_take` now holds the runner's row `FOR SHARE` while it takes a job, and `hagane_delete_idle_runner` locks it `FOR UPDATE`. So the removal either sees the new task, or the take finds the runner already gone.

5. **The scaler's credential can do only runner work.** An org bot holds `org.runners.write` (owner, or a custom org role with only that), and its token is scoped `org:runners`. That token can list, make and remove the org's runners and read their demand, and nothing else. Bot tokens expire within 30 days, so the operator's Secret is rotated. Taking the token with SPIFFE (S2), with no Secret at all, is the next step, and is forge-operator's.

6. **Metrics for scalers that read Prometheus** (KEDA, HPA with an adapter), on `HAGANE_METRICS_LISTEN` with the other queues. They count across the cell and name no org.
   - `hagane_actions_jobs_queued{class,runs_on}` and `hagane_actions_jobs_running{class,runs_on}`;
   - `hagane_actions_jobs_oldest_queued_seconds{class,runs_on}`;
   - `hagane_actions_runners_busy{class}`.

   `runs_on` is the sorted, comma-joined label set. The 50 sets with the most work are named, and the rest are summed as `(other)`, which bounds the series.

## As built (00292)

- `runners.jit` and `runners.start_by` (a just-in-time runner is always ephemeral).
- New functions:
  - `hagane_job_takeable`, `hagane_runner_demand`, `hagane_runner_supply`;
  - `hagane_create_jit_runner`, `hagane_delete_idle_runner`;
  - `hagane_metrics_runner_demand`, `hagane_metrics_runners_busy`.
- Redefined functions:
  - `hagane_runner_take` (from 00125, `FOR SHARE`);
  - `hagane_runner_declare` (pinned labels);
  - `hagane_runner_by_uuid` (it returns `start_by`; the server refuses a late runner).
- Four operations (748 in all), and `if_idle` on the two removals.
- Tests:
  - `TestRunnerAutoscaling`: permissions, demand by label set, held jobs, pinned labels, `if_idle`, the late runner;
  - `TestRealRunnersJit`: both stock runners run one job from a just-in-time runner and exit;
  - `TestRunnerDemandMetrics`.

## Not built

- Demand and just-in-time runners at enterprise scope. They wait for enterprise runners in the API (`enterprise.runners.write`).
- Hagane pushing demand to a scaler other than through webhooks.
- A per-scale-set view in the SPA. The runners page lists just-in-time runners with the others.
