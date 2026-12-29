# Everyday gaps: issues, rendering, the wiki, mirrors, planning and reach

*Design, 2026-12-27. The roadmap's "Daily use" gaps that are left, apart from editing together (on hold, Dan 2026-12-25), AGit (it needs gitdb), and snippets, Pages, discussions and the service desk (when a customer asks). Migrations 00265–00276, renumbered above main's 00263 (and the export session's 00264) when the branch was rebased.*

## Decisions

Dan, 2026-12-27:

1. **The wiki is a git repo**, `<repo>.wiki` in gitdb, of Markdown files, as on GitHub, GitLab and Gitea. It can be cloned and pushed; edits in the browser are commits; imports can carry wikis.
2. **Org labels are shared and live**, as GitLab's group labels are. One shows in every repo of the org, and renaming it renames it everywhere. A repo label of the same name hides it in that repo. A repo label can't then be made with an org label's name, since the org's is there already.
3. **Slack and Jira, both ways.** First, autolinks and Slack incoming webhooks. Autolinks are a prefix and a URL, so `PROJ-123` links to Jira; any tracker works. They need no app and work air-gapped. Then a Slack app (unfurls, `/hagane` commands) and Jira's development panel.
4. **The CLI for users is Hagane's own, built from the Codeboard client.**
   - The daemon (today `codeboard client run`) becomes **`hagsd`**. It holds the session and the local graph, once per user.
   - The shim (today `codeboard-shim`) becomes **`hags`**. It is the small binary people and agent hosts run: `hags mcp` relays MCP as the shim does now, and `hags issue|pr|run|release|api …` are the commands, answered by the daemon.
   - The Codeboard client's work (the local index, local answering, findings, hooks) is kept.

Chosen here, open to change:

5. **Pinned issues**: up to 3 per repo, as on GitHub. Issues only, not pull requests, and not confidential ones, since everyone who reads the repo's issues sees the pins. An issue made confidential or deleted is unpinned.
6. **Edit history** covers an issue's or pull request's body and every comment. A version is kept on each edit. Writers see every version; others see a body's versions only if the issue is visible to them, and a deleted comment's versions are hidden but kept. Deleting a version's text (to remove a leaked secret) needs repo.issues.delete and is audited.
7. **Saved replies** are yours, at most 100, used in any composer. Org-wide saved replies come later.
8. **Bulk edit** is one request over up to 100 issues of one repo: state, labels, assignees, milestone and issue type. Each issue gets its own timeline events and webhook, as if edited by hand, and one audit entry covers the batch. All change or none do.
9. **Issue transfer** moves an issue to another repo in the same enterprise, if you can write to both. GitHub's rules apply:
   - not from a private repo to a public one;
   - not a pull request;
   - labels and the milestone carry over by name, where they exist;
   - assignees who can't see the new repo are dropped.

   The issue takes a new number, and the old URL redirects. References to it keep working through a forwarding row.
10. **Follows** are people following people. A followed person's public activity shows in your feed, and nobody is notified by email. No follower counts are shown on profiles, for privacy; you see whom you follow, and someone sees who follows them.
11. **Release notifications** are a third watch level, `releases`: notified of new releases only. Watching includes releases. **Download counts** count each asset download and archive download per release, kept daily, without who downloaded them.
12. **Notebooks** are rendered on the server as HTML with the Markdown pipeline:
    - code cells, their text outputs, and PNG/JPEG/SVG images (SVG as an image, never inline);
    - no JavaScript or HTML outputs; they're shown as their text;
    - up to 10 MiB.
13. **Contributor and commit graphs** come from gitdb's commit walk, cached in Valkey per default branch head: commits per week, and per author over the last year. Authors are matched to people by verified email.
14. **Mirrors** use gitdb's FetchMirror and PushMirror.
    - Pull mirrors: a repo mirrored from a URL, read-only, fetched every 8 hours by default (at most every 10 minutes) and on demand.
    - Push mirrors: after each push, and hourly.
    - Credentials are sealed as secrets are, and the remote's URL is checked against the egress policy.
    - A pull mirror's refs can't be pushed to.
15. **Iterations** belong to an org: a cadence (start, length in weeks), with numbered iterations made ahead. An iteration is a project field type, as on GitHub. **Time tracking** is an estimate and spent time on an issue, set by `/estimate` and `/spend` in a comment, or by the API. The time goes on the timeline and is summed on milestones and iterations.
16. **Translations**: vue-i18n in the SPA, and Go message catalogues for emails, behind one key list. English is the only language at first. A pseudo-locale (accented, 40% longer) is a test that every string goes through the catalogue. Languages come when a customer asks.

## Slices

| Slice | What | Migrations |
|---|---|---|
| D4 | Pinned issues, saved replies, edit history, bulk edit | 00265 |
| D5 | Org labels, issue transfer | 00266–00267 |
| D6 | Follows, release notifications, download counts | 00268 |
| D7 | Notebooks, contributor and commit graphs | 00269 |
| D8 | Wiki | 00270 |
| D9 | Pull and push mirrors | 00271 |
| D10 | Iterations, time tracking | 00272–00273 |
| D11 | Autolinks, Slack incoming webhooks | 00274 |
| D12 | Slack app, Jira development panel | 00275–00276 |
| D13 | `hags` and `hagsd` | – |
| D14 | Translations' plumbing | – |

Each slice has its spec, permissions, audit, SPA screens, tests and roadmap row.

## As built (D4, 00265)

- Pinned issues, saved replies, edit history and bulk edit are built: 11 operations, 686 in all.
- Edit history is kept by triggers on `issues.body` and `issue_comments.body`, so every path that edits a body keeps a version, imports' syncs included. A version's author is the one who replaced the version before it.
- Pull request review comments keep no history yet.
- The SPA has:
  - pinned cards above the open issues, and Pin or Unpin in an issue's sidebar;
  - check boxes and a bar for bulk edits;
  - "edited" on a description or comment, which opens its versions;
  - a Saved replies menu in every composer, and Your settings › Saved replies.

## As built (D5, 00266–00267)

- **Org labels.**
  - Each repo of the org holds a copy (`labels.org_label_id`). Issues, filters, search and webhooks therefore treat it as any other label, and triggers keep the copies in step.
  - A repo can archive its copy but not change or delete it (409).
  - A rename onto a name a repo already uses leaves that repo the old copy as its own.
  - Personal orgs have no org labels, as they have no issue types.
  - The permission is `org.labels.write`, for owners and the `org:issues` scope.
- **Issue transfer** is `hagane_issue_transfer`, one function that checks and moves everything that names the issue's repo.
  - It refuses:
    - a pull request;
    - another enterprise;
    - a more visible target;
    - an archived target;
    - a legal hold on the source;
    - an issue agents worked on;
    - an issue an import keeps in step.
  - The old number answers `getIssue` with 301 and Location.
  - The timeline gets a `transferred` entry, and a webhook `issue.transferred` goes to the old repo.

## As built (D6, 00268)

- **Follows.**
  - People follow people of their own enterprise (`followUser`, `unfollowUser`, `checkFollowing`).
  - Agents and bots don't follow anyone.
  - You see whom you follow and who follows you (`listFollowing`, `listFollowers`). Nobody else sees either, and no counts are shown.
  - `listMyActivity?following=true` is the Following feed, built by `hagane_activity_followed`. It is `hagane_activity`'s walk over the 200 people you followed most recently, by actor and by on-behalf-of, and readability is checked as usual.
  - A profile has Follow and Unfollow, and the dashboard has a Following tab.
- **Release notifications.**
  - The watch level `releases` sits beside `watching`.
  - Publishing a release (an insert or a draft made public) puts an inbox entry, subject `release`, in the inbox of each person who watches the repo at either level and can read it.
  - The author gets none.
  - Release entries aren't emailed yet. Email still takes only issues and conversations.
- **Download counts.**
  - `release_downloads` holds counts per day and per file, with nothing on who downloaded.
  - A release file is counted by its name. A tag's source archive is counted by its format.
  - The count is written beside the request (the read's transaction is read-only). A count that fails is logged and doesn't fail the download.
  - `ReleaseAsset.download_count` and `Release.source_downloads` are totals over all time.
  - A branch with a release tag's name counts against the release when its archive is fetched by bare name.

## As built (D7, 00269)

- **Notebooks** are `getRenderedFile` for `.ipynb`, rendered by `markup.Notebook`.
  - Files up to 10 MiB in nbformat 4 are read whole. The blob view's 1 MiB cut doesn't apply.
  - Markdown cells go through `markup.Render`. Code cells are escaped and tagged with the kernel's language.
  - Outputs:
    - stream and error output is shown as text, with ANSI escapes stripped;
    - PNG, JPEG and SVG are shown as `<img>` with a data URL. The SPA's CSP already allows `img-src data:`, and DOMPurify keeps them;
    - `text/markdown` is rendered;
    - HTML and JavaScript are shown as their source text.
  - The blob page shows a notebook rendered, with "Source" for its JSON.
- **Contributor graphs** come from `getContributorStats`, with a page at `/:owner/:repo/graphs/contributors` linked from the repo's activity.
  - A new gitdb read, `Git.CommitsSince`, uses `ListCommits` with `after` and `no_merges`. It walks a year of the default branch, at most 20,000 commits (`truncated` says when it stopped).
  - The walk covers 53 Monday weeks in UTC, by author date. The top 100 authors are kept by address.
  - It is kept in the results cache by repo, head and current week.
  - At each request, addresses are matched to people by `hagane_people_by_email` (00269). It uses only addresses an enabled identity provider vouches for (SCIM, or the last OIDC sign-in) in the caller's enterprise, and an address that two people share matches nobody.
  - Each author's name is the one on their newest commit.
- **Not yet seen in a browser:** the notebook styling and the bar charts.

## As built (D8, 00270)

- **The repo.** The wiki is `<repo>.wiki` in the repo's gitdb org, with one branch, `main`. It is made on the first save.
  - gitdb keeps it even if the request's transaction rolls back, so its id is recorded beside the transaction by `hagane_wiki_created`.
  - `repos.wiki_enabled` turns it on and off (`getWiki`, `updateWiki`, `repo.settings.write`). Off, it is neither served nor cloned, and its pages are kept.
  - A repo can't be named `*.wiki` (checked in `checkRepoName`, and a NOT VALID constraint).
- **Who.** Readers and writers are the repo's.
  - The API reads with `repo.contents.read` and writes with `repo.branches.write`.
  - Over git, authz maps the wiki's gitdb id to the repo's (`hagane_wiki_parent`) and decides as for the repo, but with no rulesets or agent-branch rules, and with `main` as its default branch, which can't be deleted or force-pushed.
  - Over HTTPS, `/{owner}/{repo}.wiki.git` exchanges an API token for one scoped to the wiki's gitdb repo. A job's token doesn't reach a wiki.
  - The authz answers' TTL (a minute) bounds how long turning a wiki off takes to reach git.
- **Pages** are `.md` files up to four directories deep, at most 1,000 listed.
  - A page's name is its path without `.md`, and its title is the last part with dashes as spaces.
  - `getWikiPage` renders a page with `markup.Base.Pages`, so relative links go to wiki pages. Images load through `getWikiRaw`.
  - `saveWikiPage` makes one commit, with `expected_commit_id` checked against the wiki's tip. `deleteWikiPage` removes the file, and `listWikiPageHistory` lists the commits that touched it.
- **Lifecycle.** The wiki follows its repo's rename (with the redirect), soft delete (to the tombstone name), restore, and transfer (offered and taken at once, after the repo's).
- **Left out.**
  - Pushes to a wiki make no events or activity (the push consumer ignores repos it doesn't know).
  - There are no `[[Wiki links]]`.
  - Importers don't carry wikis yet.
  - Forks get no wiki.
  - A repo's deploy keys reach its wiki too.

## As built (D9, 00271)

- **`repo_mirrors`** has one row per mirror: at most one pull mirror and up to ten push mirrors per repo.
  - The repo's admins (`repo.settings.write`) list, add, change, run and remove them.
  - The secret is sealed and bound to its row, and is never returned (`has_secret`).
- **Remotes.**
  - A remote is https://, or SSH (`ssh://` or `user@host:path`) with `known_hosts`, as gitdb requires. Credentials can't go in the URL.
  - Hagane resolves the host and refuses private addresses, which tests allow via `ImportOptions.Insecure`. gitdb dials the remote itself.
- **The worker** (`RunMirrors`, every minute; `Mirrors` runs once) claims due mirrors by lease through SECURITY DEFINER functions.
  - It opens the secret and lends it to gitdb's secret store for the run only (the importers' handoff, `HAGANE_IMPORT_SECRETS`).
  - It calls `FetchMirror` or `PushMirror` as Hagane, then records `ok`, `partial` (refs refused, listed) or `failed`.
  - Failures back off from 10 minutes, doubling, up to a day.
  - Push mirrors are due again on each push (`hagane_mirror_pushed` from the push consumer), and otherwise hourly.
  - `syncRepoMirror` makes a mirror due now.
- **A pull mirror is read-only.** authz refuses every write to it unless Hagane makes the write as itself, so both the API's writes and git pushes are refused. This was tried against a real gitdb in TestGitdbAsksHagane.
- **Left out.**
  - Readers aren't yet shown "mirrored from" (`hagane_mirrored_from` exists but isn't served).
  - Mirrors were tried only against the fake git and a real gitdb's refusal, never against a real remote.
  - Wikis aren't mirrored.

