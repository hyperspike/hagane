# Importers: GitHub, GitLab, Gitea and Forgejo

*Design, 2026-12-23. Slices G (gitdb's part) and M0 to M5 are built: a repo comes from GitHub or GitLab with its branches, tags, issues and pull or merge requests (§12). GitLab's part has met only a fake built from its documentation. Dan has decided the main questions (§13). It fills the "Migration" row of the [gap document](../research/forge-gaps.md), and adds GitLab to it.*

An importer copies a repo and its history (issues, pull requests, reviews, comments) from another forge into Hagane, so that a team can move without losing its past. The numbers, dates and authors stay as they were wherever Hagane can hold them. Whatever can't be carried over is reported, never dropped silently.

## 1. Decisions

- **One engine, four sources.** A source reads its forge's API and yields the same neutral records. One writer turns those into rows. Gitea and Forgejo share a source with small differences.
- **git goes through gitdb's `MirrorService`,** which is built. Hagane never runs git, and never handles a pack.
- **An import is history, not activity.** It fires no webhooks, workflows, notifications, closing keywords or merges (§6).
- **Imported authors are not principals.** They are kept as external identities, and a person's imported work becomes theirs only by a deliberate, audited step (§5).
- **Imported data grants nothing.** An imported approval never satisfies a rule, and an imported author gets no permission or trust.
- **Numbers are kept,** except GitLab's. Its issues and merge requests have a sequence each, so they are interleaved by date into one, and every reference is rewritten to match (§4).
- **Two things come first:** [confidential issues](confidential-issues.md) (§7), and gitdb's changes for imports (§9).
- **Admins connect a forge once,** through a GitHub App or GitLab's nearest equivalents, and org owners import through that connection (§8).
- **The repo is closed until it is done.** Only those running the import can see it, and nobody can write to it.
- **Every import can be resumed and run again.** A second run brings only what changed, so the final cutover is short.
- **A dry run comes first.** It says what will come over, what won't, and what will be refused, before anything is written.

## 2. What comes over

| | GitHub | GitLab | Gitea, Forgejo | Hagane today |
|---|---|---|---|---|
| Branches, tags, default branch | yes | yes | yes | ready |
| Description, topics, archived | yes | yes | yes | ready |
| Labels, milestones | yes | yes, group ones copied into each repo | yes, org labels copied too | ready |
| Issues, comments, reactions | yes | yes, confidential ones included (§7) | yes | ready |
| Pull requests and their heads | yes | merge requests | yes | needs §9's changes |
| Reviews | yes | approvals only: GitLab has no review as an object | yes | needs §9's changes |
| Line comments and threads | yes | yes | yes | needs §9's changes |
| Timeline (closed, labelled, renamed) | main kinds | state, label and milestone events | main kinds | ready |
| Commit statuses | no | no | no | left out: they describe CI that is gone |
| Releases | later | later | later | **not built** |
| LFS objects | yes, old versions too | yes | yes | ready; see below |
| Wiki | later | later | later | **not built** |
| Attachments | later | later | later | designed: [collaboration](collaboration.md) C4 |

**LFS.** Hagane has LFS ([design](lfs.md)), and objects come over with M4: the importer finds the pointers, asks the source's batch API for the files, and stores them by their hash, checked. When some can't come, the repo fails and says which, unless an admin has ticked that they accept missing files (decided 2026-12-23). They can tick it until the import is over, and then try the repo again.

**Never imported:** secrets, tokens, deploy keys, webhooks, runners and CI history. Secrets can't be read back from any of these forges, and the rest would point at the old one. People, teams, permissions and branch protection are not imported in v1; the report lists the protection rules it found, so an admin can write rulesets for them.

**Planning** (sub-issues, links, issue types and fields, projects) comes in its own phase, `planning` ([planning](planning.md) §9 and §11, PL7). From GitHub it is wired. From GitLab, epics, iterations, weights, statuses, custom fields and boards are mapped to the same records, but nothing runs them until GitLab's import is wired into the worker. What has no home is counted in the report's `left_out`, by kind and reason. An import changes another repo's issues only where its starter may triage that repo (its own repos too, once they are open), and a sync undoes only what an import made: what people do here stands, and what an import made and someone took away or deleted here isn't made again. Where a sync makes the source win: an imported project's title, description, closed state and workflows, an imported field's name and options, imported views, and imported items' values. Until PL7, this page said GitLab's epics and boards were counted; they weren't. Time tracking and snippets have no home and aren't counted yet. `.gitlab-ci.yml` comes over as a file, and nothing runs it.

## 3. How an import runs

```
plan ──▶ numbers ──▶ git ──▶ labels, milestones ──▶ issues ──▶ pulls ──▶ comments, reviews ──▶ references ──▶ finish
                                    (each phase resumes from its own cursor)
```

1. **Plan** (the dry run). Checks the credential, reads the counts, and looks for what will fail: a taken name, a ruleset the history breaks, LFS files, issues the credential can't see, more history than gitdb will take. Nothing is written.
2. **Numbers** (GitLab only). Lists every issue and merge request, and gives each its number (§4), before any text is written.
3. **git.** Creates the repo with state `importing`, then calls `FetchMirror` for branches, tags and pull request heads.
4. **Metadata,** one page per transaction. The page's rows, its entries in `import_items` and the new cursor commit together, so a crash repeats at most one page and can't duplicate anything.
5. **References.** Once every issue exists, bodies are read for references (`internal/refs`, collaboration C1) and `issue_refs` is filled. This needs a pass of its own, because `#12` may name an issue that arrives later.
6. **Finish.** Sets the number counter, opens the repo, and writes one audit record and one `repo.imported` event.

**As built in M1,** an import is planned as soon as it is made, and an owner then starts it, looks at what arrived, perhaps syncs, and finishes or cancels it. Each repo goes through three phases: `repo` (make it here and in gitdb), `git` (fetch), and `scan` (wait for gitdb's secret scan). Details that aren't obvious:
- **Nothing is lost silently.** The source's branches and tags are listed before and after the fetch. One in both lists and not here fails the repo. One in either list alone came or went meanwhile.
- **HEAD moves after the fetch,** because gitdb takes only a branch that exists, and won't delete the one HEAD is at. A sync after the source renames its default branch brings the new one first.
- **gitdb gets a token for one repo,** that can read its contents only, through the secret store both read. Its name is on the row before it is written, so whoever takes over from a killed worker removes it.
- **What is tried again.** A refusal (a 4xx from either side) fails the repo at once. Anything else is tried six times, up to an hour apart. Waiting for a rate limit or the scan doesn't count.
- **A live gitdb token in the history** stops the repo until it is revoked. Other secrets are counted in the report.
- **`repo.imported` doesn't say from where,** since whoever reads the repo here may not be allowed to know of the one there. The import's page and the audit log do.

**As built in M2** (00113), five phases come between `git` and `scan`: `labels` (with milestones), `issues`, `comments`, `reactions` and `refs`. What differs from the plan above, or isn't obvious:
- **Every run lists everything,** and writes only what changed. GitHub's `since` doesn't tell what was deleted, and a listing costs a request per hundred.
- **Nothing is taken as deleted on a listing's word.** An issue that wasn't listed is asked for by itself, and goes only if GitHub says it is gone. Comments are counted against what each issue says it has, and an issue that doesn't add up has its own listed again.
- **The counts have to match.** If GitHub says there are more issues than it listed, the repo fails and says so.
- **An imported byline is `ghost`,** with who it was in `imported`. A client that reads only `login` then can't take the source's `alice` for the one here.
- **`#12` that didn't come** (it was deleted, say) becomes a link to GitHub. So does another repo's issue, even one in the same import; that is for M4. A mention of a team, or `@babel/core`, is escaped rather than linked.
- **The embedder has no queue.** An issue keeps when it was written here (`imported_at`), and the embedder's cursor goes by the later of that and `updated_at`.
- **Assignees** are kept as they were at the source and shown beside the issue's own, until M4 maps them.

**As built in M3** (00118), the phases `pulls` and `events` come between `comments` and `reactions`. What isn't obvious:
- **GraphQL brings them,** 20 pull requests at a time with their reviews and threads, and 50 timelines at a time. REST would take several requests for each pull request. When GitHub can't answer for that many, the question is halved until it can.
- **Numbers.** 5,000 issues and 5,000 pull requests take about 200 requests of REST's budget, and by GitHub's formula about 1,700 points of GraphQL's, so either budget of 5,000 an hour is enough. Against a fake GitHub on a laptop the whole took two minutes, and a sync that found nothing new 13 seconds. It hasn't been run against GitHub itself.
- **The heads are fetched as `refs/pull/N/head`,** which is Hagane's own name for them, and GitHub's `/merge` refs are left behind. A large repo's come in several fetches, split by how the numbers start.
- **A head from a fork is read-only here.** Its owner's repo isn't here to push to, so *Update branch* is refused (`head_imported`). It can be reviewed and merged. A fork that is gone makes no difference.
- **An open pull request whose head didn't come** is there without its commits, and the import's page names it. A sync brings them if the source has them again.
- **An imported approval never counts,** nor does a request for changes block. The review itself is marked `imported`, so mapping its author to someone here later doesn't change that.
- **A line comment keeps the diff it was made on** (`diff_hunk`), since its commit may be long gone. A comment on a whole file is put on line 1, and says so.
- **Drafts aren't brought:** a review its author hasn't sent is seen only by them.
- **A timeline is written whole on each run.** A merge and the close that comes with it are one entry. An event about a team is left out, as teams aren't mapped.
- **A merge seen in a sync does nothing here:** no restack, no webhook, and it closes no issue that the source hasn't.
- **Reactions to reviews and line comments** don't come. The report counts them.

**The worker** runs in `hagane serve`, like the webhook and Actions workers. It leases one repo at a time from Postgres, so any pod can take over. An org's import is a list of repo imports sharing one connection and its rate budget. One repo failing doesn't stop the others.

**Running again** (a sync, while the repo is still `importing`) asks each source for what changed since the last run, updates by `import_items`, and prunes refs the source has deleted. The intended cutover is: import, check it, make the source read-only, sync once more, finish. **After finishing there is no more syncing:** people are writing here by then, and two-way merging is out of scope. Pull mirrors are a separate feature.

**Cancelling** soft-deletes the repo and withdraws the credential from gitdb.

**As built in M4** (00121), the last phase before `scan` is `lfs`, and an import takes up to 500 repos.
- **Whole orgs.** The page that chooses repos can choose all of them, or all that match a filter. What repos in the same import say about each other is rewritten to the names here: `old-acme/lib#5`, or its address, becomes `acme/library#5`, with the new name if it got one. This goes by the import, so references to a repo brought in another import stay links to the source.
- **Syncing** goes through every phase again. A test cuts over 50 repos, then syncs one push and one edited issue: no other issue or comment is written.
- **Which files:** those that any branch, tag or pull request head names in any commit, so that old commits check out too. gitdb lists them (`RepositoryService.ListLFSPointers`), as one revision's `Grep` can't.
- **How they come.** The worker asks GitHub's batch API for links, 50 files at a time, and downloads four at once. The credential goes to GitHub only, never to the storage server a link names. A file is kept only if its hash and size are right. What is here already isn't downloaded again, so a killed worker's successor and a sync bring only the rest.
- **What can't come:** a file that isn't at GitHub, is over `HAGANE_LFS_MAX_OBJECT`, doesn't fit in `HAGANE_LFS_QUOTA`, has the wrong bytes three times, or that GitHub refuses (LFS is off there, or its bandwidth is used up). Size and room are checked before the first download. The report counts them, and names up to 20 with the reason.
- **The plan says less than §3 meant.** GitHub's API doesn't give a repo's LFS total, and the pointers aren't here before the fetch. So the plan only notes that the root `.gitattributes` uses LFS. A server without a blob store can bring none, so there the import doesn't start until that is accepted.

### Rate limits

| Source | Limit | What we do |
|---|---|---|
| GitHub | [5,000 requests an hour](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api) for a token. App installations start there and scale to 12,500, or 15,000 on Enterprise Cloud. At most 100 at once and 900 points a minute | Read `x-ratelimit-*`, and sleep until the reset. GraphQL has a budget of its own, in points, that scales the same way |
| GitLab.com | [Documented by plan and per minute](https://docs.gitlab.com/user/gitlab_com/rate_limits/): the lower limit applies, and some plan limits aren't enforced yet | Follow the response headers, not a constant |
| Self-hosted | Set by its admin, often none | Four requests at once by default |

**Reading by repo rather than by issue** is what makes large repos feasible. GitHub lists [every issue comment](https://docs.github.com/en/rest/issues/comments) and [every review comment](https://docs.github.com/en/rest/pulls/comments) of a repo in one paged list, with `since`. As an example, take 5,000 issues, 5,000 pull requests and 60,000 comments:
- issues, pull requests and comments take about 750 requests, at 100 a page;
- reviews over REST take one request per pull request, so 5,000 more: another hour's budget.

So GitHub's reviews are read over GraphQL, many pull requests to a query. GraphQL also says whether a thread is resolved, which the REST schema doesn't. Reactions cost a request per item over REST, so they come the same way, and can be turned off.

GitLab's discussions are listed per issue and per merge request, so a large GitLab project costs at least one request for each. A merge request takes about seven: itself, its discussions, its approvals, three kinds of event and its reactions. Reactions to comments would take one more for each comment, so they don't come, and the report says so.

## 4. Numbers, and GitLab's in particular

Hagane has one number sequence per repo for issues and pull requests (`UNIQUE (repo_id, number)`), as GitHub, Gitea and Forgejo do. Their numbers are kept exactly, gaps included. `issue_numbers.last` is set to the highest at the end.

**GitLab has two sequences.** `#12` is an issue and `!12` a merge request, and a project normally has both. One of them has to move.

**They are interleaved by creation date** (decided 2026-12-23), as if the project had always had one sequence. Issue `#1`, merge request `!1` and issue `#2` become `#1`, `#2` and `#3`. Every number may change, so every reference has to change with it.

**The map is made first.** Listing a project's issues and merge requests, a hundred to a page, gives the numbers and dates of all of them before any text is read. They are ordered by date, then kind, then old number, numbered from 1, and stored in `import_items`. In an import of a whole group, every project's map is made before the first body is written, so references between projects come out right too.

- **A number is given once.** A later sync adds what is new after the highest, which is also the order it was created in.
- **The old number stays visible** ("imported from `group/project!87`"), can be searched, and has an address: `/{owner}/{repo}/imported/issues/12` and `…/merge_requests/87` lead to the new page.

**Where numbers appear, and what happens to them:**

| Where | What we do |
|---|---|
| Titles, descriptions, comments, reviews | Rewritten when imported. This is the work below, which mentions and links need anyway |
| **Commit messages** | Can't be: it would change every commit's id and break its signature. Read through the map instead |
| Files in the repo (changelogs, code comments) | Left alone. The report counts likely ones |
| Chat, wikis, other trackers | Out of reach. The old-number addresses are for these |

**Commit messages** matter in two places:
- **Closing.** `commitsClose` (collaboration C1) reads `Fixes #12` from the commits of a merge or a push. Unchanged, merging an imported merge request would close whichever issue is now `#12`. In a repo imported from GitLab, a commit authored before the import finished is read through the map. The author date is used because it survives a rebase or an amend. Someone could fake it, but gains nothing: closing is allowed or not as the person who merges.
- **Display.** Hagane shows messages as plain text today. When it links them, the same rule applies, and a translated number shows the old one: `#12 → #31`. GitLab writes `See merge request group/project!87` into every merge commit, so this will be seen a lot.

**What was considered instead:** an offset for merge requests (`!87` as `#10087`) keeps issue numbers true everywhere, commit messages included, at the price of numbers that always look imported. Two sequences in Hagane would touch every URL, reference and API path for one source.

### Links and mentions in bodies

Bodies are rewritten once, when imported. `internal/refs` (collaboration C1) gives each reference's and mention's place in the text, and skips code and links, so those are left alone. It needs two additions for this: no limit on how many it finds (it stops at 100 references and 20 mentions, and **what is past a limit would keep its old number or name a stranger**), and GitLab's syntax (`group/subgroup/project!87`, `#12+`):

| In the source | Becomes | Why |
|---|---|---|
| `#12` | unchanged; from GitLab, its new number | |
| `!87` (GitLab) | its new number, as `#…` | |
| A number that isn't in the map: deleted, or hidden from us | a link to the source, in the old form | Left as it is, `#12` **would point at an unrelated issue** |
| A full URL to an issue in this repo | its number here | Otherwise it leads back to the old forge |
| `other/repo#5` | the Hagane repo, if it is in the same import; else a link to the source | It could name an unrelated repo here |
| `@alice` | the person here, if mapped; else a link to their profile on the source | **`@alice` here may be someone else.** A link is also skipped by the mention parser |
| A relative upload (GitLab's `/uploads/…`) | an absolute link to the source | Until attachments are built |

A sync that finds a body edited at the source rewrites it again from the original. The text as it was in the source isn't kept.

## 5. People

Imported authors usually have no Hagane account. Hagane's users come from the identity provider, share one namespace with orgs, and are counted for billing, so an import can't create them.

**Each source account becomes an `import_identities` row:** the host, its stable numeric id, login, display name and profile URL. Imported rows keep a null `author_id` and gain `import_author_id`. The byline shows the name, the source and an "imported" mark, and links to the source profile.

GitHub does this with [mannequins](https://docs.github.com/en/enterprise-server@3.20/migrations/using-github-enterprise-importer/completing-your-migration-with-github-enterprise-importer/reclaiming-mannequins-for-github-enterprise-importer) and GitLab with [placeholder users](https://docs.gitlab.com/user/import/mapping/). Both are real rows among their users. Keeping ours apart means no change to logins, seats, SCIM or permission checks.

**Mapping an identity to a person** fills in `author_id` on what they wrote, and keeps `import_author_id`, so the "imported" mark stays.
- **Enterprise owners map,** and the person isn't asked: users are managed (decided 2026-12-23). An org owner running an import can't, because an identity is shared by the whole enterprise. Every mapping is audited and can be undone.
- **In bulk.** The page lists the identities with how much each wrote, and suggests a person with the reason (the same email, from SCIM). An owner ticks the suggestions they agree with and applies them together, or downloads a CSV, fills it in and uploads it. A CSV is shown as a list of changes before it is applied.
- **Once for the enterprise.** A mapping covers every repo already imported from that host, and later ones. It can be made before the import starts, so names are right from the first day. Applying it to many rows is a job, not a request.
- **A match is only ever suggested,** never applied by itself, even when the email is the same. Whoever runs a self-hosted source controls what it says, including who wrote what.

**Collisions are a security matter.** An imported `alice` who became the Hagane user `alice` by name alone would hand over that person's words, the right to edit them, and any confidential issue they opened. So:
- An identity is keyed by host and the source's numeric id, never by login. Logins get renamed, deleted and taken by someone else.
- A login is never looked up here, neither for an author nor for a mention.
- Two hosts are two sets of identities, even when the logins agree.
- The mapping page warns when a mapping would give the person access to confidential issues they can't read now.

Commits aren't touched. Their authors are in git already.

**As built in M4** (00121), at *Enterprise settings › Imports › People*. What differs from the plan above, or isn't obvious:
- **Nobody is suggested.** GitHub doesn't give people's email addresses, and suggesting by login would invite the collision above. An owner names each person by login or by the email their identity provider gave, in the page or in the CSV.
- **An identity must have been met first,** so mapping can begin once an import has brought something, and before it is finished. Later imports then use it at once.
- **All or nothing.** If one row of a CSV can't be made, none is. Checking the list first is an operation of its own (`checkImportIdentities`), as every change is audited.
- **A mapping is applied by the worker** in steps, twice: the second time five minutes later, for a page the importer was writing meanwhile. Undoing it is mapping to nobody.
- **Assignees and requested reviewers** come over when the import finishes, if the person may read the issue. Mapping someone after that doesn't assign them.
- **Mentions in bodies** stay links to the source. A mapping doesn't rewrite text.

## 6. History without side effects

Hagane's workers act on the event outbox and on ref changes. Checked against the code, this is what would go wrong, and the fix:

| What | If nothing is done | Fix |
|---|---|---|
| **Outbox** (webhooks, Actions, activity feed, soon notifications) | Thousands of `issue.opened` events. They would also take the enterprise's event lock, and hold up everyone else's writes | The writer adds no `events` rows, only `repo.imported` at the end |
| **Push consumer** (`pushes.go`) | gitdb reports the fetched refs. Each branch becomes `push.created`, and its workflows run | It skips a repo that is `importing`, and any ref change up to the generation the import ended at. The second half is needed because the consumer may be behind when the import finishes |
| **Code graph** | It is built from push events, so with none it never builds | `repo.imported` queues a build of the default branch |
| **Search by meaning** | The embedder walks issues by `updated_at` from a cursor (`hagane_issues_changed`, 00086). Imported issues carry old dates, which are behind it, so **they would never be found** | Finishing queues the repo for the embedder explicitly |
| **Search by words** | Nothing: its trigger logs changes in order of writing | None |
| **Required reviews** (`countApprovals`) | An imported approval, once mapped to someone who may merge, **would count toward a merge** | Imported reviews are left out of the count, requests for changes as well as approvals |
| **Closing keywords** | Nothing at import: they act when a pull request merges. An imported open pull request that says "Fixes #12" closes it when merged here, as it should | None |
| **Workflows in the repo** | After finishing, the first push runs `.github/workflows` | Intended, but the plan lists the workflow files. Actions can be left off at the end |

## 7. Security

- **Reaching the source.** The URL is chosen by a user. API calls go through `internal/egress`, which refuses private addresses at dial time, and gitdb has its own policy for git. A forge on the LAN, common for GitLab and Gitea, needs both opened: a new `HAGANE_IMPORT_ALLOW` list of ranges, and gitdb's `mirror_allow`. The plan checks both and says which one refused.
- **Redirects.** Neither client follows them. A renamed GitHub repo answers with one, so the plan reports the new name and asks. Later, downloading attachments and release files will need redirects: each hop checked, and the credential never sent to another host.
- **Credentials** are §8's.
- **Confidential issues** are a prerequisite, below.
- **Visibility.** The new repo is private unless the importer asks for something else that they may set. An import never makes public what was private.
- **Hostile content.** Bodies are untrusted, as any user's are, and rendered by the same sanitizer. Names, colours, dates and paths are checked against the same limits as API input. Pages and response sizes are capped.
- **Who may do what.** `enterprise.imports.write`, held by enterprise owners, manages connections and mappings. `org.imports.write`, held by org owners, runs imports into their org through a connection they were given. It is more than `org.repos.create`, because an import writes text in other people's names. Agents can't import (`x-agent: deny`), and may read an import's progress.
- **Audit.** Connections, starting, finishing, cancelling and every mapping are recorded, with the source, the counts, and a hash of the report. Not one record per issue.

### Confidential issues: a prerequisite

**Importers depend on [confidential issues](confidential-issues.md)** (decided 2026-12-23), which are a flag on an ordinary issue, as in GitLab. GitLab is what needs them: its [confidential issues](https://docs.gitlab.com/user/project/issues/confidential_issues/) are seen by project members from Planner up, their author and their assignees, and its [internal notes](https://docs.gitlab.com/user/discussions/) from Planner up too (from Reporter, before GitLab 17.7). GitHub's issues have no such setting.

The row and the flag are written together, so an imported issue is never readable by others for a moment. An imported author gives nobody access until they are mapped.

What the importer does:
- If the source's flag is missing or unclear, the issue is imported as confidential.
- A sync applies a change in either direction, and the report lists what became readable.
- **Internal notes come as confidential comments** (P3, 00193), with every answer after them in the same discussion. So does a note that doesn't say which it is. An internal answer inside a public line thread is still left out and counted, since a review's comments have no such flag.
- **A credential below Planner doesn't see them,** and GitLab doesn't say they were withheld. The plan checks the role, and refuses to call the count complete without it.

**GitHub's repository security advisories come as issues** (00204, decided 2026-12-26): private vulnerability reports in triage, drafts and closed ones as confidential issues, published ones as public issues. Each has its advisory's id and summary for a title, and its description with the severity, CVE, CWEs, affected packages and credits below. GitHub numbers them nowhere, so each takes a number past the highest, and moves on when GitHub gives that number to an issue before the import is finished. Reading them takes the `repository_advisories` permission, asked for with a token of its own, so an App without it imports everything else and the plan says what is missing. GitHub gives no comments of theirs.

## 8. Connecting to a forge

A **connection** is one source account that Hagane may read: a host, a way to sign in, and the Hagane orgs that may use it. Enterprise owners manage connections. Org owners pick one when they import, and never see a secret.

| | Sign-in | Acts as | For |
|---|---|---|---|
| **GitHub** | **A GitHub App** (default) | the App's installation | Everything. Read-only, its own rate budget, nobody's personal account |
| | Personal access token | a person | One repo, or when an App can't be installed |
| **GitLab** | **A group access token** | a bot in the group | A whole group, subgroups included |
| | OAuth application | whoever authorizes it | GitLab.com's Free plan, and people without a group |
| | Service account or personal token | that account | Self-hosted, by its admin |
| **Gitea, Forgejo** | Access token | a person | Everything |

### GitHub App

**Registering it takes two clicks,** through GitHub's [manifest flow](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest):
1. The admin names their GitHub org. Hagane sends their browser to GitHub with a filled-in manifest and a one-use `state` tied to their session.
2. GitHub sends them back with a code. Hagane exchanges it for the App's id and private key, and seals the key. The webhook and client secrets that come with it aren't needed, and aren't kept.
3. The admin installs the App on their org, for all repos or chosen ones, and Hagane shows what it can now read.

- **Permissions,** all read: contents, issues, pull requests, metadata. Two are optional, and explained where they are asked for: administration (to report branch protection) and members (to help suggest mappings).
- **No webhook,** so GitHub never has to reach Hagane. It works behind a firewall, needing only calls out.
- **One private App for each GitHub org.** [A private App can be installed only on the account that owns it](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/making-a-github-app-public-or-private), and a public one by anybody. An enterprise with five GitHub orgs makes five connections.
- **The installation is never taken from the URL.** GitHub warns that [the `installation_id` it returns with can be spoofed](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/about-the-setup-url). Hagane asks GitHub for the App's installations with the App's own key.
- **Tokens last [one hour](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app).** The worker makes them as needed, narrowed to the repos being imported. The one for git is narrowed to a single repo and to contents, and made just before each fetch.
- **An existing App** can be used by pasting its id and key, for GitHub Enterprise Server or where a policy forbids the manifest.

### GitLab

GitLab has pieces of this, but no single match: nothing registers itself from a manifest, and nothing is installed on a group.
- **[Group access tokens](https://docs.gitlab.com/user/group/settings/group_access_tokens/)** are the closest to an installation. GitLab makes a bot user that belongs to the group and its subgroups. A group Owner makes one, for at most 365 days by default. On GitLab.com it takes Premium or Ultimate; self-managed has it on any licence.
- **[OAuth applications](https://docs.gitlab.com/integration/oauth_provider/)** belong to a user, a group, or a whole self-managed instance. The admin creates one by hand, so the page shows the name, redirect URL and scopes to copy, and takes the id and secret back. Then they press Connect and authorize it (PKCE). It sees what that person sees, and stops when they leave.
- **Scopes:** `read_api` and `read_repository`. The role must be Planner or above (Reporter, before 17.7), or confidential issues and internal notes are missing (§7).
- **OAuth tokens last two hours,** and [refreshing invalidates both the old access token and the old refresh token](https://docs.gitlab.com/api/oauth2/). So one worker refreshes at a time, stores the new pair before using it, and never refreshes while gitdb is fetching with the old one. A fetch starts with a fresh token, which outlasts gitdb's one-hour limit.

### Keeping the secrets

- **Sealed** (`internal/secrets`) and never returned by the API, like an identity provider's client secret.
- **gitdb takes only a reference** into OpenBao, so the worker writes a short-lived token under `mirror_secret_prefix` for each fetch, and deletes it after. The App's private key never goes there. A token that can't be narrowed (a personal or group one) goes there as it is, for as short a time.
- **A connection shows** when it was last used, what it can read, when it expires, and who may use it. It is checked daily, and warned about 14 days before it expires.
- **Deleting one** is refused while an import uses it, unless that import is cancelled. Hagane then links to the page on GitHub or GitLab where the App or token must be removed too, since it can't do that itself.
- **After the last import,** the page suggests deleting the connection. Migration access tends to be forgotten.

### The pages

Enterprise settings has a new **Imports** section, built like Sign-in (`EnterpriseIdps.vue`, `EnterpriseIdp.vue`):

| Page | Who | What |
|---|---|---|
| Connections: list, new, one | enterprise owners | The flows above, a Test button, which orgs may use it, expiry, delete |
| People | enterprise owners | The mapping page (§5): unmapped first, suggestions, bulk apply, CSV, undo |
| All imports | enterprise owners | Every org's imports, with state and problems |
| Org settings, Imports: list, new, one | org owners | The wizard (connection, repos, names and visibility, plan, start), progress, report, sync, finish |

An org owner with no connection sees whom to ask, not an empty list. "Import" beside "New repository" leads to the wizard. A failed step says which side refused, and what to change there: a missing GitHub permission is named, using the `X-Accepted-GitHub-Permissions` header.

## 9. What has to change

**gitdb,** a prerequisite (decided 2026-12-23). `FetchMirror` puts what it fetched through the push path, which is right for a mirror and wrong for twenty years of history:

1. **Secret scanning that records instead of refusing.** A repo with a leaked key anywhere in its history is refused today, and a mirror fetch, unlike a push, can't give a bypass reason. Many old repos have one.
   - `FetchMirrorRequest` gains `import`, which only the forge's service account may set, and only while the forge says the repo is importing.
   - Findings are stored as `bypassed`, with a new reason, `imported`, at every protection level. The response counts them, for the report and for an admin to work through.
   - The scan has 20 seconds in the push path. An import skips it there and runs a whole-repo rescan after. The nodes can do that already (`ScanRepo`), but only gitdb's reconciler may call it, so the forge needs a way to ask for one and to read how it ended. The import doesn't finish before the rescan has.
   - A live gitdb token must still refuse the import. That check moves to the rescan, so finishing is refused until the token is revoked.
2. **Large repos.** One fetch is capped by `max_pack_input_size` (2 GiB, shared with every push) and by `mirror_timeout` (1 hour). Fetching a few branches at a time doesn't help when one branch has most of the history.
   - Imports get a limit of their own, `mirror_max_input_size`, so raising it doesn't let every push be as big.
   - The timeout is set per call, up to a cap.
   - What a pack of 10 GiB costs the nodes in disk and time has to be measured before choosing the default.

*As built, 2026-12-23 (gitdb migration 0042; its `docs/ops/mirrors.md` has the details):*

- **`FetchMirror` takes `import_history` and `timeout`.** For an import, gitdb asks Hagane's authz provider for a new operation, `OP_IMPORT`, when the fetch starts and again as it commits. That one answer covers every ref, `refs/pull/` included. Hagane's provider allows its own service account every operation, so this one is checked before that, and allowed only to that account, acting for no one, while the repo is `importing`.
- **`GetImportScan` replaces asking for a rescan.** gitdb queues the scan with the commit. The worker waits for `DONE` (or `NONE`) and for `live_tokens` to be 0 before finishing. It has the counts by rule for the report; the fetch's own response doesn't, since the scan hasn't run by then.
- **Limits:** 20 GiB for a pack, and 12 hours for a call. A 6 GiB pack took 128 s with three replicas on a laptop, over loopback, and disk peaked at twice the pack on the node that fetched it. 10 GiB hasn't been run; at that rate it is about 3.5 minutes.
- **One call carries about 20,000 refs.** A repo with more pull requests than that is fetched in parts, by prefix (`refs/pull/1*:refs/pull/1*`), so the worker has to split.
- **Four things in gitdb would have broken a large import** and weren't foreseen here: a transaction was aborted an hour after it started, rescans ran one at a time for the whole cluster, finding the commits of the findings had 30 seconds or the scan failed, and a baseline scan could record an import's findings as open first.

**Hagane:**

3. **Pull requests whose fork is gone.** `headTip` answers "gone" when there is no head repo, and such a pull request can't be merged. That is every open fork pull request after an import. For an imported one, the head should be `refs/pull/N/head`, which the import brings. It can be reviewed and merged, but not pushed to; the contributor opens a new one for that.
4. **Line comments on lost commits.** After a force-push, the commit a comment was made on is often in no ref, so it isn't fetched. `pull_review_comments` gains `diff_hunk`, and the page shows that when the commit is missing. GitHub, Gitea and Forgejo send it. GitLab doesn't, so there the comment shows its file and line only.
5. **A place for imported authors:** `import_author_id` on issues, comments, reviews, line comments, timeline entries and reactions. `reactions.principal_id` becomes nullable, with exactly one of the two set.
6. **The repo's `importing` state,** respected by the API, the authz provider and the push consumer. *Built (00111):* it is applied where permissions are worked out, so the API, row security, search and git all follow. Visibility gives nothing on such a repo, and those with `org.imports.write` can only read it.
7. **Rules on imported commits.** The policy hook checks `required_signatures` on Hagane's own writes too (00052), so in an org with that rule an unsigned history is refused. History that predates the rule should pass while the repo is `importing`, with the exception audited. Pushes after finishing are checked as usual.
8. **A worker's way to write references.** Collaboration's `hagane_set_issue_refs` (00102) is for a signed-in request, and checks what that person can read. The importer needs a worker-only function beside it. It fills `source_comment`, `source_review` or `source_line` when the reference was in one of those, allows a null actor, dates each reference as the original text was, since that orders the timeline, and takes only targets that the person running the import can read.

### Pull request heads

- **GitHub, Gitea and Forgejo** keep them at `refs/pull/N/head`, the name Hagane uses, so one refspec fetches them all.
- **GitLab** keeps them at `refs/merge-requests/N/head`. The number changes and a refspec can't do that, so they are fetched to `refs/import/mr/N/head`, then moved with `UpdateRefs`, 1,000 to a call.
- **A GitLab head may be missing.** Its source describes deleting them 14 days after merging, [an issue says that is switched off](https://gitlab.com/gitlab-org/gitlab/-/issues/429894), and [another reports them gone](https://gitlab.com/gitlab-org/gitlab/-/work_items/577259). When the head commit came with a branch anyway, the ref is made from that. Otherwise the pull request arrives without its diff, and is counted.

## 10. Fitting the data in

| Field | Problem | What we do |
|---|---|---|
| Body over 65,536 characters | GitLab allows more | Cut at a paragraph; the rest follows as comments by the same author |
| Title over 256, milestone over 100, label over 50 | Over Hagane's limit | Cut, with a suffix if two then match. In the report |
| GitLab's scoped labels, `priority::high` | Hagane's scope ends at the last `/` | `priority/high`, exclusive |
| Labels or milestones that differ only in case | Unique without case here | The second gets a number: `Bug (2)` |
| Reactions outside Hagane's eight | GitLab allows any emoji | `thumbsup` and the like are mapped; the rest are counted and dropped |
| Merged with no merge commit | GitLab's fast-forward merges have none, and Hagane requires a value | The squash commit, else the head |
| Approval with no commit | GitLab's approvals don't name one | The merge request's head, marked imported |
| Assignees and requested reviewers | Must be principals here | Kept if mapped before finishing; else shown as who it was there |
| GitLab's subgroups, `a/b/project` | Orgs don't nest (decided 2026-12-23) | One org, with the path in the name: `b-project`. The plan shows every name, and any can be changed. Nested teams can stand in for the subgroups' access, by hand in v1 |

## 11. Data and API

Five tables, all under RLS by enterprise, written by worker functions as elsewhere (`hagane_worker_only`):

| Table | Holds |
|---|---|
| `import_connections` | enterprise, kind, host, account, sign-in, sealed secrets, the orgs that may use it, expiry, last checked |
| `imports` | org, connection, options, state, who started it, times |
| `import_repos` | source path, target name and repo, state, phase and cursors, lease, when it finished, counts, the report |
| `import_items` | (import repo, kind, source id) → its old number, its number here, the row it became, and the source's `updated_at`. Makes runs repeatable, and is the number map. Kept as long as the repo is |
| `import_identities` | host and source user id (unique per enterprise), login, name, profile, and who they were mapped to, by whom and when |

| Operation | Path |
|---|---|
| `listImportConnections`, `createImportConnection`, `updateImportConnection`, `deleteImportConnection`, `testImportConnection` | under `/enterprises/{enterprise}/import-connections` |
| `startGithubApp`, `finishGithubApp`; `startGitlabOauth`, `finishGitlabOauth` | the browser flows, from a signed-in session only |
| `listOrgImportConnections`, `listImportSources` | `GET /orgs/{org}/import-connections[/{id}/repos]`: what this org may use, and the repos in it |
| `createImport` | `POST /orgs/{org}/imports`: connection, and repos or a whole org or group. Makes the plan only |
| `getImport`, `listImports` | `GET /orgs/{org}/imports[/{id}]`: progress, counts, the report |
| `updateImport` | `PATCH …/{id}`: names and visibility before it starts, and whether files may be missing until it is over |
| `startImport`, `syncImport`, `finishImport`, `cancelImport` | `POST …/{id}/start`, `/sync`, `/finish`, `/cancel` |
| `listImportIdentities`, `mapImportIdentities` | `GET` and `PATCH /enterprises/{enterprise}/import-identities`: many at once, with a dry run |

The SPA's pages are §8's.

**The report** is the honest part of the product. For each repo it gives what the source said it had, what arrived, and every difference with its reason. If the counts don't match and no reason accounts for it, the import doesn't offer to finish.

## 12. Build order

GitHub first, then GitLab (decided 2026-12-23), with Gitea and Forgejo after them.

| Slice | What | Exit | Depends on |
|---|---|---|---|
| **G** (built) | gitdb: §9's 1 and 2 | A repo with a leaked key, and one of 10 GiB, arrive. An ordinary push is as strict as before | – |
| **M0** (built) | [Confidential issues](confidential-issues.md) | As that design says | – |
| **M1** (built) | The engine: tables, worker, plan, `importing` state, the signature exception. Connections and the GitHub App with its pages. git only | An admin connects a GitHub org without pasting a secret. A repo arrives with its branches and tags, no workflow or webhook fires, and a killed worker resumes | **G** |
| **M2** (built) | GitHub's labels, milestones, issues, comments and reactions; identities; the embedder's queue (§6) | Issues match by count and number, and search finds them | M1, collaboration C1 |
| **M3** (built) | GitHub's pull requests, reviews, line comments and timeline events; §9's 3 and 4 | An open fork pull request can be reviewed and merged. An imported approval doesn't count. A repo of 10,000 issues and pull requests arrives within the rate limits | M2 |
| **M4** (built) | Mapping, whole orgs, syncing, LFS objects | An org of 50 repos is cut over, with a second sync that brings only the changes. An owner maps 200 people from a CSV | M3; LFS on main |
| **M5** (built, 00194) | GitLab: its connections, interleaved numbers, commit messages through the map, discussions, subgroups | `!87` is found from its old number. Merging an imported merge request closes the issue its commits meant. A confidential issue is readable only by those it should be | M4, **M0** |
| **M6** | Gitea and Forgejo | A Forgejo repo arrives with its reviews | M3 |

**M6 as built (00205, 2026-12-26).** Connections of kind `gitea` or `forgejo`, by a person's token, at an address that has no default. One client serves both (`internal/importer/gitea`), with `giteatest` as its fake. Numbers are kept and heads come from `refs/pull/N/head`, as from GitHub. Comments are listed for the whole repo; reviews and their line comments become threads, one per line and commit; timelines, reactions on issues and comments, and dependencies (what blocks what) come over. Gitea lists issues newest first, with no other order, so a page may repeat one and miss none. A workflow in `.gitea/workflows` or `.forgejo/workflows` runs here, and the plan says so. Neither forge has confidential issues. Releases, projects and the wiki don't come. None of it has met a real Gitea or Forgejo.
| **Later** | Attachments (C4), releases, wiki; protection rules into rulesets; Bitbucket | | Each needs the feature itself first |

**M5 as built:** GitLab's client, its issues and merge requests read into records in no forge's shape, its numbers kept and its texts rewritten, and `gitlabRepo` (00131) behind the worker's interface. PL7 adds `gitlabRepo`'s planning methods and their mapping. 00194 adds `kind: gitlab` connections by a group's or a person's token, and 00202 by OAuth application (PKCE), whose pair of tokens is renewed under its row's lock and only once nobody is using the token. Its plan refuses a role below Planner. The worker fetches merge request heads to `refs/import/mr/` and moves each to its number's `refs/pull/N/head`. Git LFS files come through GitLab's batch API, and internal notes come as confidential comments. A fake GitLab (`internal/importer/gitlabtest`) drives the client's tests and the whole-import tests. 00203 brings a group's epics to the repo of the import chosen for them (`epics` on the repo): issues of type Epic, numbered after its issues and merge requests, with their child epics and their issues as sub-issues; their comments don't come. None of it has met a real GitLab.

**G comes before everything,** and M0 before importers ship. Only M5 uses M0 in code, because GitHub has no confidential issues, so M1 to M4 can be built beside it.

**Tests.** GitHub can't run in our tests, so it is recorded responses, scrubbed of names, with a run against a real test org before each release. That run covers the App flow, which can't be recorded whole. GitLab, Gitea and Forgejo can run for real in containers. Each source shares one suite: run twice and get the same rows; kill it in every phase; no outbox rows but the last.

**No code is copied.** Forgejo's importer is a reference for behaviour only. Gitea's is MIT and could be vendored as its jobparser was, but it writes straight to Gitea's models, so there is little to take.

## 13. Open questions

Decided by Dan, 2026-12-23:
- **Order:** GitHub, then GitLab.
- **Imported authors** are kept apart from users, since collisions could be a security problem.
- **Mapping:** owners do it, in bulk, without asking each person.
- **Confidential issues** are a prerequisite.
- **GitHub Apps** are supported, with pages for admins.
- **GitLab's numbers** are interleaved by date, and references rewritten (§4).
- **Confidential issues are a flag,** as in GitLab.
- **LFS:** an admin accepts missing files explicitly (§2).
- **gitdb's changes** are a prerequisite too (§9).

To check while building:
- GitLab's other ways to write a reference, beyond those in §4.
- That GraphQL's cost makes §3's estimate true for reviews and reactions on a real, large repo.
- Whether GitHub Enterprise Server takes the manifest flow at the same paths; its docs page doesn't say.
- What Gitea's and Forgejo's APIs give for a line comment's position and for resolved threads, and from which versions.
- GitLab's longest body, and how its API answers past its paging limit.
