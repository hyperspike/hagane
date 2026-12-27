# Chat: threads on work, channels, direct messages and agents (design, 2026-12-25)

*Proposed by Dan, 2026-12-25. Decided: the first version has all four kinds of conversation, it is built after [agent tasks](agent-tasks.md) T3–T5, and messages are kept as comments are, with retention an org can set. No questions open. CH1, CH2, CH3, CH6 and attachments outside threads built.*

No other forge has chat. GitHub has Discussions, which are asynchronous, and GitLab no longer bundles Mattermost. What Hagane can do that a chat product can't is hold the conversation where the work is, under the same permissions, and let people talk to the agents doing the work.

## What there is today

- **Comments** on issues and pull requests. A deleted one is soft-deleted (`deleted_at`, `deleted_by`); an edit keeps no history.
- **Attachments** (C4, [collaboration](collaboration.md) §5): uploaded to a repo, readable by whoever can read a text that links to them, images inline and everything else a download.
- **The inbox** (C2): one thread per person and issue or pull request. It holds nothing else, which already blocks telling a token's owner of a decision ([token policy](token-policy.md)).
- **Following as it's written:** `streamJobLogs` holds a request open and sends newline-delimited JSON. A write sends `NOTIFY`, one listener per process wakes the streams, and each read is its own short transaction as the caller, so a stream holds no database connection while it waits and stops when the caller may no longer read.
- **Legal holds** on an enterprise, org, repo or user, and purges that respect them.
- **Agent tasks** start from an assignment, a mention, a label or the API. A mention on a task's pull request makes a follow-up. Agents can't start tasks, and budgets hold or end them.

## Decided

- **Four kinds of conversation**, all in the first version (Dan, 2026-12-25):
  - a **thread** on an issue, a pull request or an agent task;
  - a **channel** of an org or a team, open or private;
  - a **direct message** between two to nine people of one enterprise;
  - **agents** taking part in threads and channels.
- **After agent tasks T3–T5**, so agents are in the first version.
- **Kept as comments are by default:** until deleted, with legal hold, audit and export. An org can set a retention period instead, and a legal hold beats it.

## Rules

- **A conversation's readers are decided when it is read,** as everything else in Hagane is. A thread is readable by whoever can read its issue, pull request or task, so a confidential issue's thread is as confidential as the issue. Losing access to the object loses the thread, history included.
- **Chat is not the record.** Decisions belong in the issue or pull request. A message, or a run of them, can be copied into a comment by anyone who may comment, with links back. Closing keywords in chat close nothing.
- **Mentioning gives no access,** as in C2.
- **No end-to-end encryption.** It would hide messages from legal hold, export and agents, which are why chat is in the forge at all.
- **No presence and no typing indicators.** They say when someone is working, which an enterprise's people may not want known, and they cost a write a keystroke. Read markers are kept, and are visible only to their owner.

## The model

`conversations`:

| Column | Meaning |
|---|---|
| `kind` | `thread`, `channel` or `direct` |
| `enterprise_id`, `org_id` | The owner. A direct conversation has no org |
| `issue_id`, `agent_task_id` | A thread's subject: an issue (pull requests are issues) or an agent task |
| `team_id` | A team's channel |
| `name`, `topic` | A channel's |
| `private` | A channel that only its members can read |
| `repo_id` | A channel's default repo, for starting agent tasks; a thread's repo |
| `archived_at` | An archived channel can be read, not written |

`conversation_members` holds a channel's or a direct conversation's people, their role (`member` or `admin`) and their read marker. A thread has no members: its readers are its subject's. Following a thread, or muting it, is the issue's inbox subscription.

`chat_messages`:

| Column | Meaning |
|---|---|
| `conversation_id`, `author_id`, `on_behalf_of` | As a comment's, so an agent's message names its person |
| `body` | Markdown, 1 to 16,384 characters, rendered and sanitized as a comment's |
| `reply_to` | A message this answers, shown as a quote. Replies aren't nested threads |
| `pos` | A sequence for the conversation, and for following |
| `created_at`, `edited_at`, `deleted_at`, `deleted_by` | As a comment's |

**Edits keep history** in `chat_message_edits`, unlike comments: a message is short and edited often, and eDiscovery asks what was said before. Readers see that a message was edited and what it said, as GitHub shows a comment's edits. A deletion removes the text from readers at once; the row and its history stay for legal hold and retention.

**Reactions** are a row per person, emoji and message, as comments' would be.

## Who may do what

| Kind | Read | Write | Manage |
|---|---|---|---|
| Thread on an issue or pull request | Who can read the issue (`hagane_reads_thread`) | Who can comment on it; a locked issue's thread is locked too | Who can triage: delete others' messages, lock |
| Thread on an agent task | Who can read the task | Who can comment on its issue, or with `repo.agenttasks.write` | As the issue's; the task's requester too |
| Open channel of an org | The org's members | The org's members | Channel admins; the org's owners |
| Open channel of a team | The team's members, nested teams included | Its members | Channel admins; the team's maintainers; the org's owners |
| Private channel | Its members | Its members | Channel admins; the org's owners can archive and delete it, not read it |
| Direct | Its members | Its members, while each other member hasn't blocked them | No one; each member can leave |

