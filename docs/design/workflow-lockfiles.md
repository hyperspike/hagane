# Workflow lockfiles

GitHub's workflow lockfiles went GA on 2026-10-28. Dan decided on 2026-12-27 that **Hagane supports GitHub's format**, not a pinning scheme of its own, so repos that move from GitHub keep working and the tools that write GitHub's lockfiles (`gh actions-lock`, Dependabot) work for Hagane repos too.

This page covers what GitHub documents, what Hagane does with it, and where Hagane differs.

## 1. What GitHub documents

Sources, read 2026-12-27:

- Changelog, [GA on 2026-10-28](https://github.blog/changelog/2026-10-28-github-actions-workflow-lockfiles-are-generally-available/) and [public preview on 2026-10-14](https://github.blog/changelog/2026-10-14-github-actions-workflow-lockfiles-in-public-preview/).
- Docs: [Workflow dependency lockfiles](https://docs.github.com/en/actions/concepts/security/workflow-dependency-lockfiles) (the concept), [Locking action dependencies](https://docs.github.com/en/actions/how-tos/secure-your-work/lock-workflow-dependencies) (the how-to), [Enforcing lockfiles](https://docs.github.com/en/actions/how-tos/administer/enforce-workflow-lockfiles), and [Governing execution of workflows, Require lockfile](https://docs.github.com/en/actions/how-tos/administer/control-workflow-execution#require-lockfile).
- [github/actions-lockfile](https://github.com/github/actions-lockfile) (MIT), "the authoritative definition of the GitHub Actions dependency lockfile format, plus a Go parser". It holds the JSON Schema `schema/lockfile-v0.0.3.json`. Hagane uses its Go module v0.0.6.
- [github/gh-actions-lock](https://github.com/github/gh-actions-lock) (the CLI extension that writes lockfiles) and its [troubleshooting guide](https://github.com/github/gh-actions-lock/blob/main/docs/troubleshooting.md), which names the error categories.

**The file.** It lives at `.github/workflows/actions.lock`. It's YAML, written by `gh actions-lock`, and never edited by hand. Schema v0.0.3 has three keys:

```yaml
version: 'v0.0.3'
workflows:                       # workflow path -> its pin keys
    '.github/workflows/release.yml':
        - 'actions/checkout@v7.0.1'
        - 'cli/gh-extension-precompile@v2.2.0'
dependencies:                    # pin key -> what it resolved to
    'cli/gh-extension-precompile@v2.2.0':
        ref: 'v2.2.0'            # the tag or branch it was resolved from
        commit: 'sha1-76961aa…'  # algo-prefixed digest: the code that runs
        owner_id: 59704711       # numeric ids, so a re-registered name is caught
        repo_id: 421583656
        uses:                    # a composite action's own direct dependencies
            - 'actions/attest-build-provenance@a2bbfa2…'
```

- The schema calls a workflow's list "the flat, transitive list" of its pins. The lockfiles `gh actions-lock` writes, its own included, list only the direct pins. The transitive ones are reached through `dependencies[].uses`, so Hagane follows them that way (`TestLockfileFromGitHub` reads GitHub's own file).
- A pin key is `OWNER/REPO@REF` as the `uses:` line has it, owner and repo lowercased. A sub-action's path isn't part of the key: `actions/cache/save@v4` is `actions/cache@v4`.
- An optional `hostname` is for data-residency tenants (`*.ghe.com`). Omitted, the pin is for the home host.

**What it pins.** Only step-level actions (`jobs.<id>.steps[*].uses`), including their transitive dependencies. Reusable workflow calls (`jobs.<id>.uses`) aren't pinned by the caller's lockfile. The called workflow's own repo's lockfile covers its jobs. Inputs, secrets and the runner image aren't covered. `./` local actions aren't followed. GitHub's new `$/` form, an action in the same repo at the workflow's commit, is followed.

**Onboarding.** Workflows are onboarded one at a time or all at once. A workflow is onboarded if the lockfile has it under `workflows:`. GitHub then:

- requires every action dependency the workflow uses to be in the lockfile;
- runs the locked commit, wherever the tag or branch points now;
- checks the commit is reachable from the recorded ref in the action's own repo, and checks the owner and repo ids;
- applies allowed-actions policies to the locked SHA. A lockfile also satisfies the "Require actions to be pinned to a full-length commit SHA" policy.

A workflow that isn't onboarded runs as before. The one runtime error the docs quote is `lockfile missing pin for octo-org/setup-tool@v2.0.0`, which fails the job when it reaches the step.

**Require lockfile.** This is a policy at the enterprise, organization and repository levels. It targets repositories and workflows, and has Evaluate and Active modes. In Active mode it blocks runs of targeted workflows that aren't onboarded, including workflows with no `uses:`. If a called reusable workflow isn't onboarded in its own repo, the policy blocks the calling workflow's run.

**Keeping it current.** Run `gh actions-lock` (or `--relock`, or `--accept-moved` after a force-push upstream). `gh actions-lock --verify` makes a pull-request check. Dependabot updates the lockfile entry in the same pull request as a version bump, for onboarded workflows only.

## 2. What Hagane does

**Reading.** The lockfile is read from the workflow directory's `actions.lock`, at the commit the workflows are read from, with GitHub's parser (`github.com/github/actions-lockfile/go`). So the trust table decides whose lockfile a run gets, as it decides whose workflows:

- A fork's untrusted pull request runs the base's workflows and the base's lockfile.
- An agent's or bot's run uses the default branch's.
- `pull_request_target` uses the default branch's.
- A trusted head can change both its workflows and its lockfile, as on GitHub. That's why GitHub recommends a CODEOWNERS entry for `.github/workflows/actions.lock`.

Hagane reads only the first workflow directory there is (`.forgejo/workflows`, `.gitea/workflows`, `.github/workflows`). Its lockfile sits beside those workflows, keyed by their paths. `gh actions-lock` writes only `.github/workflows`, so the other two are Hagane's extension, written by hand or by other tools.

**Planning a run** (`actions.PlanGranted`, `internal/actions/lockfile.go`):

- **No lockfile, or the lockfile doesn't have the workflow:** the workflow runs as written, unless a `workflow_lockfile` rule targets it (below).
- **The workflow is onboarded:** each job's steps are checked, and their `uses:` are rewritten to `OWNER/REPO[/PATH]@<commit>` in the job payload the runner gets. forgejo-runner and gitea-runner fetch actions themselves, from the actions URL, so the payload is where Hagane decides what runs. The run page still names a step by the `uses:` its author wrote. If anything is wrong, the run fails before any job starts, with one line per problem:
  - `not-pinned`: a step uses an action the lockfile has no pin for, for this workflow. The message is GitHub's, `lockfile missing pin for X`. A full-SHA `uses:` needs an entry keyed by that SHA, as on GitHub.
  - `incomplete-lockfile`: a pin the workflow lists, or one an entry's `uses:` reaches, has no entry.
  - `unpinnable`: a `uses:` that is an expression, or a URL-form action (`https://code.forgejo.org/actions/checkout@v4`), which the format can't pin.
  - `host`: a pin for a `*.ghe.com` tenant. Hagane fetches actions from github.com or its mirror.
- **The lockfile doesn't parse:** every workflow in the directory fails with the parser's line and column. Which workflows it has can't be known, and a broken lockfile mustn't turn enforcement off.
- `run:` steps, `docker://` images and `./` actions are left as they are. The lockfile doesn't cover them.

The run fails as a whole, not job by job. A rerun of a job is a rerun of the payload it was planned with, so a refused job kept as a job could run unpinned. A run with an error has no jobs to rerun. Pushing a fixed workflow or lockfile makes a new run.

**Reusable workflows.** A call's workflow is held to its own repo's lockfile, read from its directory at the commit it's called at, as on GitHub. A problem fails the call job with the same lines, which the run page shows under the call. A required workflow (the `required_workflows` rule) is the same: its own repo's lockfile, by its path there.

**Require lockfile is a ruleset rule**, `workflow_lockfile`, because rulesets already have GitHub's three levels, repository targeting, and an evaluate mode:

- It applies to runs on the refs it matches. For a pull request, that's its base, as with `workflow_policy`.
- `lockfile_workflows` takes globs of workflow paths. If it names none, the rule covers every workflow.
- **Active:** a targeted workflow that isn't onboarded fails with no jobs, and the error names the ruleset. That includes a workflow with no `uses:`, a repo with no lockfile, and a called workflow that isn't onboarded in its own repo.
- **Evaluate:** the run runs, and a `ruleset.evaluated` audit record (`rule: workflow_lockfile`, with the workflow and why) says it would have been stopped. That record is Hagane's stand-in for GitHub's Policy insights. It's 00330's `hagane_actions_lockfile_evaluated`. Evaluate-mode rules aren't recorded for calls yet.
- Bypass actors don't exempt runs. A run isn't its actor's write, as with `workflow_policy`.
- An onboarded workflow is enforced whether or not a rule applies, as on GitHub.

**How it sits with the trusted-workflow policy.** `trust.go` decides which commit's files a run reads, and the lockfile is one of those files. `workflow_policy` decides what an agent run may hold. The two are independent. An org that wants agents' runs locked adds a `workflow_lockfile` rule. Hagane has no allowed-actions list or SHA-pinning policy, so GitHub's rule that the lockfile satisfies the SHA-pinning policy doesn't arise.

**For lint.** `actions.CheckLockfile(workflows, rules)` returns the same problems for a commit's workflows without making a run. It also returns `stale-workflow` warnings for lockfile entries whose workflow is gone, as `gh actions-lock --verify` does. The workflow-lint endpoint being built on another branch can call it.

**Generating.** Hagane answers nothing for this. `gh actions-lock` reads the checkout's workflows and resolves actions against github.com, which is where Hagane's runners fetch them by default (`DefaultActionsURL`). A Hagane remote isn't a host `gh` knows, so the tool falls back to github.com, and `gh actions-lock --hostname github.com` says so outright. For a cell whose actions URL is a mirror, the commits are the same (a git mirror keeps them), and the ids are github.com's.

## 3. Differences from GitHub, and gaps

- **Composite actions' own actions.** The runner fetches a composite action's nested actions by the refs in its `action.yml`. Hagane can't rewrite those. It checks that the lockfile has entries for them, but at run time they run as their composite names them. GitHub runs them at their locked commits. Closing this needs the runner's cooperation, or Hagane serving the actions URL.
- **Reachability and ids aren't checked at run time.** GitHub checks that the locked commit is reachable from its ref and that `owner_id` and `repo_id` still match, which takes the action host's API. Hagane runs the locked commit as given. `gh actions-lock --verify` in a pull-request check does these checks before merge.
- **`$/` actions.** The runners Hagane takes don't know the form. Hagane leaves such steps as they are, and the runner fails them.
- **A whole run, not a job.** GitHub's documented runtime failure fails the job at the step. Hagane fails the run before any job runs (above, for reruns).
- **Renovate.** Dependabot keeps lockfiles current on GitHub. Hagane's dependency updates are Renovate's job (decided 2026-12-24), and whether Renovate updates `actions.lock` is unchecked. Until it does, a version bump also needs `gh actions-lock`, or a workflow that runs it.

## 4. As built

- **Code:** `internal/actions/lockfile.go`, the `Workflow`/`Called` lock fields, `rules.WorkflowLockfile`, and in the server `readLockfile`, `lockRules`, and the trigger and call paths.
- **Migration:** 00330, the evaluate-mode audit function. The rule lives in `rulesets.rules` like the others, so the rule itself needed no migration.
- **API:** the rule type `workflow_lockfile` and the parameter `lockfile_workflows`. There are no new operations.
- **SPA:** the ruleset editor's "Require workflow lockfile" rule. On the run page, a lockfile error keeps its lines, with a note on what to run.
- **Tests:**
  - `internal/actions/lockfile_test.go` has the pins, every refusal, the rules, and GitHub's own lockfile from `gh-actions-lock` read as written.
  - `internal/server/actions_lockfile_test.go` covers the whole path: the pinned payload a runner gets, the failed run, evaluate and active rules, and a called workflow.
