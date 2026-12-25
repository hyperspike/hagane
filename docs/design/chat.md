# Chat: threads on work, channels, direct messages and agents (design, 2026-12-25)

*Proposed by Dan, 2026-12-25. Decided: the first version has all four kinds of conversation, it is built after [agent tasks](agent-tasks.md) T3–T5, and messages are kept as comments are, with retention an org can set. No questions open. Not built.*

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

- `GET /user/chat/stream?cursor=` holds open as `streamJobLogs` does: newline-delimited events, a keepalive every 15 seconds, and an end after 10 minutes, when the client follows again from the last cursor.
- **Events:** `message` (new, edited or deleted), `read` (your marker moved on another device), `membership` (you joined or left, or a conversation was archived). Each is read again as the caller, under row security, before it is sent.
- **Which conversations:** the channels and direct conversations you're in, and the threads you have open. The client names its open threads (at most 20) with `thread=`.
- **Waking:** a message write sends `NOTIFY hagane_chat, '<conversation id>'`. One listener per process wakes the streams following that conversation, and each stream reads again every 30 seconds in case a notice was missed. This is the same feed as job logs, and works across replicas. Valkey pub/sub can replace `NOTIFY` later, through the switch in the [caching design](caching.md).
- **No websockets.** Writes are ordinary REST calls, so audit, rate limits and `x-permission` apply unchanged, and MCP gets every operation.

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
| Retention settings; turning chat off for an org | Org owner; enterprise owner for direct conversations' retention |

Every write declares `x-audit` and goes through the rate limits per principal. Chat writes get their own bucket, so a busy channel doesn't spend a person's API budget.

## Build order

Each slice includes its API, SPA and tests, and lands on its own. Migration numbers are claimed with the other sessions when building starts.

| Slice | What | Depends on |
|---|---|---|
| **CH1** | Conversations, messages, edits and reactions; threads on issues and pull requests; following live; attachments owned by conversations; the org's on and off switch; the thread beside the timeline in the SPA | – |
| **CH2** | Org and team channels: open and private, members, admins, archiving, moderation; the chat list in the SPA | CH1 |
| **CH3** | Direct conversations and blocking | CH1 |
| **CH4** | Inbox subjects beyond issues; chat mentions and direct messages in the inbox and email; `@here` and `@channel` | CH1; also unblocks telling a token's owner |
| **CH5** | Agents: a task's thread, posting and steering with the task token, mentions that start tasks in threads and channels, raising a budget from the thread | CH1, CH2; agent tasks T3 and T4 |
| **CH6** | Retention settings, the expiry worker, legal holds; chat in the org export and the enterprise's export of direct conversations | CH1–CH3; org export (#12) for the export half |

CH1 is the core. CH2 and CH3 can be built side by side. CH5 is what makes chat Hagane's rather than anyone's. CH6 must land before an enterprise turns chat on.

## Decided after review (Dan, 2026-12-25)

1. **Enterprise owners and direct conversations:** export only, for a legal hold, with a reason, audited. Nobody reads direct conversations in the app who isn't in them.
2. **Edit history** is visible to every reader of the message, as GitHub shows comment edits.
3. **Repo collaborators outside the org** get no direct messages unless an org owner allows them.
4. **Chat is on by default,** and an org's owners can turn it off (`PUT /orgs/{org}/chat`, audited). Turning it off hides the org's channels and threads and stops new messages; nothing is deleted, and retention and legal holds still apply.
5. **`org.channels.create`** for members and **`org.channels.admin`** for owners are signed off.

## Not in v1

- Search across chat. Search within a conversation is a later slice, and the search index another.
- Calls, screen sharing and huddles.
- Mobile push. The inbox, email and the stream cover a browser.
- Bridges to Slack, Teams or Matrix. Sending notifications to Slack is its own roadmap row.
- Shared channels between enterprises.
- Scheduled messages, reminders, polls and custom emoji.
- Unfurling links to other sites, which would make Hagane fetch addresses its users choose. Hagane's own links (issues, pull requests, commits, files) are shown with what the reader may see.