## As built (D10, 00272–00273)

- **Cadences** (`org_cadences`, 00272). An org's cadence has a title, a start date, 1–8 weeks per iteration, and 1–12 iterations made ahead.
  - Managed with `org.iterations.write`, a new permission in the `org:issues` scope that owners hold. Anyone who reads the org's planning can read them.
  - A project's iteration field may follow one (`cadence_id`). `hagane_cadence_sync` then writes the cadence's iterations into the field as of the server's date: numbered "Sprint 1", "Sprint 2" and so on, the last 100.
  - Each iteration's id is `md5(cadence, n)`, so it's the same in every project that follows the cadence.
  - The sync runs when a field follows the cadence, when the cadence changes, and hourly with the project workers (`hagane_cadences_advance`).
  - A following field refuses iterations changed by hand (409 `follows_cadence`). `unfollow_cadence` or deleting the cadence makes the field its own again, keeping its iterations.
  - `getOrgCadence` lists the iterations, each with the issues, estimates and time spent summed over the projects that follow the cadence. It counts only what the caller can read.
- **Time tracking** (`issue_estimates`, `issue_time_entries`, 00273).
  - Triagers set an issue's estimate and log time spent, negative to take time back, with an optional day and note. This works through the API or through `/estimate 1d` and `/spend 1h 30m [YYYY-MM-DD]` lines in their comments. Lines inside code fences don't count, and a non-triager's lines are only text.
  - Units follow GitLab: w = 5 d, d = 8 h, mo = 4 w, and a bare number means hours.
  - Both go on the timeline (`estimated`, `time_spent`) and move with an issue when it's transferred.
  - Milestones show `estimate_minutes` and `spent_minutes`.
