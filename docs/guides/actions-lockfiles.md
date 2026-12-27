# Actions: workflow lockfiles

A workflow lockfile pins every action a workflow uses to a commit, so the code you reviewed is the code that runs, wherever a tag moves later. Hagane reads GitHub's format, `.github/workflows/actions.lock`, so a repo that has one on GitHub keeps it here. [The design](../design/workflow-lockfiles.md) has the details.

## Making one

Use GitHub's CLI extension in a checkout of the repo. It resolves actions against github.com, where Hagane's runners fetch them:

```shell
gh extension install github/gh-actions-lock
gh actions-lock --hostname github.com                            # every workflow
gh actions-lock --hostname github.com .github/workflows/ci.yml   # or one
```

Review the whole diff. The extension also makes `uses:` lines more specific (`@v3` becomes `@v3.1.0`, at the same commit). Then commit the lockfile with the workflows.

Run it again whenever you add a workflow or change a `uses:` line. Don't edit the lockfile by hand: restore it from the default branch and rerun the extension. [GitHub's troubleshooting guide](https://github.com/github/gh-actions-lock/blob/main/docs/troubleshooting.md) covers its errors.

A workflow the lockfile has is **onboarded**. Each of its steps' actions runs at the commit the lockfile records. A workflow it doesn't have runs as written.

## When a run fails

A run of an onboarded workflow fails before any job starts if the lockfile doesn't match the workflow. The run page lists each problem:

| The error says | Do this |
|---|---|
| `lockfile missing pin for OWNER/REPO@REF` | Run `gh actions-lock`, and commit the lockfile with the workflow. |
| `… can't be read` | Restore the lockfile from the default branch, then run `gh actions-lock`. |
| `… has no entry for …` | Restore the lockfile, then run `gh actions-lock --relock`. |
| `uses: is an expression`, `isn't an OWNER/REPO@REF action` | Name the action as `OWNER/REPO@REF` (not a URL, not `${{ }}`), or take the workflow out of the lockfile. |
| `ruleset NAME requires … to be in the workflow lockfile` | Onboard the workflow: `gh actions-lock PATH`. |

A called reusable workflow is checked against its own repo's lockfile. Its problems fail the job that calls it.

## Requiring lockfiles

GitHub's Require lockfile policy is a ruleset rule here, `workflow_lockfile`. Add it to a repo's, org's or enterprise's ruleset, on the branches whose runs it should cover:

```json
{"name": "Locked workflows", "target": "branch", "enforcement": "evaluate",
 "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"]}, "repository_name": {"include": ["~ALL"]}},
 "rules": [{"type": "workflow_lockfile", "parameters": {"lockfile_workflows": [".github/workflows/release.yml"]}}]}
```

- `lockfile_workflows` are globs of workflow paths. Leave it out to cover every workflow.
- In **evaluate** mode, runs go ahead, and the audit log gets a `ruleset.evaluated` record (`rule: workflow_lockfile`) for each that would have been stopped. Start there.
- In **active** mode, a targeted workflow that isn't onboarded fails with no jobs. That includes one with no actions, and a call of a workflow that isn't onboarded in its own repo.

In the SPA, the rule is "Require workflow lockfile" in the ruleset editor.

## Keeping it reviewed

- Put the lockfile in CODEOWNERS (`.github/workflows/actions.lock @org/build-security`), and have the branch's ruleset require a code owner's review.
- A changed `commit` is different code. A changed `owner_id` or `repo_id` means the repo behind the name isn't the one you locked.
- `gh actions-lock --verify` in a pull-request check catches a stale lockfile before merge. It also checks what Hagane doesn't at run time: that each commit is still reachable from its tag, and the ids.

## Limits

- A composite action's own actions are fetched by the runner, as the composite names them, not at their locked commits.
- `$/` actions (GitHub's same-repo form) aren't supported by the runners.
- Hagane reads `actions.lock` beside the workflows it reads. For `.forgejo/workflows` or `.gitea/workflows`, the extension won't write it there.
