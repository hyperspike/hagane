# Admin impersonation, and abuse reports

Two items of the roadmap's "Enterprise and identity" table. They are built
together because they meet: a report is often checked by looking at what
its subject sees, and acting on one reuses the freeze
([security-signals.md](security-signals.md) §5.2).

- **Impersonation** lets an enterprise admin see Hagane as one of its
  people, to debug what they see ("why can't I see this repo?") or to
  check a report, for a stated reason and a short while. It is the
  research note's sketch ([research/enterprise.md](../research/enterprise.md)):
  a reason, the person told, time-boxed, audited as actor ≠ subject, built
  on the on-behalf-of model and the emergency override's
  ([emergency-override.md](emergency-override.md)).
- **Abuse reports** let anyone signed in report a repo, an issue or pull
  request, a comment, a person or a package, routed the way GitHub routes
  them: what breaks a project's own norms to its maintainers, and spam,
  malware and what breaks the terms of service to the admins. Each has a
  queue, and deciding a report can act on it: hide a comment, lock a
  thread, block its author from the org, or suspend the account.

## Impersonation

### How it works

An admin starts one from Enterprise settings › Impersonation: whom, why,
for how long, and whether to act or only look. It is bound to the admin's
own browser session. From then on every request of that session to
`/api/ui` runs as the person: the database sees their principal, so RLS
shows exactly what they see. It runs under a credential of its own, made
for the impersonation, whose permissions are what the mode allows; the
database narrows every check by it, as it does a token's. Its secret is
never sent anywhere, so it can't be used as a bearer token. Every page
shows a banner, with an End button, until it ends: at its end time, when
the admin ends it or signs out, or when another admin ends it.

### Decisions

