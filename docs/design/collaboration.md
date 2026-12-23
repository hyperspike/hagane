# Collaboration: references, mentions, notifications, templates, attachments, email

*Design, 2026-12-23. C1 (00102, `internal/refs`, `internal/server/issue_refs.go`), C2 (00103, `internal/server/notifications.go`), C3 (00105, `internal/templates`, `internal/server/templates.go`), C4 (00106, `internal/server/attachments.go`) and C5 (00107, `internal/mail`, `internal/server/email.go`) are built. It fills the "Collaboration" row of the [gap document](../research/gitea-forgejo-gaps.md). Behaviour follows the [inventory](../research/inventory/issues.md) except where this says otherwise.*

## 1. Decisions

- **One parser.** `internal/refs` reads a Markdown body and returns its references, closing keywords and mentions. It walks goldmark's AST, so nothing inside code or an existing link counts. Links in rendered bodies, cross-references, closing and notifications all use it.
- **Every derived thing is checked against its reader, when it is read.** A cross-reference, a notification, its title and an email are shown or sent only if the recipient can read the source at that moment. A reference to something you can't read looks exactly like a reference to something that doesn't exist: plain text.
- **Mentioning gives no access.** Someone who can't read the repo isn't notified, and the author isn't told.
- **Notifications come from the outbox,** through a worker with its own cursor, as webhooks and Actions do. A request never waits for its fan-out.
- **Titles and excerpts are read live,** as in the [activity feed](activity.md), so deleted text doesn't live on in an inbox. Email can't be recalled; §6 deals with that.

## 2. References and closing keywords (C1)

**Syntax:** `#12`, `!12`, `owner/repo#12`, this server's own issue and pull request URLs, `@login` and `@org/team`. Closing: `close[sd]`, `fix(es|ed)` and `resolve[sd]`, in any case, with an optional colon, right before a reference.

References are read from issue and pull request bodies, comments, reviews and line comments. A pending review's are recorded when it is submitted, since until then only its author may know of it. Only a pull request's body closes. Text written before 00102 has no references until it is edited.

**Storage:** `issue_refs` has the source (an issue or pull request, and the comment if it was one), the target, who wrote it, whether it closes, and when. A row is written only if the author can read the target. Editing the source replaces its rows; deleting it removes them.

**The target's timeline** gains a `referenced` entry, read from `issue_refs` rather than copied into `issue_events`: the author of a reference may have no write access to the target, and each viewer must be able to read the source.

**Closing** happens when a pull request merges into the default branch, from its description and its commits' messages, and when a commit is pushed to the default branch.
- It is authorized **when it closes, as whoever merges or pushes**: they need `repo.issues.triage` on the target's repo, or to be the issue's author. Otherwise the reference stays and nothing closes. The pull request's author needn't be able to close it, but must have been able to read it, or there is no reference.
- A merge, and an auto-merge, close with the limits of the credential used. The queue and a push close with the person's own permissions: Hagane doesn't keep the credential of either.
- A pull request's **description** can close another repo's issue, by the same test there, but not one in another enterprise. That issue's timeline doesn't name the pull request, whose repo its readers may not be able to see.
- A **commit message** closes only its own repo's issues. Whoever merges sees what the description closes, listed on the page, but not what each commit says. At most a push's or a merge's newest 250 commits are read.
- A push that creates the default branch, or that Hagane made itself, closes nothing.
- A failure to close never fails the merge.
- `reopen` keywords are not supported. GitHub has none, and they surprise people.

**A pull request lists what it will close,** and an issue lists the open pull requests that would close it.

## 3. Notifications and mentions (C2)

**An inbox thread is one row per person and issue or pull request,** moved to the top by new activity. It has a reason, unread or read, and done.

| Reason | When |
|---|---|
| `mention`, `team_mention` | You, or a team you're in or that is above yours, are named |
| `review_requested` | You or such a team are asked for a review |
| `assigned` | You're assigned |
| `author`, `participating` | Something happens on a thread you opened, or commented on, reviewed or are assigned to |
| `subscribed` | You subscribed to the thread |
| `watching` | You watch the repo |

- **Who isn't notified:** whoever did it, anyone who can't read it, and anyone who has muted the thread.
- **While a thread is unread it keeps its most personal reason,** in the table's order, however much happens after.
- **Which events notify:** comments, reviews, closing, reopening, merging, assignment, review requests and mentions. Not label, milestone or title edits, and not pushes.
- **An edit notifies only those it newly mentions.**
- **Subscriptions:** a thread is subscribed or muted. A repo is `participating` (the default, decided 2026-12-23), `watching` or `ignored`. A direct mention unmutes nothing. A thread you subscribed to is heard of even in a repo you ignore.
- **Teams:** only a team of the repo's own org can be mentioned, only by a person or bot of the repo's enterprise, and only the people in it (not bots or agents) are told.
- **An agent's news goes to its person too:** what happens on a thread your agent opened reaches you, and so does what the agent itself does there.
- **Agents:** an agent has an inbox, read over the API and MCP, but gets only mentions, assignments and review requests. A bot is the same. A post's mentions stop at 20 people and teams, and an agent's team mentions notify no one: an injected agent mustn't be able to page a company.

**Who may read what** is one function, `hagane_reads_thread`, asked for each recipient as a notification is made. The inbox is then read under RLS, with the limits of the credential used, so a thread you can no longer read vanishes from it and from the count.

**The worker** tells people and moves its cursor in one statement, so a crash or a second server tells nobody twice. It starts from the moment it is first run: nothing earlier is notified.

