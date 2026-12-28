# Files hidden from agents

An org or a repo can name files that agents must not see. People see them as before. This is the Agents row "Hiding chosen files from agents" in the roadmap. It was built on 2026-12-28 in migration 00460. Most of the gaps it left were closed the same day in 00480, and some small reads after that in 00481.

## Decided

These are the owner's decisions. They are not reopened here.

- **The API and MCP refuse hidden paths to agents.** Listings and diffs leave hidden files out. Reading a hidden file is "not found".
- **Agents can't use git on a repo that hides any file.** A clone can't leave files out and keep the commit ids. So an agent can't clone, fetch or push such a repo. This includes an agent's Actions run checking it out. Such an agent works through the API and MCP only.
- **The settings live in Hagane's database**, not in a file in the repo. An agent can't change them by pushing a commit.

From the brief:

- Patterns use gitignore syntax. There are two levels, the org's and the repo's. A repo's patterns add to its org's. A repo can't take an org pattern away: a `!` pattern in the repo's list only works against the repo's own patterns.
- Org owners set org patterns. Repo admins set repo patterns. Each change is audited.
- Archives are refused to agents on a repo with patterns.
- Humans are unaffected.

## Who counts as an agent

The database decides, in `hagane_agent_caller()`. The caller is an agent when any of these is true:

- its principal's kind is `agent` (its own token, or a per-run task token);
- it is bound to a WAG grant (`agent_wag_bindings`), or its credential is a WAG credential;
- it is a job token (`hgj_`) of an Actions run whose trust is `agent`.

The last case covers every agent-trust run, not only runs for agent tasks. An agent's code could print a hidden file into a log, so all of them count.

Settings reads and writes refuse agents outright (`x-agent: deny`, and the SQL refuses too).

## As built

**Storage.** Table `agent_hidden_paths`. One row is either an org's or a repo's (`num_nonnulls(org_id, repo_id) = 1`). It holds 1 to 200 patterns, each up to 512 bytes, with no NUL or newline. Blank lines and `#` comments are dropped before storing. Clearing the list deletes the row. Row security is on, with no policies. Access is only through `SECURITY DEFINER` functions:

- `hagane_agent_hidden_paths(repo)`: the org's and the repo's patterns, but only when the caller is an agent. Anyone else gets empty lists, so people pay one cheap query and nothing is filtered.
- `hagane_agent_hidden_settings(org, repo)` and `hagane_set_agent_hidden_paths(org, repo, patterns, at)`: the settings pages. They need `org.agenthidden.read`/`write` or `repo.agenthidden.read`/`write`. A write sends `NOTIFY hagane_authz` with the repo's gitdb ids (the wiki's too), so gitdb drops its cached answers.
- `hagane_gitdb_agent_hidden(gitdb principal, gitdb repo)`: for the AuthzProvider and the policy hook.
- `hagane_actions_git_hidden(secret, now)`: for the Actions git proxy.
- `hagane_export_agent_hidden_paths` and `hagane_org_import_agent_hidden_paths`: org export and import.

**Permissions.** `repo.agenthidden.read` and `repo.agenthidden.write` are in the repo admin role and the `repo:admin` scope. `org.agenthidden.read` and `org.agenthidden.write` are in the org owner role and the `org:agents` scope.

**API.** Four operations, tagged `workloads`:

- `GET` and `PUT /orgs/{org}/agent-hidden-paths` (`getOrgAgentHiddenPaths`, `setOrgAgentHiddenPaths`, audited as `org.agenthidden.updated`);
- `GET` and `PUT /repos/{owner}/{repo}/agent-hidden-paths` (`getRepoAgentHiddenPaths`, `setRepoAgentHiddenPaths`, audited as `repo.agenthidden.updated`). The repo's answer also shows the org's patterns.

**SPA.** Repo settings has a "Hidden from agents" page, shown with `repo.agenthidden.read`. Org settings has the same section, shown with `org.agenthidden.read`. Both use `web/src/components/AgentHiddenPaths.vue`, a textarea with one pattern per line.

**Matching.** `internal/agenthide` wraps go-git's gitignore matcher. The org's and the repo's patterns are matched as two separate sets, so a repo `!` can't undo an org pattern. A path is hidden when it matches or any directory above it does. The matcher is built per request and only for agents. Nothing is cached in-process. gitdb's cache is cleared by the NOTIFY.