- **New operations:** `org.channels.create` (members, by default) and `org.channels.admin` (owners), signed off by Dan (2026-12-25).
- **Repo collaborators who aren't in the org** see only threads on what they can read. No org channels, and no direct messages unless an org owner lets them.
- **Bots** write where their role lets them, through the API. **Agents** follow the rules in [Agents](#agents).
- **Blocking:** a person can block another in the same enterprise. The blocked person can't start a direct conversation with them or add them to one, and the blocker doesn't see their messages in direct conversations. Blocking was a later item in the roadmap; direct messages bring it forward.
- **Every write is audited,** as comments are. The record names the conversation and message, not the text.

## Following live

Two ways in, one feed behind them:

- **The SPA: one websocket per tab,** `GET /api/ui/sync`, served by Hagane's own Go code. It is the **sync hub**, which [live documents](live-documents.md) reuse later. Chat sends events down it; the client sends only subscriptions and acknowledgements up it, never messages.
  - Signed in by the session cookie, with the `Origin` checked. A socket lasts at most an hour, then the client reconnects from its last cursor.
  - A socket's subscriptions are checked when made, again on every authorization change (`NOTIFY hagane_authz`, already sent), and every event is read as the caller under row security before it is sent.
  - Frames up are at most 4 KiB, and a socket that sends too many is closed. A replica's sockets are counted in a metric, and a drain on shutdown tells clients to reconnect elsewhere.
- **API clients, agents and MCP:** `GET /user/chat/stream?cursor=`, held open as `streamJobLogs` does: newline-delimited events, a keepalive every 15 seconds, and an end after 10 minutes, when the client follows again from the last cursor. Plain HTTP is simpler for scripts and for an agent's job than a websocket.
- **Events:** `message` (new, edited or deleted), `read` (your marker moved on another device), `membership` (you joined or left, or a conversation was archived). Each is read again as the caller, under row security, before it is sent.
- **Which conversations:** the channels and direct conversations you're in, and the threads you have open. The client names its open threads (at most 20) with `thread=`.
- **Waking:** a message write sends `NOTIFY hagane_chat, '<conversation id>'`. One listener per process wakes the streams following that conversation, and each stream reads again every 30 seconds in case a notice was missed. This is the same feed as job logs, and works across replicas. Valkey pub/sub can replace `NOTIFY` later, through the switch in the [caching design](caching.md).
- **Writes are ordinary REST calls,** over either way in, so audit, rate limits and `x-permission` apply unchanged, and MCP gets every operation. The socket carries no writes in chat; live documents add edits to it, under their own rules.

## Attachments

- **C4's attachments gain a second owner:** a conversation, beside a repo. Uploading to a channel or direct conversation needs the right to write in it; a thread's attachments belong to its issue's repo, as a comment's do.
- **The rule is unchanged:** whoever can read a message that links to an attachment can read it, checked on every request. Nobody else can, and there are no secret URLs.
- **Unchanged too:** 25 MiB a file, 10 to a message, images inline (PNG, JPEG, GIF and WebP, checked by their bytes), everything else a download with raw files' headers, and unlinked files deleted after 24 hours.
- **Quotas:** a thread's count toward its repo's, a channel's toward its org's (`HAGANE_CHAT_ATTACHMENT_QUOTA`, 10 GiB by default), and a direct conversation's toward each uploader's (1 GiB).
- **Pasting** an image or dropping a file in the composer uploads it, as in comments.
- **Not in v1:** previews of documents, thumbnails, and scanning files for malware. A scanner hook is a later item that comments' attachments need too.

## Inbox and email

- **The inbox gains subjects:** a thread is about an issue or pull request, as today, or about a channel or direct conversation. This is the change token policy also needs.
- **Reasons:** a mention in a channel, `mention`, as today; a message in a direct conversation, `direct`; a message in a thread you follow, `participating` or `subscribed`, as for comments. Ordinary channel traffic isn't an inbox entry: it shows as unread in the chat list.
- **Channel mentions:** `@here` and `@channel` notify a channel's members, and only a channel admin may use them in a channel of more than 50 people. An agent's message can't use them.
- **Email,** through C5: mentions and direct messages after the same two-minute delay, dropped if read meanwhile. A direct message's mail is always `link`, whatever the org's setting, since no org owns it.
- **Muting** a channel or direct conversation stops its inbox entries and mail, except direct mentions.

## Notifications and invitations through chat

**Chat is a third way to hear of things,** beside the inbox and email, chosen by each person in their settings. Nothing is delivered through chat unless they choose it.

- **Your Hagane conversation:** each person has one direct conversation with Hagane itself, at the top of their chat list. What they route to chat appears there as messages.
- **It is a view of the inbox, not a copy.** Each message is an inbox thread, its title and excerpt read live and checked against the reader, as the inbox is. So a thread you can no longer read vanishes from it, nothing goes stale, and it adds nothing to retention or legal hold. Marking one read or done in chat marks the inbox thread, and the other way round.
- **Actions in place:** a review request links to the pull request, an assignment to the issue, a held agent task offers raising its cap to those who may, and an invitation offers accept and decline. Each is the same audited call as the API's.
- **Which ones go to chat** is chosen per reason (mention, direct, review requested, assigned, participating, subscribed, watching, agent task, invitation, access), as email already is. The defaults are inbox only, plus email for mentions, direct messages and review requests, as today.
- **An org can't push** its announcements into people's Hagane conversation. Announcements are a channel's job.

**Invitations.** Hagane has no invitation system: people come to orgs through the identity provider and SCIM, and owners add collaborators directly. Chat adds invitations where they are needed:

- **To a private channel:** a channel admin invites someone of the org; they accept or decline. Open channels need no invitation: anyone may join, and an admin may add people.
- **To a direct conversation:** starting one with someone who doesn't share an org with you sends an invitation first, which they accept or decline. People who share an org can message each other at once, unless their settings say otherwise.
- **Announcements, not invitations:** being added to an org, a team or a repo, or given an agent's management, is told to the person as an inbox thread with reason `access`, so it can go to chat or email like anything else.
- An invitation lasts 14 days. It is audited when sent, accepted, declined or withdrawn. Declining tells the inviter only that it wasn't accepted. A blocked person's invitations are dropped unseen.

## Your settings

Chat's settings are a section of your own settings page (00124), and each is also in the API (`/user/chat-settings`) for MCP and scripts:

- **Where each reason goes:** inbox, email and chat, any of them, per reason. The inbox can't be turned off: it is what the others are views of.
- **Who may message you directly:** people who share an org with you (the default), anyone in your enterprise, or nobody, with invitations from the rest. Agents and bots never can.
- **Invitations:** ask each time (the default), or accept private channels of your own orgs at once.
- **Email for chat:** mentions and direct messages, on by default; a quiet period before mail (two minutes by default, up to an hour).
- **Muted and blocked:** the conversations you muted and the people you blocked, to undo either.
- **Composing:** Enter sends, or Ctrl+Enter sends; whether images show inline or as links.
- **Chat off for you:** hides chat from your screens. Threads on work stay readable on their issues, and messages to you still arrive.


## Agents

Agents take part through [agent tasks](agent-tasks.md). They don't sit in chat between tasks.

- **Every agent task has a thread,** made with the task. On a task with an issue, it is the issue's thread too: one conversation, not two.
- **The agent posts progress there** with its task token: what it's doing, what it found, and a link when it opens a pull request. The token's scope gains `chat.write`, limited to its task's thread. An agent's messages are marked as an agent's and name its person.
- **People steer the agent there.** While a task runs, the agent follows its thread with the stream, using its task token. Messages from those who could have started the task (`repo.agenttasks.write`) reach the agent as instructions. Others' messages are shown to people but marked to the agent as not from its requesters, so a reader of a public repo can't steer it.
- **Mentioning an agent starts a task,** as a comment's mention does:
  - in an issue's or pull request's thread, with the same rules: the first agent mentioned, by someone with `repo.agenttasks.write`, and a follow-up on the agent's own pull request;
  - in a channel, on the channel's default repo, which a channel admin sets. A channel with none starts no task and says why;
  - never in a direct conversation. Agents aren't members of direct conversations in v1.
- **Budgets in the thread:** a task held for budget says so in its thread, with the cap it hit. Whoever may raise it (the org's owners, or the agent's manager for the agent's own budget) can raise this task's cap there. It is the same audited call as the API's.
- **Agents start nothing by chatting:** an agent's message that mentions an agent starts no task, as in comments. Its mentions stop at 20 people, its team mentions notify no one, and it can't use `@here` or `@channel`.
- **Agents read only what their task can.** A task's token reads its own thread, not channels or other threads, unless the task was started from a channel. Then it reads that channel's last 50 messages before the mention, as its prompt.

## Retention, legal hold and export

- **By default, messages are kept** until their author or a moderator deletes them, as comments are. Deleted text stays in the database until a retention rule or a purge removes it.
- **An org can set retention** (`PUT /orgs/{org}/chat-retention`), separately for channels and threads: keep forever (the default), or delete messages, their edits and their attachments after 1 to 3,650 days. Direct conversations follow the enterprise's setting, since no org owns them. Changing a setting is audited, and it applies to what exists already.
- **A legal hold beats retention:** a hold on the enterprise, the org, the repo or any member of a conversation keeps its messages, edits and attachments, deleted ones included.
- **A worker deletes what has expired,** in batches, and audits each batch by conversation and count.
- **Org export** ([roadmap](../roadmap.md) #12) includes the org's channels and threads. An enterprise's owners can export direct conversations for a legal hold, with a reason, audited. Nobody reads direct conversations in the app who isn't in them.
- **A user's purge** removes their messages, unless a legal hold keeps them.

## API

| Operation | Permission |
|---|---|
| List my conversations, with unread counts | Signed in |
| Create a channel; change its name, topic, privacy, default repo; archive | `org.channels.create`; channel admin |
| Add and remove channel members | Channel admin; anyone may join an open channel |
| Start a direct conversation; leave it | Signed in, same enterprise, not blocked |
| A conversation's messages, by page and cursor | Read |
| Post, edit, delete a message; react | Write; edit and delete your own; moderators delete anyone's |
| Copy messages into a comment | Write in the conversation and comment on the issue |
| Move my read marker | Read |
| Follow (`/user/chat/stream`) | Read, per conversation |
| Block and unblock a person | Signed in |
| Invite to a private channel; withdraw | Channel admin |
| Accept or decline an invitation | Its invitee |
| Your chat settings | Signed in, your own |
| Retention settings; turning chat off for an org | Org owner; enterprise owner for direct conversations' retention |

Every write declares `x-audit` and goes through the rate limits per principal. Chat writes get their own bucket, so a busy channel doesn't spend a person's API budget.

## Build order

Each slice includes its API, SPA and tests, and lands on its own. Migration numbers are claimed with the other sessions when building starts.

| Slice | What | Depends on |
|---|---|---|
| **CH1** | Conversations, messages, edits and reactions; threads on issues and pull requests; the sync hub (websocket) and the stream; attachments owned by conversations; the org's on and off switch; the chat section of your settings; the thread beside the timeline in the SPA | – |
| **CH2** | Org and team channels: open and private, members, admins, invitations, archiving, moderation; the chat list in the SPA | CH1 |
| **CH3** | Direct conversations, invitations to them, who may message you, and blocking | CH1 |
| **CH4** | Inbox subjects beyond issues; chat mentions and direct messages in the inbox and email; `@here` and `@channel`; your Hagane conversation, routing each reason to inbox, email or chat, and `access` announcements | CH1; also unblocks telling a token's owner |
| **CH5** | Agents: a task's thread, posting and steering with the task token, mentions that start tasks in threads and channels, raising a budget from the thread | CH1, CH2; agent tasks T3 and T4 |
| **CH6** | Retention settings, the expiry worker, legal holds; chat in the org export and the enterprise's export of direct conversations | CH1–CH3; org export (#12) for the export half |

CH1 is the core. CH2 and CH3 can be built side by side. CH5 is what makes chat Hagane's rather than anyone's. CH6 must land before an enterprise turns chat on.

## CH1 as built

- **A thread's id is its issue's.** The thread exists as soon as the issue does: reading it writes nothing, and its row is made with the first message. `GET …/issues/{number}/chat` gives the id to follow.
- **Cursors are per conversation.** Every change to a conversation's messages takes the conversation's row lock before it takes its number from `chat_seq`, so one conversation's numbers commit in order. A cursor holds one number per conversation followed, and nothing committed late is skipped. A read marker is sent when its position changes, not by number.
- **The stream** is `GET /user/chat/stream?conversation=…` (at most 20, given by id, threads only in CH1). It reads again every 5 seconds as well as on `NOTIFY`, as a job log's stream does.
- **The socket** follows up to 50 conversations, takes frames of at most 4 KiB and at most 20 in 10 seconds, lasts an hour, and looks the session up again every minute. Each read is as the caller under row security, so a conversation the caller can no longer read goes quiet at once. Metrics and a drain on shutdown are left for later.
- **Writes** use commenting's permission (`repo.issues.create`, or `repo.pulls.create` on a pull request). In a locked issue only triagers can write. Deleting another person's message needs `repo.issues.triage`. Deleted messages keep their text for retention and holds, and readers see neither it nor its edits. Nothing in CH1 removes a message for good.
- **"Quote in a comment"** (`POST …/chat/copy`) makes a comment quoting messages, each linked to `#chat-<pos>` on the issue's page.
- **The org's switch** needs `org.channels.admin`, which owners hold. Its scope is `org:chat`.
- **Your settings:** Enter sends, images inline, and hiding chat, at `/user/chat/settings`.
- **Attachments** link from a thread's messages as from comments (`attachment_links.chat_message_id`). Uploading is still per repo. Channels and direct conversations as owners come with CH2 and CH3.

## CH2 as built

- **Conversations by id.** Every kind is reached at `/conversations/{id}` (a thread's id is still its issue's): its messages, edits, reactions and read marker, as the issue-path endpoints do for threads. `GET /user/conversations` lists the conversations you're a member of, most recently active first, with what you haven't read. Threads aren't listed: they're on their issues.
- **New permissions, both `self`:** `chat.read` and `chat.write`, in new scopes `chat:read` and `chat:write`; `chat:write` also grants `org.channels.create`. A token's scopes still narrow inside a conversation: a thread needs the issue's permissions too. `org.channels.create` is in the org member role, as signed off.
- **Decided by kind in the database:** `hagane_chat_reads`, `hagane_chat_access` (nothing, `write` or `moderate`) and `hagane_chat_manages` branch on the kind; CH3 adds `direct` to each. The writes of 00169 take any conversation, check `hagane_chat_access`, and lock the conversation's row before numbering, as before.
- **Who reads a channel:** a person or bot of the org (a member, or of one of its teams), with the org's sign-in, address and token policy met, while its chat is on. A team's channel is the team's, nested teams included. A private one is its members'. Repo collaborators outside the org, agents (until CH5) and other enterprises see none. A deleted channel is read by nobody; its messages stay for retention and holds.
- **Who manages:** its admins (while they read it), its team's maintainers, and the org's owners (`org.channels.admin`). Managers rename it, set its topic and default repo, archive and unarchive it, delete it, and moderate (delete others' messages). Only a channel's own admins make it private or open and invite to a private one, so an owner can archive or delete a private channel but never read it, nor invite or add themselves.
- **Membership:** anyone who reads an open channel joins it (`PUT …/members/{your login}`); its managers add people of the org and set roles. A private channel takes people only by invitation (14 days; one pending per person; declining shows the inviter only "not accepted"), accepted while the invitee is still of the org and the channel isn't archived. Anyone leaves.
- **Archived** channels are read, not written, and take nobody new. **Chat off** hides the org's channels from everyone, its owners included.
- **Every write is audited** as `conversation:<id>`, naming messages, members and invitations, never text.
- **Messages in channels render** without a repo: no issue links or repo-relative paths, and no attachments yet. Channels as attachments' owners (their quota, uploading) are still to do.
- **The SPA:** `/chat` lists your conversations with unread counts, your invitations, an org's channels to join, and making a channel; `/chat/{id}` shows a channel with its settings, members and invitations. Its messages are the same component as an issue's thread (`ChatMessages.vue`).

## CH3 as built

- **A direct conversation** is kind `direct`, with no org: its enterprise owns it, and only its members (`conversation_members`) read it, an enterprise's owners and the org's owners included. `hagane_chat_reads`, `hagane_chat_access` and `hagane_chat_manages` gain a `direct` branch (00185): members read; they write while no other member has blocked them; nobody moderates or manages one. The generic `/conversations/{id}` endpoints read and write it, and the stream follows it.
- **Who takes part:** people (principals of kind `user`) of the enterprise who are a member of one of its orgs or teams, or one of its enterprise members. Agents and bots never do. A repo collaborator outside the orgs takes part only while an org whose repo they collaborate on lets them (`outside_collaborators_direct` on `PUT /orgs/{org}/chat`, `org.channels.admin`, off by default); turned off again, they stop reading the conversations they had, as everything in Hagane is decided when it is read.
- **Starting** (`POST /user/conversations`) names one to eight others. Each joins at once when their setting lets the starter in, and is invited otherwise. The same people again, counting those still invited, give the conversation they already have (200, not 201), whoever starts it; starting one you were invited to joins it. One at a time per set of people, so the same set isn't made twice.
- **Who may message you** (`direct_from` in `/user/chat/settings`): people who share an org with you (`orgs`, the default), anyone of your enterprise, or `nobody`. It decides between joining at once and an invitation, as the design says ("with invitations from the rest"): nobody of the enterprise is refused outright except across a block.
- **Adding** (`POST /user/conversations/{id}/people`) is any member who may write, by the same rule; the person reads the history once in. At most nine people, counting those invited. Nobody is added who has blocked, or was blocked by, any member.
- **Invitations** are `chat_invitations` rows, 14 days long: `GET /user/chat/invitations/direct` lists yours with who is in each, `PUT …/{id}` accepts or declines (the invitee only), `DELETE …/{id}` withdraws (the inviter only). A conversation's members see its pending ones. CH2's `GET /user/chat/invitations` lists them too, and its accept and decline answer them by these rules (00185 sends a direct invitation in `hagane_chat_answer_invitation` to `hagane_chat_direct_answer`); the direct list adds who is in each conversation.
- **Blocking** (`GET /user/blocks`, `PUT` and `DELETE /user/blocks/{login}`) is of a person of your enterprise. Neither of you can start a direct conversation with the other or add the other to one; a refusal reads as any other (403, never "blocked"). The pending invitations between you are dropped: the blocked person's as declined, which tells them only that it wasn't accepted. They can't write in the direct conversations you share, and their messages there are hidden from you by row security (`chat_messages_read`), in pages, the stream, replies, edits and reactions. Unread counts still count them. Threads and channels are unchanged.
- **Leaving** (`DELETE /user/conversations/{id}/membership`) is each member's; nobody removes anyone. `conversation_departures` remembers who was in it, so a legal hold on a former member can keep it. When the last member leaves, its pending invitations are withdrawn and the conversation stays for retention and holds.
- **For CH6:** `hagane_chat_people(c)` is everyone who is or was of a conversation (members, those who left, those invited, and its authors); a hold on any of them is "a hold on any member".
- **Audit:** `chat.direct.started`, `.added`, `.answered`, `.withdrawn`, `.left`, naming the conversation; `user.block.added` and `.removed`, naming the person.
- **The SPA:** `/chat` lists your conversations (direct ones named by their people), your invitations, and starting one; a profile has Message and Block; your chat settings have who may message you and the people you blocked; an org's chat settings have the outside collaborators' switch. They are folded into CH2's chat list and conversation page.
- **Not yet:** attachments in direct conversations (uploads are still per repo, so a direct conversation's messages link none), the `membership` stream event, and the enterprise's sign-in policy for people who are of no org.

## CH6 as built

Retention, the expiry worker, legal holds and purges (00186). The export half waits: see the last point.

- **The org's retention** is `GET`/`PUT /orgs/{org}/chat-retention`, a number of days or null (for ever, the default) for its channels and for its threads, 1 to 3,650. It needs `org.channels.admin`, the owners', as the org's switch does. Changing it is audited (`org.chat.retention.updated`, with what it was).
- **The enterprise's retention for direct conversations** is `GET`/`PUT /enterprises/{enterprise}/chat-retention`, under `enterprise.retention.read` and `enterprise.retention.write`, the permissions of the enterprise's other retention. No new permission. Audited as `enterprise.chat.retention.updated`.
- **Counted from when a message was written**, not from its deletion or its last edit. Deleted messages are deleted with the rest; their text is never kept longer than the conversation's setting.
- **The expiry worker** (`RunChatExpiry`, every 10 minutes; `ExpireChat` for tests) deletes rows, not text: a message goes with its edits, reactions and attachment links. An attachment nothing else links to is then unlinked, and expires after its 24 hours as any does. It works an enterprise at a time under the enterprise's hold lock, so a hold placed meanwhile waits for it and then counts, in batches of 500, and audits each conversation's batch as `chat.expired` by Hagane (`system`, operation `retention`) with the count, how many had been deleted, the setting and the cut-off. A setting applies to what exists already at the next round.
- **A hold keeps a whole conversation:** one on its enterprise, its org or its repo (`hagane_hold_covers`, which also follows a repo transferred away from a held org), or on anyone who is or was of it: its members, those who left, those invited, its authors and those an agent wrote for (CH3's `hagane_chat_people`, each through `hagane_principal_held`, which also covers a held org's bots and agents). That is `hagane_chat_conversation_held(c)`, so a hold on a member who never wrote keeps the conversation too.
- **A deleted message's attachments stay linked while its conversation is held,** hidden with it, so the hold keeps them; CH1 unlinked them at once. Once the hold is released the worker unlinks them, and they expire as usual.
- **A user's purge** (00024's `hagane_purge_principal`, replaced) deletes their messages and reactions, except in conversations a hold keeps, and their read markers and chat settings. The purge's audit record counts the messages deleted and those kept.
- **Followers aren't told** of expired messages: they are older than the retention, and a reload no longer shows them.
- **Still to do:** the enterprise's export of direct conversations for a legal hold, with a reason and audited, and chat in the org export (#12).

## Attachments outside threads as built (00201)

- **Two owners:** an attachment is a repo's, as before (an issue's texts and a thread's messages), or a channel's or direct conversation's (`attachments.conversation_id`). Exactly one of the two is set.
- **Uploading:** `POST /conversations/{conversation_id}/attachments?name=…`, for those who may write there now (`chat.write`). A thread refuses it with 409 `thread`: its attachments are uploaded to the repo, as before. The size, the ten-to-a-message limit and image sniffing are comments'.
- **Reading:** `GET /conversations/{conversation_id}/attachments/{attachment_id}` (`chat.read`, tainting an agent's run as untrusted), with comments' headers. Until a message links to one, only its uploader reads it, and only while they read the conversation. Then whoever reads a message that links to it. A message's `/attachments/{id}` renders as this path.
- **Links are the conversation's own:** a message names only its conversation's attachments. Naming another conversation's, or a repo's, links nothing, so its readers don't gain it.
- **Quotas:** an org's channels together, `HAGANE_CHAT_ATTACHMENT_QUOTA` (10 GiB by default); each person's uploads to direct conversations, 1 GiB. Over either is 409 `quota`.
- **Expiry and holds:** unlinked ones expire after a day, as comments' do, unless a hold keeps the conversation (CH6's `hagane_chat_conversation_held`) or their uploader. A deleted message unlinks its attachments unless a hold keeps the conversation, as CH6 built.
- **The SPA:** the composer attaches by a button, pasting or dropping, in threads (to the repo) and in channels and direct conversations (to the conversation).

## CH4 plan (2026-12-26)

Two parts, each landing on its own. Migration 00212 for part one; part two is 00230 (routing and your Hagane conversation) and 00231 (`access`), since 00213–00229 went to perms fixes, CH5 and the registry.

### What's there today

- **The inbox** (00103) is one row per person and issue, keyed `(principal_id, issue_id)`. A worker follows the events outbox and calls `hagane_notify`, which works out who is told and checks `hagane_reads_thread` for each person.
- **Email** (00107) queues a row per notification its reader wants mailed, keyed by issue too, and `hagane_email_take` reads the text only when it may be sent.
- **Chat writes no events,** so nothing in chat reaches the inbox, and chat has no mentions at all yet.

### Part one (00212): chat in the inbox and email

- **Subjects.** `notifications`, `email_queue` and `email_unsubscribes` gain `conversation_id` beside `issue_id`. Exactly one is set, and each keeps its cascade. The key becomes `(principal_id, subject)`, with `subject` a stored `coalesce(issue_id, conversation_id)`. The API's `id` stays the subject's id, so an issue's entry keeps its id and existing clients still mark it. Later subjects, such as a token decision or an `access` announcement, add a column the same way.
- **A thread's messages are its issue's.** A message in a thread on an issue or pull request is told on the issue's entry, with part `chat` and the message's id, by the comment rules: mentions, `participating` (who wrote in the thread or commented), `subscribed` and `watching`. Muting the issue mutes its thread.
- **Channels and direct conversations are their own subjects,** with the reasons:
  - `mention`: named in a message, if they can read the conversation. Mentioning gives no access, so naming someone outside a private channel tells no one.
  - `direct`: any message in a direct conversation you're in, from someone you haven't blocked.
  - `channel`: `@channel` or `@here` in a channel you're in.
  - Ordinary channel traffic is no entry: it's an unread count in the chat list.
- **How it gets there.** A trigger on `chat_messages` queues the message id (`chat_notify_queue`) on a post, and on an edit that changes the body. The notifications worker drains it after the outbox, woken by the same `hagane_wake` signal. An edit tells only whom it newly names, from its edit history. Posting stays fast, and a mention of 50 people doesn't hold the writer's transaction.
- **Channel mentions:** in a channel of more than 50 members only a channel admin may use them, and an agent never may. A message that breaks this is refused, 422 `channel_mention`, so its author knows rather than finding out nobody was told.
- **Agents' messages:** at most 20 mentions, no team mentions and no channel mentions, as in comments.
- **Muting:** `conversation_members.muted`, set by `PUT /conversations/{id}/mute`, stops a conversation's entries and mail, except mentions by name.
- **Reading is reading.** Moving your read marker past the message that made an entry marks it read, and drops its mail. Marking it read in the inbox doesn't move the marker.
- **Email:** reasons `direct` and `channel` join the preferences, and `mention` and `direct` are on by default. Mail waits for your quiet period (`chat_user_settings.email_delay`, 2 minutes by default, at most an hour) and is dropped if read meanwhile.
  - Direct conversations' mail is always `link`, since no org owns them.
  - Channels, open or private, follow their org's setting, and threads follow their issue's.
- **API and SPA:** `Notification` gains `subject` (`issue` or `conversation`), `conversationId`, `conversationKind`, `conversationName` and `messageId`, and the issue's fields become optional.
  - `GET /conversations/{id}/mentionable` completes `@` in the composer.
  - The inbox lists chat entries, which open the conversation at the message.

### Part two: routing, your Hagane conversation, and `access`

- **Routing:** per reason, to the inbox (always), email and chat, in `chat_user_settings.routes`. Email's reasons move into it.
- **Your Hagane conversation:** a `direct` conversation of kind `hagane`, one per person, at the top of the chat list. Its messages are a view of your inbox entries whose reason you routed to chat, read live, so it keeps nothing and adds nothing to retention or holds. Marking read or done there marks the entry.
- **`access` announcements:** being added to an org, a team or a repo, or given an agent's management, makes an entry with reason `access`. These are new subjects, with a column each, written by the functions that grant access.
- **Actions in place** (accept and decline an invitation, open the review): links and the same audited calls as the API's.

### Part two as built (2026-12-27)

- **Routing:** email's reasons stay in email preferences, which already route per reason; moving them would break a stable API for nothing. Chat's are `chat_reasons` in your chat settings, beside them. The inbox has everything.
- **Your Hagane conversation is virtual** (Dan): no conversation row, so nothing to retain, hold, export or purge. It is `listNotifications?route=chat` and `countNotifications?route=chat`, the entries whose reason you route to chat, shown at the top of the chat list. It is live: a change to your inbox wakes the sync hub, which sends your tabs an `inbox` message.
- **Default chat reasons** (Dan): the personal ones: `mention`, `team_mention`, `direct`, `review_requested`, `assigned` and `access`. Watching, subscribed, participating and authoring stay in the inbox.
- **`access`** (Dan): being added to an org, a team or a repo (a role on it), or made a manager of an agent.

### Decided (Dan, 2026-12-26)

1. **`@here`** tells the inbox but sends no mail. `@channel` also mails, per each person's settings.
2. **Channel mentions over the limit are refused** with 422 `channel_mention`, rather than posted without telling anyone.
3. **Private channels' mail follows the org's setting,** as open channels' does. Only direct conversations' mail is always `link`.
4. **Reading in chat marks the inbox entry read,** and drops its mail.

## CH5 plan (2026-12-27)

Already there from CH1: agents post in issue threads with their own token, chat reads carry `x-agent-taint: untrusted`, and agents take no part in channels or direct conversations. CH5 adds the rest in three slices, from migration 00215.

1. **Task threads.** Every task has a thread: its issue's when it has one, else one of its own (`conversations.agent_task_id`, its id the task's). A task's thread is read by who reads the task and written by who could comment on its issue, or with `repo.agenttasks.write`. A task's token (run `task:<id>`) reads and writes only its task's thread, and follows it with the stream. Each message it reads says whether its author could have started the task (`steers`), so the agent takes instructions only from them.
2. **Mentions start tasks.** In an issue's or pull request's thread by the comment rules: the first agent named, by someone with `repo.agenttasks.write`, a follow-up on the agent's own pull request. In a channel, on its default repo, with the channel's last 50 messages before the mention as the prompt. Never in a direct conversation, and never from an agent's message. The task starts in the post request, and the message says which task it started.
3. **Budgets in the thread.** A task held, or ended, for budget says so in its thread with the budget it hit. The SPA offers whoever may raise that budget the setting in place.

### Built (2026-12-27)

All three slices, on branch chat-agents: 00215 (task threads, a new conversation kind `task` for a task without an issue, a task's token kept to its thread, `steers`), 00219 (notices; mentions start tasks in the post request, the message's `agent_task` naming it) and 00220 (budget notices with `budget` and `can_raise`; the SPA's raise control calls setAgentBudgets or updateAgent). Left as they were: edits never start tasks, as comment edits don't; a notice tells nobody's inbox. A channel task's prompt carries the channel's messages into the task, which its repo's task readers see. Dan (2026-12-27): an org setting, `private_channel_tasks` on the org's chat settings, on by default; off, naming an agent in a private channel gets a notice saying why instead of a task.

### Decided (Dan, 2026-12-27)

1. **Notices:** Hagane writes notice messages in a thread (a task held, no default repo): no author, no edits, no replies, and kept, held and expired as the conversation's other messages are.
2. **Raising from the thread** is the monthly budget's existing setting (the org's, or the agent's), the same audited call as the API's. There is no per-task allowance.

## Decided after review (Dan, 2026-12-25)

1. **Enterprise owners and direct conversations:** export only, for a legal hold, with a reason, audited. Nobody reads direct conversations in the app who isn't in them.
2. **Edit history** is visible to every reader of the message, as GitHub shows comment edits.
3. **Repo collaborators outside the org** get no direct messages unless an org owner allows them.
4. **Chat is on by default,** and an org's owners can turn it off (`PUT /orgs/{org}/chat`, audited). Turning it off hides the org's channels and threads and stops new messages; nothing is deleted, and retention and legal holds still apply.
5. **`org.channels.create`** for members and **`org.channels.admin`** for owners are signed off.
6. **Notifications and invitations can go through chat,** chosen in each person's settings, and chat's settings live in your own settings page (Dan, 2026-12-25).
7. **The SPA follows over a Go websocket, the sync hub,** so live documents can reuse it later (Dan, 2026-12-25). API clients keep the plain stream.

## Not in v1

- Search across chat. Search within a conversation is a later slice, and the search index another.
- Calls, screen sharing and huddles.
- Mobile push. The inbox, email and the sync hub cover a browser.
- Editing documents together. That is [live documents](live-documents.md), on hold; its live planning (LD1) comes right after chat, on the sync hub.
- Bridges to Slack, Teams or Matrix. Sending notifications to Slack is its own roadmap row.
- Shared channels between enterprises.
- Scheduled messages, reminders, polls and custom emoji.
- Unfurling links to other sites, which would make Hagane fetch addresses its users choose. Hagane's own links (issues, pull requests, commits, files) are shown with what the reader may see.
