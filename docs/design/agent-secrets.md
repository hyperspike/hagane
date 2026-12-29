# Secrets and variables for agent runs

An agent run is an Actions run with agent trust: a bot's or an agent's push or pull request, an agent task's run (`on: agent_task`), and the rest of [§4](s4-actions.md#4-trust-which-workflows-which-secrets-which-runners)'s bot row. Until now such a run got no Actions secrets and no variables (00058, 00066, 00125). Now the org's Actions policy file can grant chosen ones by name. Built in migration 00600.

## Decided

Dan, 2026-12-28: "Agents should be allowed secrets, but it should be configurable, probably by CI rules."

- **None by default.** An agent run gets no secret and no variable unless a grant names it.
- **A grant names one secret or variable.** It can be narrowed to some agents, some workflows and some environments.

## Where the grant lives

In the org's Actions policy file, `.hagane/actions-policy.yml` on the policy repo's default branch (S4 A8, 00069). Each entry of the file can now have `agent_secrets` and `agent_variables`:

```yaml
policies:
  - repositories: [widgets]
    refs: [~DEFAULT_BRANCH]
    agent_secrets:
      - name: ANTHROPIC_API_KEY
        agents: [reviewer]                              # logins; default any agent
        workflows: [.github/workflows/hagane-reviewer.yml]  # path patterns; default any
        environments: [review]                          # default every job
    agent_variables:
      - name: REVIEWER_MODEL
```

Why there, and not in a new rule or a ruleset field:

- **It is the CI rule system that already loosens agent runs.** `agent_oidc` and `agent_token_permissions` live there. A secret for an agent is the same kind of loosening.
- **Loosening must not be one person's choice.** 00069 moved every loosening knob out of rulesets for this reason: whoever can write a ruleset could loosen alone. The policy file counts only while an enterprise ruleset with no bypass actors requires an approval and a code owner's review on the policy repo, and CODEOWNERS owns the file. So no org owner, repo admin or agent can grant a secret alone.
- **Rulesets still only tighten.** A `workflow_policy` ruleset can't grant a secret. `Tightening()` drops the field, as it drops OIDC and write permissions.
- **Every change is reviewed and recorded.** A grant changes only by a reviewed pull request merged into the guarded branch. Git keeps the history of who changed it, and the merge is audited as every merge is.

Rulesets are enterprise-, org- or repo-level, but the policy file is per org. So org owners name the policy repo, and the file's code owners approve its changes. Repo admins have no lever of their own. That is on purpose.

## What a grant means

- **The name, not a scope.** The value is whichever one the job would get as a trusted run: its environment's, else the repo's, else the org's. Naming `ANTHROPIC_API_KEY` grants the repo's key where the repo has one, and the org's otherwise.
- **`agents`**: agents' logins, matched without regard to case against the run's actor. An agent task's run is its agent's. A bot's push is the bot's.
- **`workflows`**: path patterns, as rules match paths (`*`, `**`, `?`), against the run's workflow (`.github/workflows/x.yml`). A required workflow's run matches its key, `OWNER/REPO/PATH@REF`.
- **`environments`**: names, without regard to case. Only a job deploying to one of them gets the secret, and only once its deployment is approved. Environment protection still holds: required reviewers, refs, and no agent approving.
- **Overlapping entries combine most restrictively**, as the rest of the file does. Where two entries apply to a run, a secret is granted only if both grant it. Its agents and environments are those both allow, and its workflow must match both entries' patterns. When they share nothing, there is no grant.
- **A reusable workflow's job** gets what its caller passes (`secrets:` or `inherit`), out of what the run was granted.
- **Variables likewise.** A job gets only granted variables. Expressions (`vars.X` in `if:` and the like) see only granted variables that aren't narrowed to environments, because an expression is the run's, not a deployment's.

A mistake anywhere in the file still voids all of it. Then agent runs get nothing.

## As built

- **Parsing** (`internal/rules/agentinputs.go`). Names are upper-cased and must be Actions names (`^[A-Z_][A-Z0-9_]*$`, not `GITHUB_`, `GITEA_` or `FORGEJO_`). Each entry takes at most 50 grants, and each grant at most 50 agents, workflows and environments. Naming a secret twice in one entry is a mistake.
- **The run's grants.** The trigger worker works out the policy for the run's ref, as it does for `agent_grants`. It keeps the grants whose workflow patterns match, and sets them on the run before its jobs (`hagane_actions_run_agent_inputs`, into `workflow_runs.agent_inputs`). A check keeps non-agent runs' list empty. A rerun keeps the run's grants. A later change to the file applies to new runs.
- **Enforced in the database.** `hagane_task_inputs` (CREATE OR REPLACE of 00125's) gives an agent run's job only the (kind, name) pairs `hagane_actions_agent_granted` allows. That function checks the run's actor against `agents` and the job's approved deployment against `environments`. `hagane_actions_run_vars` does the same for expressions. Trusted and default runs are unchanged.
- **Masking.** Every secret a job is given is masked in its log and outputs, as before. Granted secrets go through the same path.
- **Recorded.** Each delivery is audited by name (`actions.secrets.delivered`, which now carries the run's `trust`). The names are also kept on the task (`job_tasks.secrets`), and shown on the run page and in `listRunJobs` as each job's `secrets`. Values are never stored outside the sealed secret.
- **API.** No new operations. `getOrgActionsPolicy` lists the file's grants (`agent_inputs`), entry by entry, while the file counts. `WorkflowJob` has `secrets`.
- **SPA.** Org settings › Actions policy shows the grants in force and the new keys in the file's example. A run's job shows the names of the secrets it was given.

## Not checked

- Only tested with the Actions rig and a fake runner (`TestAgentSecrets`, `TestAgentTaskSecrets`). No real forgejo-runner run was tried.
- The reviewer reading `ANTHROPIC_API_KEY` from a granted secret wasn't run end to end. The shipped workflow passes it through `env:`, and the SDK reads it from there.
- A grant for a bot's run (not an agent's) by the bot's login was not tested.
- Nothing tells the file's reviewers which of its grants changed. They read the diff.
