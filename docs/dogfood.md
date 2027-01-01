# Dogfooding: Hagane builds Hagane

Status: plan, 2027-01-01. Tracking issue:
[#32](https://github.com/hyperspike/hagane/issues/32).

Hagane's source, pull requests and CI move from GitHub onto a Hagane instance. GitHub stays
as a push mirror and, for now, the release channel. This page is the audit that plan rests
on: what Hagane can already do for its own repository, what has to change first, and what
stays on GitHub.

## The short answer

Moving the source and CI is realistic once four code changes, some workflow edits and a runner
setup are done. Releases can't move yet: they rely on keyless Sigstore signing, GitHub
attestations, ghcr.io, `gh release` and GitHub Pages.

| Area | State |
|---|---|
| Rulesets, required workflows, reviews, CODEOWNERS, merge queue, emergency override, signed commits | Ready |
| Fork and agent trust (no secrets, approval, agent-class runners), secrets, variables, environments | Ready |
| Push mirror to GitHub | Built, tried only against fakes |
| `ci.yaml`, `policy.yaml`, `scan.yaml` as written | Don't run: see below |
| `release.yaml`, `pages.yaml` | GitHub-only: they stay there |
| Sessions working without `gh` | Partial: `hags` lacks checks, reviews, labels, comments |

## What has to change in Hagane

1. **Label-triggered pull request runs**
   ([#23](https://github.com/hyperspike/hagane/issues/23)).
   - Only opened, synchronize and reopened start `pull_request` runs
     (`internal/server/actions.go`).
   - The event payload has no `labels` and no `head.repo`.
   - `github.base_ref` and `github.head_ref` are sent empty (`internal/actions/service.go`).
   - The result: `policy.yaml` can never see the `security-review` label, so a pull request
     that loosens policy can't be accepted, and `make breaking` and `make policy` compare
     against `origin/`.
2. **A job token that reads other repositories**
   ([#24](https://github.com/hyperspike/hagane/issues/24)).
   - The `setup` action checks out `hyperspike/gitdb` with the job token.
   - Hagane refuses a job token for any repository but its own
     (`internal/server/gitproxy.go`), so every Go job fails.
3. **Current action versions on a real runner**
   ([#25](https://github.com/hyperspike/hagane/issues/25)).
   - Only `checkout@v4` and `cache@v4` have run against Hagane. CI uses `checkout@v7`,
     `cache@v6`, `setup-go@v7`, `setup-node@v7` and BuildKit's cache.
   - Hagane serves only the v1 cache API.
   - `strategy.fail-fast` is parsed but never enforced.
4. **Commit statuses can't pass for an Actions job**
   ([#28](https://github.com/hyperspike/hagane/issues/28)).
   - Any token with `repo.statuses.write` can post `ci / test (pull_request)` = success.
   - Until this lands, require workflows (`required_workflows`, which checks runs) rather than
     status contexts.

## What changes in the workflows

Hagane reads `.forgejo/workflows` before `.github/workflows` (`internal/actions/detect.go`), so
Hagane's copies live there and GitHub keeps running its own unchanged
([#26](https://github.com/hyperspike/hagane/issues/26)).

- **gitdb:** checked out from github.com until gitdb moves too.
- **graph-db's image cache:** BuildKit's `type=registry` on Hagane's registry, not `type=gha`.
- **gosec:** its SARIF goes to `uploadGraphFindings`, not `codeql-action/upload-sarif`, which
  has no endpoint on Hagane.
- **Artifacts:** a workflow that passes artifacts between jobs uses Forgejo's
  `upload-artifact`/`download-artifact` v4 forks. GitHub's v7 and v8 refuse any other host. CI
  passes none today.

## Who pushes and who merges

Today many Claude Code sessions push branches and open pull requests with `gh`, and only Dan
merges. On Hagane:

- **The sessions sign in as their own user account: not as Dan, not as a bot, not as agents.**
  - As Dan, a session could merge and bypass rules.
  - As an agent acting for Dan, Dan counts as the pull request's author
    (`internal/server/required.go`), so an approval from Dan never counts.
  - As a bot or a service account, the pull request's runs get agent trust
    (`internal/actions/trust.go`). They would run main's workflows with no secrets, on agent
    runners only, and agent runners must not have Docker.
  - So the sessions use a separate user-kind account, for example a local account. It gets one
    token per session, expiring within 7 days. The tokens are made by hand in the web UI, since
    `createUserToken` is web-only and `hags auth login` would keep one device signed in for a
    year.
  - Its permissions: contents read, branches write, pulls create. Nothing to merge, no commit
    statuses, and no label permissions: with `repo.labels.write` a session could rename a label
    on its own pull request to `security-review`, and `repo.pulls.triage` would let it apply that
    label outright.
  - The alternative is a Hagane change that lets a repository's `workflow_policy` run named bots
    at trusted level on standard runners. It isn't built.
- **A ruleset on `main`** with no bypass actors:
  - changes by pull request only;
  - no force push, no deletion;
  - linear history;
  - required workflows `ci` and `policy`;
  - stale reviews dismissed;
  - review threads resolved;
  - required approvals 0, because Dan's merge is the review.
  - Required workflows must be pinned to a commit or a tag, so every CI change means updating
    the rule. They also run alongside the repository's own copy, so CI runs twice unless that
    copy is turned off (untested).
- **A second ruleset on `main`** with only the `update` rule, and Dan as its only bypass actor.
  That makes merging Dan's alone.
- **A ruleset on `v*` tags** refusing creation, update, deletion and force pushes, with Dan as
  the only bypass. `repo.branches.write` also lets the sessions push tags, the mirror carries
  every tag to GitHub, and GitHub's `release.yaml` publishes any `v*`.
- **Forks and agents:** untrusted forks always wait for approval; that isn't a setting. A
  ruleset's `workflow_policy` holds only agent approval and its paths, for agent-trust runs.
- **Secrets:** a session's pull request runs its own `.forgejo/workflows` at trusted level, with
  the repository's secrets and no approval. Keep CI on Hagane free of secrets: the release
  secrets stay on GitHub.
- **The CLI:** sessions use `hags` in place of `gh`
  ([#27](https://github.com/hyperspike/hagane/issues/27)). CLAUDE.md's Landing section changes
  at cutover.

## Runners

A runner for Hagane's CI is not an agent runner
([#29](https://github.com/hyperspike/hagane/issues/29)).

- **What runs the jobs:** forgejo-runner or gitea-runner, with `ubuntu-latest` mapped to a full
  image.
- **Tools on the runner:** make, Go, Node on the PATH, gcc (`go test -race`), `free`, helm, the
  Docker CLI and buildx. jq and gpg are only needed by the release.
- **A Docker daemon on the host:** the tests start PostgreSQL and the graph's database as
  containers, publish them on 127.0.0.1 and bind-mount the checkout. So Docker-in-Docker as a
  job service doesn't work. What works is the runner's host backend on a dedicated machine,
  preferably ephemeral, taking one job at a time, as Hagane's own runner tests do.
- **Runner settings:** `ACTIONS_CACHE_URL` and `HAGANE_BLOB_URL`.
- **Keep Docker off agent runners.** Docker access undoes the isolation agent runs rely on, so
  these runners never take agent-class jobs.

## Cutting over

[#30](https://github.com/hyperspike/hagane/issues/30) needs a running instance and Dan's
decisions, so it isn't handed to an agent.

1. Bring up the instance, with passkeys required.
2. Set up the runners.
3. Import hyperspike/hagane and gitdb from GitHub.
4. Create the sessions' account and the rulesets.
5. Set up the push mirror to GitHub. Try it on a scratch repository first.
   - Its token needs the `workflow` scope.
   - Set `prune: false`, or it deletes Dependabot's branches and any tag made on GitHub during
     an outage.
   - GitHub's ruleset on main requires pull requests and signatures with no bypass, so it would
     refuse the mirror's push: split it first.
   - Every session branch reaches GitHub, where `on: push` workflows get secrets. Move the Helm
     signing secrets into an environment only `v*` tags can use.
6. Dry-run `.forgejo/workflows` on a scratch copy, and match the check names to the ruleset.
7. Take a base backup and run a restore drill.
8. Change CLAUDE.md, then move.

Tags are pushed on Hagane, the mirror carries them to GitHub, and GitHub's `release.yaml` keeps
publishing.

**If the instance breaks:** it hosts its own source, so a bad release could leave it unable to
build its own fix. The GitHub mirror and GitHub's CI are the way back. Build the fix there and
roll the instance forward. Going back to the previous binary works only if no migration raised
`min_binary`; otherwise restore from backup or roll forward. Several recovery steps need a
passkey in the browser. The runbook is part of
[#29](https://github.com/hyperspike/hagane/issues/29).

## Staying on GitHub for now

[#31](https://github.com/hyperspike/hagane/issues/31) covers these:

- **Keyless image signing:** public Fulcio doesn't trust Hagane's OIDC issuer. Hagane's own
  attestations use its own key, and keyless signing (A5 in
  [attestations](design/attestations.md)) isn't built.
- **Other release steps:** `actions/attest-build-provenance`, ghcr.io as the public pull
  location, `gh release create`, and the Helm index on GitHub Pages.
- **Dependency updates:** Dependabot. Renovate works against Hagane, but only in an opt-in test.
- **The Go module path:** it stays `github.com/hyperspike/hagane`, because Hagane serves no
  `go-import` tags.
