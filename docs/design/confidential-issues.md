# Confidential issues

*Design, 2026-12-23. P1 and P2 are on main (migration 00104); P3, confidential comments, is migration 00193 (2026-12-26). Dan decided the same day that it is a flag on an issue, as in GitLab, and that [importers](importers.md) depend on it.*

A confidential issue is an ordinary issue that only some of the repo's readers can see. It is for a security report, a customer's data, or anything else that shouldn't be public while it is being worked on. A comment on an ordinary issue can be confidential too: GitLab calls that an internal note.

## 1. Who sees what

**A new permission, `repo.issues.confidential.read`,** in the built-in `write` role and up. Custom roles can have it without write access, which is how a security team or a support desk gets in.

| | Confidential issue | Confidential comment |
|---|---|---|
| Holds the permission | yes | yes |
| The issue's author | yes | no |
| An assignee | yes | no |
| The comment's author | – | yes |
| Any other reader of the repo | no | no |

- All of them also need `repo.issues.read`: someone removed from a private repo loses their own confidential issues too.
- **To everyone else it doesn't exist.** Its page answers 404, exactly as an unused number does. A gap in the numbers is all there is to notice, and deleted issues leave those too.
- **Tokens and agents** need it spelled out. It isn't part of `issues:read`; it is a scope of its own, `issues:confidential`. An agent has it only when its own token names it, never from the person it acts for, since an injected agent could copy what it reads somewhere public.
- **A narrowed token must name it even for its owner's own reports.** An app with `issues:read` doesn't get them.
- **An assignee must meet the org's single sign-on.** An author needn't: a reporter is often an outsider.

**Setting it:**
- Anyone who may open an issue may open it as confidential. That is how an outsider reports a vulnerability in a public repo.
- Making an open issue confidential takes `repo.issues.triage`, or being its author. It is refused to someone who couldn't see it afterwards, such as a triager whose custom role lacks the new permission. Opening one follows the same rule.
- Making it public takes both `repo.issues.triage` and the new permission, and a confirmation that shows how many comments will become readable. Confidential comments stay confidential.
- A comment's flag is set when it is written, and can't be taken off. It can be deleted and written again.
- Each change is in the timeline and the audit log.

**Pull requests can't be confidential,** nor can they in GitLab. Their branches are readable by everyone who reads the repo, so the flag would be a false promise. The page says so where a confidential issue would be linked to a fix. Fixing in private needs a private fork, which is a later feature.

## 2. The check

One SQL function, `hagane_sees_confidential`, says whether someone may see an issue. `hagane_sees_issue` asks it for the request. An ordinary issue costs what it does today, because the rest is evaluated only when the flag is set.

**Row policies** cover plain reads: `issues`, `issue_comments`, `issue_events`, `reactions`, and through `issues` its labels and assignees. The assignee test runs in a `SECURITY DEFINER` function, since `issue_assignees`' own policy reads `issues` and the two would otherwise recurse.

**Row policies aren't enough.** These read issues past them, on main at 870e3d2e, and each needs the check:

| What | Functions | What would leak |
|---|---|---|
| References | `hagane_ref_links`, `hagane_issue_referrers`, `hagane_set_issue_refs`, `hagane_closing_links` | Titles and states, on other issues' pages |
| Closing | `hagane_close_issues` | That it exists. Someone who can't see it doesn't close it |
| Search | `hagane_search_issues`, and the word index's query in Go | See below |
| Workers' reads | `hagane_search_docs`, `hagane_issues_changed` | Nothing themselves, but they must carry the flag along |
| Webhooks | `hagane_webhook_fanout`, `hagane_webhook_context` | See §3 |

**A test keeps this list honest.** It finds every `SECURITY DEFINER` function whose body names `issues`, `issue_comments` or `issue_events`, and fails when one is in neither the checked list nor a list of exceptions, each with its reason. A second test makes a confidential issue with a unique word in it, calls every read operation in the spec as someone who mustn't see it, and looks for the word.

**Search.** Pages are read again under row policies, so titles are safe today, but the total isn't: `total_count` for a guessed word would say whether a confidential issue has it. So the filter goes inside the query:
- the word index gets the flag, author and assignees, and every query includes them;
- the search by meaning filters its candidates the same way, before counting;
- **confidential comments aren't indexed** in v1, because the index joins an issue's comments into one text.

**Counts.** Open issues, a milestone's progress and a label's use are counted under row policies, so each viewer gets their own numbers. `issues.comments` is a stored count that everyone sees: it counts ordinary comments only. Confidential ones have no stored count; their readers count what the timeline shows them.