- **SPA.**
  - An issue's sidebar has a Time box with a meter, Estimate and Log time.
  - Org settings has an Iterations page with each cadence's table of sums.
  - A new iteration field can pick a cadence.
- **Left out.** Burndown charts, per-user timesheets, and importing GitLab's cadences and time onto these. The importers still make the fields' own iterations.

## As built (D11, 00274)

- **Autolinks** (`autolinks`). A repo's (`repo.settings.write`) and an org's (`org.autolinks.write`, a new permission for owners and the `org:issues` scope) apply together. For the same prefix, the repo's wins.
  - The shape is GitHub's: `key_prefix`, `url_template` with `<num>`, `is_alphanumeric`. There are at most 100 per repo and per org.
  - `refLinks` puts them on every rendered body, which covers issues, pulls, comments and reviews.
  - They link only in plain text (`refs.Plain`), so code and existing links are left alone. A reference starts and ends a word.
  - The longest prefix wins, and an autolink that overlaps an issue reference or a mention is dropped.
  - Repo settings and org settings each have an Autolinks box.
- **Slack incoming webhooks** are a fourth webhook format, `slack`. Each event becomes `{"text": …}` in Slack's mrkdwn, which Mattermost and Rocket.Chat also accept.
  - Sent for: pushes (up to five commits' first lines), pull requests opened, closed, reopened, merged or ready, issues opened, closed or reopened, comments, reviews, releases published, and finished workflow runs. Everything else isn't sent (`hagane_webhook_translates`).
  - The URL is the secret, so Slack messages carry none of GitHub's or Gitea's headers.
  - Only tried against a local receiver, never Slack itself.

## As built (D12a, the Slack app, 00275)

- **One Slack app per Hagane**, registered by its operator, who sets `HAGANE_SLACK_CLIENT_ID`, `_CLIENT_SECRET` and `_SIGNING_SECRET`.
  - Its URLs are the redirect `<base>/settings/slack/installed`, events at `/integrations/slack/events` (`link_shared` for the base's domain), and the `/hagane` command at `/integrations/slack/commands`.
  - Scopes: `commands`, `links:read`, `links:write`.
- **Installing.** An org's admins (`org.integrations.write`, a new permission for owners and the `org:webhooks` scope) start the install, and Slack sends the browser back to the SPA.
  - The state is the org's login, then a random part whose hash is kept for an hour.
  - `finishOrgSlackInstall` trades the code for the bot token, sealed and bound to the org (`slack_workspaces`). A workspace belongs to one org; another org's attempt gets 409.
  - `disconnectOrgSlack` forgets the token and the people's links.
- **Slack's requests** are checked against the signing secret and must be at most five minutes old.
  - Unfurls show only public repos and their issues and pull requests that aren't confidential. A channel sees the unfurl, so it is what anyone could read, whoever posted the link.
  - `/hagane` answers ephemerally:
    - `help`;
    - `login`, which gives a link for an hour. Opened while signed in to Hagane (`linkSlackUser`), it links the Slack user to that account, if the account is a person in the workspace's enterprise;
    - `logout`;
    - `whoami`;
    - `owner/repo#12` or a link, read as the linked account under RLS.
- **Left out.**
  - Channel subscriptions through the bot. Slack webhooks (D11) already post events.
  - Opening issues from Slack, and interactive buttons.
  - Tried only against a fake Slack, never the real one.

## As built (D12b, Jira's development panel, 00276)

- **A connection** (`jira_connections`) is an org's Jira Cloud site, plus an OAuth client-credentials pair made in Jira for development information. The secret is sealed and bound to the org. Managed with `org.integrations.write`.
  - `setOrgJira` tries both at once: the site's cloud id (`/_edge/tenant_info`) and a token from `api.atlassian.com/oauth/token`.
  - It starts after the newest event, so nothing from before the connection is sent.
- **The worker** (`RunJira`, every 30 seconds) leases due connections and reads their org's events from the outbox after each connection's own cursor (`hagane_jira_events`).
  - Only pushes and pull requests are read, and nothing confidential.
  - Jira keys (`PROJ-123`) come from commit messages, branch names, and pull requests' titles and head branches. What names none isn't sent.
  - It posts one `devinfo/0.1/cloud/{id}/bulk` per batch of up to 200 events. `updateSequenceId` is the event's sequence number.
  - A failure keeps the cursor and backs off from 2 minutes, doubling, up to 6 hours. Tokens are kept in memory until a minute before they end.
- Org settings has a Jira page showing the last run.
- **Left out.**
  - Builds and deployments: Actions runs and environments, which devinfo's siblings take.
  - Jira Data Center.
  - A backfill of history.
  - Tried only against a fake Atlassian.

## As built (D13, hags and hagsd)

- **`hagsd`** (`cmd/hagsd`) is the Codeboard client daemon under its own name. Its files sit in `hags` directories, not `codeboard` ones: `shim.DaemonPathsFor`. Its user agent is `hags/<version>`.
  - The client's commands moved from `cmd/codeboard` to `internal/codeboard/clientcmd`, behind a `Profile`. `codeboard client …` and `hagsd …` run the same code.
  - `hagsd` with no command runs the daemon. `hagsd cli …` runs one of hags' commands in its own process.
- **`hags`** (`cmd/hags`, 4.8 MB) is the standard library and the shim protocol only.
  - `hags mcp` and `hags hook-guard` do what `codeboard-shim` does, against `hagsd`.
  - The CI commands are passed to `hagsd` with `exec`.
  - Everything else is a **command preamble**, a new kind next to session, control and hook. It carries the command line, the directory, the settings and, when a flag reads `-`, up to 512 KiB of stdin. The daemon answers it and streams the output back as frames: stdout, stderr, then the exit code. Closing the socket cancels the command.
  - A newer `hags` drains an older daemon, as a session does, and the command runs in process meanwhile. So do `HAGS_DAEMON=off` and a daemon that can't be reached.
- **The commands** (`internal/hags`) cover:
  - issues: list, view, create, close, reopen, comment;
  - pull requests: list, view, create, merge, checkout;
  - runs: list, view;
  - releases: list, view, create;
  - projects: list, view, item-add; chat: list, read, send; the wiki: list, view, edit;
  - `repo view`, `api`, `auth` and `completion`.

  They call the REST API directly and decode into the generated client's types. Settings are the shim's variables over the daemon's defaults. `auth login` checks the token on `/user`, then saves it and the URL as the defaults, in `client.json`, mode 0600. An agent's merge that needs approval says so, and takes `--approval` when it is repeated.
- **Tested** against the seeded server, through a real daemon's socket: login kept and used, a shim's token winning over the kept one, output of 180 KB arriving whole. The built binaries were tried by hand against a stand-in API: the daemon starting itself, login, status, the in-process fallback, and a refused token.
- **As built later: projects, chat, the wiki and completion.**
  - `project list|view|item-add`: `listOrgProjects`, falling back to `listUserProjects` for a user; `getProject`, `listProjectFields` and `listProjectItems`, shown in columns by Status; `addProjectItem`, an issue or a draft, with `--field Name=value`.
  - `chat list|read|send`: `listUserConversations`; `listIssueChatMessages` and `createIssueChatMessage` for a thread; `listOrgChannels` to find a channel by name, then `listConversationMessages` and `createConversationMessage`.
  - `wiki list|view|edit`: `listWikiPages`, `getWikiPage` and `saveWikiPage`. An edit doesn't send `expected_commit_id`, since a file from disk didn't start from the wiki's commit.
  - The commands are one table (`internal/hags/commands.go`). `hags completion bash|zsh|fish` is made from it: commands, subcommands, and flags read from each command's own flag set. A test checks that every command is in Usage and in each script, checks the scripts with `bash -n` and `zsh -n` (fish wasn't installed), and runs bash's completion. The new commands are tested against the seeded server.
  - Every operation used is on `/api/v1` (`x-surface: both`). Left out on purpose: deleting wiki pages, and managing projects, fields, views and channels, which `hags api` reaches.
- **Left out.**
  - Publishing the packages. `make cli-dist` builds them locally: tarballs for Linux and macOS on amd64 and arm64, a `.deb` and an `.rpm` for each Linux arch (nfpm, `packaging/nfpm.yaml`), a Homebrew formula from `packaging/homebrew/hags.rb.tmpl`, and `SHA256SUMS`. Nothing is uploaded, and the formula's `CLI_DIST_URL` is a placeholder. Their third-party notices are `docs/licences-hags.csv` and `packaging/THIRD_PARTY_NOTICES-hags.txt`, from `make notices`.
  - Completion of values, such as numbers and page names. The .deb and .rpm carry no completions yet; the formula makes them.
  - `codeboard-shim` stays for Codeboard's own installs.

## As built (D13 follow-up: signing in in a browser)

Dan chose expiring tokens with refresh tokens, as `gh` now issues (2026-12-29).

- **The flow** is RFC 8628's, for one client, `hags`:
  - `POST /oauth/device/code` answers a device code, a user code of 8 consonants (`BCDF-GHJK`), `/device` and a 5-second interval. It is rate-limited by address, as the token endpoint is.
  - `/device` is a page of the SPA. Signed in, the person sees the device's name, address, program and scopes, and approves (`approveDeviceAuthorization`, step-up, audited) or refuses. The token policy is checked then, for an 8-hour token.
  - `POST /oauth/token` takes `grant_type` device_code and refresh_token beside WAG's jwt-bearer. The answer has an 8-hour access token, a refresh token, and the device's id.
- **A device** is a row of `device_grants` (00800). Its access tokens are personal tokens (`credentials`, kind token) with `device_grant_id` set, so they work wherever a personal token does, and the token list leaves them out.
  - A refresh token is used once. Trading one gives new tokens, and the token it replaces stops a minute later. Orgs' token approvals move to the new token.
  - A refresh token presented a second time ends the device, with its tokens.
  - A device lasts while it is renewed every 90 days, and at most 366 days from its approval.
  - Revoking a device's token any other way (a finding's revoke-all, a freeze, offboarding) ends the device, through a trigger. A frozen token isn't renewed. A restore replays `user.device.revoked`.
  - `listUserDevices` and `revokeUserDevice` are on both mounts. The SPA lists devices under Sessions.
