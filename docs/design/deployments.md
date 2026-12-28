# Deployments: an API for outside tools, wait timers and protection rules

*Design, 2026-12-27. Two of the roadmap's "Pull requests and Actions" gaps, on top of protected environments (00125): outside tools make deployments and report on them, and environments get wait timers and custom protection rules. Migration 00284.*

Before this, a deployment was a job's attempt to deploy to an environment (00125). Only jobs made them, people approved them, and the API could only list and review them.

## Decisions

Chosen here, open to change:

1. **The API is GitHub's deployments API, at Hagane's own paths.** Argo CD, Flux, Spinnaker and scripts already speak it:
   - `POST /repos/{owner}/{repo}/deployments` with `ref`, `environment` (`production` by default), `task` (`deploy`), `description`, `payload`, `transient_environment` and `production_environment`;
   - `GET` and `POST /repos/{owner}/{repo}/deployments/{id}/statuses` with `state` (`queued`, `pending`, `in_progress`, `success`, `failure`, `error`, `inactive`), `description`, `log_url`, `environment_url` and `auto_inactive`.

   `auto_merge` and `required_contexts` are accepted and ignored: Hagane never merges the default branch into the ref, and required checks belong in rulesets. GitHub-compatible *paths* (a `/compat/github` like `/compat/gitea`) aren't served; Gitea has no deployments API, so `/compat/gitea` has nothing to add.
2. **One list.** A deployment from the API sits beside the jobs' in `listRepoDeployments`, the environment's page and the webhooks, told apart by having no run. A job's deployment gets statuses too, written as it moves (`waiting`, `queued`, `in_progress`, then its outcome), so one client reads both kinds the same way.
3. **Outside deployments are protected too.** GitHub lets the API skip an environment's rules. Hagane doesn't:
   - a ref the environment doesn't take is refused (422);
   - a deployment to an environment with reviewers, a wait timer or protection rules starts `waiting`, and goes `approved` only when they all pass, as a job's does.

   Until then it takes no statuses (409), so a tool polls its `state` or listens for `deployment_status`. Otherwise anyone with write could record a deployment to production that nobody approved. The ref is a branch, a tag, or a commit id. An environment with ref patterns refuses a bare commit, since it names no branch.
4. **Who may.** A new permission, `repo.deployments.write`, is in the write role and in the `repo:write` and new `repo:deployments` token scopes. A job's `permissions: deployments: write` grants it, so a workflow can record a deployment it hands to another system. Agents are denied: their runs may only deploy through jobs, as they may only release with approval. Statuses go on outside deployments only; a job's are the job's.
5. **Wait timers**, of 0 to 43,200 minutes (30 days) per environment, as on GitHub. The timer starts when the deployment is made (a job queued, or an API call), and runs alongside the reviewers and rules, not after them. Reviewers may approve during the wait, and the deployment goes ahead when it ends. A reviewer may still reject it. Housekeeping, every minute, lets out the deployments whose timers have run.
6. **Custom protection rules are bots.** A rule names one of the org's bots, which must be able to read the repo, and a timeout (1 to 43,200 minutes, 30 by default). At most six per environment, as on GitHub. When a deployment opens, each rule gets a pending check and a `deployment_protection_rule.requested` event. The event goes out through the outbox to webhooks, Hagane-, or GitHub-shaped with `deployment_callback_url`, so a GitHub App's handler mostly works. In Hagane's format the payload has `deployment_callback_path`, relative to Hagane's address, as the outbox doesn't know it. The bot answers with its own token:
   - `POST /repos/{owner}/{repo}/deployments/{id}/protection-rule` with `state` (`approved` or `rejected`) and `comment`;
   - only the rule's bot may answer, only once, and only while the deployment waits;
   - a rejection rejects the deployment (reason `rule`), which fails its job;
   - a check that isn't answered by its deadline times out, and rejects too.

   Everything a rule decides is in the deployment's `checks` and the audit log (`deployment.rule.answered`). Why bots, and not a webhook and a shared secret: a bot is an identity Hagane already has, with tokens, SPIFFE, audit and revocation. A webhook secret would be a second kind of credential that answers for an environment.
7. **The gates are mostly re-read, not snapshotted.** A waiting deployment goes ahead when all of these hold:
   - its environment's timer, as it is now, has run from when the deployment was made;
   - the rules it asked that are still the environment's have approved;
   - if the environment has reviewers now, one has approved.

   So adding a reviewer holds a waiting deployment, and removing the last reviewer, a rule or the timer lets it go at once. A rule added later isn't asked about deployments already waiting. Removing a rule's bot removes the rule, so it's an owner's decision, and audited as one.
8. **Maintenance.** Advancing and timing out happen in `actions_housekeeping`, which runs while draining, but protection rules' timeouts don't. While draining, the API refuses the bots' answers, and a rule mustn't fail for that. Read-only pauses housekeeping altogether. A deadline that passes during the window times out at the next round after it, so a rule's timeout should be longer than a window. The answer, the deployment and status writes take no `x-maintenance`: they wait for the window, like any write.
9. **Events**, with GitHub's names and payloads in the `github` format, and Hagane's own otherwise:
   - `deployment.created`;
   - `deployment_status.created`;
   - `deployment_protection_rule.requested`.

   Gitea has no equivalents. A success status marks the environment's earlier successful deployments `inactive`, each with its own status, as GitHub's `auto_inactive` does. A transient deployment, or a status that says `auto_inactive: false`, leaves them be.

## Slice

| Slice | What | Migration |
|---|---|---|
| DP1 | Outside deployments and statuses; wait timers; protection rules; events; the SPA | 00284 |

Left: deleting a deployment (GitHub lets an inactive one be deleted); admins bypassing protection; carrying wait timers and protection rules in org exports; a GitHub-shaped `/compat/github` for tools that only speak to `api.github.com`'s paths.