**Answers that change.** Counts are an agent's: `TreeView.total_entries` leaves out the directory's hidden entries on every page (Hagane counts them over all the directory's pages when there is more than one); a pull request's `changed_files`, `additions` and `deletions` leave out hidden files, in `getPull` and `listPulls`; `conflicted_paths`, on a pull request and on `compareCommits`, counts only the conflicts outside hidden files (Hagane lists the conflicts to count them, only for an agent and only when there are any). `mergeable` stays false when a hidden file conflicts: the merge still does. The merge blockers are worked out from every file, as before.

These fields were added to say what was left out:

- `TreeView.hidden_entries`;
- `hidden_files` on `CompareView`, `CommitView` and `FileDiffPage`;
- `CodeSearchResult.hidden_matches`.

A filtered answer's ETag includes the patterns' hash, so an agent never gets a person's cached answer or the other way round.

### Read paths that return file content or names

Covered, for an agent:

| Read | What an agent gets |
|---|---|
| `getTree` | hidden entries left out, counted in `hidden_entries`; a hidden directory is 404; a hidden readme is left out |
| `getBlob`, `getRawBlob`, `getBlame`, `getRenderedFile` (notebooks too) | 404 for a hidden path |
| `listCommits` with a path | 404 when the path is hidden |
| `getCommit` | hidden files left out, counted in `hidden_files` |
| `compareCommits` | hidden files left out and counted; their additions and deletions taken off the totals |
| `listCompareFiles` (pull request files and patches) | hidden files left out and counted; paging stays on the unfiltered list |
| `getArchive` | 403 `hidden_from_agents` on a repo with patterns |
| `getLanguages` | hidden files left out. gitdb's count takes no paths, so for an agent Hagane walks the tree itself, a directory at a time and never into a hidden one, and sorts each file by gitdb's rules (copied into `internal/server/languages_hidden.go` from gitdb 9fc6f2a). A tree of more than 5000 directories is refused (403 `hidden_from_agents`) rather than counted in part |
| `getGraphSBOM`, `getGraphVEX`, `getGraphLicences` (and its CSV), `listGraphAdvisories`, `getPullLicences` | dependencies whose only manifests are hidden left out, as are those only they reach. The graph doesn't record which lockfile named a dependency that no manifest declares, so such a dependency is kept only when a kept one depends on it. Edges keep only kept ends; a kept dependency's hidden manifests are taken off its list. The VEX and `listGraphAdvisories` leave out the advisories of dependencies left out. `getPullLicences` applies the rule to base's and head's SBOMs before comparing them; its `blocking` still counts every denied dependency, as the pull request's merge blockers do |
| `getWikiPage`, `getWikiRaw`, `listWikiPageHistory`, `saveWikiPage`, `deleteWikiPage` | the repo's patterns apply to the wiki's files: 404 at a hidden path (`secret/` hides `secret/Keys.md`) |
| `listWikiPages` | hidden pages and directories left out |
| `getJobLogs`, `streamJobLogs`, `listRunSummaries`, `listRunArtifacts`, `downloadArtifact` | on a repo with patterns, 403 `hidden_from_agents` unless the run is the agent's own (below) |
| `downloadLfsObject`, `getLfsObject` | 403 `hidden_from_agents` on a repo with patterns |
| `getCheckRun`, `listCommitCheckRuns` (and the check runs in other answers through `checkRunsAPI`) | on a repo with patterns, the title, summary and text are emptied unless the check run comes from the agent's own run (below); `render=html` renders what is left |
| `listCheckRunAnnotations`, `listCheckRunReports` | on the same rule, 403 `hidden_from_agents` |
| `listCommitCheckAnnotations` | on the same rule, the annotation's title, message and raw details are emptied; its path and lines stay, filtered by path as below |
| `searchCode` | hidden matches left out, counted in `hidden_matches` |
| `searchCodeSemantic` | nodes in hidden files left out |
| graph reads through `graphRead` (nodes, neighbours, traverse, path, dependents, hubs, communities, community, cycles, source, rules, compare, impact, upgrade impact, advisories, layout, community links) | records naming a hidden file left out, then records that point at a removed key; a read about a hidden node is 404 (the answer's own `node` or `root` too). Keys the answer names without placing them in a file (an edge's ends, a cycle's members and hops, a community's top members, a path's meeting point) are looked up in the graph (`NodeFiles`, codegraph's `CodeNodesByKeys`), and those of hidden files are left out wherever they are. A layout's hidden nodes are left out and its edges, which name nodes by index, numbered anew. A Mermaid drawing is left out |
| community labels | a label is its top members' directory and the names of its first three. It is kept when neither is hidden; else it is the directory alone if that isn't hidden, else `community N`. A label of a community the answer doesn't carry with its top members (a linked community's, an edge end's) is taken from one it does, or is `community N`. A hidden `directory` is emptied |
| `graph-query`, `lookupGraph`, the Markdown graph report, `exportGraph` | 403: their answers are text that can't be filtered |
| `getGraphReport` (JSON), `getGraphNode`, `getPullImpact` | filtered as above; hidden files left out of the impact's input |
| `listPullConflicts` | hidden conflicts left out; `resolvable` is false if any were |
| `getRepoTemplates`, and an issue made from a template | a hidden issue or pull request template is left out, and can't be used to fill an issue; Hagane fills no pull request's body itself, so a client that fills one has only the templates shown |
| `listPullReviewComments`, `listPullReviews`, `listIssueTimeline` | review comments on hidden paths left out |
| `listCheckRunAnnotations`, `listCommitCheckAnnotations`, `listCheckRunReports` | annotations and report entries on hidden paths left out |
| `listSecretFindings` | findings in hidden files left out |
| `getPullCoverage`, `getPullReviewTier`, `getPullApprovalRules` | entries for hidden paths left out |
| `listWorkflows`, `listWorkflowRuns`, `getWorkflowRun` | a workflow whose file is hidden is left out; a run of one is 404 |
| `getPullStack` | file entries on hidden paths left out |
| MCP | the MCP gateway calls the API with the caller's own token, so every row above applies to MCP tools too |
| Gitea compat (`/compat/gitea`) | it calls the native API, so the rows above apply |

The last eleven rows are filtered by one strict middleware, `hidePaths`. It walks the JSON answer. It drops objects whose `file`, `path` or `old_path` is hidden, and path strings in lists under keys that name files or paths.

Writes an agent asks for are refused when they touch a hidden path:

- `commitFiles` (web edits), when a change's path or old path is hidden;
- `applyPullSuggestions`, `resolvePullConflicts`;
- `mergePull` and `mergePullStack`, when what the pull request changes since its merge base includes a hidden path (any method);
- `enqueuePull` and `enablePullAutoMerge`, on the same check, when they are asked. The merges come later, so each is checked again then:
  - the merge queue's worker drops an entry an agent enqueued that would change a hidden path on the tip it would merge onto, as `failed` with reason `hidden_from_agents` (`hagane_queue_entry_agent_hidden`, worker only). An entry is an agent's when its principal is an agent or WAG-bound, or when the caller that enqueued it was an agent: a trigger records `hagane_agent_caller()` in `merge_queue_entries.enqueued_as_agent`, and the run whose job or task token it used in `enqueued_run` (00480). So an entry an agent-trust run put there with its job token, whose principal is the Actions bot, is checked too;
  - auto-merge merges as whoever turned it on, through `mergePull`, so the check there refuses it; auto-merge then goes off with reason `hidden_from_agents`, shown on the timeline;
- `createPullReviewComment` and `createPullReview`, for a comment, a suggestion or a reply on a hidden path: 404, as reading the file is, so the path isn't shown to be there;
- `updatePullBranch`: a rebase when the head's own changes touch a hidden path; a merge when what the base brings does;
- `restackPull` and a stack's restack, when the replayed commits touch a hidden path (the pull request is left as it was, with the reason);
- `createFork` and creating a repo from a template, on a repo with patterns (the fork would be a full copy);
- `createRepoMirror` for a push mirror (it would copy everything out).

### Git

- **Over Hagane's HTTPS** (`/{owner}/{repo}.git`), an agent's API or task token is refused before it is exchanged for a gitdb token. The answer is a 403 with the message "this repository hides files from agents …". This covers clone, fetch, ls-refs and push.
- **The Actions git proxy** refuses a job token of an agent-trust run the same way, so the run's checkout fails with the message.
- **Over SSH, and gitdb's own HTTP door**, the AuthzProvider's `Check` refuses every op for an agent on a repo with patterns. It doesn't only refuse reads: gitdb learns a caller's role by asking for admin, then write, and each of those grants reading. The reason is `AgentHiddenRefusal`. gitdb tells the git client only "repository not found", as it does for any refused read. Hagane's own calls for an agent (`viaHagane`) go on, since they filter what they return.
- **Pushes.** Agents can't push such a repo at all, as above. The policy hook also checks each push that does reach it. If the pusher is an agent, a commit new in the push that adds, changes or deletes a hidden path is refused. Commits the repo already had are others' work, and an agent may bring them onto its branch.
- **Hagane's writes for an agent.** gitdb sees these as written for the agent's person, not the agent, so the hook can't tell. Hagane checks them itself before writing (the list above).
- **The wiki.** Its git is mapped to the parent repo, so agents can't clone it either.
- **LFS.** Objects are fetched by id, and nothing says which pointer an id is behind. So on a repo with patterns an agent's downloads are refused, as git is: the batch API's `download` (403, over HTTPS and with the token `git-lfs-authenticate` gives over SSH, which uses the same handler), the object's own URL, and `downloadLfsObject`. Lock listings and verification leave out locks on hidden paths. Uploads aren't refused here, by decision: an agent can't push such a repo, so it can't push the pointers that would use them.

### CI logs and artifacts

A run's logs, step summaries and artifacts can print any file the run read, and a person's run reads them all. So on a repo with patterns an agent may read them only of its own runs (`hagane_agent_ci_hidden`, 00480):

- the run whose job token it holds (an agent-trust run's token, which counts as an agent);
- with an agent task's token, that task's run;
- with the agent's own token, the runs of its tasks.

Any other run's, a person's or another agent-trust run's, is a 403 `hidden_from_agents`. A WAG credential has no runs of its own. A run that isn't the repo's is 404 as before. People are unaffected. Within an Actions run, the ArtifactService only ever served the job's own run.

Check runs' output is CI output too, so the same rule decides it (`hagane_agent_checks_hidden`, 00481). A check run comes from a run when it is an Actions job's check run (its `job_id`'s run), or when it was posted through the API with that run's job or task token: a trigger records `hagane_caller_run()` in `check_runs.created_run`, and clears it when anyone else writes the check run afterwards. A check run that an app, a bot, a person or the agent's own token posted has no run, so it is never the agent's.

### Export

`agent_hidden_paths.jsonl` (the org's) and `repos/<name>/agent_hidden_paths.jsonl` are exported and imported with the other settings. They are described in `docs/reference/export-format.md`.

### Tests

- `internal/agenthide`: `TestHidden`, `TestNil`, `TestKey`, `TestClean`.
- `internal/server` `TestAgentHiddenFiles` (fake git): who may set patterns; a pattern that is too long; comments dropped; the audit events; an agent's tree, blobs, raw files, blame, commits and compares; the archive refused to the agent but not to bob; a web edit to a hidden path refused; clearing the patterns gives everything back.
- `internal/authz` `TestAgentHiddenGit` (real gitdb, real `git` and `ssh`): the agent's task token clones over HTTPS, then is refused once the repo has patterns. An agent-trust run's job token is refused the same way. The agent's SSH key fetches, then is refused, and so is ls-remote and push. `Check` answers with `AgentHiddenRefusal` for write as well as read. Alice still clones. An agent's rebase of a pull request whose own commit changes a hidden file is refused, and its merge of `main`, which changes none, goes through. Clearing the patterns lets the agent clone over HTTPS and SSH again.
- `internal/server` `TestAgentHiddenPulls` (fake git): the agent's comment, suggestion and review comment on a hidden file are 404, and its comment on another file and bob's on the hidden one go in; with `.github/` hidden, bob sees the pull request and issue templates and the agent neither, and its issue from the hidden template is refused; the agent's enqueue (approved by bob) of a pull request changing a hidden file is a 403, of another is queued; one it enqueued while nothing was hidden is dropped by the queue's worker with reason `hidden_from_agents` once the file is hidden.
- `internal/server` `TestAgentHiddenAutoMerge`: an agent-trust run's job token can't turn on auto-merge for a pull request changing a hidden file (403); one turned on before the file was hidden doesn't merge and goes off with reason `hidden_from_agents`; on a pull request changing nothing hidden, it merges. The job's permissions were set while its run was trusted, then the run was made an agent's in the database: a real agent run would need an agent task's grant to merge.
- `TestOrgExport`, `TestOrgExportParts` and `TestOrgExportRoundTrip` carry org and repo patterns through.
- `internal/server`, the 00480 gaps (fake git, fake graph): `TestAgentHiddenCounts` (a tree's total, paged and not; `getPull` and `listPulls`' changed files, additions and conflicted paths; a compare's conflicted paths), `TestAgentHiddenLanguages`, `TestAgentHiddenSBOM` (CycloneDX, SPDX, VEX and the licence report), `TestAgentHiddenGraphKeys` (the report's cycles, community top members and labels; a hidden node's read is 404; a node's neighbours), `TestAgentHiddenWiki`, `TestAgentHiddenCI` (an agent-trust run's job token, the agent's own token with its task's run, a person's run; bob; no patterns), `TestAgentHiddenLFS` (the batch API, the object's URL, the REST download, locks), `TestAgentHiddenQueueRun` (an agent-trust run's job token enqueues, the entry is recorded as an agent's with its run, and the worker drops it; bob's entry stays).
- `internal/server`, the 00481 reads: `TestAgentHiddenAdvisories`, `TestAgentHiddenPullLicences` (a dependency only a hidden manifest declares, added at head), `TestAgentHiddenLFS` (`getLfsObject`, the agent's 403 and bob's 200), `TestAgentHiddenChecks` (check runs posted by an agent-trust run's job token, by bob, by the job token and then rewritten by another caller (in SQL: only a check run's creator may update it through the API), and an Actions job's of the agent's task's run; read by bob, the job token and the agent through `getCheckRun` with HTML, `listCommitCheckRuns`, `listCheckRunAnnotations`, `listCommitCheckAnnotations` and `listCheckRunReports`; no patterns).
- `internal/authz` `TestAgentHiddenGit` also has the agent's LFS downloads: its task token's batch over HTTPS and an SSH key's `git-lfs-authenticate` token (`LFSLogin`), 200 before patterns and 403 after.

## Not checked

These are gaps, or things nobody has tried:

- **Commit messages aren't filtered.** A message can name a hidden file.
- **Webhook payloads** list changed files unfiltered. Webhooks go to their configured URL whoever triggered them; an agent that controls a receiver can read them.
- **SSH's message** is only "repository not found". gitdb doesn't pass on a read refusal's reason. A clear message would need a gitdb change.
- **Counts, still.** A community's `size` and `files`, and the graph report's `stats`, count hidden files' nodes. A compare whose file list gitdb truncated takes off only the listed hidden files' additions and deletions. `mergeable` is false when only a hidden file conflicts, with `conflicted_paths` 0; on `compareCommits` that `mergeable` object is all zero, so the answer leaves it out.
- **The SBOM's versions.** A kept dependency's locked versions, checksums and registry may come from a hidden lockfile: the graph doesn't keep which lockfile pinned them. A dependency no manifest declares and no kept one reaches is left out even when its lockfile isn't hidden.
- **`getLanguages` for an agent** sorts files by a copy of gitdb's rules: if gitdb's change, the agent's breakdown can differ from a person's in names, though never by a hidden file. It walks the tree with one gitdb read a directory.
- **Graph keys** not in the graph that was read (a compare's head-only nodes, a dependency graph's) are taken to be visible. Community labels of communities an answer doesn't carry are redacted even when nothing they name is hidden.
- **A check run's title elsewhere.** It is also its commit status's description, and `check_run` events (to webhooks and workflows) carry the title and the start of the summary and text; neither is filtered. A check run's name, conclusion and details URL aren't output and stay.
- **A pull request's licence blocking** counts denied dependencies the agent's answer leaves out, so `blocking` can be true with nothing denied shown.
- **LFS uploads** by an agent aren't refused on such a repo, by decision: it can't push the pointers.
- **Forks.** A fork a person makes into another org carries only that org's patterns, not the source's.
- **Personal orgs** have no org-level patterns, because org permissions leave personal orgs out. Their repos can still have their own.
- **Negation** follows go-git's gitignore rules. They are close to git's but not tried against every case git handles.
- **The policy hook's agent check** only runs when the pusher is the agent. Today agents can't push such a repo at all, so it is a second line, for a push gitdb let in before the NOTIFY reached it.
- Real Managed Agents and WAG-bound agents were not tried. The SQL covers them, and the tests used an agent principal's own token, a task token and a job token. A task token's own run, for CI logs, was not tried: the test gave the agent's own token a task's run.