- **The client.** `client.json` keeps `HAGANE_REFRESH_TOKEN`, `HAGANE_TOKEN_EXPIRES` and `HAGANE_DEVICE_ID` beside `HAGANE_TOKEN`.
  - Every process that sends the kept token renews it the same way (`client.Bearer`): under the config file's lock, it reads the file again and renews only if that still needs it. So hagsd and an in-process `hagsd cli` never trade one refresh token twice.
  - A token once kept for the device stays good to the process: `Bearer` answers the device's current one. So an MCP session that started hours ago goes on working.
  - The daemon's own writes to the file (defaults, the watch list) now read it under the lock first, so they don't undo a renewal.
  - At a terminal, `hags auth login` reads no stdin, and signs in in a browser.
- **Tested**: the flow, the step-up page's API, renewal, reuse, expiry, refusal, signing out, and revocation by another path, against the seeded server; `hags auth login` through approval, renewal through `Bearer`, and logout.
- **Left out.**
  - Other OAuth clients. Hagane's OAuth provider (authorization code, for other apps) is still only declared in the spec.
  - A signal or audit event when a refresh token is reused. It is logged as a warning, and the device shows "reused".
  - The `/device` page hasn't been looked at in a browser.

## As built (D14, translations' plumbing)

- **One catalogue**, `internal/i18n/messages/en.json`: flat keys, `{name}` placeholders, and plurals split by ` | ` and picked by `count`, as vue-i18n does.
  - Go embeds it (`i18n.T(locale, key, args)`).
  - The SPA imports the same file (`web/src/lib/i18n.ts`, `t(key, args)`). Its keys are a TypeScript type, so vue-tsc refuses a key that isn't there.
