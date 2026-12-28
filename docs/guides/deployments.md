# Deployments: outside tools, wait timers and protection rules

A deployment is something going to an environment, such as `production` or `staging`. Actions jobs with `environment:` make them, and so can outside tools: Argo CD, Flux, Spinnaker, or a script. An environment can hold each deployment until it passes:

- its reviewers;
- a wait timer;
- protection rules (bots that approve or reject);
- the refs it takes deployments from.

The design is in [deployments](../design/deployments.md), and the environments themselves are under a repo's Settings › Environments.

## Recording a deployment from an outside tool

The API is GitHub's deployments API, at Hagane's paths under `/api/v1`. The token needs `repo.deployments.write`, which writers have. The scopes `repo:write` and `repo:deployments` carry it, and so does a job's `permissions: deployments: write`. Agents can't make deployments.

```sh
H=https://hagane.example/api/v1/repos/acme/widgets
# Make one: ref is a branch, a tag or a commit id; environment defaults to production.
curl -sS -H "Authorization: Bearer $TOKEN" -d '{"ref":"main","environment":"staging","payload":{"app":"widgets"}}' $H/deployments
# Report on it, as it goes.
curl -sS -H "Authorization: Bearer $TOKEN" -d '{"state":"in_progress","log_url":"https://argo.example/app/widgets"}' $H/deployments/42/statuses
curl -sS -H "Authorization: Bearer $TOKEN" -d '{"state":"success","environment_url":"https://staging.example"}' $H/deployments/42/statuses
```

- **States:** `queued`, `pending`, `in_progress`, `success`, `failure`, `error` and `inactive`. A success makes the environment's earlier successful deployments `inactive`, unless the status says `"auto_inactive": false` or the deployment was made `transient_environment`.
- **Protected environments hold outside deployments too.** GitHub lets the API skip an environment's rules; Hagane doesn't.
  - A ref the environment doesn't take is refused with 422. An environment with deployment refs takes no bare commit id, because a commit names no branch.
  - A deployment to an environment with reviewers, a wait timer or protection rules is made `waiting`. It takes no statuses (409) until its `state` is `approved`, so poll `GET …/deployments/42`, or listen for `deployment_status` events.
- `auto_merge` and `required_contexts` are accepted and ignored.
- A job's deployments are listed beside outside ones, and their statuses are written as the job moves: `waiting`, `queued`, `in_progress`, then the outcome. Only the job writes them.

## Wait timers

An environment's wait timer, from 0 to 43,200 minutes (30 days), holds each deployment for that long from when it's made. A job's deployment is made when the job is queued. The timer runs alongside the reviewers and the rules, so a reviewer may approve during the wait. Housekeeping lets deployments out within a minute of their timers running out. Changing the timer changes it for deployments already waiting.

## Protection rules

A protection rule is a bot of the repo's org, or of its enterprise, that must be able to read the repo. Give it the read role on the repo. An environment can have up to six rules, each with a timeout of 1 to 43,200 minutes (30 by default).

1. When a deployment is made, each rule gets a pending check and a `deployment_protection_rule.requested` event. Subscribe a webhook to `deployment_protection_rule.*`.
   - In the `github` format, the event is GitHub's `deployment_protection_rule`, with `deployment_callback_url`.
   - In Hagane's format, the payload has `deployment_callback_path` instead, relative to Hagane's address, and the rule's bot and deadline under `rule`.
2. The service behind the webhook decides, then answers with **the bot's own token**:

   ```sh
   curl -sS -H "Authorization: Bearer $BOT_TOKEN" -d '{"state":"approved","comment":"change window open"}' \
     https://hagane.example/api/v1/repos/acme/widgets/deployments/42/protection-rule
   ```

   Only the rule's bot may answer, once, while the deployment waits. A GitHub App's `environment_name` is accepted and must match.
3. One rejection rejects the deployment (reason `rule`), and its job fails, naming the bot. So does a check that isn't answered by its deadline.

A deployment's `checks` show each rule's answer, and the audit log has each as `deployment.rule.answered`.

**Maintenance.** While Hagane drains or is read-only, the bots' answers are refused like any write, and rules don't time out. A deadline that passes during a window times out just after it ends, so give rules timeouts longer than your windows.
