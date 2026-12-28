# Reusable workflows, web editing, releases and authoring workflows

*Design, 2026-12-23. The three gaps left in [daily use](../research/forge-gaps.md) once collaboration was built, each with its pages. They land in this order: D1 reusable workflows and step summaries, D2 web editing, D3 releases.*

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

## 3. Releases (D3, 00110)

A release is a tag with a title, Markdown notes and files. `releases` has
one row per tag, drafts included; `release_assets` has the files, whose
bytes are in the blob store.

- **Who.** Whoever reads the code reads releases. A draft, and every write,
  needs `repo.releases.write`: in the `write` role, the `repo:write` scope,
  and a workflow token's `contents: write`. Row security enforces it.
- **Publishing** takes the commit of the tag if there is one. Otherwise it
  makes a lightweight tag at `target`, a branch or full commit id, which
  also needs `repo.branches.write` and passes the tag's rulesets. The tag is
  made last, in git; if someone makes it first, the release isn't
  published (409 `tag_exists`). The API can't make a published release a
  draft again or change its tag. Deleting a release leaves its tag.
- **Latest** is the newest published release that isn't a prerelease or
  marked `can_be_latest: false`.
- **Notes** (`GET .../releases/notes`) list the pull requests merged since
  the newest earlier release the tag contains, and link to the comparison.
  It's a read: nothing is saved. A first release's notes read 1000 commits.
- **Files.** At most 2 GiB each, 200 a release and 20 GiB a repo
  (`HAGANE_RELEASE_QUOTA`). An upload is authorized, spooled to a temporary
  file and put in the blob store before its transaction opens, so a slow
  one holds no database connection; it needs that much space in `TMPDIR`.
  If the server stops between storing the bytes and committing, the blob is
  left with nothing pointing to it.
- **Downloads** are at `/tags/{tag}/release/assets/{name}`, which doesn't
  change. They're always attachments, sandboxed, with their SHA-256 as the
  ETag and in `Repr-Digest`. Access is checked every time.
- **Agents** need approval to create, change or delete a release or delete
  a file. They may upload, but only to a draft. An agent's workflow run can't
  write releases, even where the org's policy grants it `contents: write`.
- **Events.** `release.published`, `release.edited` and `release.deleted`;
  drafts send none. An event has the first 10,000 bytes of the notes and 50
  files. GitHub's and Gitea's webhook formats have them too.
- **Workflows.** `on: release` runs at the tag when a release is published,
  for the types `published`, `created` and `released` or `prereleased`.
  Edits and deletions run nothing.
- A legal hold on the repo keeps its releases and files (409 `held`).

In the SPA, a new release with files is a draft until they've all arrived,
so no workflow or webhook sees it without them.

Not built: notifications for releases, download counts.

## 4. Source archives

`GET /repos/{owner}/{repo}/archive?ref=v1.2&format=zip` (or `tar.gz`, the
default) sends a ref's files in one directory, `site-1.2/`. gitdb makes the
archive as it's sent, so Hagane stores nothing. Whoever reads the code
(`repo.contents.read`) can download it.

- Its length isn't known beforehand. If the stream breaks, Hagane drops the
  connection, so the download fails rather than looking whole.
- Submodules' files aren't in it, and a file kept in Git LFS is its pointer.
- The code page and each published release link to both formats, and release
  webhooks have them as `tarball_url` and `zipball_url`.

## 5. Authoring workflows: the pipeline graph and linting

*2026-12-27. The roadmap's "pipeline graph; linting a workflow before the push".*

### 5.1 The pipeline graph

The run page draws the run's jobs by their `needs` above the job list,
once the run has more than one job key. It's built from `listRunJobs`
alone, so it needs nothing new on the server and moves as the page reads
the run again (every 4 s until it finishes).

- **One node per job key.** A matrix's jobs share their key (what `needs`
  names), so they're one node, listing each job by its matrix values. A
  job that calls a workflow is one node listing the jobs it called, at any
  depth; the called jobs' own `needs` aren't drawn.
- **A node's status** is its jobs': running while any is; else, while any
  hasn't finished, the earliest state one is in (awaiting approval,
  queued, waiting); else failure, cancelled, success, then skipped.
- **Columns** are the longest way back through `needs`, and a node sits
  near the mean of the rows of what it needs. A line is solid once the job
  it leaves has finished, dashed before.
- Every job links to its log, as the list does. A line that skips a column
  passes behind the node in between.

### 5.2 Linting a workflow before the push

`actions.Lint` reads a workflow as the trigger worker does: the same YAML
library, the same tables of events, filters and permissions, the same
`ParseUses`, `checkEnvironment` and `ParseWorkflowCallSpec`, and finally
the planner itself (`jobsOf`, as a trusted push would plan it), whose
error is the one a run would fail with. Its own checks walk the YAML
nodes, so each problem has a line and column; expressions are parsed by
the same actionlint parser the evaluator uses, and positioned within
their scalar (exactly for plain and quoted ones, by the source's
indentation for block scalars). [The guide](../guides/actions-lint.md)
lists the rules.

- **`lintWorkflow`** (`POST /repos/{owner}/{repo}/actions/lint`,
  `repo.contents.read`, audited as `workflow.linted`) runs it for a repo:
  calls are read as a run at `ref` would read them (`readCalled`, shared
  with the trigger worker, so another repo's workflow must be as visible),
  and the workflow directory `ref` has is compared with the file's. With
  `workflows`, a checkout's other files, `./` calls read those instead and
  they decide the directory. A POST because the file can be 256 KiB; it's
  audited because specgen makes every POST so, though nothing changes.
  At most 20 calls are followed per check.
- **The web editor** checks a file in a workflow directory 600 ms after
  each change, against the branch head the edit started from, and lists
  the problems under the text; a click moves the cursor. It never blocks
  the commit.
- **`hags workflow lint`** checks a checkout's workflow files, sending each
  with the others, and exits 1 on an error (a `pre-push` hook can run it).

**Not built:** a warning on `git push` itself. A push goes to gitdb, whose
policy hook can only reject (`Verdict.rejections`); a `remote:` notice
would need a non-blocking message in gitdb's hook protocol. A workflow
that doesn't parse already makes a failed run with the error. Nor are a
job's runner labels checked against the runners there are, nor an
action's inputs.
