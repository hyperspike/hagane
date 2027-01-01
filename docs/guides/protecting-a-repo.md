# Protecting a repository: hyperspike/hagane's settings

These are the settings for Hagane's own repository once it moves onto a Hagane instance
([dogfooding](../dogfood.md)). They assume many automated sessions push branches and open pull
requests, and one maintainer merges. [`docs/scripts/dogfood-settings.sh`](../scripts/dogfood-settings.sh)
applies them with `hags api`. It can be run more than once, and `DRY_RUN=1` prints the calls
instead of making them. Nobody has run it against an instance yet.

## Who is who

| Who | Kind | Can |
|---|---|---|
| The maintainer (Dan) | user | everything; the only one who merges into `main` or makes release tags |
| The sessions (Claude Code) | see below | push branches, open and comment on pull requests |
| Actions jobs | the enterprise's Actions bot | what each workflow's `permissions:` asks for, within the rulesets |

### The sessions' identity: an open decision

There are three possible identities for the sessions, and none does everything:

- **Not the maintainer.** A session signed in as the maintainer could merge, and would bypass
  the `main-merge` ruleset.
- **Not an agent acting for the maintainer.** `countApprovals` (`internal/server/required.go`)
  treats the pull request's `on_behalf_of` as its author. The maintainer would then be the
  author of every session's pull request, and no approval of his would count. Ruleset bypass
  never applies to agents either (`internal/rules`: `rs.Bypassed && !agent`).
- **A bot isn't workable yet.** The trust table (`internal/actions/trust.go`) gives every run
  caused by a principal of kind `bot` or `agent` the `agent` trust. Such a run reads the
  default branch's workflows, gets no secrets, holds a read-only token, and runs only on
  agent-class runners. A Docker-capable runner must never be agent-class
  ([CI runners](ci-runners.md)), so a bot's pull requests would get no CI. They would also
  never run their own workflow changes. Service accounts are bots too
  ([local accounts](../design/local-accounts.md), Service accounts).

That leaves two options, for Dan to choose between:

**(A) A user account used only by the sessions. This is the script's default.** Use a local
account such as `hagane-sessions`: a principal of kind `user`, which belongs to nobody else.

- Its pull requests from branches of the repository are `trusted` runs. They read the pull
  request's own workflows, get the repository's secrets, and run on standard runners.
- Its approvals never count, because it is the author of its own pull requests. The
  maintainer's approvals do count.
- It can't merge: its role doesn't hold `repo.pulls.merge`, and `main-merge` refuses every merge
  but the maintainer's.
- What it costs:
  - A session's pull request that edits `.forgejo/workflows/` runs that edit before anyone
    reviews it. It runs with the repository's secrets, and with write permissions if the
    workflow asks for them. Keep no Actions secrets on the repository (CI needs none), and rely
    on the rulesets, which hold for job tokens too: nothing but the maintainer's merge moves
    `main`, and nothing but the maintainer makes a `v*` tag.
  - `workflow_policy`'s agent approval doesn't apply to it, because it isn't an agent.
  - Its tokens are personal access tokens, which only a signed-in browser session can make
    (`createUserToken` is `x-surface: ui`). So each session's token is made by hand, in the
    browser, as that account.

**(B) A bot, once Hagane can run a named bot's runs at trusted level.** This would be a repo's
`workflow_policy` listing bots whose runs get `trusted` trust on standard runners. It isn't
built. With it, bot tokens would also be scriptable, with a `run` per session
(`createBotToken`). `SESSIONS_IDENTITY=bot` in the script makes the bot today, and warns that
its pull requests won't get CI.

## The sessions' role

`session`, a custom repo role (`createRole`, at `POST /enterprises/{enterprise}/roles`). Its
permissions:

| Holds | For |
|---|---|
| `repo.metadata.read`, `repo.contents.read` | reading the repository, cloning |
| `repo.branches.write` | pushing branches, over git or the API |
| `repo.pulls.read`, `repo.pulls.create` | opening pull requests, reviewing and commenting on them |
| `repo.issues.read`, `repo.issues.create` | reading and commenting on issues (`Fixes #29`) |
| `repo.actions.read`, `repo.packages.read` | reading runs and logs, pulling images |

What it leaves out, and why:

