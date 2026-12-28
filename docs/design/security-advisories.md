# Private vulnerability reports and repository security advisories

*Design, 2026-12-28. Built on branch `sec-advisories` (migration 00340). It follows GitHub's repository security advisories, and its REST API's shapes where they fit.*

[Confidential issues](confidential-issues.md) let an outsider report a vulnerability as an issue few can see. That covers the report, but not what comes after it: a severity, the affected packages and versions, the fix, and a public advisory that scanners can read. This is that flow.

## 1. What there is

**An advisory** belongs to a repo. It has:
- a **summary** (one line) and a **description** (Markdown);
- a **severity**: a CVSS 3.0 or 3.1 base vector, from which Hagane works out the score and the severity (critical, high, medium or low), or a severity alone, without a vector;
- **CWE ids** (`CWE-79`), at most 20;
- **affected packages**, at most 50: each has an ecosystem (GitHub's names: `npm`, `pip`, `maven`, `nuget`, `go`, `rubygems`, `rust`, `composer`, `erlang`, `actions`, `pub`, `swift`, `other`), a name, the vulnerable range (`>= 1.0.0, < 1.2.3`), the patched versions (`1.2.3`), and optionally the vulnerable functions;
- an **id**, `HGSA-xxxx-xxxx-xxxx`, which is §5's;
- **collaborators**: people a manager adds, who see and edit the draft;
- a **private conversation**: comments that only its insiders (below) read, published or not.

**States:**

| State | How it gets there | Next |
|---|---|---|
| `triage` | Someone reports a vulnerability privately | `draft` (accepted) or `closed` |
| `draft` | A manager makes one, or accepts a report | `published` or `closed` |
| `published` | A manager publishes the draft | Nothing. Its text can still be edited, as on GitHub |
| `closed` | A manager closes a report or a draft | `draft` again (`triage`, for a report never accepted) |

A published advisory can't be unpublished or deleted: scanners and people have already read it. A wrong one is corrected by editing it.

## 2. Who sees what

**A new permission, `repo.advisories.write`:** read and decide private vulnerability reports, and make, edit, publish and close the repo's advisories. It is in the built-in `admin` role only, as on GitHub, where admins and security managers do this and writers don't. A custom role can have it without admin, and that is Hagane's security manager: a team given that role on its repos. Its holders are the advisory's **managers**.

| | Report or draft | Published | Its comments |
|---|---|---|---|
| A manager | yes | yes | yes |
| Its author (the reporter, or the manager who made it) | yes | yes | yes |
| A collaborator | yes | yes | yes |
| Anyone else who reads the repo | no | yes | no |

- All of them also need to see the repo (`repo.metadata.read`): someone taken off a private repo loses the drafts there too, their own reports included.
- **To everyone else it doesn't exist:** a 404, as for an id never used.
- **Agents never see an unpublished advisory**, whatever their token or their person holds, and every operation on one is `x-agent: deny`. A report's text is an attacker's description of a hole, and an agent's run can be steered by what it reads to put that somewhere public. Agents read published ones, as untrusted text.
- **A narrowed token** reads its owner's own reports and the drafts they are a collaborator on only if it names `repo.advisories.write` (the `repo:advisories` scope) and, if it lists repos, this one. An app with `repo:read` doesn't get them. Sessions and unrestricted tokens do.
- **Reporting** takes `repo.contents.read`, so anyone who can read the code may report, signed-in people and bots only, and only while the repo has private reporting on.

One SQL function, `hagane_advisory_insider`, decides who is an insider; `hagane_sees_advisory` adds "or it is published and you see the repo". Row policies on the three tables use them, so every read, the inbox's included, goes through the same check.

**Writes.** Row policies say who may insert and update; a trigger (`hagane_advisory_guard`) refuses what a policy can't see: a change of state by anyone but a manager, a move the table above doesn't have, and a change to what never changes (its id, repo, author, whether it was reported). Managers edit anything. The author and collaborators edit the text while it is `triage` or `draft`.

## 3. Private vulnerability reporting

- A repo setting, **off by default**, as on GitHub: `PUT` and `DELETE /repos/{owner}/{repo}/private-vulnerability-reporting`, by managers. Anyone who reads the repo can `GET` it, so the SPA knows whether to offer the button.
- A report has a summary, a description and optionally everything else a draft has. Its author is the reporter.
- Turning reporting off stops new reports. Those already made stay, and are still decided.

## 4. What goes out

- **The inbox.** `notifications.advisory_id` is a new subject, `advisory`. A report, a comment, a change of state and a collaborator added each tell the advisory's insiders, all but whoever did it: its author (reason `author`), its collaborators (`participating`), and the people of the repo's org who are managers (`security`, a new reason). The entry is read under the advisory's row policy, so someone who has lost sight of it loses the entry too. **Nothing is mailed** in v1: release notifications aren't either, and mail of a report would put its text where the org's mail settings, not this design, decide.
- **Webhooks.** Publishing emits `repository_advisory.published` (GitHub's name), readable with `repo.metadata.read`, with the advisory as it was published. Nothing is emitted before then: a report reaching an admin's hook would send it to an outside system. That is the trap confidential issues needed a setting on each hook to avoid, and no event means no setting.
- **The audit log.** Every write is audited (`advisory.reported`, `advisory.created`, `advisory.updated`, `advisory.commented`, `advisory.collaborator.added`, `advisory.collaborator.removed`, `repo.vulnreporting.enabled`, `repo.vulnreporting.disabled`). Its detail has the advisory's id and state changes, never the summary or the text: the audit log's readers aren't the advisory's.
- **OSV.** `GET .../security-advisories/{ghsa_id}/osv` gives the advisory as an OSV 1.6 record, the format the code graph's advisories are read from (`internal/codeboard/advisory`). The ranges are OSV events (`introduced`, `fixed`, `last_affected`), and the test reads the record back with the graph's own parser. That makes a published advisory something any OSV-reading scanner takes.
- **The code graph and VEX don't read them yet** (§7).

## 5. The id

`HGSA-` and three groups of four characters from GHSA's own alphabet, `23456789cfghjmpqrvwx` (no vowels, nothing that reads like another character), at random: `HGSA-8cpv-q2wm-3hxr`. It is unique in the database. The prefix says it is Hagane's and can't be taken for GitHub's id, and the shape is the one tools that parse GHSA ids already expect. No CVE is assigned: Hagane isn't a CNA. An advisory has no field for a CVE id in v1 either (§7).

## 6. API

| Operation | Permission | Agents |
|---|---|---|
| `GET /repos/{o}/{r}/security-advisories` (`?state=`) | `repo.metadata.read`; rows by §2 | allow (published only) |
| `POST /repos/{o}/{r}/security-advisories` | `repo.advisories.write` | deny |
| `POST /repos/{o}/{r}/security-advisories/reports` | `repo.contents.read`; reporting on | deny |
| `GET /repos/{o}/{r}/security-advisories/{ghsa_id}` | `repo.metadata.read`; §2 | allow (published only) |
| `PATCH /repos/{o}/{r}/security-advisories/{ghsa_id}` (text, and `state`) | `repo.metadata.read`; §2 | deny |
| `GET .../{ghsa_id}/osv` | `repo.metadata.read`; §2 | allow (published only) |
| `GET`, `POST .../{ghsa_id}/comments` | `repo.metadata.read`; insiders | deny |
| `PUT`, `DELETE .../{ghsa_id}/collaborators/{login}` | `repo.advisories.write` | deny |
| `GET`, `PUT`, `DELETE /repos/{o}/{r}/private-vulnerability-reporting` | `repo.metadata.read` to read, `repo.advisories.write` to change | allow to read, deny to change |

As on GitHub, a change of state is a `PATCH` with `state`: `draft` accepts a report (or reopens), `published` publishes, `closed` closes.

**SPA:** a Security tab on the repo, with the advisories (published ones for everyone; reports and drafts for those who see them), a "Report a vulnerability" form when reporting is on, a page per advisory with its fields, collaborators and conversation, and the setting.

## 7. Not in v1

- **A temporary private fork** to fix it in. Hagane's forks are whole repos of their own in an org, and a private fork that only the advisory's insiders see, and that merges back, needs a repo whose readers are an advisory's. That is not cheap. A manager fixes it on a branch of a private fork made the usual way, or in a confidential issue's linked work.
- **Feeding the code graph.** The graph's advisories live in the graph's own database, in a global table that every graph reads, filled by its reference worker from OSV's downloads. Putting a repo's advisories there needs the worker to take them from Hagane, and only public repos' (the table is read by every repo's graph). The OSV record of §4 is the format it would take; the worker's source is the part left.
- **Mail**, and the `repository_advisory.reported` webhook event (§4).
- **Credits** (GitHub's finder, remediation developer and so on), a CVE id field, and asking another CNA for one.
- **Teams as collaborators**, and collaborators who can't already see the repo: a collaborator must already read it (a private repo's outsider can't be given sight of one advisory alone).
- **CVSS 4.0.** Its score is a table lookup over a large matrix; v1 takes 3.0 and 3.1 vectors, or a severity alone.
- **Moving the GitHub importer to these.** It brings GitHub's advisories as confidential issues (00204); bringing them as advisories now is a change to the importer, left for Dan's word (open question).
- An org-wide list of advisories, and the org export of them.

## Decisions taken

Choices made here, following GitHub where it has an answer, that Dan may want otherwise:

1. **One permission, admin-only by default.** `repo.advisories.write` both reads and decides; there is no separate read permission. A security team is a custom role with it.
2. **Agents are kept out of unpublished advisories entirely**, rather than allowed when their token names the permission as confidential issues do.
3. **Narrowed tokens** need `repo.advisories.write` named (the new `repo:advisories` scope) to read their owner's own reports.
4. **Reporting takes `repo.contents.read`** and is off by default; bots may report, agents may not.
5. **The reporter and collaborators edit the text** until it is published; only managers change state, and only managers edit a published one.
6. **Reopening** a closed advisory is allowed (to `draft`, or `triage` for a report never accepted). GitHub allows it too.
7. **No webhook event before publishing**, and only `repository_advisory.published` after.
8. **Inbox only, never mailed**, with a new notification reason `security` for managers. `security` can be routed to your Hagane chat conversation (off by default), which reads the inbox under the same policies; email is left out because a mail leaves the forge.
9. **The id is `HGSA-xxxx-xxxx-xxxx`**, GHSA's alphabet, random, unique per installation (not across installations).
10. **Version ranges** take GitHub's syntax but only the forms OSV can say exactly: `= v`, or an optional `>= v` with an optional `< v` or `<= v`. A `>` lower bound is refused.
11. **Severity** comes from the CVSS vector when there is one (a vector scoring 0.0 has none); a severity given beside a vector must agree with it.
12. **Comments are private forever**, even after publishing: the conversation with a reporter is not part of the advisory.
13. **Collaborators must already read the repo.**
