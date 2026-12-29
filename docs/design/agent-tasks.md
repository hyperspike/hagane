# Agent tasks (design, 2026-12-24)

Roadmap item 7. An **agent task** is one resource for a piece of agent work:
- what was asked (an issue, a comment or a prompt) and who asked;
- which agent took it, and the run that did it;
- the branch it pushed and the pull request it opened;
- its state, what it cost and what it may still spend.

GitHub's cloud agent and GitLab's Duo flows both have such a thing. Ours is the governed version: every step goes through the policy Hagane already enforces on agents, and budgets are enforced, not only shown.

Status: the four questions below were answered on 2026-12-24 (see [Decided](#decided)). T1 (00152), T2 (00155), T3 (00161), T4 (00162) and T5 (the SPA) are all on main; `require_actions` (00170) is built.

## What there is today

- **Agents are principals** (00019). An agent belongs to an org, acts for the member who made it, and can do only what both it and that human may. Its human gives it repo roles. Its tokens expire in at most 7 days.
- **Per-run tokens** (00028). A token may be minted for one run (`run`), and every audit record made with it names that run. "What did run X do" is one filter.
- **Agent runners and the trusted-workflow policy** (S4 A5, A8):
  - A bot's or agent's run reads workflows only from the default branch, so an agent can't run its own edit of a workflow.
  - It runs only on `agent`-class runners, which can't be instance-wide.
  - It gets no secrets or variables unless the org's Actions policy file grants them by name (`agent_secrets`, `agent_variables`, 00600; [agent secrets](agent-secrets.md)). Its job token writes only what the same file allows (`agent_token_permissions`).
  - `agent_approval` can hold its runs for a person's approval.
- **Agents can't approve.** Bots and agents can't approve pull requests or bypass rules. The `agents` rule can stop them changing chosen refs.
- **Issues and pull requests are ready to carry it:** assignees, labels, mentions, a timeline of events, and the inbox for whoever takes part in an issue.

What's missing is the link between these. Today an agent's work is a token, some audit records, maybe a branch and maybe a pull request. Nobody can see that these belong together, what the work cost, or stop it when it costs too much.

## Decided

Dan's answers, 2026-12-24:

1. **Execution: both, Actions first.**
   - Hagane queues a task and dispatches it as a job on an `agent`-class runner, with a token that ends with the task.
   - An agent outside Hagane can claim a queued task through the same API: a laptop, or a WAG workload later.
2. **Triggers: all four.** A task starts when:
   - an issue is assigned to an agent;
   - someone calls the API or MCP;
   - someone `@mention`s an agent in a comment;
   - a repo's chosen label is added.
3. **Pushes: a branch prefix in the repo, not forks.**
   - An agent works on `refs/heads/agent/<login>/<n>`, which only that agent may write.
   - This replaces the architecture's "forks by default". The trusted-workflow policy already does what the fork was for: an agent's workflow edits don't run.
   - Reviews stay in one repo, and there is no fork to keep in sync.
4. **Budgets: reported and enforced.**
   - The run reports the model tokens it used and their cost.
   - Hagane enforces monthly budgets per org and per agent, a cap per task, and limits on how many tasks run at once.
   - When a budget runs out, no new task starts, and a running task's token is revoked.
   - There is no model gateway, so usage is what the run says it is (see [Limits](#limits)).

## The resource

`agent_tasks`, one row per task, numbered per repo (`#n` within the repo's tasks, apart from issue numbers):

| Field | What it is |
|---|---|
| `number` | Per repo, from 1 |
| `agent` | The agent that does it |
| `requested_by` | The person who started it: the assigner, the commenter, the labeller or the API caller |
| `source` | `assignment`, `mention`, `label` or `api` |
| `issue`, `comment` | What it's about, when it came from one |
| `prompt` | The text it was given: the comment's, or the API's. An issue's task carries its title and body at the time |
| `parent` | The task it follows up, for a mention on a task's pull request (see [Follow-ups](#follow-ups)) |
| `base`, `branch` | The branch it starts from (default: the repo's default branch), and `agent/<login>/<n>` |
| `pull_request` | The pull request it opened from `branch`, once it has |
| `runner` | `actions` (a run of the repo) or `external` (claimed by a credential) |
| `run_id`, `credential_id` | The Actions run, and the task's own token |
| `state` | See below |
| `reason` | Why it ended as it did: the agent's summary, or `budget`, `model` ([agent models](agent-models.md)), `cancelled` or `timeout` |
| `usage` | Input, output and cached model tokens, and cost in millionths of a dollar, per model |
| `max_cost` | Its cap: the agent's default, which a task can only lower |
| `created_at`, `started_at`, `finished_at` | When it was made, began running and ended |

**States:** `queued` → `running` → `succeeded` or `failed`, and also `cancelled`. `held` means queued but not allowed to start: over a budget, over a concurrency limit, or waiting for `agent_approval`. A held task starts by itself when that changes, for example when the month turns or a limit is raised.

**Who the agent acts for.** Nothing changes here: an agent still acts for its own human, and can do only what both of them may. The requester is recorded on the task and in its audit records, but gives the agent nothing. Starting a task needs `repo.agenttasks.write` (repo writers by default) and an agent that holds a role on the repo. So a reader can't make an agent write for them.

**Agents don't start tasks.** An agent can't assign, mention or label its way into another agent's task, nor its own: an agent's comment that mentions an agent starts nothing. This stops loops, and keeps a person at the start of every task.

## Running a task

### On Actions

- A repo's workflow opts in with `on: agent_task`, optionally narrowed by `agents: [login, ...]`. It's read from the default branch, as every agent run's workflow is. GitHub's equivalent is `copilot-setup-steps.yml`.
- When a task can start, Hagane enqueues a run of that workflow:
  - trust `agent`, on `agent`-class runners;
  - the task in `github.event.agent_task`: number, prompt, issue, base, branch;
  - the agent's per-run token for the task in `HAGANE_AGENT_TOKEN`, run `task:<id>`, narrowed to the repo. It expires with the job's `timeout-minutes`.
- The job's own token stays the ordinary Actions token, with the agent run's limits. The agent pushes and opens its pull request with the agent token, so the push is its own and the branch rule applies.
- When the run ends, the task ends: `succeeded` if the run did and the agent didn't say otherwise, `failed` if not.
- **Several matching workflows:** the first by path runs; the rest are skipped and noted on the task.
- **None:** the task waits for an external claim (below). A repo where no outside agent is expected can say `agent_tasks.require_actions`, and then the task fails at once instead.

### Outside Hagane

`POST /repos/{owner}/{repo}/agent-tasks/{number}/claim`, with the task's agent's own token:
- moves a `queued` task to `running`;
- mints the task's token (run `task:<id>`, narrowed to the repo, at most 8 hours) and returns it.

A second claim is a 409. A task nobody claims within a day fails with `timeout`.

### Reporting

Both kinds of run report with the task's token:
- `POST .../agent-tasks/{number}/usage` adds model tokens and cost, per model. Each report is audited. One that takes the task over a budget ends it (see [Budgets](#budgets)).
- `POST .../agent-tasks/{number}/complete` ends the task with `succeeded` or `failed` and a summary (at most 4,000 characters), and revokes its token.
- A pull request the agent opens from its task's branch is linked to the task, and closes the task's issue when merged if the agent wrote `Fixes #n`.

## Branches

`refs/heads/agent/<login>/<n>` is written only by agent `<login>`, with the token of task `n`. This is a built-in rule, enforced:
- over git, through the AuthzProvider;
- over the API, in branch writes;
- by gitdb's policy hook.

Other people and agents can't push there. Repo admins can delete such a branch, and it's deleted when its pull request merges, as other branches can be.

Agents still push only where they could before. Confining an agent to its prefix is the existing `agents` rule on the repo's other branches.

## Triggers

Triggers are read from the event outbox by a task worker, as Actions' trigger worker does. So an assignment made through the API, the SPA or an import is all one path. Events from imports start no tasks.

- **Assignment.** Adding an agent as an issue's assignee makes a task with the issue. Removing it cancels the task if it hasn't ended. The assigner needs `repo.agenttasks.write` as well as the right to assign.
- **Mention.** `@login` of an agent with a role on the repo, in an issue comment or a pull request comment, makes a task with the comment as its prompt.
  - Only the first agent mentioned in a comment is started, and only by someone with `repo.agenttasks.write`.
  - A mention in a quote or a code block isn't one, as with notifications.
- **Label.** A repo can set `agent_tasks.label` and `agent_tasks.default_agent`. Adding that label to an issue makes a task for that agent, and removing it cancels the task as unassigning does.
- **API and MCP.** `POST /repos/{owner}/{repo}/agent-tasks` with `agent`, plus `issue` or `prompt` (or both), and optionally `base` and `max_cost`. MCP gets it as a tool, as it gets every operation.

Each start is idempotent per source: a second assignment of the same agent to the same issue, while a task for it is open, starts nothing.

### Follow-ups

A mention of the agent on its own task's pull request makes a follow-up task:
- `parent` is the first task;
- it works on the same branch and pull request;
- the comment, or the review it's in, is its prompt.

That's how a reviewer asks for changes: comment `@agent fix the null check`, and the agent pushes again.

### On the issue

The task shows on its issue's timeline:
- `agent_task_started`, `agent_task_held` and `agent_task_finished`, each naming the task;
- the pull request, when it's linked.

So whoever takes part in the issue hears of it through the inbox and email they already have. A task without an issue shows only in the repo's task list and to its requester.

## Budgets

Set by an org's owners (`PUT /orgs/{org}/agent-budgets`). Agents' own budgets are set on the agent (`PATCH /orgs/{org}/agents/{login}`) by whoever manages it.

| Budget | Where | Default |
|---|---|---|
| Monthly cost, per org | Org | None (unlimited) |
| Monthly cost, per agent | Agent | None |
| Cost per task (`max_cost`) | Agent default, lowered per task | $20 |
| Tasks running at once, per org | Org | 20 |
| Tasks running at once, per agent | Agent | 3 |

Months are calendar months in UTC, as GitHub's billing has them.

**Enforcement:**
- A task over a concurrency limit is `held` until a running task ends.
- A task that would start over a monthly budget is `held` with reason `budget` until the month turns or the budget is raised.
- A usage report that takes a task over its cap, or its agent or org over a monthly budget, ends that task:
  - its token is revoked at once;
  - its Actions run is cancelled;
  - it becomes `failed` with reason `budget`.
  Other running tasks run on: each ends on its own next report, so one agent's overspend doesn't end another's.
- Every refusal and ending for budget is audited (`agent_task.budget`), and counted in a metric with an alert.

**Who sees what:**
- Cost per task: the requester, the agent itself (so it can stop short of its cap), the agent's human, and the org's owners.
- Totals per org and per agent: the org's owners, and an agent's human for that agent.
- Readers of the repo see a task's state and links, not its cost.

## API

| Operation | Permission | Who |
|---|---|---|
| `GET /repos/{o}/{r}/agent-tasks` (state, agent, issue filters) | `repo.agenttasks.read` | Repo readers |
| `POST /repos/{o}/{r}/agent-tasks` | `repo.agenttasks.write` | Repo writers; not agents |
| `GET /repos/{o}/{r}/agent-tasks/{n}` | `repo.agenttasks.read` | Repo readers |
| `POST .../{n}/cancel` | `repo.agenttasks.write` | The requester, the agent's human, repo admins |
| `POST .../{n}/claim` | the task's agent | Its own token |
| `POST .../{n}/usage` | the task's agent | The task's token |
| `POST .../{n}/complete` | the task's agent | The task's token |
| `GET /orgs/{org}/agent-tasks` | `org.agenttasks.read` | Org owners: every repo's tasks, with cost |
| `GET`/`PUT /orgs/{org}/agent-budgets` | `org.agentbudgets.read`/`.write` | Org owners |
| `GET /orgs/{org}/agent-usage` (month, by agent) | `org.agentbudgets.read` | Org owners |

Eleven operations. The agent's own calls (`claim`, `usage`, `complete`) are `x-agent: allow`. Every other write is `x-agent: deny`. Every write is audited, and the task's own records carry run `task:<id>`, so the audit log answers "what did this task do".

## T1 as built (00152)

- Seven operations: list, create, get, cancel, claim, usage and complete. The org-wide list and the budget endpoints come with T4.
- **Who may ask:** a person with `repo.agenttasks.write` (repo writers; scope `tasks:write`), for an agent that is a member of the repo's org and may push to the repo (`repo.branches.write`, its own role capped by its human's). Bots and agents can't.
- **Branches:** `rules.AgentBranch`, for the branches of the repo's tasks only: a branch named `agent/…` that no task has is anyone's, as before (repos already use such names). Over the API, only agent `<login>` creates or moves its task's `agent/<login>/<n>`. Over git nobody does: agents have no git tokens and write through the API, so a git push there is never theirs. Deleting one is left to the usual permissions and rulesets. Not "with the token of task n": over git there is no credential to check, and over the API the agent's own name is enough for now.
- **The task's token:** minted at claim with the claiming token's permissions, narrowed to the repo, run `task:<id>`, and never outliving the claiming token (at most 8 hours). It's revoked when the task ends, however it ends.
- **Usage and cost:** summed per model. The task's own cap is enforced (past it: `failed`, `budget`, token revoked). The agent sees its own cost and cap, so it can stop short of it.
- **Confidential issues** (00104): only someone who sees an issue asks about it, and a task about a confidential issue is shown only to those who see the issue.
- **Timeouts:** Actions housekeeping fails tasks nobody claimed in a day, and running ones whose token expired or was revoked (`timeout`).
- **Audit:** `agenttask.created`, `.claimed`, `.usage`, `.completed` and `.cancelled`. Reports and the end carry run `task:<id>`.

## T2 as built (00155)

- Making a task emits `agent_task.queued`. The trigger worker runs the default branch's first workflow, by path, with `on: agent_task` whose `agents:` (if any) names the task's agent. The run is the agent's, with trust `agent`, on agent runners, under the repo's `workflow_policy` for agent runs. The task becomes `running`, runner `actions`.
- `github.event.agent_task` carries its number, agent, requester, prompt, issue, base and branch. For a confidential issue it carries `confidential: true` and no issue number, since the run's payload and logs are for the repo's readers; the agent reads the task and the issue through the API with its token.
- The first of the run's jobs that a runner takes gets `HAGANE_AGENT_TOKEN`: the task's token (run `task:<id>`, narrowed to the repo, the agent's own permissions as capped by its human, for 6 hours, the longest a job runs). Only one job gets it, so a workflow for agent tasks should run the agent in one job.
- The run's end ends the task, if the agent hasn't: `succeeded` when the run did, otherwise `failed` with `run <status>`. The token is revoked either way.
- A task no workflow takes stays `queued`, for its agent to claim, and times out in a day if it isn't. `require_actions` came later (00170, below).
- **Git push** (decided 2026-12-24): a running task's token works as git's password at Hagane's URL, as people's API tokens do. It's exchanged for a five-minute git token of the agent, for the task's repo alone; the agent's gitdb account is made and linked on first use, as the Actions bot's is. Over git an agent writes only under its own `agent/<login>/`, deletes included, and nobody else writes a task's branch there. Any of its tasks' branches, not only this task's: over git, gitdb's check doesn't know which token asked. An agent's own token, without a task, still gets no git.

## T3 as built (00161)

- **A worker follows the outbox**, as the inbox's does, from where each enterprise's outbox was when it first ran: nothing that happened before starts a task. Each event starts its tasks once, in the statement that moves the cursor. It reads `issue.opened` (its assignees and labels), `issue.assigned`, `issue.unassigned`, `issue.labeled`, `issue.unlabeled`, `issue_comment.created` (on issues and pull requests) and `pull_review.submitted` (the review's text and its line comments').
- **Who starts one:** the event's actor must be a person (not an agent or a bot) with `repo.agenttasks.write` who can see the issue, confidential ones included. The agent must be one of the repo's org that may push to it; one that can't is passed over. Each task is made, audited (`agenttask.created`, operation `AgentTaskTrigger`) and queued for Actions (`agent_task.queued`) as the API's are.
- **Assignment** makes a task per agent assigned to an issue, its prompt the issue's title and body then. Unassigning cancels the agent's open assignment task (reason `unassigned`). A second assignment while one is open starts nothing.
- **Label:** `PUT /repos/{owner}/{repo}/agent-task-settings` (`label`, `agent`), for the repo's maintainers (`repo.settings.write`; agents may not), sets the label, matched without case, and the agent it starts. Taking the label off cancels the issue's open label tasks (`unlabeled`). An empty label turns it off. `GET` is for the repo's readers.
- **Mention:** the first agent of the org that a comment or review names, outside quotes and code (as the inbox reads mentions), gets a task with the comment as its prompt and as its `source_id`. On a pull request the task is about the pull request.
- **Follow-ups:** a mention of an agent on the pull request one of its tasks opened makes a task with that one as `parent`, on its branch and pull request, so the agent pushes there again.
- **Linking:** a pull request opened in the repo (not from a fork) from a task's branch is that task's.
- **The timeline:** the task's issue (or pull request, for a mention on one) shows `agent_task_started` (by whoever asked), `agent_task_finished` (its state, and the start of its reason) and `agent_task_pull_opened` (the pull request). Written by a trigger on the task, so the API's tasks show too. `agent_task_held` is T4's.
- **Not built:** events from imports carry no outbox events, so they start nothing, as decided. An edited comment that adds a mention starts nothing.

## T4 as built (00162)

- **Setting them:** an org's owners `GET`/`PUT /orgs/{org}/agent-budgets` (`monthly_cost`, 0 for none; `max_running`, 20 by default; and this month's `spent`), with the new `org.agentbudgets.read`/`.write`. Whoever manages an agent sets its `task_budget` on `updateAgent`: `monthly_cost` (none), `max_running` (3) and `max_cost` (a task's cap, $20). What isn't given stays. `getAgent` shows it.
- **Active** is queued or running: a queued task holds its place until it's claimed, dispatched, or times out.
- **Held:** a new task, from the API or a trigger, is held when its org or agent has spent its month (reason `budget`), or has as many active as it may (`concurrency`). It's checked under a lock per org, so two at once can't both slip in. A held task can't be claimed or dispatched.
- **Let through:** when an active task ends, when either budget is set, and at each Actions housekeeping (for the month turning), the org's held tasks that may go now are queued, oldest first, and `agent_task.queued` is emitted for them as for a new one. A task's day to be claimed counts from when it was queued.
- **Ended:** a usage report that takes the task over its `max_cost`, or its org or agent over its month, fails it with reason `budget`, revokes its token and cancels its Actions run, as `cancelWorkflowRun` does. Other tasks run on.
- **The month's spend** is kept per org, agent and UTC month as reports come in. `GET /orgs/{org}/agent-usage?month=YYYY-MM` gives each agent's spend and tasks made, for the org's owners.
- **Agent's cap:** a task's `max_cost` defaults to its agent's, and a task asking for less gets less. The API still refuses a cap over $20, so an agent's cap above that is reached only by default.
- **Audit:** each hold and ending is `agenttask.budget` (operation `AgentTaskHold`, or the usage report), with the outcome and which budget.
- **Metrics:** `hagane_agent_task_budget_ended_total` and `hagane_agent_tasks_held{reason}` (set at housekeeping), with the alerts `HaganeAgentTasksOverBudget` and `HaganeAgentTasksHeldForBudget`.
- **The timeline:** a task made held shows `agent_task_held` (with its reason), then `agent_task_started` when it goes.
- **Not built:** `GET /orgs/{org}/agent-tasks` (every repo's tasks, for owners), and an agent's human seeing its agent's totals. Usage is for the org's owners only.

## require_actions as built (00170)

- A repo's maintainers turn it on with `require_actions` in `PUT .../agent-task-settings`, beside the label or without one; a PUT that leaves it out keeps it, and the settings always say it. The SPA has it under Settings › Agent tasks.
- Where it's on, a task that no workflow takes when it's queued fails at once with reason `no_workflow`: there's no `on: agent_task` workflow on the default branch for its agent, or no default branch yet. The failure is audited (`agenttask.failed`) and shows on the task's issue. A held task is checked when it's released, as any queued one is.
- Its agent can't claim a task there (409), so every task runs on Actions, under the trusted-workflow policy.
- If Actions' trigger worker isn't running, nothing checks: a task waits, and times out in a day as before.

## T5 as built (the SPA)

- **The repo's tasks** (`/:owner/:repo/tasks`, a Tasks tab for those with `repo.agenttasks.read`): newest first, filtered by state, each with its agent, requester, how it started, its issue and, for those who may see it, its cost. A repo writer asks an agent there: agent, prompt, issue and base.
- **A task's page** (`.../tasks/:number`): what it was asked, by whom and how, the task it follows up, why it's held or how it ended, its issue, branch and pull request, what ran it, and its cost per model against its cap, for those who may see cost. Whoever may cancel it (the server decides) cancels it there.
- **On the issue:** the timeline says who asked which agent, links the task (and the one it follows up), says why it's held, links the pull request it opened, and says how it ended.
- **Settings › Agent tasks** (repo maintainers): the label that starts a task, and its agent, or turning it off.
- **Org settings › Agent budgets** (owners, `org.agentbudgets.read`): the monthly budget and tasks at once, this month's spend, and usage by agent for this month and the eleven before it.
- **Org settings › Agents › an agent:** its task budget (monthly cost, tasks at once, a task's cap), for whoever manages it, and read-only for others.
- Costs are shown and typed as dollars; the API's are millionths of a dollar (`web/src/lib/agenttasks.ts`, with tests).

## Slices

Each slice is one migration (numbers claimed with the other sessions when building starts):

| Slice | What |
|---|---|
| **T1** | The resource and API: create, list, get, cancel, claim, usage, complete. The branch rule. The task's token. External agents can use it end to end. |
| **T2** | Actions: `on: agent_task`, the token in the job, the run's end ending the task, and `require_actions`. |
| **T3** | Triggers: assignment, mention, label, follow-ups; timeline events; linking the pull request. |
| **T4** | Budgets and concurrency: held tasks, ending on overspend, the org's usage, the metric and alert. |
| **T5** | The SPA: the repo's tasks, a task's page, the task on its issue, the org's usage. |

T1 and T2 are the core. T3 makes it daily use, and T4 is what makes it safe to turn on for an org. T5 can follow any of them.

## Limits

- **Usage is self-reported.** A run that lies about its tokens spends past its budget. What bounds it:
  - the job's timeout;
  - concurrency limits;
  - the token's lifetime;
  - the audit of every report.
  Exact metering needs a model gateway in Hagane, which was decided against for now. It stays possible later, with the same `usage` records.
- **One agent per task.** Several agents on one issue are several tasks.
- **Not here:** content exclusion for agents, which is its own roadmap row. Model and provider allowlists are built ([agent models](agent-models.md), 00450), and so is the reviewer ([its own design](reviewer-agent.md), 00470), with a pull request trigger.
