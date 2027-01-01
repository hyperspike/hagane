# Tools made for Gitea

*Agreed 2026-12-23: T0 to T2 now, T3 (Woodpecker) when someone asks. It answers the architecture's open question 3: build a Gitea-compatible API, or only the native one.*

**Hagane serves the part of Gitea's API these tools call, at `/compat/gitea/api/v1`, by translating each call into one of Hagane's own.** First, make API tokens work as git passwords, which every tool needs and people want too.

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

**A sub-path works for all but Flux.** Gitea's Go SDK appends `/api/v1` to whatever address it's given, and Renovate joins the two as well. forgejo-release takes an address as its `url`. Flux takes only a host name, from the repo's address, so it needs one whose root is this API: `HAGANE_GITEA_HOST` (§3). This matters because Hagane's own API is at `/api/v1`, with some of the same paths and different answers.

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
- A comment or release is found by an indexed SQL function that computes the same number (`hagane_num_id`, 00123). It runs under the caller's row policies, so a guessed number finds nothing they can't see.

**Differences to bridge:**

| Gitea | Hagane | Bridge |
|---|---|---|
| `Authorization: token …`, also as `?token=` | `Bearer` | The header is accepted. The query form isn't, as addresses get logged |
| Pages by number, with `X-Total-Count` and `Link` | Cursors, no totals | Issues, pull requests and repo search are read at the page's offset, with a `count` in the native API. Shorter lists are read whole, up to 10,000 |
| Pull requests by latest update | Newest first | A `sort` on `listPulls` |
| Merge styles as repo settings | Set by rulesets | Say what the default branch's rules allow |
| `merge_when_checks_succeed` | Auto-merge, or the queue | `enableAutoMerge` |
| Status `warning`, `skipped` | Not there | `success`, with the original in the description |
| Errors as `{message}` | Problem documents | The problem's detail. An action needing approval is a 403 that says so |

**Version.** `/version` has to say something, because tools turn features on by it. It answers `1.25.0`: enough for Renovate's automerge (1.24) and Woodpecker's skipped status (1.25), and below 28, from which Woodpecker asks for Gitea's deploy tokens.

**Signing keys, for Argo CD.** Argo CD's source integrity checks a source's commits with the GPG keys it is given. `/signing-key.gpg` answers, as Gitea's does, with the armored OpenPGP keys that sign the commits Hagane makes (gitdb's instance key, every version), as `text/plain`, and empty when there are none; `/signing-key.ssh`, as Forgejo's, with the SSH keys, a 404 when there are none. Both are Hagane's own `/signing-key.gpg` and `/signing-key.pub`, for anyone. A repo's `/repos/{owner}/{repo}/signing-key.gpg` isn't served.

**A host of its own, for Flux.** `HAGANE_GITEA_HOST` names a second host that reaches the same server, such as `gitea.forge.example`. Its root is the compatible API, and git works there too; pages redirect to Hagane's own address. Without the setting there is only `/compat/gitea`.

**What isn't served is a 404**, with a message naming the operation. A log line counts them, so we learn what tools want.

**The spec.** These operations stay out of `spec/`, which describes Hagane's own API, and they're no MCP tools. There is no spec of their own: `TestGiteaCompat` checks the answers' values, and the tools' own clients check their shapes (§6). On 2026-12-23 the answers it dumps (`HAGANE_TEST_DUMP_GITEA`) were also compared with Gitea 1.27.3's spec, and no field had the wrong type.

**What's different for a tool's user:**

- A body longer than 65,536 characters is cut short, with a note saying so. Renovate allows itself a million.
- A draft pull request has `WIP: ` before its title, as in Gitea.
- `issues` without a `type` lists issues alone, and pull requests can't be filtered by label.
- There's no making or deleting a tag by itself. Publishing a release makes its tag, but forgejo-release makes the tag first, so its tag has to exist, as it does in a workflow that a tag starts.
- An agent's action that needs approval is refused, as these tools can't wait for one.
- Renovate doesn't find release notes of repos on Hagane: it expects an owner and a name right after the host.

## 4. API tokens as git passwords

