# Files hidden from agents

An org or a repo can name files that agents must not see. People see them as before. This is the Agents row "Hiding chosen files from agents" in the roadmap. It was built on 2026-12-28 in migration 00460.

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

**Answers that change.** These fields were added to say what was left out:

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
| `searchCode` | hidden matches left out, counted in `hidden_matches` |
| `searchCodeSemantic` | nodes in hidden files left out |
| graph reads through `graphRead` (nodes, neighbours, traverse, path, dependents, hubs, communities, community, cycles, source, lookup, rules, compare, impact, upgrade impact, advisories, layout, community links) | records naming a hidden file left out, then records that point at a removed key; a read about a hidden node is 404 |
| `graph-query`, the Markdown graph report, `exportGraph` | 403: their answers are text that can't be filtered |
| `getGraphReport` (JSON), `getGraphNode`, `getPullImpact` | filtered as above; hidden files left out of the impact's input |
| `listPullConflicts` | hidden conflicts left out; `resolvable` is false if any were |
| `getRepoTemplates` | a hidden issue or pull request template is left out |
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
- **LFS.** Objects are fetched by id. An id is only learned from a pointer file, and hidden pointer files are 404 or left out. An agent also can't clone. So LFS downloads by id are not refused separately.

### Export

`agent_hidden_paths.jsonl` (the org's) and `repos/<name>/agent_hidden_paths.jsonl` are exported and imported with the other settings. They are described in `docs/reference/export-format.md`.

### Tests

- `internal/agenthide`: `TestHidden`, `TestNil`, `TestKey`, `TestClean`.
- `internal/server` `TestAgentHiddenFiles` (fake git): who may set patterns; a pattern that is too long; comments dropped; the audit events; an agent's tree, blobs, raw files, blame, commits and compares; the archive refused to the agent but not to bob; a web edit to a hidden path refused; clearing the patterns gives everything back.
- `internal/authz` `TestAgentHiddenGit` (real gitdb, real `git` and `ssh`): the agent's task token clones over HTTPS, then is refused once the repo has patterns. An agent-trust run's job token is refused the same way. The agent's SSH key fetches, then is refused, and so is ls-remote and push. `Check` answers with `AgentHiddenRefusal` for write as well as read. Alice still clones. An agent's rebase of a pull request whose own commit changes a hidden file is refused, and its merge of `main`, which changes none, goes through. Clearing the patterns lets the agent clone over HTTPS and SSH again.
- `TestOrgExport`, `TestOrgExportParts` and `TestOrgExportRoundTrip` carry org and repo patterns through.

## Not checked

These are gaps, or things nobody has tried:

- **Counts aren't adjusted** in `TreeView.total_entries`, a pull request's `changed_files`, or `MergeStatus.conflicted_paths`. An agent can tell that something is missing, which it is told anyway.
- **Commit messages aren't filtered.** A message can name a hidden file.
- **`getLanguages`** counts hidden files.
- **`getGraphSBOM` and `getGraphVEX`** aren't filtered. They list packages, and a hidden manifest's packages show.
- **Graph keys.** A node's symbol key can still appear in an edge when the node itself isn't in the same answer. Community labels aren't filtered.
- **Wiki pages** live in their own git tree, and the repo's patterns don't apply to them.
- **Webhooks and other people's CI.** Webhook payloads list changed files unfiltered. A person's CI logs and artifacts are not filtered either. Only agent-trust runs are kept out.
- **Merges made later.** An agent's `enqueuePull` or auto-merge is merged by Hagane's worker, not in the agent's request, so the merge check above doesn't run. The pull request's diff was already filtered for the agent, but the merge itself goes through.
- **Review comments.** An agent isn't refused when it creates a review comment on a hidden path. It would have to guess the path.
- **A new pull request's body** can be filled from a pull request template that the repo hides.
- **Forks.** A fork a person makes into another org carries only that org's patterns, not the source's.
- **Personal orgs** have no org-level patterns, because org permissions leave personal orgs out. Their repos can still have their own.
- **Negation** follows go-git's gitignore rules. They are close to git's but not tried against every case git handles.
- **SSH's message** is only "repository not found". gitdb doesn't pass on a read refusal's reason. A clear message would need a gitdb change.
- **The policy hook's agent check** only runs when the pusher is the agent. Today agents can't push such a repo at all, so it is a second line, for a push gitdb let in before the NOTIFY reached it.
- **LFS objects** aren't refused by id (see above).
- Real Managed Agents and WAG-bound agents were not tried. The SQL covers them, and the tests used an agent principal's own token, a task token and a job token.
