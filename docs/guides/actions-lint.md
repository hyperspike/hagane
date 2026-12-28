# Actions: checking a workflow before you push it

Hagane checks a workflow file with the parser it runs workflows with, and
says what a run would refuse or ignore, by line and column. Three places
ask it:

- **The web editor.** Editing or creating a file directly in
  `.forgejo/workflows`, `.gitea/workflows` or `.github/workflows` shows a
  *Workflow check* under the text, a moment after each change. A click on
  a problem's line moves the cursor there. Problems never stop the commit.
- **`hags workflow lint`**, from a checkout. With no files it checks every
  workflow file in the checkout; it exits 1 when one has an error, 0 when
  there are only warnings.

  ```sh
  hags workflow lint                                # every workflow file of the checkout
  hags workflow lint .github/workflows/ci.yml       # path:line:col: severity: message (rule)
  hags workflow lint --json                         # {path: [problems]}
  ```

  Each file is sent with the checkout's other workflow files, so a call
  to `./.github/workflows/build.yml` is checked against the file as you
  will push it. To check before every push, a `pre-push` hook is enough:

  ```sh
  #!/bin/sh
  # .git/hooks/pre-push
  exec hags workflow lint
  ```

- **The API**: `lintWorkflow` (`POST /repos/{owner}/{repo}/actions/lint`)
  with the file's `path` and `content`, and optionally `ref` (where calls
  are read, the default branch by default) and `workflows` (all the other
  workflow files, as `hags` sends them). Agents have it as an MCP tool. It
  needs read access to the code (`repo.contents.read`), and each check is
  audited (`workflow.linted`, with the path). Like every audited call,
  it's refused during maintenance.

## What it checks

An **error** means the run fails, or no run is made, or GitHub would
refuse the file. A **warning** means it runs, but probably not as meant.
Each problem names its rule:

| Rule | Checks |
|---|---|
| `syntax` | The YAML parses, and is a mapping |
| `size` | At most 256 KiB, the most Hagane reads |
| `path` | The file is a `.yml` or `.yaml` in a workflow directory, and the one Hagane reads: only the first of `.forgejo/workflows`, `.gitea/workflows`, `.github/workflows` that a commit has (a warning) |
| `key` | No key a workflow, job or step doesn't have (with the nearest one it might mean), none given twice, and a job that calls a workflow has only a call's keys |
| `type` | Lists, mappings and values where they belong |
| `on` | Each event is one Hagane starts runs for. GitHub events Hagane never fires (`pull_request_review`, `deployment`, `watch`, …) are warnings; anything else is an error. `workflow_dispatch` and `workflow_call` inputs are well formed |
| `filter` | Each event's filters are its own (`types`, `branches`, `paths`, …), not both `branches` and `branches-ignore`, patterns compile, `types` are the event's, and `workflow_run` has `workflows:` |
| `cron` | Each schedule's cron is one Hagane reads |
| `job` | Job ids, `runs-on` and `steps`, `timeout-minutes` (over 360 is capped: a warning), concurrency groups, containers, empty matrices |
| `needs` | Each need is a job, not the job itself, with no cycle; `needs.<job>` in an expression is one the job needs |
| `step` | `uses:` or `run:`, not both; `with:` only on `uses:`; `shell:` only on `run:`; step ids unique |
| `uses` | An action is `OWNER/REPO@REF`, `OWNER/REPO/PATH@REF`, `./PATH` or `docker://IMAGE` |
| `expression` | Every `${{ }}`, and every `if:`, parses, and calls only functions there are |
| `context` | Expressions name only contexts there are (`github`, `needs`, `matrix`, …) |
| `permissions` | Each key is a permission, each value `read`, `write` or `none` |
| `environment` | The name is one an environment can have |
| `call` | `uses:` names a workflow file in a workflow directory, which exists (read at `ref`, or among `workflows`) and declares `on: workflow_call`; `with:` gives only its inputs, all those it requires, booleans and numbers unquoted; `secrets:` names only its secrets and all those it requires |
| `injection` | A warning for an issue's or pull request's title, body, branch name and the like put straight into `run:`, where they can run commands: pass them through `env:` |
| `trust` | Warnings for what a run's trust won't give: writes on an `agent_task` run, unless the branch's workflow policy grants them; `pull_request_target` checking out the pull request's head |
| `plan` | Anything else the planner refuses (two matrix jobs with one name, say), in the words a failed run would use. It's shown only when nothing above found an error |

Not checked: whether a runner has the labels a job's `runs-on` asks for,
what an action's `with:` takes, and anything only a runner knows (step
outputs, `env`, secrets' values).
