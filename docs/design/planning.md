# Planning: dependencies, sub-issues, issue types, issue fields and projects

*Design, 2026-12-24. PL1 (relationships, migration 00140), PL2 (issue types and fields, 00141), PL3 (projects' backend and API, 00156), PL4 (the projects SPA), PL7 (importers, 00157) PL5 (issues and projects in the code graph, 00158 and the code graph's 00069) and PL8 (projects linked to repos, and a board's columns edited on it, 00173) are built, and so are a board's swimlanes and a roadmap's groups; §11 says how they differ from this design. Nothing else is built. Dan decided the same day that planning comes before agent tasks ([roadmap](../roadmap.md) #6), and answered every question (§10): GitHub's conventions with links kept to one owner, types and fields for users too, GitHub-style projects that also go into the code graph (private ones filtered per reader), offer to close a parent, `relates_to` now, iterations now.*

Hagane has labels, milestones and issue templates, and nothing else for planning. GitHub has sub-issues, dependencies, issue types, issue fields and Projects. GitLab has work items with types, fields and statuses, and boards. Gitea and Forgejo have dependencies and boards ([gaps](../research/forge-gaps.md)). Anyone moving from those forges expects these, and the [importers](importers.md) will bring the data.

**Hagane follows GitHub's model throughout,** so that the importer and the `/compat` APIs can carry it over as it is. Where Hagane adds something, it says so: projects in the code graph (§6), and the rule that a link nobody may see isn't shown or counted (§1).

**Owners are orgs, and users are orgs too.** Every user has a personal org (00078, `orgs.personal_principal_id`). Types, fields and projects are keyed by `org_id`, and a user's belong to their personal org. A user owns theirs the way an org admin owns an org's, which is what GitHub has done since 2026-11-11.

## 1. Relationships

**Sub-issues.** `issues.parent_id`, nullable, pointing at another issue.
- An issue has one parent at most. As in GitHub, a parent has at most 100 children, depth is at most 8, and the order of children is the parent's own (`sub_issue_rank`). A trigger refuses a cycle.
- **The child can be in any repo of the same owner that the person linking can read** (decided 2026-12-24). GitHub's picker offers other repos, but its docs don't say whether across owners, so Hagane keeps to one owner. The same rule applies to `blocks` and `relates_to`, and a trigger enforces it. A repo moving to another owner drops its links across the new boundary, with a timeline event on each side.
- A pull request is never a parent or a child. Pull requests are linked to issues by `closes` in `issue_refs` (00102), as they are now.
- The parent shows its children, and how many are closed (`sub_issues_summary`, as in GitHub's API).
- **Offer to close.** When the last open child closes, nothing else closes. The parent shows "All N sub-issues are closed" with a *Close* button until someone closes or reopens it. The response to the close says `parent_ready_to_close: {owner, repo, number}`, so an agent closing through MCP is offered it too. The parent's assignees are notified, as participants are for any other event.

**Links.** A new table, `issue_links(source_id, target_id, kind)`:
- `blocks`: "A blocks B" is one row. B shows "blocked by A", and A shows "blocking B". An issue is *blocked* while any issue blocking it is open. That is a filter (`is:blocked`) and a mark in lists. It stops nothing: a blocked issue can still be closed, and its pull request can still merge. A trigger refuses a cycle.
- `relates_to`: symmetric, kept once with the smaller id first, and shown on both issues.

**Who may change them:** `repo.issues.triage` on the repo of the issue being changed (the child, or the one blocked), and `repo.issues.read` on the other. Both are read through `hagane_sees_issue`. **A link to an issue the reader can't see isn't shown, and isn't counted.** That is stricter than GitHub, which shows such links redacted: a confidential parent doesn't leak even its existence to a public child's readers. The word test from [confidential issues](confidential-issues.md) is extended to links and to `sub_issues_summary`.

## 2. Issue types

`issue_types(org_id, name, description, color, position, archived_at)`, at most 25 per owner, as in GitHub. A new owner gets *Bug*, *Feature* and *Task*, which it can rename or archive. An issue has one type at most: `issues.type_id`. If the issue's repo moves to another owner, its type is dropped, unless the new owner has a type of the same name.
- Defining types needs a new permission, `org.issues.types.write` (the spec's lint allows no underscore in a permission's name), which an org's admins have, and a user has in their personal org.
- Setting an issue's type needs `repo.issues.triage`, the same as a label. Whoever opens an issue can pick its type, as with a template, and an issue template's front matter can name one (`type:`, as in GitHub).

## 3. Issue fields

GitHub's issue fields: values that belong to the issue, wherever it is shown. `issue_fields(org_id, name, kind, options, type_ids, position, archived_at)`.
- `kind` is `text`, `number`, `date` or `single_select`, as in GitHub.
- A new owner gets *Priority* (select), *Effort* (number), *Start date* and *Target date*, as in GitHub.
- `type_ids` limits a field to some types. Empty means every type.
- Values go in `issue_field_values(issue_id, field_id, text_value, number_value, date_value, option_id)`, one typed column for each kind, indexed so that lists and projects can filter and sort on them.
- Defining needs `org.issues.fields.write`. Setting a value needs `repo.issues.triage`.
- These are separate from custom properties (00026), which belong to repos and to the enterprise.

## 4. Projects

GitHub's Projects, owned by an org or a user (a user's belong to their personal org), numbered per owner (`/{owner}/-/projects/{n}`).

**Items.** `project_items(project_id, issue_id, draft_title, draft_body, rank, archived_at)`.
- An item is an issue, a pull request or a draft. A draft can be turned into an issue in a repo the person can write to.
- Items can come from any repo the person adding them can read. **A reader of the project sees an item only if they can read its issue,** so two people can see the same project with different items. The hidden ones aren't counted.
- A limit on items per project, set to GitHub's.

**Fields.** A project shows the issue's own data (title, assignees, labels, milestone, repo, type, the issue fields of §3, linked pull requests, parent, sub-issue progress) and fields of its own: `project_fields(project_id, name, kind, options, iteration)`, with values in `project_item_values`.
- Kinds: `text`, `number`, `date`, `single_select` and `iteration`.
- *Status* is a select field every new project has (*Todo*, *In progress*, *Done*), as in GitHub.
- **Iterations** (decided: now): a duration in days or weeks, a start date, and the list of iterations with their titles and breaks between them. As in GitHub, a new iteration field starts with three, and past iterations are shown as *completed*.

**Views.** `project_views(project_id, number, name, layout, filter, group_by, sort_by, column_field, fields, slice_by)`.
- `layout` is `table`, `board` or `roadmap`. A board's columns are the values of a select or iteration field, and moving a card sets that value. A roadmap sets dates or iterations by dragging.
- `filter` is GitHub's project filter language: `status:`, `iteration:@current`, `assignee:@me`, `-label:`, `is:open`, `parent-issue:` and the rest.
- Each view saves its order separately from the field order. Moving a card writes one `rank`.

**Workflows.** The built-in ones are GitHub's:
- an item added sets *Todo*;
- closed sets *Done*;
- a merged pull request sets *Done*;
- reopened sets *In progress*;
- auto-add from a repo by filter;
- auto-archive by filter.

Each one can be turned off. Hagane adds one, *Status sets closed*, off by default: setting an option that is marked closing closes the issue, as GitLab's statuses do.

**Permissions.** Projects are `public` or `private`.
- Roles on a project are `read`, `write` and `admin`, granted to people and teams, as in GitHub.
- An org sets the base role its members have on its projects: none, `read` (Hagane's default) or `write`.
- New permissions: `org.projects.create`, and `project.read`, `project.write` and `project.admin`.
- Changing an item's own fields needs `project.write`. Changing the issue's own data from the project needs what the issue needs (triage on its repo).

**Agents' work queues.** An agent with a grant on a project asks `listProjectItems(view: "Ready")` and moves the item it takes to *In progress*. Nothing is for agents only.

## 5. Events, webhooks and search

- **Timeline:** `parent_added`, `parent_removed`, `sub_issue_added`, `sub_issue_removed`, `blocked_by_added`, `blocked_by_removed`, `blocking_added`, `blocking_removed`, `related_added`, `related_removed`, `typed`, `untyped`, `field_changed`, `added_to_project`, `removed_from_project`, `project_status_changed`. A change to a link writes to both issues' timelines, and each half is shown only to that issue's readers.
- **Activity and audit:** `issue.parent_changed`, `issue.links_changed`, `issue.typed`, `issue.field_changed`, `issue_type.*`, `issue_field.*`, `project.*`, `project_item.*`, `project_field.*` and `project_view.*`. Every write has its `x-audit` event, and `make policy` checks them.
- **Webhooks:** in the GitHub-compatible format, `sub_issues`, `issue_dependencies`, `issues.typed`, `projects_v2` and `projects_v2_item`. Issue fields go in the issue's payload as `issue_field_values`, as in GitHub.
- **Search:** in Postgres and in Bleve (P5), `type:`, `parent-issue:`, `has:sub-issues`, `is:blocked`, `is:blocking`, `project:owner/n` and `field.<name>:`.
- **MCP:** the operations come out of the spec into `mcp/tools.json` as now, with `x-agent` on reading projects and moving items.

## 6. Projects and issues in the code graph

A Hagane addition. **The code graph learns what work touches what code.** An agent can then ask "which open issues touch this function?", "what's blocked around the files in my diff?", or "which iteration's work changed this package?", and a review tier can see that a pull request touches code an open blocking issue is about.

- **Where:** in the graph of the repo's default branch, a synthetic file `.hagane/planning`, the way documents enter through `.codeboard/history` (doc links).
- **Nodes:** `issue` (key `issue:N`; title, state, type, labels, issue fields, and the projects, iterations and status it has), `project`, and `iteration`.
- **Edges:**
  - `child_of`, `blocks` and `relates_to` between issues of the same repo. Edges never cross graphs, so a link to another repo's issue is an attribute that names `owner/repo#N`, as `ExternalRef` names a dependency's symbol.
  - `resolved_by` from an issue to the files and symbols its merged pull requests changed, with a confidence that falls as the change spreads.
  - `in_project` and `in_iteration`.
- **What enters:** a graph's readers are the repo's readers. No confidential issue ever enters. Public projects enter every graph whose repo has items in them. **Private projects of the repo's own org enter too** (decided 2026-12-24). Their `project` and `iteration` nodes, their `in_project` and `in_iteration` edges and the project attributes on issue nodes are filtered for each caller when the graph is read, through `hagane_effective_project_perms`, so a repo reader who can't read the project never sees it. Another owner's private projects never enter. A link to an issue of a less visible repo of the same owner is left out.
- **When:** issue and project changes come through the change log (00099), and the graph worker rewrites `.hagane/planning` only, without rebuilding the code. A merge rewrites the `resolved_by` edges of the issues it closes.
- **Queries:** the graph's query language and MCP tools gain `issues_touching(node)`, `code_of(issue)` and `blocked_near(paths)`.

## 7. Data and API

About 55 operations:
- `spec/paths/issue-relations.yaml`: sub-issues list, add, remove and reprioritize; dependencies list, add and remove; related list, add and remove. These are GitHub's REST paths, and `/compat` serves them too.
- `owner-issue-types.yaml` and `owner-issue-fields.yaml`: CRUD for each, with options, under `/orgs/{org}/` and `/user/` as in GitHub.
- Issue create and update take `type` and `issue_field_values`, and lists filter on them.
- `projects.yaml`: projects, items (with drafts and conversion), fields, iterations, views, workflows and collaborators.

RLS on every new table goes through `hagane_sees_issue`, project roles or org membership. `CheckRepoPermsSet` runs after every write in the server tests as now. The new permissions go in `spec/permissions.yaml` and both forms of `hagane_effective_*_perms`. Project permissions get a function of their own, `hagane_effective_project_perms`, with its set form and the same test.

## 8. The SPA

- **The issue page:** a sidebar with type, fields, projects with their status, parent, sub-issues (with progress, add and reorder), and relationships. A picker searches across the repos the person can read. The banner of §1 is here too.
- **The issue list:** columns and filters for type and fields, and a *blocked* mark.
- **Settings:** pages for types and fields, for an org and for a user.
- **Projects:** `/{owner}/-/projects` and the project page with its three layouts, the view bar, field settings, workflows and access. Drag-and-drop is written without a library, as the rest of the SPA is.

## 9. Importers

What each forge has, and where it goes:

| Source | Has | Goes to |
|---|---|---|
| GitHub | Sub-issues, dependencies | `parent_id`, `issue_links` |
| GitHub | Issue types, issue fields | Types and fields of the receiving owner, matched by name in the import's mapping step |
| GitHub | Projects v2 | Projects as they are: items, fields, iterations, views and workflows |
| GitLab | Tasks and child items | `parent_id` |
| GitLab | Linked items: blocks, relates to | `issue_links` |
| GitLab | Epics | Issues of type *Epic*, in a repo the person importing chooses, with their issues as children |
| GitLab | Custom fields, weights | Issue fields (a weight becomes *Effort*) |
| GitLab | Statuses | A project's *Status*, with *Status sets closed* turned on |
| GitLab | Iterations | An iteration field in a project for the group |
| GitLab | Issue boards (columns by label) | A project with a board view. Its label lists become *Status* options |

Whatever has no home is **counted in the report**, in `left_out` (PL7, §11).

## 10. Questions

Answered by Dan, 2026-12-24:
1. Cross-repo links: follow GitHub (§1).
2. Personal repos: GitHub's model, so users have types and fields (§2, and the owners paragraph above).
3. Projects: GitHub-style, and taken into the code graph (§4, §6).
4. The last sub-issue closing: offer to close the parent (§1).
5. `relates_to`: yes, in PL1.
6. Iterations: now, in projects (§4).

7. Private projects in the graph: yes, the org's own, filtered for each caller when read (§6).
8. Links across owners: no, the same owner only (§1).

Nothing is open.

## 11. Build order

Migration numbers are claimed when a slice starts. PL1 has 00140, PL2 00141, PL3 00156 and PL8 00173.

| Slice | What | Exit | Needs |
|---|---|---|---|
| **PL1** (built) | Relationships: sub-issues, `blocks` and `relates_to`, triggers, policies, API, `/compat`, events, webhooks, search, offer to close, and the issue page's part | A child in another repo of the owner shows on its parent with progress. A cycle, and a link to another owner, are refused. The word test finds nothing with a confidential parent | – |
| **PL2** | Issue types and issue fields for orgs and users: defaults, permissions, templates, filters, settings pages | A type is set from a template, and a number field filters and sorts through its index | – |
| **PL3** (built) | Projects: items and drafts, fields and iterations, views, workflows, permissions, API, events, webhooks | An agent takes an item from Ready through MCP, and *closed sets Done* fires | PL2 |
| **PL4** (built) | The projects SPA: table, board and roadmap | Two people see the same board with different items. A drag is one write | PL3 |
| **PL5** | The code graph: `.hagane/planning`, updates from the change log, `resolved_by`, queries and tools | `issues_touching` finds the issue whose pull request changed a function, and never a confidential one. A repo reader without access to a private project sees none of it | PL1, PL3 |
| **PL6** | GitHub-compatible projects in `/compat` | Only if a tool asks for it. GitHub's Projects API is GraphQL, which Hagane won't serve (decided 2026-12-24) | – |
| **PL8** (built) | Projects linked to repos, many to many, with a repo's Projects tab; a board's columns edited on the board, with limits and hidden columns per view | A repo reader doesn't learn of a private project linked to it. A column renamed on the board keeps its items | PL4 |
| **PL7** | Importers: records, GitHub, then GitLab, and the report's counts | A GitHub project arrives with its views and iterations, and a GitLab epic as a parent issue | PL3, importers M5 |

PL1 and PL2 can be built in parallel. PL6 is likely to stay unbuilt.

**PL1 as built** (2026-12-24). Where it differs from the sections above:
- Twelve operations, in GitHub's paths, in nine files (`spec/paths/repo-issue-sub-issues.yaml` and its neighbours) rather than one.
- The audit events are `issue.parent.updated` and `issue.links.updated`: specgen takes no underscores in them. The outbox's are `issue.parent_changed` (on the child), `issue.sub_issues_changed` (on the parent), `issue.links_changed` (blocks), `issue.related_changed` and `issue.sub_issues_completed`. The last notifies participants, assignees among them.
- An issue may have at most 50 links of each kind, as in GitHub.
- An event, and so a webhook, names the other issue only when it is in the same repo, or in a public repo and not confidential. Otherwise that side gets no event. Links between two private repos send no webhooks.
- Bleve isn't changed. A search with `parent-issue:`, `has:sub-issues`, `is:blocked` or `is:blocking` goes to Postgres, because what it finds depends on who asks.
- `/compat`: Gitea's dependencies and blocks. Gitea has no sub-issues or related issues.
- **Ready to close** counts every sub-issue, those the closer can't see too, and answers with a yes or no only. A pull request merging gives the same notification. A commit pushed to the default branch closes in the worker, which gives none; the banner on the parent still shows.
- **A hidden parent is revealed to the child's triagers.** Adding a sub-issue that already has a parent answers 409 `has_parent`, also when the person can't see that parent, and so tells them one exists. Replacing a parent they can't see is refused the same way.
- An event stored about an issue carries none of its parent, its sub-issue and link counts, or what closes it, as those depend on who reads them.
- Deleting an issue frees its parent and its sub-issues and drops its links. The other issues' timelines say so, naming no issue.
- Changes to sub-issues and links lock, in order, the repos of both issues (shared, so neither moves to another owner meanwhile), then the owner, then the issues.

**PL2 is built** (00141, 18 operations). What it has:
- 25 types and 25 fields an owner at most, and 50 options a field. An org's defaults are made with it, and a user's with their personal org.
- `org.issues.types.write` and `org.issues.fields.write` are the org owner role's, and a user holds them in their own personal org through `user.profile.write`.
- `type` and `issue_field_values` on issues, `type:` and `field.<name>:` in lists and search (a range as `>3` or `1..5`), and `sort=field`. In search, `type:issue`, `type:pr` and `type:pull` keep their old meaning, and `type:` with one of `is:`'s words (`open`, `closed`, `merged` and the rest) is still an error, so issue types of those names can't be searched for with `type:`. Both filters run inside the search's and the list's own query, per issue, scoped and paged with the rest; the search index (Bleve) knows neither, so such a search is Postgres's.
- A value goes when it stops fitting: its issue's type changes, its field's types change, or the repo moves to an owner whose field of that name is for other types. Each leaves a `field_changed` entry with a `reason` (`retyped`, `field_types_changed`, `transferred`), and no outbox event.
- A template's `type:`, the timeline's `typed`, `untyped` and `field_changed`, and the events `issue.typed`, `issue.untyped` and `issue.field_changed`. GitHub-format webhooks get `typed` and `untyped`, and `issue_field_values` in the issue.
- Settings pages for orgs and users, and the issue page's, new issue's and list's parts.

What it hasn't:
- Org-level events when a type or field is defined. The audit log has them.
- A timeline entry when a move to another owner drops a type, or drops a value for want of a same-named field or option.
- Type and values in the issue a comment's webhook carries.

**PL3 as built** (00156, 29 operations). Where it differs from §4 and §5:
- Paths: `/orgs/{org}/projects`, `/users/{login}/projects` and `/user/projects` to list and make; a project's own are under `/projects/{owner}/{project_number}` (items, fields, views, workflows, collaborators, teams), whose resource is the project. `GET /repos/{owner}/{repo}/issues/{number}/projects` gives an issue's projects and its status in each.
- Permissions: `project.read`, `project.write` and `project.admin`, from the project roles read, write and admin. `org.projects.create` is the org member role's; `org.projects.admin` (admin of every project of the org) the owner role's. Scopes `projects:read`, `projects:write` and `projects:admin`. A job's token, and a token kept to some repos, read only public projects.
- The base role (none, read or write) is the project's own, as on GitHub, and read by default. A user's project has none: only the user and those given a role.
- An org's project's maker is its admin. Collaborators are of the project's enterprise; teams of its org.
- Filters are read by the server into terms and matched in SQL (`hagane_project_item_matches`), under the policies: `status:`, any field by name, `is:`, `repo:`, `author:`, `assignee:` (`@me`), `label:`, `milestone:`, `type:`, `parent-issue:`, `has:`/`no:`, `updated:`/`created:` with `@today-2w`, an iteration's `@current`, `@next` and `@previous`, the owner's issue fields, and plain words for the title. A value in quotes may have a comma or colon (`status:"Blocked, waiting"`). A login, repo or issue the reader can't see matches nothing, and `has:parent-issue` holds only of a parent the reader reads; an unknown field or option is 400. Dates are UTC's, for views and workflows alike.
- Lists: `listProjectItems` works out which items the reader reads once for the lot (`hagane_project_items_readable`: `project.read` once, the items' repos in one call to the set form, a confidential issue alone), as the definer, and then reads the page under the policies, whose per-row checks keep their answer for the statement (`hagane_request_project_perms`, `hagane_project_reads_repo`). `total_count` only with `count=true`; `counts_by=<field>` counts the matching items by a single_select's options or an iteration field's iterations, and none, for a board's columns in one call. An item's content has its parent, sub-issues summary, the pull requests that close it and a pull request's reviewers, as getIssue reads them; events don't carry them.
- An item's order is a numeric rank; a view may keep its own (`project_view_ranks`). Moving after an item the mover can't read is 400, as after one that doesn't exist. When two ranks have no room left between them the project's (or view's) are spaced out again, every item's, hidden ones too; a view's then has a rank of its own for every item.
- Workflows are rows of their own, each switchable. One auto_add a project, of one repo of the owner's; its filter is of the issue alone. auto_archive runs hourly in a worker and needs a filter. Status sets closed closes an issue (never a pull request) only as a closing pull request does (`hagane_close_issues`): with `repo.issues.read` and `repo.issues.create` on its repo, as the credential narrows them (a token of `projects:write` and `issues:read` doesn't close), and then for someone who triages it or wrote it; only through updateProjectItem, and a value given when an item is added doesn't close. The close is in the repo's audit log as updateIssue's, beside the item's; a draft converted likewise has createIssue's.
- Workflow changes write the issue's timeline (`project_status_changed`, `added_to_project` with `workflow: true`) and send no events.
- Events: `project.created`, `.edited`, `.closed`, `.reopened`; `project_item.created`, `.edited` (one per field), `.archived`, `.restored`, `.deleted`, `.converted`, `.reordered`. One about an issue's item is read with the issue's permission on its repo and `project.read`, so the project's other readers never learn of it; a draft's and the project's with `project.read`. `events.project_id` carries it. Only a public project's deletion is sent (as the org's, read with `org.read`); a private one's isn't. An item of an issue of another enterprise's public repo sends none.
- Webhooks: GitHub's `projects_v2` and `projects_v2_item`, to org hooks whose creator reads the project (and the issue), checked again at sending. An item names its content by node id only, as GitHub's does. Gitea has no projects.
- Search: `project:owner/N` in issue search, in Postgres.
- Timeline: `added_to_project`, `removed_from_project`, `project_status_changed` and `converted_from_draft`, read only by the project's readers.
- Limits: 50 fields, 50 views, 50,000 items (a deleted issue's not counted), 100 iterations a field. `projects.item_count` is at least the items' count: adding adds to it under the project's row, and only when it passes the limit are they counted again. The refusal doesn't say how many there are. auto_add passes over a full project, and its workflow's `skipped` and `skipped_at`, shown to the project's admins, say so.
- auto_archive's worker goes through the items in id order, a batch after the last, so it asks of each once a run.
- An issue opened from a template in a repo auto_add watches gets the template's labels and assignees: `hagane_apply_issue_template` lets a project's timeline entries be.

What it hasn't:
- The SPA (PL4), and the issue page's projects box.
- Events or webhooks for fields, views and workflows (the audit log has them), or for what workflows do.
- A project's `updated_at` doesn't move when its items do.
- Roadmap dates: a roadmap view names its date fields through `fields`; nothing else is kept for it.
- Status sets closed for pull requests, and when an item is added.
- A list of a user's issue fields that anyone but the user can read: someone else's user-owned project can't name them in a filter.

**PL7 as built** (branch `planning-pl7`, migration 00157):

- A worker phase of its own, `planning`, after `refs` and before `lfs`. Its functions run under the worker's lease and are listed in `confidential_test.go`.
- **GitHub, wired and tested end to end** (`TestImportPlanning`, `TestImportPlanningNoProjects`, against `githubtest`):
  - Sub-issues in their order, and *blocked by*, over REST (`sub_issues`, `dependencies/blocked_by`). They are read only for an issue whose summary says it has some, or that has imported ones here to clear.
  - Issue types and issue fields over REST, matched to the owner's by name (and kind). Missing ones are made while the owner has room (25 each), and a select field gets the options it lacks, up to 50. That takes what it takes in the API, of whoever started the import: `org.issues.types.write` to make a type, `org.issues.fields.write` to make a field or add an option. Without it the owner's stay as they are, and the report counts what didn't come. A value whose field has no name is named from the org's field list.
  - Projects v2 over GraphQL, with paging. A project is found from the repo's linked projects, and from its items' issues and pull requests (by node). Of the latter, only the repo owner's come: anyone may put a public issue in a project of their own, and that is no part of the repo; the report counts those left. An owner gets at most 100 projects from a host. A project is made once for the owner and host: a later import into the same owner from the same host finds the one an earlier import made, by its id there. It is made **private, with base role none**, and its maker is whoever started the import, who must hold `org.projects.create` and still be of the org; otherwise the report counts it, and the rest comes. Its fields (iterations too), views and workflows come as they are, a select field with 50 options at most, and a view's grouping or sorting by a field that didn't come is dropped. Its items come with their values. A project GitHub refuses to show is counted, and the rest comes. Only a refusal of a project held by an issue is let through as a missing one; any other refusal stops the query, so a token without the projects permission reads as "project, no permission". A listing GitHub gives as null (items, or an item's values) is unknown, not empty: nothing here is taken away for it.
  - **What the App reads.** With `organization_projects: read` the App reads the org's private projects, which whoever starts the import may not see on GitHub. Hagane can't tell who they are there, so it can't check. That is why an imported project is private here, with base role none: only its maker (the starter) and the org's owners see it until someone shares it. Starting an import already takes `org.imports.write`, an owner's permission by default.
  - An issue in another repo is linked when it is here, of the import's owner (same import, or an earlier import into the same owner from the same host, found by what that import brought, not by number alone), and the import's starter may read it, confidential ones included. To change it (as a sub-issue's child, or either side of a link) they must also triage its repo, which isn't archived, as the API asks. The import's repos that aren't open yet (importing, or imported and not finished) are exempt, since only the import writes them; one that is open is anyone's repo and gets the same checks. Both are checked when the ref is read and again when a waiting one is written. When the other repo of the same import hasn't been through its planning yet, the ref waits (`import_pending`) and is written when that repo's planning runs; after that it isn't here. A repo's waiting refs are dropped when its planning starts again, and read afresh. When the repo they wait for fails or is cancelled, they are counted as not here and dropped, so a later try never writes what the source may no longer have. An issue that can't be linked is counted, and nothing of it is kept: not its title, and not a draft in its place. One the starter can't read is counted as one that isn't here, with the same reason, so the report doesn't tell that it exists (`TestImportPlanningConfidential`). An item GitHub redacts is counted as hidden.
  - The same-owner rule holds through the 00140 triggers. A batch of relations takes the owner's relations lock first, then each pair's repos (`hagane_lock_issue_pair`) before any issue row, as the API does. A deadlock with someone changing a repo meanwhile (Postgres's 40P01) is tried again, twice, and then the phase's usual retry takes over. A refused relation is counted, not written.
  - **What people do here stands.** The import keeps what it made: sub-issues (`import_sub_issues`), links (`import_links`), the type and values it set (`import_issue_marks`), project items and views. A sync undoes only those, and only where the starter may still change both sides. A relation that is there already and isn't the import's (a person's, or another import's) is never claimed. A parent set here, by a person or another import, is never replaced (counted as "another parent"). What the import made and a person took away (a sub-issue, a link) is kept as removed by triggers on `issues` and `issue_links`, and isn't made again (counted). A type or value someone changed here since the import last set it is left (counted). An item someone added to an imported project, and values of a field made here, are left. A project, field, view or item the import made and someone deleted here isn't made again; the report says so for projects and items.
  - **Where the source wins.** An imported project's title, description, closed state and workflows, an imported field's name, options and iterations, an imported view, and an imported item's values of the import's own fields, are the source's at each sync. A field renamed here, or given options here, is set back to the source's. Change them here after the import is finished, or make your own view.
  - A sync rewrites only what changed. Fields taken off a project there stay here.
  - The App asks for `organization_projects: read`. An App installed without it, or a token that can't read projects, imports everything else, and the report counts "project, no permission".
  - GraphQL's point cost is GitHub's to count: its answers carry the GraphQL bucket's `X-RateLimit-Remaining`, and the client waits for the reset at 0, as for REST. A project's items are read 100 a page, at most 600 pages, and a cursor that comes back stops it.
- **A user's project** there (not an org's) comes when it is linked to the repo, which takes the repo's admin, into the import's org, private, like the rest. The report counts them in `personal_projects`, and the import page says so. Putting it in the person's own org instead would need to know who they are here, which an import can't tell safely, so it doesn't.
- **Confidentiality** is tested both ways. An issue the starter can't read leaves no trace in the report, the project, events or timelines. An issue confidential here is hidden from a reader of its repo and project in its parent's sub-issues, in what it blocks, in the project's items and their count, and under filters. A sync makes an issue as confidential as its source has it (00131's rule), so for GitHub a sync makes public again one marked confidential here while the import is open.
- **The report** gains `sub_issues`, `issue_links`, `issue_types`, `issue_fields`, `field_values`, `projects` and `project_items`, each an `ImportCount` that may say `waiting`. It also gains `left_out`: what has no home, by kind and reason. GitHub's workflows other than the four built-in ones, fields of kinds Hagane hasn't (tracks, tracked by), and layouts it hasn't are counted there.
- **GitLab: records and mapping only, unit tested, not wired** (`internal/importer/gitlab/planning.go`, `internal/server/import_gitlab_planning.go`). GraphQL work-item widgets give the hierarchy, linked items, weight, iteration, status and custom fields. REST gives group epics and their issues, and boards. Tasks and child items become sub-issues. Linked items become links. Weight becomes *Effort*. Custom fields become issue fields, and a multi-select is counted. Statuses and the main iteration cadence become one project (Status sets closed on for done and canceled). A board becomes a project with a board view, its label lists the Status options between Open and Closed. `Epics` maps epics to issues of type *Epic* with their children, but nothing picks a repo or numbers for them yet. `gitlabRepo` implements the planning methods. Its refs are by iid and project path, and the import says which issue here each is from the numbers it gave (`import_numbers`), as `hagane_import_lookup` does, for its own repo, the import's others and an earlier import's. Its project ids name the repo's path, so two repos don't share one. GitLab's import (M5) isn't wired into the worker, so none of this runs.
- The import page shows the counts in its "brought" line, what waits for another repo, and `left_out`, a line for each kind and reason.
- Not done: project views' ranks and roadmap dates aren't brought. No events or timeline entries are written.

**PL5 as built** (Hagane 00158, code graph 00069, 3 operations). Where it differs from §6:
- The file: `.hagane/planning`, in the default branch's graph only. Nodes `issue` (`issue:N`), `project` (`project:owner/N`) and `iteration` (`iteration:owner/N/id`). Edges `child_of`, `blocks`, `relates_to` (once, from the smaller number), `in_project`, `in_iteration` and `resolved_by`. A link to another repo's issue is an attribute (`owner/repo#N`), as is a parent there.
- What enters: at most 5,000 issues, never a confidential or deleted one. Projects that are public, or of the repo's own org, with the issue's status there and its iterations; archived items don't. Another owner's private project never enters. A link's other end enters only in the same repo, or in a public repo when it isn't confidential (PL1's rule), so a private repo's link to another private repo is left out.
- `resolved_by`: from an issue to the files and declarations its merged, closing pull requests changed, the newest three, through the merge commit's diff with its first parent. A changed line is placed in its innermost declaration. Confidence is 90 for a change of one file, then 80, 70, 50 and 30, and 20 past 50 files. At most 100 targets an issue. A rebased or fast-forwarded pull request's diff is its last commit's only. A merge commit's change (its paths, and at most 5,000 changed lines) is read from gitdb once and kept in `graph_merge_changes`, keyed by repo and commit; a merged commit never changes. A rewrite reads at most 1,000 new diffs, eight at a time, and holds at most 2 million lines. An issue whose merges it didn't read keeps the `resolved_by` edges it had, so a partial rewrite takes nothing away, and the rest is queued 30 seconds later. After 50 partial rewrites in a row it logs a warning, and the rest waits for the repo's next change.
- Only a rewrite writes the file, never a build. An ingest may not write `.hagane/planning` or a planning key, and a full ingest leaves the file be, so a build can't put back what a rewrite took out. A rewrite writes only what changed: nodes whose content differs, edges that went, came or changed. It adds no commit row, state version, change log entry or embedding job, so nothing changes when nothing did, and planning leaves no trace in a graph's history.
- When: the graph queue follows `issue.*`, `label.*`, `project_item.*`, `repo.*`, `project.*` and pull request merges, closes, reopens and edits into `graph_planning`. An issue event also queues the repos whose issues link to that issue or are its parent or sub-issues. A repo event queues the repos linked to any of its issues, so a named `owner/repo#N` goes once it is confidential or its repo private. A build of the default branch, a change of the default branch, and a repo's deletion (with its linked repos) queue one too. Restoring a repo queues it with its linked repos. The planning rewrites have three workers of their own, apart from the builds, each on another repo. A rewrite skips a branch's graph with no planning to take out, waits at most 5 seconds for a graph a build holds, and then tries again 10 seconds later, not counted as a failure. A graph with no head loses its file.
- A failed rewrite is tried again with backoff, at most an hour apart, and never given up; after six failures in a row it logs an error each time. When any part of a rewrite fails (reading the planning, placing the changes, listing or writing a graph), it takes the repo's planning files out, with a context of its own, rather than leave a stale one. A failure in one graph doesn't stop the others being written.
- Branches: only the default branch's graph has the file. A rewrite removes it from every other branch's graph, and a read of any other branch is granted none of it, so an old default branch shows nothing even before the rewrite.
- Who reads it, in one place: `graphsvc.read` grants every read of a branch's graph, and only a read of the default branch gets planning grants. Without `repo.issues.read` on the repo, a read sees nothing of the file. With it, it sees the projects `hagane_graph_readable_projects` names: those with the repo's items on which the request holds `project.read`. A failure reads none. The code graph database enforces this as row policies (00069: `app.planning_repos` and `app.read_projects`), so every read (find, neighbours, traversals, paths, queries, exports, reports) is filtered, not only the new ones. A traversal from a planning node never follows `in_project` or `in_iteration`, because traversals run outside the policies. A traversal leaves out the nodes the caller can't see before it applies its limit. One that can't read the planning follows only the code's edge kinds: those named less the planning's, or, with none named, every kind it sees. A directed path that crosses a hidden node is searched for again without the planning's edges; as they are written today, none can. The issue nodes' project attributes are read only by the planning reads, which drop the projects the caller can't read.
- Analytics leave the file out: degrees, communities, hubs, stats, embeddings, the change log, branch diffs, and exports unless synthetic files are asked for.
- Operations: `listGraphIssuesTouching` (issues_touching, `GET /repos/{owner}/{repo}/graph/nodes/{key}/issues`), `getGraphIssueCode` (code_of, `GET …/graph/issues/{number}/code`) and `listGraphBlockedNear` (blocked_near, `GET …/graph/blocked-near?path=`). Each is `repo.contents.read`, both surfaces, agent allow, no audit, and an MCP tool. Parents reach up to 8 levels through `child_of`; `via` names the sub-issue whose work it was. blocked_near is open issues, blocked or blocking, whose own or sub-issues' work changed the paths.

What it hasn't:
- An issue made confidential, or deleted, leaves at the next rewrite, seconds later, not in the same transaction.
- An org's rename sends no event, so another repo's planning file names its issues by the old login until that repo's next rewrite.
- A traversal with no edge kinds named, by a caller who can't read the planning, lists the graph's edge kinds first, which reads all its edges.
- A rewrite waiting for a graph a build holds isn't a failure, so it doesn't take the planning out: a confidential issue leaves once the build lets go.
- Renaming a project field, an option or an iteration, and what workflows do, send no events, so the graph shows the old names until the next event of the repo or the next build.
- The graph's free-text query language is unchanged; the three operations are the planning queries.
- The SPA shows none of it.

**PL4 as built** (2026-12-24, the SPA only, no API change). Where it differs from §8:
- Pages: `/{owner}/-/projects` (open and closed, and New project for an org's members or the user on their own), `/{owner}/-/projects/{n}/views/{v}`, and `/{owner}/-/projects/{n}/settings` with general, fields, workflows and access. The org page has a Projects tab, and a user's profile a link.
- Each board column, and each table group by a select or iteration field, pages on its own `listProjectItems` with the column's term (`<field id>:<option id>`, or `no:<field id>`) beside the view. One more call with `counts_by` counts every column, and a view's slices the same way; a layout of one lane asks its first page for `count=true`. A table grouped by anything else groups the rows loaded, and counts a group only once every row is loaded.
- A move is one `updateProjectItem`: the column's value, and `move` with the view and `after` the item above where it lands (none for the top). A sorted view, or a filter not yet saved, moves between columns but keeps its order.
- Dragging is the browser's own drag and drop for rows and cards, and pointer events for roadmap bars. With a keyboard, Space or Enter picks up, the arrow keys move, Space or Enter drops, and Escape puts it back; a live region says where it is.
- The filter applies as typed, without the view (so in the project's order) until saved. The view's other settings are saved as they are chosen, by those who write; readers only filter.
- A roadmap's dates are the first two date fields among the view's `fields` (a project's, or an issue field's, which is written to the issue), else its iteration field. Without dates an item gets a "Set" button.
- Iteration settings send the whole list, the completed ones too, and warn of any left out. A break is a gap before an iteration; adding or taking one out moves the iterations after it.
- The issue page's sidebar lists its projects with their Status (`listIssueProjects`), changes the Status, and adds it to an open project of the repo's owner, or the viewer's own, that they may write to.
- The issue's parent, sub-issue progress, linked pull requests and reviewers are columns, from the item's content; the API doesn't sort by them, so the sort menu leaves them out.
- auto_add's `skipped` shows in the workflow settings, with when it last passed an issue over.
- Not tried in a browser: the PL4 session had none. Its API calls were tried with curl against `make serve`.

What it hasn't:
- Counts on table groups other than by a select or iteration field, until every row is loaded.

**Editing an item's issue in place, as built** (2027-01-02, no migration, one response field). As on GitHub, an issue's or pull request's title, assignees, labels and milestone are edited from the project, not only on the issue's page:
- `ProjectItemContent.viewer_can` (`edit`, `triage`) is what the reader may change of the issue itself, as `getIssue`'s `viewer_can` says on its repo: `edit` (the title) for whoever triages it, or for its author while it isn't locked; `triage` (labels, assignees, milestone, issue fields) for `repo.issues.triage`; both need `repo.issues.create` and the repo not archived. It is worked out from `hagane_request_repo_perms` once a repo a page, so what the credential narrows is narrowed here too. It depends on the repo, never on the project: a project's writer who can't triage the repo sees these read-only, and a project's reader who can triages from it. Only items whose issue the reader reads are listed at all, so it says nothing of the others, and a confidential issue shows no more than before.
- The writes are the issue's own operations, as its page makes them: `updateIssue` for the title and the milestone, `addIssueLabels` and `removeIssueLabel`, `addIssueAssignees` and `removeIssueAssignee`, each under its own `x-permission`. No operation is new. Pull requests take the same ones, at their number, so they are edited too. After each write the item is read again (`getProjectItem`); one the reader no longer sees (taken off a confidential issue they read only as its assignee) leaves the layout.
- The table: a title cell has an edit button (faded until hovered or focused, so the keyboard reaches it) that opens a text box, set on Enter or on leaving it; the assignees, labels and milestone cells are buttons, as a field's are, that open a login box with unassign buttons, the repo's labels as checkboxes, or its open milestones (a closed one it has shows as not open). Escape or Done ends it and gives the focus back. Issue fields' cells now follow `viewer_can.triage` too, instead of the project's write.
- A board card's menu, and a table row's, open the item's details, which have an Issue (or Pull request) section with the same four editors, or what they are when the reader may not change them. The card and the row change as soon as the write is read back.
- A closed project shows them read-only, as it does its own fields.
- Live (LD1): the issue's triggers already woke a project's followers for its title and milestone (`issues`), its labels and its assignees; `TestProjectsLive` now checks all four.
- Not tried in a browser: the session had none to spare (the dev server's port was another session's). Checked by `vue-tsc`, the unit tests, and the API tests.

**PL8 as built** (migration 00173, 5 operations). Dan asked for it on 2026-12-24: projects reached from repos, many to many, and a proper left-to-right board with editable columns.
- `project_repos` links a project to repos of its own owner, as GitHub's `linkProjectV2ToRepository`: at most 100 a project. `linkProjectRepo` (PUT, idempotent: only a new link emits) needs `project.admin`, and `repo.settings.write` on the repo, in the handler and again in RLS; agents may not. Either side alone takes a link away (Dan, 2026-12-25): `unlinkProjectRepo` for the project's admins, and `unlinkRepoProject` (DELETE `/repos/{owner}/{repo}/projects/{project_number}`, `repo.settings.write`) for the repo's, through `hagane_project_repo_unlink`, which reads past the policies. A project admin names a repo they can't read by its id, and a repo admin a project they can't read by its number; then the answer is 204 whether it was linked or not, so nothing is learnt. `listProjectRepos` (`project.read`) lists the linked repos you can read; `listRepoProjects` (`repo.metadata.read`, open, closed or all) lists the linked projects you can read, so a repo reader learns of no private project, by name or by count. No permission is new and no role gains one.
- A trigger refuses a link to another owner's repo (`project_repos_owner`). Deleting a project, or deleting or transferring a repo, removes its links.
- `createOrgProject` and `createUserProject` take `repository`: it is checked before the project is made and linked after, so a refusal makes nothing. Adding an issue to a project doesn't link its repo.
- Events `project.repo_linked` and `project.repo_unlinked`, with the repo's id, so a repo's webhooks and feed see them (event perm `repo.metadata.read`, plus `project.read`). GitHub has no such webhook, so its format leaves them out.
- The code graph: a repo's linked projects are project nodes of it, with `linked: true`, even with none of its issues on them (a private one only for the repo's own owner, as before); a link or an unlink, and every change to a linked project, queues the repo.
- The GitHub importer links a project to the repos the source links it to, when the repo is the import's owner's and live, through `hagane_import_project_link`, and only when whoever started the import administers the project (one an earlier import made may not be theirs) and has `repo.settings.write` of their own on the repo; else the report counts it left out.
- A new project starts with a view named Board, by Status, and then Table.
- A view has `column_limits` (option or iteration id, or `none` for "No &lt;field&gt;", to a limit 1..10000) and `hidden_columns`. Keys not of the board's field are refused (400 `invalid_column`). They are kept with `columns_field`, the field they were set for: a board now of another field (its column field changed, by a person or an import, or the Status it fell back to deleted) reads them as none, and a key whose column has gone is never shown or applied. A trigger takes out the ids of options and iterations that are gone, and a view's save holds its board's field, so an option deleted meanwhile waits for it. The fallback to Status is case aside, as the code graph's is.
- A project field has a `version`, raised by a trigger at every change of its name, options or iterations, whoever writes it. `updateProjectField` takes `expected_version`, and holds the field `FOR UPDATE`: a whole list read before another's change is refused, 409 `field_changed`, rather than undoing it.
- The SPA: the board's columns are 320px, side by side and scrolling across, as tall as the window, each scrolling down under its header. Over a limit the count reads "5 / 4" in the attention colour; nothing is refused. A writer's header has a menu (rename, colour and description; limit; move left or right; hide from this view; delete, which asks and gives the count), a "+" column at the right adds an option, and a header drags onto another to take its place. "No Status" doesn't move. Every change to the options is one `updateProjectField` with the whole list, ids kept, so items keep their values, and with `expected_version`. On a 409 the board reads the field again and makes the one change (add, rename, recolour, move or delete) on that, by option id; when it no longer fits (the column is gone, or the name now clashes) it shows the field as it is and says so. An iteration field's columns have limit and hide, and a link to iteration settings. Hidden columns are shown again from the view's settings.
- A repo has a Projects tab: open and closed, Link a project (one of the owner's you administer) and New project (linked as made) for those who change the repo's settings. Project settings have Linked repositories, and the project's header shows the linked repos.
- Tried in headless Chrome at 1440 and 900 wide: adding, renaming, moving and hiding columns, and a column over its limit.

What it hasn't:
- Deleting or transferring a repo removes its links without an unlink event, and a deleted project's graph node stays until the repo's next rewrite.
- An import adds links but never takes one away on a later sync.
- Moving a column header with the keyboard: the menu's Move left and Move right do it instead.

**Swimlanes as built** (2027-01-02, the SPA only: no migration, no API change). A board's and a roadmap's grouping, as GitHub's "Swimlanes" and roadmap "Group by", from the view's `group_by`, which the API already kept for every layout and the GitHub importer already read from `groupByFields`.
- The view's settings offer Swimlanes on a board and Group by on a roadmap, of the same fields as a table's groups; a board's own column field isn't offered, and is read as none.
- A board with swimlanes is a grid: the column headers on top, held there as the board scrolls, then each lane's header across every column (fold, name, count) and a row of its cells. A column stays one strip across the lanes, and its count, and its limit (PL8), are of the whole column, across every lane: one `counts_by` call by the column field. Folding is the person's own, for as long as the page is open.
- Lanes by a single select or iteration field: each cell pages on its own `listProjectItems`, with the lane's term and the column's together (`<lane field>:<option> <column field>:<option>`, `no:` for none), 20 at a time, and counts itself on its first page; one more `counts_by` call, by the lane field, counts the lanes. No API change: terms were already ANDed. A board of L lanes and C columns makes L×C + 2 calls.
- Lanes by anything else (assignees, labels, milestone, repository, type, a number or date field, an issue field): the columns page as without lanes, and the cards loaded are put in lanes by what they read, as a table's groups are, in the values' order with "No <field>" last. Those counts show once a column has no more to load, and a column's "Show more" is under its last lane. A lane stays until the board is read again, so that moving a lane's last card out doesn't renumber the lanes under the move.
- Moving a card to another lane, by dragging or with the keyboard (up from a cell's top and down from its end go to the same column of the next open lane), sets the lane's field in the same `updateProjectItem` as the column's value and the place. A lane of what isn't the project's to set (assignees and the issue's other columns, and issue fields) refuses it: the board says so above it, a cell of another lane is marked and takes no drop, and the keyboard says why. Moves between columns within a lane still work there.
- A card added in a cell gets the lane's value too, when the project sets it.
- A roadmap's rows are in groups likewise: by a select or iteration field each group pages on its own query, else the rows loaded are grouped; each group folds. A bar moves in time, not between groups.
- A value that clears (a move to "No <field>") is now left out of the write, not sent as `null`: the API's description gives `SetProjectItemValue.value` no type, so its request check refuses a `null` (400 "Value is not nullable"), which made every move into a "No Status" column fail; a value left out clears the same. The description wants a type (or the check a nullable any) so that `null` is taken as it says.
- Tried in headless Chromium at 1440 wide against a server of its own: lanes by a select field, a number field and assignees; keyboard moves across lanes and columns, written as one call; a lane of assignees refusing; a drop by the browser's drag events (synthetic: Playwright's mouse drag performs no HTML drop); a roadmap grouped by a select field.

What it hasn't:
- Dragging a lane to reorder the lanes (GitHub's follows the field's options, as here).
- Folded lanes kept between visits, and a roadmap's bars dragged between groups.
- Touch dragging of cards, which the browser's drag and drop doesn't do.

## 12. Later

- Time tracking (Gitea and GitLab have it).
- Charts of a project (GitHub's insights): burn-up by iteration.
- Status updates on a project (GitHub's), and a project's README.
- Templates for projects, copied with their fields and views.