- **No vue-i18n**, a change from the plan. Its message compiler and its dependencies bring little to a 60-line formatter that has to agree with Go's anyway, and a new runtime would need checking against the SPA's CSP.
- **The pseudo-locale `en-XA`** is accented, 40% longer and bracketed, in both formatters. In the SPA, `?locale=en-XA` turns it on and `?locale=default` turns it off; it is kept in localStorage. Otherwise the browser's languages pick a locale, and English is the only one there is.
- **Converted.**
  - Every email: notifications, chat and security notices. `TestMailPseudo` writes each kind in the pseudo-locale and finds no English outside the catalogue and the values put in.
  - The SPA's shell: header, footer, user menu, the loading and error states, and the colour-vision names.
  - `i18n.test.ts` keeps a list of converted templates that may have no text of their own. A component joins the list once it is converted.
  - `TestKeysUsed` fails on a key nothing uses, and on a key the Go code names that the catalogue lacks.
- **Left out.**
  - The rest of the SPA's text. It moves into the catalogue page by page, before a second language.
  - A stored locale for mail. There is nothing else to choose yet, so no migration. The first language adds `email_preferences.locale` and has `hagane_email_take` return it.
  - CLDR plural rules for languages English's two forms don't fit.
  - The pseudo-locale hasn't been looked at in a browser.
