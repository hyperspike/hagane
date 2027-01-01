# Pushing a mirror to GitHub

A push mirror sends a repository's branches and tags to another remote after every push to it,
and every hour otherwise. Hagane's own repository uses one to keep
`github.com/hyperspike/hagane` current. GitHub then keeps running releases
([dogfooding](../dogfood.md)), and it is the way back if the instance breaks
([recovery](self-hosting-recovery.md)).

**Status.** Mirrors are built ([everyday](../design/everyday.md), D9, 00271). They have been
tried only against the fake git and a real gitdb's refusal, never against a real remote, GitHub
included. Try one on a scratch repository before you point it at `hyperspike/hagane`.

## What it pushes

gitdb's `PushMirror` is called without refspecs (`internal/gitdb/imports.go`), so it uses its
defaults: `+refs/heads/*:refs/heads/*` and `+refs/tags/*:refs/tags/*`. That means:

- **Every branch and every tag,** the sessions' branches included.
- **Forced** (the `+`). If GitHub's `main` has moved past Hagane's, the mirror overwrites it,
  unless a rule on GitHub refuses the force push.
- **`prune`** deletes GitHub's branches and tags that Hagane doesn't have. It is on by default.
  Turn it off (`prune: false`), or it deletes Dependabot's branches (Dependabot stays on
  GitHub), and any fix made on GitHub during an outage.

## The GitHub token

The mirror pushes with HTTPS Basic, as `x-access-token` and a token:

- **A classic personal access token with `repo` and `workflow` scopes,** or a fine-grained one
  with Contents and Workflows write on the repository. GitHub refuses a push that changes
  `.github/workflows/` from a token without the workflow scope, and some of Hagane's merges do
  change those files.
- **A GitHub account that the repository's rulesets let push to `main`.** GitHub's `basic`
  ruleset on `main` has `pull_request` and `required_signatures` and no bypass actors. It would
  refuse the mirror's push twice over: the push isn't a pull request, and GitHub can't verify
  commits that Hagane signs. Split it:
  - one ruleset with `deletion` and `non_fast_forward` and no bypass actors, so the mirror can
    never force-push over a `main` that moved on GitHub. It then reports `partial`, which is
    what you want to see;
  - one with `pull_request` and `required_signatures`, with the mirror's account able to bypass
    it, for example through the Repository admin role.

  Untried.
- **GitHub's secrets.** Every session branch reaches GitHub, where a workflow in it that runs
  `on: push` runs with the repository's secrets. Today's sessions push to GitHub directly, so
  this isn't new. Still, move `release.yaml`'s signing secrets (`HELM_SIGNING_KEY`,
  `HELM_SIGNING_PASSPHRASE`) into a GitHub environment that only `v*` tags may deploy to.

## Adding it

The repository's admin does this (`createRepoMirror`, `repo.settings.write`, `x-step-up`):

```sh
jq -n --arg s "$GITHUB_TOKEN" '{direction: "push", url: "https://github.com/hyperspike/hagane.git",
  username: "x-access-token", secret: $s, prune: false}' |
  hags api -X POST --input - /repos/hyperspike/hagane/mirrors
```

`GITHUB_MIRROR_TOKEN=... docs/scripts/dogfood-settings.sh` does the same, and updates the
mirror if it exists already.

- The secret is sealed and never shown again (`has_secret`). To replace it, send a new `secret`
  with `updateRepoMirror` (`PATCH …/mirrors/{id}`).
- `every_seconds` (600 to 604800) sets how often it runs besides after pushes.
- `PATCH …/mirrors/{id}` with `{"enabled": false}` stops it, and `{"enabled": true}` starts it
  again.

## Checking that it ran

```sh
hags api /repos/hyperspike/hagane/mirrors |
  jq '.items[] | select(.direction == "push") | {url, last_at, last_status, last_error, failures, next_at}'
```

- `last_status` is `ok`, `partial` (some refs refused; `last_error` lists them) or `failed`.
- `failures` counts failed runs in a row. Each one waits longer, from 10 minutes up to a day.
- `POST /repos/hyperspike/hagane/mirrors/{id}/sync` makes it due now, and the worker runs it
  within a minute (audited `repo.mirror.synced`).
- Compare the two sides:

  ```sh
  git ls-remote https://hagane.example.com/hyperspike/hagane.git refs/heads/main
  git ls-remote https://github.com/hyperspike/hagane.git refs/heads/main
  ```

There is no metric for mirrors. Watch `last_status` or the comparison above, for example from a
scheduled workflow.
