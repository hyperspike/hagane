# Tools made for Gitea

*Proposed, 2026-12-23. Nothing is built. It answers the architecture's open question 3: build a Gitea-compatible API, or only the native one.*

**Proposal: serve the part of Gitea's API these tools call, at `/compat/gitea/api/v1`, by translating each call into one of Hagane's own.** First, make API tokens work as git passwords, which every tool needs and people want too.

## 1. What the tools call

Read from each project's source on 2026-12-23, not observed on the wire.

| Tool | Calls | What it needs beyond them |
|---|---|---|
| **Renovate** (712275c) | About 30: user, version, orgs, repo and repo search, contents, branches, pull requests (list, make, edit, merge, reviewers), issues, labels, comments, commit statuses | One token for the API and git |
| **Woodpecker** (56117ef) | 24: user, orgs and membership, my repos, repo by name and by number, branches, tags, contents, a pull request's files, webhooks, deploy keys, statuses | **Sign-in with OAuth2**, with refresh tokens |
| **Argo CD** ApplicationSets (2d664c8) | 6: an org's repos, branches, labels, contents, pull requests | – |
| **Flux** notifications (b89a310) | User, and commit statuses | – |
| **forgejo-release** (6ccf25a) | Tags; releases by tag and latest; make, edit and delete; assets | Runs in a job, with the job's token |
| **tea** (397e630) | Over 100, administration and time tracking included | – |

The first five overlap heavily: about 50 operations cover them all.

**A sub-path works.** Gitea's Go SDK appends `/api/v1` to whatever address it's given, and Renovate joins the two as well. forgejo-release takes an address as its `url`. This matters because Hagane's own API is at `/api/v1`, with some of the same paths and different answers.

## 2. Why not drivers

| | One compatible API | A driver for each tool |
|---|---|---|
| Where the code lives | Here | In Renovate (TypeScript), Argo CD and Flux; Woodpecker takes plugins |
| Who decides if it ships | Us | Each project's maintainers |
| Works with versions people run today | Yes | No |
| Tools we haven't looked at | Often work | Don't |
| The cost | Following Gitea's changes to these operations | Following each tool's |

GitHub's API is the other candidate. It's larger, and tools often assume github.com's behaviour. Gitea's tools expect small self-hosted servers. `gh` and actions that call GitHub's REST API stay unsupported; what those need hasn't been studied.

## 3. How it works

**It is a client of Hagane's own API, in the same process.** Each call becomes one or more native requests, made with the caller's own token through the native handler. Permissions, rulesets, IP allowlists, agents' limits, audit and events therefore apply with nothing repeated. The compatible API holds no permission logic and reads no tables of its own, with one exception: numbers.

**Numbers.** Gitea's ids are integers and Hagane's are UUIDs. The `gitea` webhook format already derives a number from each UUID (`numID`), and the API must give the same ones, as Woodpecker matches them.
- A label or hook is found by listing the repo's.
- A comment, release, asset or repo is found by an indexed SQL function that computes the same number. It runs under the caller's row policies, so a guessed number finds nothing they can't see.

**Differences to bridge:**

| Gitea | Hagane | Bridge |
|---|---|---|
| `Authorization: token …`, also as `?token=` | `Bearer` | The header is accepted. The query form isn't, as addresses get logged |
| Pages by number, with `X-Total-Count` and `Link` | Cursors, no totals | Walk the cursors, up to a limit. Totals come from a count in the native API where a tool stops without one |
| Pull requests by latest update | Newest first | A `sort` on `listPulls` |
| Merge styles as repo settings | Set by rulesets | Say what the default branch's rules allow |
| `merge_when_checks_succeed` | Auto-merge, or the queue | `enableAutoMerge` |
| Status `warning`, `skipped` | Not there | `success`, with the original in the description |
| Errors as `{message}` | Problem documents | The problem's detail. An action needing approval is a 403 that says so |

**Version.** `/version` has to say something, because tools turn features on by it. It answers `1.25.0`: enough for Renovate's automerge (1.24) and Woodpecker's skipped status (1.25), and below 28, from which Woodpecker asks for Gitea's deploy tokens.

**What isn't served is a 404**, with a message naming the operation. A log line counts them, so we learn what tools want.

**The spec.** These operations stay out of `spec/`, which describes Hagane's own API. They get a small spec of their own, cut from Gitea's, and responses are checked against it in tests. They're no MCP tools.

## 4. API tokens as git passwords

Today git over HTTPS takes a git token from `POST /user/git-tokens`, or a job's token. A personal or bot API token is refused.

Hagane's git proxy would exchange an API token for a five-minute git token, as it does for a job's. The git token keeps the API token's repositories, and is read-only unless the API token may push. The token is accepted as the password, or as the username, which is where Renovate puts it.

- **Agents** still can't use git this way.
- **SSO:** an org that requires a provider still does; the exchange must pass on what `createGitToken` passes on.
- **A clone or push already running** outlives a revoked token by up to five minutes at most, and gitdb asks Hagane again before a push lands.

## 5. OAuth apps, for Woodpecker

Woodpecker signs people in through the forge and then acts as them. Hagane has no OAuth server; the spec only names its addresses. It needs:

- apps registered by an org's owners, with exact redirect addresses and a hashed secret;
- a consent page;
- codes used once, with PKCE where the client offers it. Woodpecker doesn't, so its secret is required;
- access tokens of an hour, and refresh tokens replaced at each use, where reuse revokes them all;
- both listed and revocable with a person's other tokens.

This is security-sensitive and useful beyond Woodpecker, so it's a slice of its own.

## 6. Slices

| | What | Done when | Size |
|---|---|---|---|
| **T0** | API tokens as git passwords | `git clone` and `git push` work with a personal or a bot's token, within its repos, and stop when it's revoked | S |
| **T1** | The compatible API, for Renovate | Stock Renovate opens, updates and automerges a pull request, and keeps its dashboard issue | M |
| **T2** | Argo CD, Flux, forgejo-release | Each project's own client passes against it; a job publishes a release | S |
| **T3** | OAuth apps, then Woodpecker | Stock Woodpecker signs someone in, runs a pipeline on a push and reports its status | M |
| **T4** | tea: repos, issues, pull requests, releases | The everyday commands work. Administration isn't served | S |

T1 is tested with the real Renovate in a container. The same goes for Woodpecker in T3.

## 7. To decide

1. **The compatible API, or drivers?** Proposed: the API (§2).
2. **Is Woodpecker wanted?** Hagane has its own Actions, and T3 is most of the risk here. Proposed: T0 to T2 now, and T3 when someone asks.