- **`repo.pulls.merge`.** Only the maintainer merges.
- **`repo.statuses.write`.** Any token that holds it can post a passing status for CI's context
  ([#28](https://github.com/hyperspike/hagane/issues/28)).
- **`repo.labels.write` and `repo.pulls.triage`.** The `security-review` label is what accepts a
  policy loosening in `policy.yaml`. `repo.pulls.triage` puts labels on pull requests.
  `repo.labels.write` creates and renames labels, so it could rename a label that is already on
  the pull request to `security-review`. [The plan](../dogfood.md) gave the sessions "labels
  write". They shouldn't have it: the maintainer labels.
- **`repo.releases.write`, `repo.branches.delete`.** The maintainer releases, and deletes merged
  branches.

`repo.branches.write` also makes tags. The `tags-release` ruleset below is what stops a session
making a release tag.

createRole is `x-passkey: required`, and so is updateRole. While the enterprise requires
passkeys, a token is refused them (`passkey_required`), and you make the role in the browser.
The script says so, and prints the permissions to give it.

## The account, and its tokens

For option A:

1. Invite the account as a local account that isn't an owner (`inviteLocalAccount`,
   `POST /enterprises/{enterprise}/local-accounts`). That operation is two-person and needs a
   passkey, so it is done in the browser. Enrol it.
2. The script makes it a member of the org (`setOrgMember`, role `member`) and gives it the
   `session` role on the repository (`setCollaborator`). The org has no base repository role,
   so this is all it can reach, besides what public and internal visibility give everyone.
3. Tokens, one per session: signed in as the account, on the **API tokens** page
   (`createUserToken`), with:
   - an expiry of at most 7 days (`expires_in` 604800);
   - the repository `hyperspike/hagane` only;
   - scopes `repo:write`, `pulls:write`, `issues:write`, `actions:read`. The scopes only narrow
     a token: the role still caps it, so `pulls:write` doesn't give it merge.

   Name each token after its session, so that revoking one ends one session.
4. To hold every token to 7 days, set the org's token policy to `max_lifetime_days: 7`
   (`setOrgTokenPolicy`). That holds every person's tokens in the org, the maintainer's
   included. It is `x-passkey: required`, so it too is done in the browser.

`hags auth login`'s browser sign-in isn't suitable for the sessions. Its device stays signed in
for up to a year, and `hagsd` keeps one token per user on a machine, shared by all its sessions.

## The rulesets

Three rulesets on the repository (`createRepoRuleset`, at `POST /repos/{owner}/{repo}/rulesets`).

### main-protect

On `~DEFAULT_BRANCH`, with no bypass actors, so it holds for the maintainer too:

| Rule | Parameters | Effect |
|---|---|---|
| `pull_request` | `required_approving_review_count: 0`, `dismiss_stale_reviews_on_push: true`, `required_review_thread_resolution: true` | `main` moves only by merging a pull request. Zero approvals, because the maintainer's merge is the review. Every line-comment thread must be resolved first. |
| `deletion`, `non_fast_forward` | | No deleting or force-pushing `main`. |
| `required_linear_history` | | No merge commits. Pull requests merge by squash or rebase. |
| `required_workflows` | `workflows`: `.forgejo/workflows/ci.yaml` and `policy.yaml` of `hyperspike/hagane`, at `REQUIRED_REF` | They run on every push to `main` and every pull request into it. A pull request merges only once each has succeeded on its head. |
| `workflow_policy` | `agent_approval: paths`, `agent_approval_paths`: `.github/**`, `.forgejo/**`, `spec/permissions.yaml` | An agent's run whose change touches those paths waits for someone with `repo.actions.approve`. It applies only to agent-trust runs. |

Use required workflows, not required status checks, until
[#28](https://github.com/hyperspike/hagane/issues/28) lands: they check the workflow's runs,
which a status posted by a token can't fake.

What required workflows do (`internal/server/actions.go`, `requiredWorkflows`):

- **The ref is pinned:** a commit's full sha or `refs/tags/NAME`, never a branch. The pinned
  copy runs, not the pull request's. When CI changes, move the pin by running the script again
  with a new `REQUIRED_REF`. With a tag, moving the tag moves the pin, and `tags-release`
  covers only `v*`. A tag such as `ci-v1` can be moved by anyone who can push tags, so pin a
  sha unless you protect the tag too.
- **They run as well as the repository's own workflows.** They don't replace them. Without
  another change, each pull request runs `ci.yaml` twice, once as the file in the pull request
  and once as the pinned copy. Disabling the repository's own copy (`disableWorkflow`, at
  `PUT /repos/{owner}/{repo}/actions/workflows/ci.yaml/disable`) leaves only the pinned one.
  Nobody has tried that.
- **The pinned copy checks out the pull request's head.** Its local actions
  (`./hagane/.forgejo/actions/...`) therefore come from the pull request.

Forks' approval isn't a ruleset setting. An untrusted fork's run always waits for approval:
`fork_approval` defaults to `all_untrusted`. `first_time`, agents' extra token permissions and
their OIDC loosen that default. They count only from the org's policy file (`setOrgActionsPolicy`,
`.hagane/actions-policy.yml`), and only while an enterprise ruleset guards it
([s4-actions](../design/s4-actions.md) §4, as changed in 00069). Leave them unset.

### main-merge

On `~DEFAULT_BRANCH`: the one rule `update`, and the maintainer (`{kind: user, name: dan}`) as
its only bypass actor.

- In `internal/rules`, `refuses` makes `update` refuse `Update`, `Write` and `Merge`, and
  `mergePull` checks `rules.Merge` (`internal/server/pulls.go`). So nobody else can merge, not
  even an admin or an Actions job with `pull-requests: write`.
- `Check` exempts a ruleset's bypass actors unless they are agents, so the maintainer's merge
  passes `main-merge`. It still meets every rule of `main-protect`, which has no bypass actors.
- `pull_request` refuses a plain push (`Update`) but lets a merge through. So the maintainer
  can merge into `main` but not push to it.

Auto-merge and the merge queue haven't been tried with this rule.

### tags-release

On tags matching `v*`: `creation`, `update`, `deletion` and `non_fast_forward`, with the
maintainer as the only bypass actor. This one isn't in [the plan](../dogfood.md), and it is
needed:

- `repo.branches.write` makes tags, so the sessions can push them.
- The push mirror carries every tag to GitHub.
- GitHub's `release.yaml` publishes any `v*` tag pushed there.

## If the maintainer is unavailable

An emergency override (`startEmergencyOverride`) makes a person with
`enterprise.overrides.write` a bypass actor of every ruleset on the repository for up to 240
minutes. It is audited, and the org's owners are told. Use it to merge a fix when the
maintainer can't. [The recovery runbook](self-hosting-recovery.md) uses it to bring `main` back
in line with GitHub.