Hagane's git proxy exchanges an API token for a five-minute git token, as it does for a job's. The git token keeps the API token's repositories, and is read-only unless the API token may push. The token is accepted as the password, or as the username, which is where Renovate puts it.

- **Agents** still can't use git this way.
- **SSO:** an org that requires a provider still does; the exchange must pass on what `createGitToken` passes on.
- **A clone or push already running** outlives a revoked token by up to five minutes at most, and gitdb asks Hagane again before a push lands.

## 5. OAuth apps, for Woodpecker

Woodpecker signs people in through the forge and then acts as them; Argo CD only signs them in. Hagane is an OAuth 2.0 authorization server and OpenID Connect provider for both (built 2027-01, migration 00002; set-up in [the guide](../guides/oauth-apps.md)):

- **Apps** are the enterprise's or an org's, managed by their owners (`enterprise.oauthapps.*`, `org.oauthapps.*`) or their bots (`enterprise:oauth-apps`, `org:oauth-apps`). A name is its owner's only one, since forge-operator adopts an app by name. Redirect addresses are exact: `https`, or `http` on loopback. A confidential app's secret is shown once and kept hashed. Only the enterprise's apps may be `trusted`, which skips the consent page.
- **Authorize** (`/login/oauth/authorize`) takes a person's browser session only: no bots, agents or impersonation. An org's app meets the org's single sign-on and IP allowlist. Consent is remembered per person, app and scopes. An unknown client or address is a page, never a redirect.
- **Codes** are used once, last 60 seconds, and are bound to the app, the address, the PKCE challenge and the nonce. PKCE (S256) is required of public apps and checked whenever it's sent; Woodpecker sends none, so its secret is required. A code presented again revokes what it issued.
- **Tokens** (`/login/oauth/token`, `/oauth/token`, and Gitea's `/login/oauth/access_token`): an access token of an hour, a credential of the person narrowed to the granted API scopes (OpenID Connect's alone grant nothing but userinfo); a refresh token replaced at each use, where reuse revokes the chain; and, with `openid`, an ID token. They're listed and revocable as the person's apps (Settings › Sessions), not among their API tokens, and turning an app away revokes them.
- **OpenID Connect:** Hagane's issuer signs the ID tokens, with `aud` the client id and `typ` `id_token+jwt`, which `issuer.Verify` refuses, so no ID token passes as a gitdb or other Hagane token. Client ids are UUIDs, never one of Hagane's audiences. `groups` is the person's orgs and `<org>:<team>` per team. Discovery lists the endpoints beside the `issuer` and `jwks_uri` gitdb reads.

Left: Woodpecker itself (untried), Gitea's app-management endpoints, and `hgoauth_` secrets in secret scanning.

## 6. Slices

| | What | Done when | Size |
|---|---|---|---|
| **T0** (built) | API tokens as git passwords | `git clone` and `git push` work with a personal or a bot's token, within its repos, and stop when it's revoked | S |
| **T1** (built) | The compatible API, for Renovate | Stock Renovate opens, updates and automerges a pull request, and keeps its dashboard issue | M |
| **T2** (built) | Argo CD, Flux, forgejo-release | Each project's own client passes against it; a job publishes a release | S |
| **T3** (OAuth apps built; Woodpecker untried) | OAuth apps, then Woodpecker | Stock Woodpecker signs someone in, runs a pipeline on a push and reports its status. Argo CD's sign-in is tested with go-oidc and x/oauth2 | M |
| **T4** | tea: repos, issues, pull requests, releases | The everyday commands work. Administration isn't served | S |

T1 and T2 are tested with the real tools, when asked for:

- `HAGANE_TEST_RENOVATE=renovate/renovate:latest` runs `TestRenovate`. On 2026-12-23, Renovate 45.49.10 opened a pull request, updated it, kept its dashboard, merged it, and had Hagane merge the next one.
- `HAGANE_TEST_GITEA_TOOLS` is a command that `TestGiteaTools` runs with a repo, an API token and a job's token. It has run Argo CD's own provider code, Flux's notifier and forgejo-release's script, which published, replaced and downloaded a release as a job.

## 7. Decided

1. The compatible API, not drivers (§2).
2. Woodpecker waits: Hagane has its own Actions, and T3 is most of the risk here.
