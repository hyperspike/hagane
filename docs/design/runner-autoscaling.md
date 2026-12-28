# Runner autoscaling

Status: built (00292), 2026-12-27; the scaler's credential rotates itself, and overlapping scale sets split the demand (00472, 00473), 2026-12-28; scale sets are registered with Hagane, and the demand split across all of them (00550, 00551), 2026-12-28. Roadmap: "Runner autoscaling", with the forge-operator driver (#3).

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

5. **The scaler's credential can do only runner work.** An org bot holds `org.runners.write` (owner, or a custom org role with only that), and its token is scoped `org:runners`. That token can list, make and remove the org's runners and read their demand, and nothing else. It rotates itself ([decision 7](#7-rotating-the-scalers-credential)), so no one rotates it by hand.

6. **Metrics for scalers that read Prometheus** (KEDA, HPA with an adapter), on `HAGANE_METRICS_LISTEN` with the other queues. They count across the cell and name no org.
   - `hagane_actions_jobs_queued{class,runs_on}` and `hagane_actions_jobs_running{class,runs_on}`;
   - `hagane_actions_jobs_oldest_queued_seconds{class,runs_on}`;
   - `hagane_actions_runners_busy{class}`.

   `runs_on` is the sorted, comma-joined label set. The 50 sets with the most work are named, and the rest are summed as `(other)`, which bounds the series.

7. **Rotating the scaler's credential** (00472). Dan, 2026-12-28: rotating by hand isn't acceptable. The scaler's bot token rotates itself, by the scope's runners permission, so the token that can already manage runners is the only thing needed.
   - `POST /orgs/{org}/actions/runners/scaler-token/rotate` and `.../repos/{owner}/{repo}/...` (`rotateOrgScalerToken`, `rotateRepoScalerToken`), audited as `runner.scaler.token.rotated`. Only a bot's token rotates (409 `not_rotatable`); a person's isn't the scaler's credential. The new token has the old one's name, permissions and repos. It lives `expires_in`, the old one's lifetime by default, cut to the bot's 30 days and the token policies' limit, and at least an hour. The answer shows it once.
   - The old token isn't revoked at once. It **overlaps for an hour**, then expires. Once the scaler has stored the new token, it revokes the old one with the new one: `DELETE .../scaler-token/previous` (`revokeOrgScalerPreviousToken`, `revokeRepoScalerPreviousToken`), audited as `runner.scaler.token.revoked` with the revoked token's id and its successor's.
   - **A rotation nobody stored is done again.** If the scaler crashes between rotating and storing, it still holds the old token, which still works. Rotating from it again revokes the unused successor (`replaced_id`, in the audit record too) and makes another. Once the successor has been used (its `last_used_at`, written on its first use), the old token can't rotate any more (409 `superseded`), so a copy of an old token can't fork the chain. The successor is linked to the old token by `credentials.rotated_from`.
   - forge-operator rotates a token it didn't make at once, so the token a person handled stops working. Then it rotates daily, with 30-day tokens (Dan, 2026-12-28: "allow 30 days"; the org's token policy can cut them), so a failing rotation shows for 29 days before anything expires, and the expiry alert fires with 7 days left: as the `CredentialRotated` condition, a `CredentialRotationFailed` event, and its `forge_operator_hagane_credential_rotation_failures_total` and `_expiry_timestamp_seconds` metrics, with alerts. It writes the new token to its Secret, then revokes the old; the Secret's annotations record where it got to, so a restart finishes the job.
   - **Why not a workload identity exchange.** WAG ([wag.md](wag.md)) takes grants from agent platforms: `oauth-wag+jwt` JWTs naming an `agent_id` and a workspace, issuers found by discovery, and 15-minute tokens. A Kubernetes service account token has none of those claims, and a cluster's issuer is often not reachable from Hagane (`https://kubernetes.default.svc`), so trusting it would mean pasting its keys, which then need rotating by hand when the cluster's signing key changes. SPIFFE (S2, 00021) already does this for clusters that run SPIRE, and a bot bound to a SPIFFE ID needs no Secret at all; that remains the way to go further. Rotation works on any cluster today, with the token and permission the scaler already has, and adds no trust root. Its cost is a bearer token in a Secret; that token lives 30 days, is replaced daily, and a stolen copy stops when the scaler next rotates (or at once, if the thief rotated first: the scaler is then told `superseded`).
   - **Rotation doesn't need the operator running** (Dan, 2026-12-28: "spool up a node to rotate"). For each scale set the operator also makes a daily CronJob, on its own image (`/manager rotate-hagane-token`), whose ServiceAccount may only get and update that one Secret. It does the same rotate, store, revoke, so a stopped or crashing controller doesn't let the token run out. The controller's rotation stays as the fast path. They don't race: a rotation first claims the Secret with an annotation written against its resourceVersion (a lease that lapses after 10 minutes), and the loser backs off before it calls Hagane; storing checks the Secret still holds the old token and the claim. Hagane needs nothing more for this: `superseded` and the replacement of an unused successor already cover a second rotation that gets through.
   - Its limit: a token not rotated for its whole life, with neither the operator nor the CronJob running (or both failing for 30 days), needs a new token by hand.

8. **Overlapping scale sets split the demand** (00473; registered since 00550, [decision 9](#9-registered-scale-sets)). Two scale sets can fit the same job: `linux` and `linux, gpu` for a job that asks for `linux`. Each counted it, so both scaled up for it. Now each job is counted for one of them, the one that fits it most specifically:
   1. a repo's scale set before an org's, since it was made for that repo;
   2. then the one with the fewest labels: every candidate carries the job's labels, so the fewest is the one with the fewest beyond the job's, and a `gpu` pod isn't started for a job any runner could take;
   3. then the lowest name, byte by byte (`COLLATE "C"`), so every scaler, and Hagane, agree on a tie.
   - A job another scale set ranks first for is **ceded**: not counted in `queued`, `held` or `running`, and counted in `ceded`, overall and by set.
   - The split is in `hagane_runner_demand`, so it holds across scopes: an org's scale set loses the jobs of a repo with its own, which the scaler couldn't tell from the org's counts alone.
   - As first built (00473), the demand query named its scale set and the others its scaler ran (`peer`, as `name|repository|label,label`). A scale set run by another operator or cluster wasn't named, so both counted the same jobs and both scaled up. Dan, 2026-12-28: that isn't acceptable. Decision 9 replaces peers with registration.
   - **The split decides who starts a runner, not who takes the job.** `hagane_runner_take` is unchanged: a runner takes the oldest job its labels fit, just-in-time ones too (TestRunnerDemandSplit). So a `gpu` runner that is idle (minRunners) can still take a `linux` job, and then the `linux` scale set's new pod finds nothing and is reaped. Restricting a just-in-time runner to the jobs its scale set was counted would need each runner to name its scale set.

9. **Registered scale sets** (00550, 00551), as GitHub's Actions Runner Controller registers runner scale sets. The scaler registers the scale set it runs with Hagane, holds it with a lease, and asks for its share; Hagane splits the demand across every live registered scale set of the org, whoever runs it. Callers no longer name peers.
   - **A scale set** belongs to an org or a repo, as runners do: `POST /orgs/{org}/actions/runner-scale-sets` and `.../repos/{owner}/{repo}/...` (`registerOrgRunnerScaleSet`, `registerRepoRunnerScaleSet`), by the scope's runners permission, so the scaler's own `org:runners` token. It has a name, unique in its scope (forge-operator's `namespace/name`), a class, and label names (sorted, 1 to 64). It is managed by the credential that registered it, or a token rotated from that one (`credentials.rotated_from`, followed at any remove), so a rotation doesn't orphan it; the first heartbeat with the new token moves it to that token. A scope has at most 500.
   - **Its lease** is `lease_seconds` (two minutes by default, 30 seconds to an hour). Registering again renews it, and updates the class and labels. The scaler renews it while it runs, well within the lease: `POST .../runner-scale-sets/{id}/heartbeat` (`heartbeatOrgRunnerScaleSet`), which may change its length. forge-operator renews at every poll, with a lease of four polls.
   - **Demand** with `scale_set` names a registered scale set of the scope; 409 `not_registered` otherwise. `label` and `class` default to its own and must be its if given (400), so its rank is the one registered. Only the credential that manages it may ask for its share (409 `not_manager`): two scalers reading one share would both scale for it. The answer carries the scale set, with its lease. Without `scale_set`, nothing is ceded: the whole demand, for a dashboard or a scaler that runs alone.
   - **When a lease runs out:** the scale set isn't counted, by the others or by itself. Its jobs go back to the others at once, by the same ranking; asking for itself, it is counted nothing (all `ceded`), so a scaler whose heartbeats fail doesn't go on scaling for jobs the others now count. Its runners are left alone: they finish what they took, and are removed as any just-in-time runner is. A heartbeat from its manager resumes it (audited as `runner.scaleset.resumed`). Another credential may then take the name over by registering it (audited, with the previous manager). Housekeeping removes a scale set a week after its lease ran out (00551).
   - **Two scale sets with the same name** in a scope are one scale set: the name is the key. While one credential holds it with a live lease, another registering it gets 409 `taken` and changes nothing, and its heartbeats get 409 `not_manager`. A scaler refused so must not scale: it would count the jobs the other does. forge-operator then says `Registered` False, `NameTaken`, starts nothing, and takes `spec.scaleSetName` to register under another name. In different scopes the same name is two scale sets, and they never tie: a repo's ranks before an org's, and two repos' never fit the same job.
   - **Admins** see a scope's scale sets in org and repo settings › Runners (`listOrgRunnerScaleSets`, `listRepoRunnerScaleSets`): name, labels, class, the lease's state (live, held through maintenance, or run out), when it was last renewed, and the bot and token that manage it. They remove one whose scaler is gone (`deleteOrgRunnerScaleSet`), which gives its jobs to the others at once and leaves its runners alone. A scaler still running registers it again; to stop one, stop it or revoke its token. The scaler deregisters its own the same way when its scale set is deleted.
   - **Audit:** `runner.scaleset.registered` when one is created, its class or labels change, or it is taken over (`outcome` created, updated or taken_over, with `previous_manager`), not for a renewal; `runner.scaleset.resumed` when a heartbeat renews a lease that had run out, not for an ordinary heartbeat; `runner.scaleset.deleted`, with `deregistered` true when its manager removed it and false for an admin.
   - **Maintenance:** heartbeats are marked `x-maintenance: lease`. While draining, or read-only with the database kept (an expired licence), they are written as usual. While the database can't be written they are answered without writing: the server checks the scale set and its manager in a read-only transaction and says `lease_frozen`. Every lease that was live when writes stopped then holds through the window and for a full lease after writes come back (`hagane_scale_set_live` with the window's `frozen_` and `resumed_`), so no scaler loses its share because of the window, and none needs to have heartbeated at the moment writes resume. Registering is refused (503) in maintenance, like other writes. Each server process keeps the window it saw (the operator's row's `started_at`, after any drain); a process started after a window doesn't know it, and a lease that ran out during it is out there until its scaler's next heartbeat, a poll later.
   - **The peer parameter is removed, not deprecated.** No release carried it: it landed on main the same day (00473), and the only scaler that used it, forge-operator's, is on an unmerged branch that this change updates. Keeping it for a release would keep the failure Dan ruled out (scale sets the caller doesn't know of aren't split) for any client that used it, and two ways of splitting whose counts don't add up when mixed. `scale_set` is kept, now naming a registered scale set.
   - The rotation CronJob (decision 7) doesn't heartbeat. An operator that is stopped runs no new runners, so its scale set should lose its share; its lease runs out and the others take its jobs.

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

## As built (00472, 00473)

- `credentials.rotated_from`.
- New functions: `hagane_scaler_token`, `hagane_rotate_scaler_token`, `hagane_revoke_rotated_token`.
- Redefined: `hagane_runner_demand` (00292's, with the scale set, its peers and `ceded`).
- Four operations (764 in all), and `scale_set` and `peer` on the two demand reads.
- Tests: `TestScalerTokenRotation` (permissions, overlap, a rotation done again, superseded, the audited revocation, the overlap running out, `expires_in` cut to 30 days and to a token policy, a repo's scale set) and `TestRunnerDemandSplit` (four scale sets, repo before org, fewest labels, name, a peer in no repo, and a just-in-time runner taking only what its labels fit).

## As built (00550, 00551)

- `runner_scale_sets`: scope, name, class, labels, the managing credential and principal, the lease. RLS by the scope's runners permission.
- New functions:
  - `hagane_scale_set_live` (the lease, through a window), `hagane_scale_set_manages` (the credential or one rotated from it), `hagane_scale_set_scope`;
  - `hagane_runner_scale_sets`, `hagane_register_scale_set`, `hagane_scale_set_check`, `hagane_scale_set_heartbeat`, `hagane_delete_scale_set`.
- Redefined:
  - `hagane_runner_demand` (00473's, with the asking scale set by id and the live registered ones in place of peers);
  - `hagane_actions_housekeep` (00278's, removing scale sets a week after their lease ran out).
- Eight operations (832 in all): list, register, heartbeat and delete, at org and repo. `peer` is gone from the demand reads.
- `x-maintenance: lease` (specgen): written while draining or with the database kept, answered without writing when it can't be.
- SPA: Scale sets under Runners in org and repo settings, with the lease's state and Remove.
- Tests: `TestRunnerScaleSetRegistry` (two scalers' scale sets split the demand; renewals not audited; `taken` and `not_manager`; a rotated token manages its predecessor's; a lease running out gives the job to the other and counts its own scale set nothing; resuming, audited; taking a name over, audited; admin removal and deregistering; housekeeping after a week; a repo's), `TestRunnerScaleSetLeaseInMaintenance` (draining writes heartbeats and refuses registering; read-only answers `lease_frozen` and the split holds through the window and a lease after), and `TestRunnerDemandSplit` (as before, by registration).

## Not built

- Demand and just-in-time runners at enterprise scope. They wait for enterprise runners in the API (`enterprise.runners.write`).
- Hagane pushing demand to a scaler other than through webhooks.
- Runners don't name their scale set: the runners page lists just-in-time runners with the others, and a runner takes any job its labels fit (decision 8).
