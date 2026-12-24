# Planning: dependencies, sub-issues, issue types, custom fields and boards

*Design, 2026-12-24. Nothing is built yet. Dan decided the same day that planning comes before agent tasks ([roadmap](../roadmap.md) #6). The questions in §9 are his to answer before PL1 starts.*

Hagane has labels, milestones and issue templates, and nothing else for planning. GitHub has sub-issues, dependencies, issue types, issue fields and Projects. GitLab has work items with types, fields and statuses, and boards. Gitea and Forgejo have dependencies and boards ([gaps](../research/forge-gaps.md)). Anyone moving from those forges expects these, and the [importers](importers.md) will bring the data.

The idea that runs through this design: **one model, not two.** A board isn't a separate store with its own fields, as GitHub's Projects are. It's a saved view over issues, and its columns are the values of a field the issues already have. What someone sees on a board, an agent gets from the API by asking for the same field.

## 1. Relationships

**Sub-issues.** `issues.parent_id`, nullable, pointing at another issue.
- An issue has one parent at most. Depth is limited to 8 and a parent to 100 children, as in GitHub. A trigger refuses a cycle.
- **The parent can be in another repo of the same owner,** as in GitHub. That is how an epic in a planning repo collects work from several code repos. Never across owners.
- A pull request is never a parent or a child. Pull requests are linked to issues by `closes` in `issue_refs` (00102), as they are now.
- The parent shows its children and how many are closed. Closing a parent doesn't close its children, and closing the last child doesn't close the parent (§9.4).

**Dependencies.** A new table `issue_links(source_id, target_id, kind)`, where `kind` is `blocks`. "A blocks B" is one row, and B shows "blocked by A".
- The same owner's repos, the same as for parents. A trigger refuses a cycle.
- An issue is *blocked* while any issue that blocks it is open. That is a filter (`is:blocked`) and a mark in lists. It stops nothing: a blocked issue can still be closed, and the pull request for it can still merge.
- `relates_to` as a second kind is §9.5.

**Who may change them:** `repo.issues.triage` on the repo of the issue being changed (the child, or the one blocked), and `repo.issues.read` on the other. Hagane reads both through `hagane_sees_issue`. **A link to an issue the reader can't see isn't shown, and isn't counted.** A confidential parent doesn't leak its title to a public child's readers. The word test from [confidential issues](confidential-issues.md) is extended to links.

## 2. Issue types

Types belong to an **org**: `issue_types(org_id, name, description, color, position, archived_at)`. A new org gets *Bug*, *Feature* and *Task*, which it can rename or archive. An issue has one type at most: `issues.type_id`.
- Defining types needs a new permission, `org.issue_types.write`, in the org's admin role.
- Setting an issue's type needs `repo.issues.triage`, the same as a label. Whoever opens an issue can pick its type, as with a template.
- An issue template's front matter can name a type.
- Personal repos (§9.2).

**Why not exclusive labels.** `labels.exclusive` already gives "one of these at a time". But labels belong to a repo, and a type has to mean the same thing across every repo of the org. Fields hang off types (§3), and GitHub and GitLab both export types as their own thing.

## 3. Custom fields

Fields belong to an org too: `issue_fields(org_id, name, kind, options, type_ids, position, archived_at)`.
- `kind` is `text`, `number`, `date`, `single_select` or `iteration` (§9.6). This matches what GitHub's issue fields and GitLab's custom fields have in common. Multi-select is left out because labels already do that.
- `type_ids` limits a field to some types. Empty means every type.
- Values: `issue_field_values(issue_id, field_id, text_value, number_value, date_value, option_id)`, with one typed column for each kind. Boards filter, group and sort on them, which jsonb in `repos.properties` would make slow and loose.
- A select option has a name, a color and a position. **An option can close the issue** (`closes_as`: `completed` or `not_planned`). An org's *Status* field is an ordinary single-select field whose options *Done* and *Won't do* close. Moving a card to Done then closes the issue, and closing an issue sets the first such option. This is GitLab's custom statuses and GitHub's preview statuses in one mechanism.
- Defining fields needs `org.issue_fields.write`. Setting a value needs `repo.issues.triage`.
- It is modeled on custom properties (00026), but per org and per issue, and kept separate. A repo's properties are about the repo.

## 4. Boards

`boards(org_id, name, query, group_by, ...)`. A board is a saved search across the org's repos, shown in columns.
- **`query`** is the same language as issue search: `repo:`, `type:`, `label:`, `milestone:`, `assignee:`, `is:blocked`, `parent:`, and `field.<name>:`. A board for one repo is a board whose query says `repo:`.
- **`group_by`** is a single-select field, the type, the assignee or the milestone. Each value is a column, and "none" is the last one. Moving a card sets that value, so the permission is whatever setting it needs.
- **Order within a column** is the board's own: `board_cards(board_id, issue_id, rank)`, a fractional rank so that a move writes one row. Issues the board hasn't ranked yet come last, newest first.
- **A table view** of the same board (columns of fields) is the same API with no grouping. A roadmap view by date is later.
- Reading a board needs only `org.read`. Every card goes through `hagane_sees_issue`, so two people can see the same board with different cards. Creating or editing a board needs a new permission, `org.boards.write`, which members have.
- **Agents' work queues.** An agent asks `listBoardCards(board, column: "Ready")` and moves the card it takes to *In progress*. That needs triage on the issue's repo, which an agent gets through its grants. Nothing in this design is for agents only.

GitHub's draft items (cards that aren't issues) are left out: a draft is an issue in a planning repo.

## 5. Events, webhooks and search

