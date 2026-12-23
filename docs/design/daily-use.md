# Reusable workflows, web editing and releases

*Design, 2026-12-23. The three gaps left in [daily use](../research/gitea-forgejo-gaps.md) once collaboration was built, each with its pages. They land in this order: D1 reusable workflows and step summaries, D2 web editing, D3 releases.*

## 1. Reusable workflows (D1)

A job with `uses:` calls another workflow, whose jobs run in its place.

### 1.1 A call is a job, expanded when its needs have finished

What a call passes (`with:`) can come from earlier jobs' outputs, and its `if:` can depend on their results, so it can't be expanded when the run is planned.

- The calling job is a `workflow_jobs` row like any other, with `uses` set and no `runs_on`, so no runner takes it. It waits on its `needs` as other jobs do.
- Once it's ready, the trigger worker (every 2 s) evaluates its `if:` and `with:`, reads the called workflow, and adds its jobs with `parent_id` set to the call. `needs` only names jobs of the same parent.
- When all of them have finished, the worker evaluates the workflow's `outputs` and finishes the call: failed if one failed, else cancelled if one was, skipped if all were, else successful. A called job named `build` in the job `deploy` is `deploy / build`, and its status is `CI / deploy / build (push)`, as on GitHub.
- The call posts a status of its own too (`CI / deploy (push)`). GitHub doesn't. It gives a ruleset one check to require, whatever the called workflow's jobs are named.
- Calls nest up to 10 deep, and a run has at most 1000 jobs.

### 1.2 `inputs` are written into the called workflow

Forgejo's and Gitea's runners each learn a called job's `inputs` their own way. Hagane replaces `inputs.name` in the called workflow's expressions with the value before it splits the workflow into jobs, so any runner works. A value goes in as an expression literal, never as text, so it can't add an expression of its own.

### 1.3 What a called workflow may be

| `uses:` | Read from |
|---|---|
| `./.github/workflows/x.yml` | The repo and commit the calling workflow was read from. A fork's or an agent's run therefore never picks up files it changed where the trust table says it may not |
| `owner/repo/.github/workflows/x.yml@ref` | A repo of the same enterprise, at a branch, a tag or a full commit id |

Another repo's workflow must be **no less visible than the run's repo**: its job names and logs show in the run. So a private repo's workflows can only be called within that repo; put shared ones in an internal repo. The file must be in a workflow directory.

### 1.4 What it runs with

- **Trust** is the run's, always: runner class, approval and secrets follow the calling run.
- **Token:** at most the calling job's permissions. A called job that names none gets the caller's; one that asks for more fails the call, and the error says which permission.
- **Secrets:** none, unless passed by `secrets:` or `secrets: inherit`. Everything is still masked in the log.
- **Variables:** the calling repo's.
- **OIDC:** `job_workflow_ref` and `job_workflow_sha` name the called workflow, so a cloud's trust policy can require it. `sub` is unchanged.
- **Concurrency:** a call's own group holds for the whole call. A called workflow's group is used when the call has none.

### 1.5 Running again

"Re-run all" expands every call again, from the same commit for `./` and from `ref` as it is now for another repo. "Re-run failed" only runs a failed call's failed jobs, and what needs them, unless a job the call needs is run again too; then the call is expanded again. Jobs keep their ids, attempts and logs.

### 1.6 Step summaries

What steps write to `$GITHUB_STEP_SUMMARY` has been stored since A1. `listRunSummaries` serves each job's latest, rendered by the same sanitizing Markdown as comments, and the run page shows them under the jobs. Secrets are masked before they're stored. Whether a runner sends summaries is up to it.

## 2. Web editing (D2)

`commitFiles` (`POST /repos/{owner}/{repo}/commits`) makes one commit of up
to 100 changes, as the caller, through gitdb's `CommitFiles`: `create`,
`update`, `delete`, and `move` with new content if it has some. Content is
text or base64, at most 25 MiB a file and 64 MiB a request.

- **Which branch.** `branch` as it is, or a new one started `from` a branch
  or commit. An empty repo's first commit needs neither.
- **What it was made against.** `expected_head` is the commit the person was
  looking at. When the branch has moved since, the changes go on top unless
  a file they touch changed too: then 409 `file_changed`. gitdb's own
  compare-and-set catches a push in between.
- **Rules.** The permission is `repo.branches.write` and the ref's rulesets
  apply as to any push; gitdb's policy hook sees the write too. A path can't
  have a part named `.`, `..` or `.git`. An updated file keeps its mode,
  and a symbolic link can be moved or deleted but not written.
- It's audited as `commit.created`, with the branch, commit and paths.

The SPA has New file, Upload files, Edit and Delete, on branches only. Each
ends in the same form: a message, and the branch itself or a new branch,
which leads to the pull request form. Where a ruleset wants a pull request,
only the new branch is offered. A textarea turns CRLF into LF, so the
file's own line endings are put back. There's no preview and no
highlighting while editing.

Someone without write access isn't offered a fork to edit in; they fork
first.
