# Evidence: artifacts on issues and pull requests (design, 2026-12-29)

*Proposed 2026-12-29. Dan decided on 2026-12-29: a new artifact type, not a view over what Hagane already has ([forge gaps](../research/forge-gaps.md#open-questions)); it is called **Evidence**; only the base repo's writers meet a required artifact; versions are kept for an audit window of 13 months by default ([Decided](#decided-dan-2026-12-29)). Migrations claimed: 00650–00659 (renumbered from 00710–00719 at landing, so the 00626–00649 claims below stay landable). A1 is built (00650, 2026-12-29): the API on both paths, versions and restore, the hidden-files rule, pruning, webhooks, the org export and `hags`. A2 is built (00651, 2026-12-29): the SPA's section, tab and side panel, and images through attachments. A3 is built (00652, 2026-12-29): signed versions, the signature operations and `hags evidence verify`. A4 is built (00653, 2026-12-29): the `required_evidence` ruleset rule in the merge box, the merge queue and auto-merge, and the reviewer agent's findings published as signed evidence, `Agent review`. All four slices are built.*

People, CI jobs and agents produce things about a piece of work that are neither a comment nor a file in the repo: a plan, test evidence, a visual diff, a security review, a link to the thread where it was decided. Today they go into comments, where they scroll away, get edited without trace, and can't be found by the next agent. GitHub made these a resource of their own: [issue artifacts](https://blog.github.com/changelog/2026-12-10-issue-artifacts-ga/) (GA 2026-12-10) and [pull request artifacts](https://blog.github.com/changelog/2026-12-15-pull-request-artifacts-public-preview/) (preview 2026-12-15).

This design adds them to Hagane as **Evidence**, with GitHub's model and API, and then goes further where Hagane's strengths are: every version kept and attributed from Hagane's own records, artifacts as confidential as their issue, agents governed by the same policy as everywhere else, versions signed as evidence, and a ruleset rule that requires them. That last part is what the [compliance frameworks](../roadmap.md) work will build on.

## What GitHub has (read 2026-12-29)

Sources: the changelogs above, [using artifacts with issues](https://docs.github.com/issues/tracking-your-work-with-issues/using-issues/using-artifacts-with-issues), [pull request artifacts](https://docs.github.com/en/pull-requests/reference/pull-request-artifacts), and the REST pages for [issues](https://docs.github.com/en/rest/issues/artifacts) and [pulls](https://docs.github.com/en/rest/pulls/artifacts).

- **Issue artifacts** have four types: `generic` (Markdown), `plan` (Markdown), `link`, and `embedded_html` ("a self-contained HTML document"). Each has a number scoped to its issue, a name, a description, a creator and a version history. They have no commit.
- **Pull request artifacts** have two types, `generic` and `embedded_html`, and each version may name a commit (`commit_oid`, by default the head). `PUT …/artifacts/{name}` creates the artifact or adds a version, and the list filters by `commit_oid=current|<oid>|all`.
- **Who:** writing needs write access, or the permission to update the issue; reading needs the issue's or pull request's read permission. Apps, workflows (`pull-requests: write`) and agents write them, and GitHub's MCP server has tools for both kinds, off by default.
- **HTML** is shown in a sandboxed frame on `viewscreen.githubusercontent.com`, reportedly with `connect-src 'none'`. Whether scripts may run is still undecided at GitHub: users report that it differs between issues and pull requests.
- **Missing at GitHub:** webhooks, GraphQL, a size limit that is written down, retention, audit-log entries, any link to rulesets or required checks, any link to attestations, comments on artifacts, and support for GHES (issue artifacts come in 3.25). Deleting an artifact deletes its history for good.

## Decisions

1. **One resource for issues and pull requests.** A pull request is an issue in Hagane (00620), so an artifact belongs to an issue, and one on a pull request is the same row. The API has both paths, as GitHub does: `/repos/{owner}/{repo}/issues/{number}/artifacts` and `/repos/{owner}/{repo}/pulls/{number}/artifacts`. On the pulls path, the pull request's permissions apply (`x-permission-pull`), as they do for its comments.
2. **The name is Evidence; the paths are GitHub's.** The SPA, `hags`, the docs, the tables, the events and the audit say "evidence", so nothing is confused with Actions' artifacts (`/actions/runs/{n}/artifacts`, 00061). The REST paths and their fields stay GitHub's (`…/issues/{number}/artifacts`), so a tool written for GitHub needs only a different base URL. The operations are named for the paths (`listIssueArtifacts`), and each one's summary says "evidence", which is what the MCP tools show an agent.
3. **GitHub's types, with GitHub's names:** `generic` (Markdown), `plan` (Markdown, shown with its checkboxes as progress), `link` (a name and a URL), and `embedded_html`. Using GitHub's names means a tool written for GitHub needs only a different base URL. The type is set at creation and can't change.
4. **Identified by number and by name.** Each artifact has a number scoped to its issue, and a name unique on that issue (GitHub's name rules: 1–231 characters, letters, digits, combining marks, spaces, `.`, `-` and `_`, starting with a letter or digit, not all digits). `PUT …/artifacts/{name}` creates the artifact or adds a version, so a CI job can publish "Visual diff" on every push without remembering a number.
5. **Every change is a new version, and versions are never edited.** A version has its body, an optional commit, who wrote it, on whose behalf, and from which job, run or agent task, all taken from the token and never from the request (as attestations do, [attestations](attestations.md) §1). Restoring an old version writes it again as a new one. Versions are kept for the audit window (decision 13).
6. **Who may add a version.** Its creator may always. Anyone else needs `repo.issues.triage` (on a pull request, `repo.pulls.triage`). That way a bot's evidence can't be quietly replaced by another bot with the same write access, which GitHub allows by number.
7. **Commits, on both kinds.** A version may name a commit, which must be one gitdb has in the repo. On a pull request it defaults to the head at the time of writing, as on GitHub. When the head moves, versions for older commits are shown as **outdated**, as review threads are. The list takes GitHub's `commit_oid=current|<sha>|all`. On an issue the commit is optional and never defaults, but it can say what a plan or report was about.
8. **Permissions follow the issue.** Reading needs `repo.issues.read` (on a pull request, `repo.pulls.read`), through the issue's row-security policy. So a confidential issue's artifacts are as confidential as the issue, and a public repo's can be read signed out, as its issues can. Creating one needs `repo.issues.create` (`repo.pulls.create`), the same as a comment. A locked issue takes artifacts only from those who may still comment.
9. **Agents.** Writes are `x-agent: allow`, so agents publish under the same intersection of grants as any write. Reads are `x-agent-taint: untrusted`, as comments are, because anyone who can comment can write one. On a repo whose files are hidden from agents ([agent-hidden-files](agent-hidden-files.md)), an agent may read only the versions written by people, by itself, or by its own runs. This is the rule that step summaries follow (`hagane_agent_ci_hidden`), because a person's job can print a hidden file into its evidence. An agent task's token may publish on its own issue and its pull request.
10. **HTML is never part of the SPA's page.** An `embedded_html` version is served on its own URL with `Content-Security-Policy: sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:` and `nosniff`, the headers that raw files and attachments have. The SPA shows it in an `<iframe sandbox>` with no `allow-` tokens at all.
    - It has no scripts, no network, no forms and no navigation, and an opaque origin, so it needs no user-content domain (which Hagane still lacks: architecture §4.7, open question 5).
    - Images must be `data:` URLs, so an artifact can't load a tracking pixel or send what it shows elsewhere.
    - Scripts would need the user-content origin and are left out (see [Not doing](#not-doing)). GitHub hasn't settled this either.
11. **Markdown** is rendered by `internal/markup` with `render=html` and the one SafeHtml path, as issue bodies are, with Mermaid and maths. A Markdown artifact can show images through attachments (C4): `attachment_links` gains a link to an artifact version, so an image is as readable as the artifact it's in.
12. **Limits:**
    - a body: 1 MiB of Markdown or 2 MiB of HTML (GitHub's viewer is reported to time out near 250 KB);
    - a link's URL: `https` or `http`, 2,000 characters;
    - a description: 1,000 characters;
    - 100 pieces of evidence an issue. There is no cap on versions: the audit window and the org's quota bound them.

    Bodies are kept in Postgres, compressed, and identical bodies within an artifact are stored once. They count towards the org's storage quota under `attachments` (00510).
13. **Kept for the audit window.**
    - Evidence follows the enterprise's audit retention, `audit_retention_days` (00020). Where that isn't set, so the audit log is kept for ever, evidence is kept for 13 months (decided 2026-12-29). An enterprise can set `evidence_retention_days` to keep it longer than either. An org may lengthen it for its own repos, but not shorten it: the longer window wins, as the most restrictive rule does elsewhere.
    - A version older than the window goes, except the latest version of a piece of evidence that hasn't been deleted: what a pull request shows today is never dropped, however old it is.
    - A delete hides the evidence and all its versions at once, and they are purged when the window has passed since the delete, not after the repo's shorter soft-delete window. Deleting needs the creator, or `repo.issues.triage`, and is audited with the name and the number of versions.
    - A legal hold over the repo (on it, its org or its enterprise) stops all of this, as it stops audit pruning.
    - A daily job, run by the leader, does the pruning and audits what it dropped, in counts per repo.
    - GitHub deletes for good, and keeps no window. Evidence that can vanish without trace is no evidence.
14. **Signed versions, as evidence.** Each version can be signed by Hagane with the attestations key (ECDSA P-256, [attestations](attestations.md) §2). The signature is a DSSE envelope over an in-toto v1 statement whose subject is the body's SHA-256, and whose predicate (`https://hagane.dev/evidence/v1`) holds the repo, issue, artifact, version, commit, writer, on-behalf-of, job, run and agent task, all from Hagane's own records. `hags evidence verify` checks it offline against the published key. Signing is automatic for versions written by jobs and agent tasks, and on request for people. A failure to sign never fails the write; the attestations worker tries again.
15. **Required evidence, a ruleset rule.** `required_evidence` names evidence by name, each with who may write it (people, teams, bots or agents) and whether it must be signed. A pull request into a matching branch merges only when each named piece has a version for its current head, written by one of them. Only writers from the base repo count: a version written by a fork's job, or by a principal acting only through the fork, never meets the rule, so a fork can't vouch for itself. It refuses no write. The merge box shows what's missing, as it does for required checks. This is the piece that [compliance frameworks](../roadmap.md) bundle: "a security review by the review agent, signed, on the head".
16. **Events, webhooks, MCP.**
    - The outbox gets `issue.evidence.created`, `.versioned` and `.deleted`, named per pull request too.
    - Webhooks deliver an `issue_artifact` or `pull_request_artifact` event, with action `created`, `updated` or `deleted`, in GitHub's payload style. GitHub has no such event, so this is Hagane's own, written so that GitHub can adopt the same shape later.
    - The MCP tools come from the spec, as every tool does.
17. **On the page.**
    - An issue gets an **Evidence** section under its description.
    - A pull request gets an **Evidence** tab, with a count, and a line under its description, as on GitHub.
    - An artifact opens in a side panel, or full screen, with its versions, who wrote each and from what, a diff between two Markdown versions, a commit badge (outdated or not), and the signature's state.
    - The timeline shows an artifact being created or deleted, but not each new version, so a job that publishes on every push doesn't flood it. No one is notified unless they're mentioned in the body.
18. **Export and audit.** Artifacts, their versions and their signatures go into the org export and back in on import (the [format](../reference/export-format.md) gains `evidence.jsonl`), in the same slice that adds the table. That way the export doesn't fall behind again, as it has for approval rules. Creating, versioning, deleting, restoring and purging are audited.

## API

| Operation | Path | Permission | Notes |
|---|---|---|---|
| `listIssueArtifacts` | `GET /repos/{owner}/{repo}/issues/{number}/artifacts` | `repo.issues.read` | `?type=`, `?commit_oid=current\|<sha>\|all`, cursor pages of up to 100 |
| `createIssueArtifact` | `POST …/issues/{number}/artifacts` | `repo.issues.create` | `type`, `name`, `description`, `body` or `url`, `commit_oid` |
| `getIssueArtifact` | `GET …/issues/{number}/artifacts/{artifact}` | `repo.issues.read` | by number or by name; `versions` listed, bodies not |
| `putIssueArtifact` | `PUT …/issues/{number}/artifacts/{name}` | `repo.issues.create` | creates the artifact, or adds a version (decision 6); `If-Match` on the latest version |
| `updateIssueArtifact` | `PATCH …/issues/{number}/artifacts/{artifact}` | as `put` | a new version, or only the description |
| `deleteIssueArtifact` | `DELETE …/issues/{number}/artifacts/{artifact}` | creator or `repo.issues.triage` | soft delete |
| `getIssueArtifactVersion` | `GET …/artifacts/{artifact}/versions/{version}` | `repo.issues.read` | `body`, `body_html` for Markdown, provenance, signature state |
| `getIssueArtifactContent` | `GET …/artifacts/{artifact}/versions/{version}/content` | `repo.issues.read` | the raw body; HTML with decision 10's headers |
| `getIssueArtifactSignature` | `GET …/artifacts/{artifact}/versions/{version}/signature` | `repo.issues.read` | the DSSE bundle |
| `restoreIssueArtifactVersion` | `POST …/artifacts/{artifact}/versions/{version}/restore` | as `put` | writes it again as the newest |

The `/pulls/{number}/artifacts` operations are the same and use the pull request's permissions. `hags` gets `hags issue evidence` and `hags pr evidence` (`list`, `view`, `publish`, `download`, `delete`, `verify`). `publish` takes a file, and `--commit`, as `gh pr-artifact publish` does.

For Actions, a job's token writes them under `issues: write` or `pull-requests: write`, the scopes GitHub's sample workflow uses. No new scope is needed.

## Tables (00650)

- `evidence`:
  - `id`, `repo_id`, `issue_id`, `number` (per issue), `name`, `type`, `description`;
  - `creator_id`, `created_at`, `deleted_at`, `deleted_by`;
  - `latest_version`.
  - Unique `(issue_id, number)` and `(issue_id, lower(name))` where not deleted.
- `evidence_versions`:
  - `artifact_id`, `version`;
  - `body_id` (into `evidence_bodies`), `url` for links, `commit_sha`;
  - `writer_id`, `on_behalf_of`, `job_id`, `run_id`, `agent_task_id`;
  - `signature` (bytea; null until signed), `sign_tries`, `sign_error`;
  - `created_at`.
- `evidence_bodies`: `id`, `sha256`, `size`, `content` (compressed), shared by an artifact's versions.

Row security comes from the issue's policy, as comments' does. `attachment_links` gains `evidence_version_id`. `enterprises` and `orgs` gain `evidence_retention_days` (null: the audit window, else 13 months). The storage triggers count bodies under `attachments`.

## Slices

| Slice | What | Migration |
|---|---|---|
| **A1** | The tables, the API for issues and pull requests, versions and restore, Markdown, plans and links, permissions, agents' taint and the hidden-files rule, the audit window and its pruning, the outbox and webhooks, audit, the org export and import, `hags` | 00650 |
| **A2** | The SPA: the Evidence section and tab, the side panel, versions and their diff, outdated commits; `embedded_html` in its sandboxed frame; images through attachments | 00651 |
| **A3** | Signed versions and `hags evidence verify`; the attestations worker signs them | 00652 |
| **A4** | `required_evidence` in rulesets and the merge box; the reviewer agent publishes its findings as a signed artifact | 00653 |

A1 and A2 are what GitHub has. A3 and A4 are what it doesn't, and what the compliance frameworks design will rely on.

### As built: A1 (00650)

What A1 settled that the design left open:

- **Retention settings** are their own operations, as chat's are: `getOrganizationEvidenceRetention` and `updateOrganizationEvidenceRetention` (`org.security.read` and `.write`), `getEnterpriseEvidenceRetention` and `updateEnterpriseEvidenceRetention` (`enterprise.retention.*`). The window is the longest of the audit window, the enterprise's and the org's days, 395 when none is set; an org's shorter than its enterprise's changes nothing.
- **`If-Match`** on a PUT is optional, and names the latest version (`"3"`); a stale one is a 412.
- **`commit_oid` on a list** is `current` (the latest version names the head, or no commit: a pull request's default), `all` (an issue's default) or a full SHA.
- **Bodies** are text in `evidence_bodies`, one row per distinct body of a piece of evidence, compressed by Postgres, so the export and import are SQL like the rest. They count as the repo's attachments in storage use.
- **Agents**: a version hidden from an agent is listed with an empty body and `hidden_from_agents`; reading or restoring it is a 403 `hidden_from_agents`.
- **Events** are `issue.evidence.created|versioned|deleted` (`pull.evidence.*` on a pull request), GitHub's `issue_artifact` and `pull_request_artifact` to github-format hooks; Gitea has no equivalent. The timeline gains `evidence_created` and `evidence_deleted`.
- **Import**: provenance (`run`, `job`, `agent_task`, `by_agent`) and signatures come in as they were exported; accounts not matched become `ghost`.
- **Not in A1**: mentions in evidence don't notify; the signature operation and its column's use are A3's.

### As built: A2 (00651)

What A2 settled that the design left open:

- **Where it shows.** An issue's Evidence section is under its description, above its sub-issues, and shows only when there is some or the viewer may add some. A pull request's Evidence tab (`/{owner}/{repo}/pulls/{n}/evidence`) counts every live piece, outdated ones included, and the line under its description names the first five and how many are outdated.
- **The panel opens from the URL.** `#evidence-N`, which is each piece's `html_url`, opens it on any of the page's tabs, so a link in a comment or a timeline entry opens it; closing it drops the hash. It shows one version at a time, the latest unless one is picked from the list.
- **Who may write** is read from the API: anyone who may comment adds evidence (`viewer_can.comment`, as the API's own rule), and `viewer_can.publish` and `.delete` on a piece decide its buttons. A new version from the SPA is a `PUT` by name with `If-Match` on the version shown, so it never writes over one published meanwhile; a 412 shows the newer one. Restore is the API's restore; the description is a `PATCH` and makes no version. On a pull request every call takes the pulls path.
- **The diff** is computed in the browser between any two Markdown versions (`lib/evidence.ts`, Myers over lines, three lines of context). Past 1,000 changed lines it says the versions are too different instead. HTML versions aren't diffed.
- **HTML** is an `<iframe sandbox="">` loading the version's `/content` URL, on white, 60% of the window high (more when full screen), with a download link; it never sizes itself, since it has no script to say how tall it is. Tried in headless Chromium: its script didn't run, its form and top navigation were refused, an `https` image was refused by `img-src data:`, and the frame's origin was `null` with no access to cookies.
- **Images through attachments** needed only one change. 00650 already linked a Markdown version's attachments through the version, so an image follows the issue's row security and goes when the evidence is deleted. 00651 also hides the link from an agent the version is hidden from (`hagane_agent_evidence_hidden`), as the body is. An agent can't link an image it can't read, as anywhere else.
- **The signature's state** is shown on each version, with the body's SHA-256. A2 showed Unsigned, Signed and Signing failed; A4 brought it to A3's states: Unsigned, Waiting for signature, Signing failed (trying again), **Signed only when `verified`**, and Signature not verified otherwise (a revoked key, an import from another Hagane, a signature that isn't this version's).
- **Not in A2**: more than 100 versions in the panel (the API pages them; the panel says so and shows the newest 100); a preview of a new version before publishing it; comments on evidence.

### As built: A3 (00652)

What A3 settled that the design left open:

- **Which versions are signed.** Always: those written with a job's token, an agent task's, or by an agent (`by_agent`: its own token, a WAG grant, or a job of an agent's run). The design said jobs and agent tasks; an agent's own token is signed too, as its pushes are attested ([attestations](attestations.md) §3), so the reviewer agent's findings are signed however it runs. A person's (or a bot's own token's) only on request.
- **How a person asks**: `sign: true` on `createIssueArtifact`, `putIssueArtifact` and `updateIssueArtifact` (on update only when it adds a version), and `hags … evidence publish --sign`. It is one optional field GitHub clients never send, so a tool written for GitHub works unchanged. Restoring a signed version (or one waiting to be) signs the new one. There is no operation to sign a version afterwards: publish it again with `sign` (a PATCH with only `commit_oid` and `sign` writes the same content anew). Versions written before 00652 stay unsigned.
- **The subject.** One subject, named `owner/repo/issues|pulls/N/artifacts/M/versions/V`, whose digest is the SHA-256 of the body's bytes as stored, which is what the content operation serves, so `cosign verify-blob-attestation` takes the downloaded body as its blob. **A link's subject is the SHA-256 of its URL**, exactly as stored, and the predicate's `version.url` holds the URL.
- **The predicate** (`https://hagane.dev/evidence/v1`, `attest.EvidencePredicate`): `instance` (the base URL), `repository {id, owner, name}`, `issue {id, number, kind}` (`kind` is `pull` for a pull request), `artifact {id, number, name, type}`, `version {id, number, created_at, restored_from, size, url}`, `commit`, `writer` and `on_behalf_of` (`{id, login, kind}`), `run {id, number, workflow}`, `job {id, name}`, `agent_task {id, number}` and `by_agent`. They are read when it is signed, not copied at the write: ids don't change, and the run's, job's and task's numbers and names are the version's own columns, kept when those go. A repo renamed between the write and a retry is named as it is then.
- **Stored** whole, as attestations are: the Sigstore bundle (v0.3), with the key's id as its hint, in `evidence_versions.signature`. 00652 adds `sign_next_at` (due to be signed; null when not to be, or done) and `signed_at`, and uses A1's `sign_tries` and `sign_error`. The trigger decides who is signed, so a request can ask for signing but can't refuse it.
- **When.** Once the write has committed, in the request (as a push's attestation is, at most 10 s); if that fails, the attestations worker (`RunAttestations`, every minute) tries again after a minute, then two, up to an hour, claiming versions for five minutes with `SKIP LOCKED`. The write never fails for it. Without a key (no secret store and no `HAGANE_ATTEST_KEY`) versions wait as pending. Each signing is audited as `evidence.signed`, by `hagane` (system), with the numbers, the key and the tries that failed first; not the name, which on a confidential issue is the issue's.
- **The state on the API** is `signature {state, verified, key_id, signed_at, tries, error}`, with `state` `unsigned`, `pending`, `signed` or `failed` (a try failed; the worker keeps trying). **`verified`** is worked out on every read: the bundle checks against a key published now (so not a revoked one), and its statement is about this version: its id, the repo's id, the issue, artifact and version numbers, the commit, and the digest, both the stored SHA-256 and, when the version is read with its body, the body itself.
- **`getIssueArtifactSignature` / `getPullArtifactSignature`** serve the bundle's bytes as stored (`application/json`); 404 `not_signed` while it isn't signed, and the hidden-files rule as for the version itself.
- **`hags issue|pr evidence verify NUMBER NAME [--version N] [--key FILE] [--bundle FILE]`** checks it on the user's machine with `internal/attest` (`Verify`, then `CheckEvidence`): the signature against `/.well-known/hagane/attestation-keys.pem` or the key file, the subject against the content as downloaded (a link's URL), and the predicate against the repository by name, issue, evidence number, version and commit. The keyring moved to `internal/attest/attestkey`, so `internal/attest` needs only the standard library.
- **Export and import**: the export gains `signed_at`, and a signature's base64 is on one line (A1's broke it every 76 characters, which decoders accept). An imported signature comes in as it was; nothing imported is signed again, as the importing Hagane didn't see it written. It shows `signed`, but not `verified`, on the importing Hagane: the exporting Hagane's key signed it, about another repo id. `hags evidence verify --key` with that key checks it.

Checked (`internal/server/evidence_sign_test.go`, `internal/hags`, `internal/attest`): a person's version unsigned unless asked; an agent's and a job's (on the pulls path, with its run, job and head) signed unasked; the statement and predicate rebuilt by hand with DSSE's PAE and the well-known key; a link's subject; a restore; a forged statement, a body changed in the store, a signature moved to another version and a revoked key each not verified; signing failing with the secret store down, the write succeeding, the failure shown, the worker waiting until due and then signing, audited with its tries; pending without a key; the export round trip; `hags evidence verify` passing with the published key and a key file, and failing for an unsigned version, another key, a body changed behind Hagane's back and another version's bundle; and **`cosign verify-blob-attestation --key … --type https://hagane.dev/evidence/v1 --rekor-threshold=0 --timestamp-threshold=0`** (cosign v3.1.7) with the body as the blob, refusing another body.

Not checked: a real agent task's token end to end (its predicate field is tested from the version's columns), a WAG agent, OpenBao Transit, and the SPA's showing of `verified` (A2's).

### As built: A4 (00653)

What A4 settled that the design left open:

- **The rule's parameters.** `required_evidence` takes `parameters.required_evidence`, 1–20 pieces, each `{name, writers, signed}`. `name` is matched without regard to case, as evidence names are, and must be one evidence can have. `writers` are 1–20 `{kind, name}`:
  - `user`, `bot` and `agent`, by login, of the enterprise, checked when the ruleset is saved (a login of another kind is a 400);
  - `team`, by slug: a team of the repo's org, its members and those of the teams below it, as code owners' teams are. An enterprise's ruleset names a team of whichever org the repo is in, so its slug isn't checked.
  - A job writes as the enterprise's Actions bot (`actions-<enterprise>`), so a ruleset names that bot for CI's evidence. The rule doesn't say which workflow: anyone who can push a workflow to a branch of the base repo can write as it, as with required status checks.

  A name twice in one ruleset is a 400; two `required_evidence` rules in one ruleset are merged (any writer of either, signed if either says so). Rules in different rulesets are each checked on their own, so the strictest wins.
- **What counts** is the piece's **latest** version, and only it:
  1. it names the pull request's head (`commit_oid`, which a pull request's versions default to);
  2. its writer (the version's `writer_id`, from the credential, never the request) is one of the writers;
  3. it was written from the base repo (`hagane_evidence_from_base`): a job's version (or an agent task's run's) by a run of the base repo whose trust isn't `fork` or `untrusted`, and never one whose run is gone; anyone else's by a principal with a standing of their own in the base repo (a member of its org or of a team of it, a personal repo's owner, or granted the repo: `hagane_repo_insider`), and, when written for someone (an agent's human), for one with a standing too. A fork's contributor who can comment on a public repo's pull request has no standing, so their version never counts, however the rule names them. An imported version never counts: its run isn't here, and its writer is whoever was mapped;
  4. with `signed`, `signature.verified` (A3), not merely `state: signed`.

  An older version that met the rule doesn't vouch for a newer one that doesn't: what the pull request shows is what counts.
- **The merge box** gets a blocker of kind `evidence` per rule that isn't met, whose `message` names each piece, and whose new `evidence` list says, for each, `name`, `number` and `version` (when there is a piece), `signed`, and `reason`: `missing`, `outdated` (not on the head), `writer` (not one of the writers, or not from the base repo), `pending` (waiting for its signature, including a try that failed and is being made again), `unsigned`, or `unverified`. The SPA lists them beside the approval rules, each linked to the piece (`#evidence-N` on the Evidence tab), or to the tab when there is none. Evaluate mode and bypass actors work as for every rule: the blocker is marked and doesn't block.
- **No new operations.** The rule is stored with the ruleset's other rules, so the org export and import carry it, as `rulesets.jsonl`'s `rules`. The op count is unchanged.
- **Merging, the queue and auto-merge** read the blockers as they do every rule's: `mergePull` is refused (409 `merge_blocked`), `enqueuePull` too. A queued entry isn't checked again when its evidence changes, as it isn't for approvals. **Auto-merge is tried again** when a version that names a commit is written (`evidence_versions_nudge`, an `AFTER INSERT` trigger, for the pull requests at that head) and when one is signed (`hagane_evidence_signed`, 00653's), since signing happens after the write has committed and nothing else would wake it. 00180's trigger wakes the worker.
- **The reviewer agent** (`hagane-reviewer review`, [reviewer agent](reviewer-agent.md)) publishes its findings, after posting its comment review, as the pull request's evidence **`Agent review`**: a new version each review, `generic`, about the head it compared, with the review's text and its line comments (all of them, even when the head moved and the review was posted without them), mentions defused. It is written with the task's token, so it is the agent's, `by_agent`, with the task's number, and signed as every agent's version is. `REVIEWER_EVIDENCE` names it otherwise, or `none` publishes none. A publish that is refused (the name is someone else's evidence, and the agent may not add a version to it) fails the task, leaving the review posted. So "a security review by the review agent, signed, on the head" is:

  ```json
  {"type": "required_evidence", "parameters": {"required_evidence": [
    {"name": "Agent review", "writers": [{"kind": "agent", "name": "reviewer"}], "signed": true}]}}
  ```

- **The ruleset editor** has "Require evidence": each piece's name, its writers one a line as `kind:name` (a bare login is a user's), and Signed.

Checked (`internal/server/evidence_required_test.go`, `internal/server/agent_task_rereview_test.go`, `internal/rules`, `internal/reviewer`, the SPA's unit tests): the rule's parameters checked and read back; missing pieces block the merge; a person's piece met, then not by a newer version from someone not named, then by a team member's; a new head makes it outdated; a job's version met through the Actions bot, and not once its run is a fork's; an agent's piece waiting for its signature while signing fails, the auto-merge blocked and saying so, and merged once the worker signs it, by the signing's nudge alone; on a public repo, an outsider's signed version not counted until a team makes her one of the org; unsigned and a signature moved from another version (unverified) refused; evaluate mode reporting and merging; the reviewer, run against the real server with a fake model, publishing `Agent review` signed and meeting a rule, and, for a fork's pull request, about the fork's head.

Not checked: a real fork's run writing evidence (the fork case is the run's trust set by hand; a fork's run gets a read-only token, `actions.Writes`, so it shouldn't be able to write evidence at all), the merge queue with the rule (it reads the same blockers), a WAG agent, and the merge box in a browser (type-checked and unit-tested only).

## Not doing

- **Scripts in HTML artifacts.** They need a user-content origin, which Hagane doesn't have, and even then a script could show anything to a reader. Revisit once the user-content domain exists.
- **Comments on artifacts.** GitHub is still deciding. For now, a comment on the issue links to the artifact by its URL.
- **Files of any kind.** An artifact is a document; files belong in attachments, Actions artifacts, releases or packages, and an artifact links to them.
- **Moving them between issues**, and changing a type.
- **A `/compat/github` path.** Hagane's API is its own; using GitHub's field and type names is the compatibility.

## Decided (Dan, 2026-12-29)

1. **The name is Evidence**, in the SPA and everywhere else but the REST paths, which stay GitHub's (decision 2).
2. **Forks don't meet required evidence:** only the base repo's writers count (decision 15).
3. **Retention is the audit window**, not a count of versions: the enterprise's `audit_retention_days`, or 13 months where that isn't set (decision 13; following the audit setting decided later the same day).