- **Timeline:** `parent_added`, `parent_removed`, `sub_issue_added`, `sub_issue_removed`, `blocked_by_added`, `blocked_by_removed`, `blocking_added`, `blocking_removed`, `typed`, `field_changed`. A change to a link writes to both issues' timelines, and each half is shown only to that issue's readers.
- **Activity and audit:** `issue.parent_changed`, `issue.links_changed`, `issue.typed`, `issue.field_changed`, `issue_type.*`, `issue_field.*` and `board.*`. Every write has its `x-audit` event, and `make policy` checks them.
- **Webhooks:** GitHub's `sub_issues` and `issue_dependencies` events and `issues.typed` in the compatible format. Fields go in the issue's payload as `issue_field_values`, as in GitHub.
- **Search:** in Postgres search and in Bleve (P5), the filters from §4's query, plus `has:parent`, `has:sub-issues` and `-is:blocked`.
- **MCP:** the operations come out of the spec into `mcp/tools.json` as now, with `x-agent` set on reading and moving cards.

## 6. Data and API

About 28 operations, across six specs:
- `spec/paths/issue-relations.yaml`: sub-issues list, add, remove and reorder; links list, add and remove.
- `org-issue-types.yaml` and `org-issue-fields.yaml`: CRUD for each, and options.
- Issue create and update take `type` and `fields`, and lists filter on them.
- `org-boards.yaml`: CRUD, `listBoardCards`, `moveBoardCard`.

RLS on every new table goes through `hagane_sees_issue` or org membership. `CheckRepoPermsSet` already runs after every write in the server tests, and the new permissions go in `spec/permissions.yaml` and both forms of `hagane_effective_*_perms`.

## 7. The SPA

- **The issue page:** a sidebar with type, fields, parent, sub-issues (with a progress bar) and dependencies, and a picker that searches across the owner's repos.
- **The issue list:** columns and filters for type and fields, and a *blocked* mark.
- **Org settings:** pages for types and fields.
- **Boards:** a new page, `/{org}/-/boards/{id}`, with drag-and-drop (no library, as with the rest of the SPA), and its table view.

## 8. Importers

What each forge has, and where it goes:

| Source | Has | Goes to |
|---|---|---|
| GitHub | Sub-issues, dependencies | `parent_id`, `issue_links` |
| GitHub | Issue types, issue fields | Types and fields of the org that receives it, matched by name, with the import's mapping step |
| GitHub | Projects v2 | A board per project. Its fields become org fields, and its Status field becomes the board's grouping |
| GitLab | Tasks and child items | `parent_id` |
| GitLab | Linked items: blocks, relates to | `issue_links` (relates_to waits for §9.5) |
| GitLab | Epics | Issues of type *Epic*, in a repo the person importing chooses, with their issues as children |
| GitLab | Custom fields and statuses, weights, iterations | Fields; statuses as a closing *Status* field |
| GitLab | Issue boards (columns by label) | A board grouped by the label set. A label has to become a select field first, which mapping can do |

Whatever has no home is **counted in the report.** Right now that isn't true: `docs/design/importers.md` says epics and boards are counted, but `ImportReport` has no such fields. That is fixed in PL6, which also adds the records in `internal/importer/records.go` that both forges fill.

## 9. Questions for Dan

1. **Cross-repo parents and dependencies.** I propose the same owner's repos. The alternatives are the same repo only (simpler, as in Gitea) or any repo the person can see (as GitHub has for dependencies).
2. **Personal repos.** Types, fields and boards belong to orgs here. Do personal repos get nothing, the three default types fixed, or user-level types and fields?
3. **Boards as views.** I propose boards as saved searches whose columns are a field, with no fields of a board's own. That means a GitHub project's fields become org fields when it's imported. The alternative is GitHub's model, a project with its own fields and draft items, which costs a second store of values.
4. **Closing.** Should closing the last sub-issue offer to close the parent, close it, or do nothing (as proposed)?
5. **`relates_to`.** Add it in PL1 as a second link kind, or leave it out (GitHub has it in preview, GitLab has it)?
6. **Iterations.** As a field kind in PL3 (GitHub's model), or later, with milestones as the plan for now?

## 10. Build order

| Slice | What | Exit | Needs |
|---|---|---|---|
| **PL1** | Sub-issues and dependencies: tables, triggers, policies, API, events, webhooks, search, and the issue page's part | A child in another repo shows on its parent with the progress count. A cycle is refused. The word test finds nothing with a confidential parent | §9.1, §9.5 |
| **PL2** | Issue types: tables, defaults, permission, templates, filters, settings page | Types are set from a template and filtered in lists and search | §9.2 |
| **PL3** | Custom fields, closing options and Status | Moving to Done closes. Filtering and sorting on a number field use an index | PL2, §9.6 |
| **PL4** | Boards: the API, ranks and moves | An agent takes a card from Ready through MCP | PL3, §9.3 |
| **PL5** | The board page and its table view | Two people see the same board with different cards. A move by drag-and-drop is one write | PL4 |
| **PL6** | Importers: records, GitHub, then GitLab, and the report's counts | A GitHub project arrives as a board, and a GitLab epic as a parent issue | PL4, importers M5 |

PL1 to PL3 can be built in parallel once §9 is answered, apart from PL3 needing PL2's types.

## 11. Later

- Time tracking and estimates (Gitea and GitLab have them): a field kind, or a feature of its own.
- A roadmap view of a board, by date or iteration.
- Automation on boards: setting a field when a pull request opens or merges. Workflows can already do this through the API.
- Weights and burndown charts.