1. **Who.** Three new enterprise permissions:
   `enterprise.impersonation.read` (see the enterprise's impersonations),
   `enterprise.impersonation.write` (start a read-only one, and end
   anyone's) and `enterprise.impersonation.act` (start one that acts as the
   person). Enterprise owners hold all three: custom enterprise roles
   don't exist yet, so if owners didn't hold `act`, nobody could. A token
   has them only with the new `impersonation` scope, which is not in
   `enterprise:admin`, like `overrides`; and starting one is
   `x-surface: ui` anyway, as it binds to a session. Only a person starts
   one: `x-agent: deny`, and the database refuses any principal that
   isn't a user.
2. **Whom.** A person (kind `user`) of the same enterprise: not a bot or
   an agent, not deleted, not frozen (GitHub Enterprise refuses suspended
   users too), not yourself, and not anyone who holds
   `enterprise.impersonation.write` themselves: one admin can't borrow
   another's view, or the record would show the wrong person's powers.
3. **Read-only by default.** `mode` is `read` unless the request says
   `act`, which needs `enterprise.impersonation.act`. GitHub Enterprise's
   impersonation acts as the user, and GitLab's does too; both are
   all-or-nothing. Hagane splits them, as asked: looking is the common
   case, and acting is the one to keep to fewer people. While read-only,
   every request but a GET or HEAD is refused (`403
   impersonation_read_only`), except ending it; and the credential holds
   only the permissions that read (those ending in `.read` or `.list`), so
   the database refuses a write that got past that.
4. **Never reachable, in either mode.** Credentials, tokens, keys and the
   person's security settings:
   - by permission, the credential never holds `user.keys.*`,
     `user.tokens.*`, `user.git.token`, `approvals.*`, any `enterprise.*`
     beyond the three every member holds, `repo.secrets.write`,
     `org.secrets.write`, `repo.deploykeys.*`, `repo.webhooks.*`,
     `org.webhooks.*`, `repo.runners.write`, `org.runners.write`,
     `repo.secretalerts.*`, `org.security.*`, `org.tokenpolicy.*`,
     `org.tokenapprovals.*`, `org.ipallowlist.*`, `org.imports.*`,
     `org.integrations.write` and (on `ent-all`) `user.passkeys.*`; the
     enterprise's passkey policy, its own key, shreds, the audit lake and
     storage limits are `enterprise.*` beyond a member's
     (`TestImpersonationNeverReaches`);
   - by path, every operation under `/user/security`, `/user/sessions`,
     `/user/tokens`, `/user/ssh-keys`, `/user/signing-keys`,
     `/user/git-tokens`, `/user/slack-links`, and the passkeys'
     `/user/passkeys`, `/user/passkey-registrations`,
     `/user/passkey-checks` and `/user/passkey-approvals` is refused (`403
     impersonating`), as some of them need only `user.read`;
   - the sync socket (`/api/ui/sync`, chat's live updates) is refused, so
     the person's chat is read by page loads only, each of them a
     request;
   - git over HTTPS and SSH can't be reached: there is no way to mint a
     git token, and `/api/v1` never sees the impersonation.
5. **One at a time, for a while.** A reason of 20 to 2000 characters, as
   an override's; 1 to 60 minutes, 30 if none is given. It can't be
   extended: you start another, with a reason again. One per admin
   session; one active per admin. The time is the server's clock, as a
   session's is, so tests can move it.
6. **What's recorded.**
   - `impersonation.started` and `impersonation.ended` in the audit log,
     with the admin as actor and the person in `on_behalf_of` (the
     on-behalf-of model: an agent's records name its human the same way),
     and the impersonation's id, mode, reason and end time in the detail.
   - Every audited write made while acting has the admin as actor, the
     person as `on_behalf_of`, and `impersonation` in the detail. What it
     writes is the person's (an issue opened is theirs), as GitLab does;
     the audit log says who really did it.
   - Reads are not audited one by one, as no read is today. The start's
     reason is what accounts for them.
7. **The person is told.** A security notice (reason `impersonation`) on
   their security page, with who, why, the mode and the window, and an
   email, as soon as it starts. Nobody can start one silently.
8. **The banner.** `getAuthenticatedUser` says `impersonation` (id, by,
   mode, reason, ends_at) while it lasts; the SPA shows a banner on every
   page with an End button (`DELETE /user/impersonation`), and goes back
   to the admin's own view. The enterprise's list (`GET
   /enterprises/{enterprise}/impersonations`) shows every one, active or
   not, and an admin may end anyone's there.
9. **Its session.** The impersonation's credential is a session (kind
   `session`), so every check that treats a session differently from a
   token (an org's sign-on, the IP allowlists, the token policy) treats it
   as the admin's session is treated: it carries the admin's identity
   provider. It is left out of the person's own list of sessions
   (`hagane_sessions`), so they can't end it from there; the security
   notice is how they learn of it, and an admin with
   `enterprise.security.write` can still revoke it as a member's
   credential.

### Not doing

- An impersonation from the API or the CLI: it binds to a browser
  session.
- Approval of an impersonation by a second admin, or asking the person
  first. The record, the notice and the reason stand in for it, as for an
  override; the passkey gate (below) is the second factor.
- Auditing every page viewed.
- Telling the security signals apart: a write made while acting counts
  in the person's behaviour baseline, as the outbox's events name them
  as its actor. The audit log is where the admin is named.

## Abuse reports

### Decisions

1. **Who reports.** Anyone signed in who is a person: never a bot or an
   agent (`x-agent: deny`, and the function refuses other kinds). A token
   reports only with the new `abuse:report` scope. Anonymous reports are
   not taken: a report needs someone to rate-limit and to answer to.
2. **What.** A target of one kind: `repo` (owner/name), `issue` (an issue
   or a pull request, by number), `comment` (an issue's or pull
   request's comment, by id), `user` (a person, bot or agent, by login) or
   `package` (by its repo and image). The reporter must be able to see it: one they can't
   is as one that doesn't exist (404), a confidential issue included.
   Review comments on a diff, chat messages, releases and wiki pages wait.
3. **Categories.** `spam`, `malware`, `abuse` (harassment, hate,
   threats), `off_topic`, `sensitive_data` (personal data, doxxing),
   `copyright`, `tos` (another breach of the terms of service) and
   `other`, with details of up to 2000 characters (required for `other`).
4. **Routing, the GitHub way.** A report goes to the repo's
   **maintainers** when it is about an issue, pull request or comment and
   its category is `abuse`, `off_topic` or `other`: things a project's
   code of conduct covers. Everything else goes to the **admins**: every
   `spam`, `malware`, `sensitive_data`, `copyright` and `tos` report, and
   every report about a repo, a person or a package, as no maintainer
   should judge their own repo. Maintainers may **escalate** one of
   theirs to the admins. The reporter doesn't choose the route.
5. **Maintainers and admins.** A repo's maintainers are those with
   `repo.issues.triage` on it (its write role and up), who can already
   hide, lock and delete there. The admins are those with the new
   `enterprise.abuse.read` and `enterprise.abuse.write` (owners hold both;
   scope `enterprise:abuse`). The admins see every report of the
   enterprise, both routes, so nothing is decided out of their sight.
   Hagane has no operator above the enterprise yet: on SaaS the
   enterprise's admins are the "instance" admins until an operator role
   exists.
6. **A snapshot.** A report keeps, as they were when it was made, what
   its target was called (`acme/widgets#12`) and up to 4000 characters of
   its text (the comment's or issue's body), so an edit or a delete
   doesn't erase the evidence. Maintainers read a report only while they
   can read its thread.
7. **Who sees it.** Its reporter (their own, with its state, not the
   decider's note), its route's triagers, and the admins. Its subject
   never does, nor who reported them.
8. **Deciding.** A report is `open` until decided once: `resolved` (with
   an action, or none) or `dismissed`, with an optional note of up to 2000
   characters. A decided report stays decided; a new one can be made.
   The actions:
   - `hide`, for a comment: shown collapsed to everyone, with the
     category as its reason, as GitHub minimizes one; anyone who reads it
     can still open it. Triagers can also hide and unhide any comment
     directly (`PUT`/`DELETE …/comments/{comment_id}/hidden`).
   - `lock`, for an issue or pull request, or a comment's thread: the
     existing lock, reason `spam` for spam and `too_heated` for the rest.
   - `block`: blocks the content's author (or the reported person) from
     the repo's org, see 9. A maintainer needs `org.members.write` in the
     org for it; an admin needs `enterprise.abuse.write`.
   - `suspend`, admins only: freezes the account in the enterprise, the
     existing freeze, with the report as its reason. It needs
     `enterprise.security.write` too, as every freeze does.
   An admin may act on content in a repo they can't read themselves: the
   function acts, not the admin's view.
9. **Org blocks.** New, as GitHub's: a person blocked from an org can
   still read what anyone can, but every write they, or an agent for
   them, make to the org, its repos or its projects is refused (`403
   blocked`). An org's members can't be blocked: freeze them in the org
   instead (the existing org freeze). Owners list, add and remove blocks
   under Organization settings › Blocked people (`/orgs/{org}/blocks`).
   Git pushes are not checked against blocks: a non-member can push only
   to a repo that granted them write, and the grant is what to take away.
10. **Rate limits.** Per reporter, 10 reports an hour and 50 a day, and
    one open report per reporter per target; past that, `429` with
    `Retry-After`, or `409`. Counted in the database, in the transaction
    that writes the report, under a lock per reporter, by the server's
    clock: reports are few, and the count must be exact. The Valkey
    buckets (00137) are for request rates, which this isn't.
11. **What's recorded.** `abuse.report.created` (actor: the reporter;
    detail: the target and category, not the details text, which may be
    personal), `abuse.report.escalated`, `abuse.report.decided` (state,
    action, note), `issue.comment.hidden` / `issue.comment.unhidden`,
    `org.block.added` / `org.block.removed`. A suspend is also the
    freeze's own record in the detail (`frozen`).
12. **Nobody is emailed** in this first cut. The queues show the open
    count (Enterprise settings › Abuse reports, and the repo's Reported
    content page); the reporter sees their reports' state under Settings
    › Your reports.

### Not doing

- Telling triagers of a new report by inbox or email.
- Org-level queues: a report about an org's repo goes to the admins, as
  a repo report does; an org's owners triage through their repos.
- Exporting reports, blocks and hidden comments in the org export
  ([org-export.md](org-export.md)): blocks and hidden comments are org
  data and should join it; reports are the enterprise's.
- A restore's replay of security decisions made after the cut
  ([backup-restore.md](backup-restore.md) §6) doesn't know org blocks,
  or a suspend made by deciding a report, yet.

## The passkey gate

The branch `ent-passkeys` adds a passkey confirmation for sensitive admin
operations. On `ent-all` these require it (`x-passkey: required` on
`startImpersonation`, which is `x-step-up` too, and `blockOrgPerson`; a
handler check, `s.requirePasskey`, for a decision that suspends or
blocks):

| Operation | Why |
|---|---|
| `startImpersonation` (both modes; certainly `act`) | It lends the admin someone else's view |
| `decideEnterpriseAbuseReport` with action `suspend` | It freezes an account |
| `decideEnterpriseAbuseReport` and `decideRepoAbuseReport` with action `block` | It shuts a person out of an org |
| `blockOrgPerson` | The same, directly |

Ending an impersonation, hiding a comment, locking a thread, dismissing
and resolving without action, and unblocking should not: they end or undo
something, or are a maintainer's everyday tools.

## Decisions taken (for Dan to review)

1. Owners hold `enterprise.impersonation.act`; no one else can, until
   custom enterprise roles exist.
2. Read-only is the default mode; acting needs the separate `act`
   permission and an explicit `mode: act`.
3. Admins (holders of `enterprise.impersonation.write`), bots, agents,
   frozen and deleted people can't be impersonated.
4. 1 to 60 minutes, 30 by default; no extending; one at a time per
   admin; reason 20 to 2000 characters.
5. Bound to the admin's browser session, UI only; no API or CLI
   impersonation, and no git.
6. The never-reachable list in Impersonation §4, by permission and by
   path; chat's sync socket is refused, but chat pages (DMs included) are
   readable while impersonating, each load a request.
7. Writes while acting are authored by the person, and audited with the
   admin as actor and the person as `on_behalf_of`; reads aren't audited
   one by one.
8. The person is told by a security notice and an email at the start;
   the impersonation's credential is hidden from their sessions list.
9. Anyone signed in who is a person reports; agents, bots and anonymous
   callers don't.
10. The routing rule in Abuse reports §4: maintainers get `abuse`,
    `off_topic` and `other` about threads and comments; admins get the
    rest, and every repo, person and package report; maintainers may
    escalate; reporters don't choose.
11. Maintainers are `repo.issues.triage` holders; admins are holders of
    the new `enterprise.abuse.*` (owners); admins see both routes.
12. On SaaS the enterprise's admins stand in for "instance admins" until
    an operator role exists.
13. Actions: hide (comments), lock, block from the org (new org blocks,
    members can't be blocked), suspend (the existing enterprise freeze,
    admins only, needs `enterprise.security.write` too).
14. Org blocks refuse every API write in the org by the person or their
    agents; git pushes aren't checked.
15. Rate limits: 10 an hour, 50 a day per reporter, one open report per
    target per reporter, counted in the database.
16. The details text is not copied into the audit log.
17. No inbox or email notices for reports in this cut.
18. Reports, blocks and hidden comments are not in the org export yet.

## Slices

1. **Impersonation** (00500): the table, its credential, the functions,
   the API, the banner and Enterprise settings › Impersonation, the
   security notice and its email.
2. **Abuse reports** (00501): reports, routing and rate limits, the
   queues, deciding and its actions, hidden comments and org blocks, and
   their pages.