## 3. What goes out

- **Events** name the permission it takes to read them (`events.perm`). A confidential issue's events, and a confidential comment's, carry the new permission. The outbox API and the activity feed then need no change. An author without the permission doesn't see their own confidential issue in the feed, which is acceptable.
- **Making one public** shows everything on it, old titles in its timeline included. Its earlier events stay confidential, and so does the text replaced by an edit made in the same change.
- **Making an issue confidential** also raises the permission on its past events, whose payloads hold its title and text. What a webhook or an email has already sent can't be taken back, and the dialog says that.
- **Webhooks** are sent by their creator's permissions, and admins create most of them. Without more, **every existing hook on `issue.*` would start sending confidential issues to outside systems.** So a hook gets a setting, off by default, to receive them. GitLab has the same split. Only someone who holds the permission can turn it on, or change a hook that has it on. A delivery is checked again as it is sent, so one that was queued, or is redelivered, after the issue became confidential fails instead.
- **Actions** never run on a confidential issue or comment. A run's log is readable by everyone who reads the repo.
- **Notifications and email** (collaboration C2, C5) use the same check, when made and again when read or sent. Email about one is always the link-only form, whatever the org has chosen.
- **References** from a confidential issue to an ordinary one appear only to those who can see the source. A person who writes `#12` about a confidential issue in public shows only the number.
- **Attachments** (C4) follow the issue or comment they hang on.

## 4. Data and API

- `issues.confidential` and `issue_comments.confidential`, `boolean NOT NULL DEFAULT false`, with a check that a pull request's is false.
- **The audit log** leaves out a confidential issue's title: its readers, and the systems it is streamed to, aren't the issue's.
- `confidential` on creating and updating an issue, on creating a comment, in both responses, and as a filter on lists and search.
- `webhooks.confidential`, for §3's setting.
- Timeline kinds `made_confidential` and `made_public`; events `issue.made_confidential` and `issue.made_public`.
- **SPA:** a checkbox on the new-issue form and the comment box; a mark that can't be missed on the page, in lists and on the comment; the dialog for making one public.

## 5. Build order

| Slice | What | Exit |
|---|---|---|
| **P1** | The issue flag: permission, scope, `hagane_sees_issue`, policies, the functions of §2, search, events, webhooks, and both tests | The word test finds nothing, in every operation. Built 2026-12-23 |
| **P2** | The SPA, and making one confidential or public | Someone without the permission can report one and follow it; publishing one is confirmed with what it shows. Built 2026-12-23 |
| **P3** | Confidential comments | The word test, with a comment. Built 2026-12-26 (00193) |

P1 is one slice on purpose: the flag mustn't exist on main while something still reads past it. Importing GitLab's issues needs P1, and its internal notes need P3.

**P3 as built (00193).** `issue_comments.confidential`, set when a comment is written and kept by a trigger. `hagane_sees_confidential_comment` decides, for those who hold the permission and the comment's author; the issue's author and assignees aren't among them unless they wrote it. It is used by the comments' and reactions' policies; by references (`hagane_issue_referrers`: a reference from one shows only to those who see it); and by the inbox (`hagane_reads_thread`, for a comment's part). Email of one is link-only (`hagane_email_take`). Search leaves them out, in Postgres and in the word index. Events carry the permission, so webhooks need their setting and Actions never run on one. An agent task isn't started by a mention in one, since its text would become the task's prompt. An import writes GitLab's internal notes as confidential comments, and a sync never makes one public.

**Imports, 2026-12-26.** What is private at a source stays private here. GitLab's confidential issues and epics, and its internal notes, come confidential (M5, 00194 and 00203). GitHub has no confidential issues, but its unpublished security advisories, private vulnerability reports among them, come as confidential issues (00204). Hooks in GitHub's and Gitea's formats, which have no word for confidential, and the Gitea-compatible API are tested against this flag (`TestConfidentialForeignHooks`, `TestGiteaCompatConfidential`): a confidential issue or comment reaches a hook only when it is set to send them, and the API only for a caller who may read them.

**Collaboration's C2** (migration 00103) landed first. It decides who may be told of an issue in one function, `hagane_reads_thread`, which 00104 gives the check.

## 6. Later

- **Security reports** as a flow of their own: built as [security advisories](security-advisories.md), a table of their own rather than this flag. An embargo date, credit and a private fork for the fix are still to come.
- A repo setting that makes new issues confidential unless said otherwise.