**API:** `/user/notifications` (list, unread count, mark read, mark done) and `/repos/{owner}/{repo}/subscription` and `/issues/{number}/subscription`. Rows are visible only to their owner through RLS. Marking takes the time you had seen, so what came since stays unread. It is a write, so it declares `x-audit`, as every write must: opening an unread thread's page writes an audit record.

**SPA:** a bell with an unread count, polled on focus and each minute like the activity feed; an inbox page; subscribe and mute in the sidebar; and completion for `@` and `#` in composers. `@` completion lists only people who can read the repo, and nobody to someone outside its enterprise.

## 4. Templates (C3)

- Read from the default branch, in the first of `.hagane`, `.forgejo`, `.gitea`, `.github`, the root and `docs` that has them.
- **Issues:** Markdown with front matter (`name`, `about`, `title`, `labels`, `assignees`), YAML forms (`markdown`, `input`, `textarea`, `dropdown`, `checkboxes`), and `config.yml` (`blank_issues_enabled`, `contact_links`).
- **Pull requests:** `PULL_REQUEST_TEMPLATE.md`, filled into the description.
- A form's answers become a Markdown body in the SPA. The server parses and validates the template and returns it as data (`GET /repos/{owner}/{repo}/templates`). A form's Markdown is HTML only with `render=html`, sanitized as a comment's is.
- **Reading them needs `repo.contents.read`,** as they are files of the repo. Someone who can only read issues gets the blank form.
- A template's labels are applied even when the author can't triage, because someone with push access chose them. Its assignees are too, if they can read the repo. `createIssue` takes the template's file name and reads the template itself, so a caller can't name labels of their own this way; what the repo lacks is left out. On a confidential issue, only assignees who can read those anyway are set, since being assigned would let them see it. The body isn't checked against the form.
- **`blank_issues_enabled: false` hides the blank form** from those who can't triage. The API still takes any issue.
- A broken template is listed with its error, not hidden. A broken `config.yml` is ignored, and its error shown.
- **Not in v1:** several pull request templates, and GitLab's `.gitlab/issue_templates`.

## 5. Attachments (C4)

- **Upload** to a repo (`POST /repos/{owner}/{repo}/attachments`), then link from a text: `/attachments/{id}`, which the renderer points at the repo's download. A rename doesn't break it. Bytes go to the blob store (`HAGANE_BLOB_URL`), and without one the feature is off.
- **Who may read one:** whoever can read a text that links to it, checked on every request by the row-security policies of that issue, comment or review. So a confidential issue's files are as confidential as it is, and a pending review's are its author's. There are no secret URLs. This is stricter than GitHub was for years, where an attachment's URL was enough.
- **Before it is linked,** only its uploader can read it, and it is deleted after 24 hours. An edit or a deletion that removes the last link starts the same 24 hours.
- **Linking shares nothing new:** naming an attachment you can't read, or another repo's, doesn't link it.
- **Serving:** the user-content domain doesn't exist yet, so attachments come from the forge's own origin, with raw files' headers (`sandbox`, `nosniff`). Only PNG, JPEG, GIF and WebP, checked by their bytes, are shown inline. Everything else, SVG and HTML included, is a download.
- **Limits:** 25 MiB a file, 10 to a text, and 1 GiB a repo (`HAGANE_ATTACHMENT_QUOTA`). Uploads at the same moment can go slightly over the quota.
- Uploads are audited. A repo's purge takes its attachments, and a legal hold on the repo or the uploader keeps them.
- **Not in v1:** removing a photo's metadata, such as where it was taken, and thumbnails.

## 6. Email (C5)

- **Last, because it only delivers what C2 decides.** An email is another way to receive an inbox thread, with the same rules.
- **Transport:** SMTP (`HAGANE_SMTP_URL`, from `HAGANE_EMAIL_FROM`), and off when unset. TLS is required unless the URL says `?tls=off`. No provider APIs.
- **Addresses** come from the identity provider: SCIM, which we store, and otherwise OIDC's `email` as of the last sign-in, when `email_verified` is true. An org that requires a sign-in provider mails only the address that provider gives. Entra doesn't send `email_verified`, so its people get mail only where SCIM gives the address. People can't type one in, so mail about private code can't be pointed at a personal account.
- **One message for a person and thread,** plain text, saying each thing that happened. A server that is down is tried again for about a day; an address it refuses is dropped.
- **Permission is checked again just before sending,** after a two-minute delay that also batches quick edits and drops anything read meanwhile.
- **Content** is an org setting: `link` (who, where and why, with no title or text), the default, or `full` (the title and the text), which an org's owners can turn on (decided 2026-12-23). The change is audited. A confidential issue's mail is always `link`, whatever the setting, including one made confidential after the mail was queued.
- **Preferences:** by reason. Mentions, assignments and review requests are on by default; the rest are off.
- `List-Unsubscribe` mutes the thread in one click with a link whose random token, one for each person and thread, can do only that. Opening the link asks first, since mail scanners open links. Threading headers keep a conversation together.
- **Not in v1:** replying by email. It is a way to write to the forge with no sign-in.

## 7. Build order

| Slice | What | Depends on |
|---|---|---|
| **C1** | References, links, closing keywords | – |
| **C2** | Mentions, inbox, subscriptions, completion | C1's parser |
| **C3** | Issue and pull request templates | – |
| **C4** | Attachments | The blob store |
| **C5** | Email | C2, stored OIDC addresses |

Each slice includes its API, SPA and tests, and lands on its own.
