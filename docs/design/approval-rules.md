# Named approval rules

*Design, 2026-12-27. Built the same day: migration 00280, `internal/server/approval_rules.go`, the SPA's Settings › Approval rules and the merge box's rule list. Part two, 2026-12-28 (Dan's three follow-ups): org rules, the pusher bar and review requests, migration 00471 and `internal/server/approval_rule_requests.go`.*

A ruleset's `pull_request` rule counts approvals from anyone who may merge. CODEOWNERS asks for an owner of each file it covers, and review tiers raise the count as the change gets riskier. None of them says "two of the security team, and one of legal for the licence files", with the security team's approvals counted separately from everyone else's. GitLab's approval rules do. This is that: a rule has a name, its own approvers, a count, and the branches and paths it applies to.

## Decisions

1. **Where rules live: the repo, or its org.** A rule belongs to one repo (`approval_rules.repo_id`), managed by those who manage its rulesets (`repo.rulesets.write`, so repo admins), or to an org (`org_id`; see [Org rules](#org-rules)). Rulesets aren't their home. Approvers are people and teams, kept by id, so a rename doesn't break a rule the way it breaks a CODEOWNERS line. An org or enterprise ruleset can't name a repo's people.
2. **What a rule is.**
   - A **name**: unique in the repo, case aside.
   - **Approvers**: people of the repo's enterprise who can read its pull requests (as for a review request), and teams of the repo's org. A team counts its members and the members of the teams below it, as review requests and CODEOWNERS do.
   - **Approvals needed**, 0 to 20. 0 is an optional rule: it shows on the pull request and never blocks.
   - **Branches**: the base branches it applies to, as rulesets' patterns (`~DEFAULT_BRANCH`, `~ALL`, globs). None means every branch.
   - **Paths**: globs as review tiers' (`*` within a directory, `**` across them). The rule applies when the pull request changes a matching path, a rename's old path included. None means every pull request.
   - At most 50 rules a repo, and 50 people and 20 teams a rule.
3. **How rules combine with what exists.** Each rule that applies is checked on its own, as each ruleset is. A rule adds to the base's rulesets and replaces nothing. Merging needs the `pull_request` rules' count, the code owners, the review tier's count, and every applicable approval rule. One approval can count for several of them: an approver on the security team who may also merge counts toward the ruleset's count and toward the Security rule. An unsatisfied rule is a merge blocker of a new kind, `approval_rule`, wherever blockers go: the pull request's `merge_blockers`, `mergePull`'s 409, the merge queue, stacks and auto-merge. Its `ruleset` and `ruleset_id` are the rule's name and id. The documented contract allows new blocker kinds, so older clients show it by its message.
4. **Which approvals count.** For each approver, their latest review that isn't a comment counts if all of these hold:
   - it is an approval;
   - it isn't dismissed and wasn't imported;
   - it isn't by the author, or by the human an agent author acts for;
   - its author can still review (`repo.pulls.create`).

   This is the ruleset count's rule, except that an approver needn't be able to merge. Naming someone in a rule is what makes their approval count. A legal reviewer with write access is enough.
5. **What makes an approval stale.** The behaviour that already exists: when an active `pull_request` rule on the base dismisses stale reviews, only approvals of the head count, for approval rules as for the rest. Without one, an approval survives pushes, as it does for the ruleset count. A rule has no stale setting of its own. Changing a rule (its approvers, count, branches or paths) dismisses nothing: approvals already given are counted again under the rule as it now is.
6. **Self-approval.** An author can't approve their own pull request (`own_pull`), and the count leaves the author out regardless, so a rule that names its author needs someone else. A rule can also leave out those who pushed to the pull request: see [Pushers' approvals](#pushers-approvals).
7. **Bypass.** A rule has no bypass actors of its own. The emergency override (roadmap #10) gets its holder past a rule as it gets them past every ruleset: the blocker is marked `bypassed` for them. Agents never bypass.
8. **Audit.** `repo.approvalrule.created`, `.updated` (with the rule before and after) and `.deleted`, on the repo; `org.approvalrule.*` the same, on the org. A merge made under an override carries the override's id, as before.

## Org rules

GitLab has group-level approval rules (and its security policies' approval rules) that projects inherit. Hagane's org rules are those.

1. **What one is.** A repo rule's fields, and the repos it applies to, targeted as an org ruleset targets them: `repository_name` patterns (include and exclude, `~ALL` for every one) and `repository_property` custom-property targets. Neither given means every repo of the org, as no branches means every branch. Unlike an org ruleset, which must name its repos, an org rule can leave them out: a rule with no paths and no branches already applies everywhere, and requiring `~ALL` would only add a step. At most 50 an org, as a repo has.
2. **Its approvers belong to the org.** People must be members of the org (`org_members`), and teams its teams. Someone who leaves the org stops being an approver of its rules (a trigger on `org_members`). Their approval also needs them still able to review the repo's pull requests, as for a repo rule.
3. **Repos can raise the bar, not lower it.** A repo inherits each org rule that targets it. Its admins see it in the repo's list, marked as the org's (`level: org`, `source`), and can read it with `getRepoApprovalRule`, but can't change or delete it: `updateRepoApprovalRule` and `deleteRepoApprovalRule` answer 409 `inherited_rule`. There is no per-repo switch to turn one off or relax its count or its pusher setting. A repo raises the bar by adding a rule of its own: every rule that applies is checked on its own, so a repo rule "Security, twice" with the same team and a count of 2 next to the org's "Security" with 1 means two of security. GitLab lets a project override an inherited rule unless the group locks it. Hagane has only the locked behaviour, since a lower bar set in a repo would defeat the org's rule. Unlocked inheritance can come later as a per-rule setting if someone asks.
4. **Names.** Unique in the org, case aside, as repo rules are in the repo. A repo rule can share a name with an org rule. The pull request's rule list and blockers carry `level`, and a blocker's message says "(org)", so the two can be told apart. `ruleset_id` is always the rule's own id.
5. **Who manages them.** `org.rulesets.read` lists them (`listOrgApprovalRules`, `getOrgApprovalRule`), and `org.rulesets.write` changes them (org owners by default): the same permissions as org rulesets, under Org settings › Approval rules. Anyone who reads a repo's pull requests sees the org rules it inherits, as they see its own.
6. **Order.** A repo's list, and a pull request's, has the repo's own rules by name, then the inherited ones by name.

## Pushers' approvals

GitHub's setting is "Require approval of the most recent reviewable push" (`require_last_push_approval` on the pull_request rule and branch protection). Its docs say "the most recent reviewable push must be approved by someone other than the person who pushed it", and "users who have already reviewed a pull request can reapprove after the most recent push". GitHub doesn't say which pushes are reviewable, and it has no setting about committers. GitLab's "Prevent approvals by users who add commits" leaves out the Git author and committer of each commit. Dan asked for GitHub's configurable behaviour, from push-time records rather than commit authors.

1. **The setting.** Each rule, repo or org, has `pusher_approvals`:
   - `count` (the default): pushers' approvals count, as before.
   - `except_last_pusher`: GitHub's behaviour. The approval of whoever pushed the head as it is now doesn't count for the rule. Their approval counts again once someone else pushes, and the new pusher's stops counting.
   - `except_pushers`: stricter, GitLab's idea by pusher instead of committer. Nobody who pushed to the pull request's head while it was open, or pushed the head it opened with, counts.

   An agent's push bars the human it acts for too, as the author rule does. The setting is per rule. The ruleset `pull_request` rule has GitHub's `require_last_push_approval` for its own count, from the same records (see [The ruleset's last-push bar](#the-rulesets-last-push-bar)).
2. **"Reviewable push".** Hagane counts every push that moved the head: git, the API (web edits), and Hagane's own writes of the head for someone, such as Update branch, applied suggestions and resolved conflicts, which are that person's push. A push that restores a head someone else pushed earlier makes the restorer that commit's pusher.
3. **The records.** `pull_pushes` (00471) has one row per head commit of each pull request: who pushed it (and the human an agent acts for), how, and when. Rows are written as the push happens, never inferred from commit authors:
   - the ref stream (`handlePush`) records each git or API push that moves an open pull request's head, with the pusher gitdb reports;
   - a request that writes the head itself (`updatePullBranch`, `applyPullSuggestions`, `resolvePullConflicts`) records its principal, since the ref stream sees those as Hagane's own;
   - opening a pull request records who pushed the head it opens with, from `branch_last_pushes`, which the ref stream keeps for every branch: its tip and who pushed it. If the stream hasn't reached that push yet, it records it on the pull request when it does.
   
   Pushes made before migration 00471 aren't known. Pull requests opened before it bar nobody until their next push.
4. **What it doesn't do.** It doesn't dismiss approvals, as GitHub doesn't: it only leaves some out of the count. Stale approvals are still the base's `pull_request` rule's (decision 5). `getPullApprovalRules` lists each rule's `pushers_excluded`: the rule's approvers whose approval it leaves out.

## The ruleset's last-push bar

*2026-12-28.* A ruleset's `pull_request` rule takes GitHub's `require_last_push_approval` (a boolean, default false, in the rule's `parameters` beside `dismiss_stale_reviews_on_push`).

1. **What it does.** When it's true, the approval of whoever pushed the head as it is now (and of the human an agent pusher acts for) doesn't count toward that rule's `required_approving_review_count` or its `require_code_owner_review`. It is `except_last_pusher`, computed the same way (`pushersOf` over `pull_pushes`), so the two can't drift. Earlier approvals by others still count, as GitHub's docs say ("the pull request remains approved as long as someone other than the person who made the most recent changes approves it"). Nothing is dismissed.
2. **Layers.** Each `pull_request` rule that applies is checked on its own, so an enterprise or org rule with the bar binds a repo whose own rule hasn't it. Where params are combined (two `pull_request` rules in one ruleset), it is ORed, most restrictive, like the other booleans. Review tiers' counts, which combine across rulesets, leave out the last pusher when any active `pull_request` rule on the base sets it, as they count only fresh approvals when any dismisses stale ones.
3. **Approval rules.** They keep their own `pusher_approvals`: the ruleset setting doesn't change them, as the ruleset's count isn't changed by a rule's setting.
4. **Telling people.** The rule's blocker says whose approval it left out: "0 of 1 required approvals. Not counting @alice's approval: the rule needs someone other than whoever made the most recent push." The SPA's ruleset editor has the checkbox, and the merge box shows the blocker's message.
5. **Before 00471.** A pull request whose head was pushed before the push records existed has no last pusher, so the bar leaves nobody out until its next push, as for approval rules.

## Review requests

1. **When.** Opening a pull request asks each rule that applies, as CODEOWNERS does (`requestOwners`). A push that moves the head (ref stream or Hagane's own writes), or a new base (`updatePull`), asks each rule that applies now and hasn't asked yet. `pull_rule_requests` records that a rule asked, so a rule asks once on a pull request. Someone who withdraws a request isn't asked again on the next push.
2. **Whom.** The rule's people who can read the repo's pull requests, as review requests are, never the author or the human an agent author acts for. An optional rule (0 needed) asks too, since it names who is expected to look. Its teams get team requests, which any member's review answers. The earlier worry about a request to every member of a large team doesn't apply, because a team request is a single request.
3. **Records.** Each request is a `review_requested` timeline entry with `approval_rule` set to the rule's name. A request made on opening is covered by `pull.opened`'s notifications. One made later sends `pull.review_requested` with `reviewer` or `team`, so the person or team is notified as for a manual request. The ref stream asks as the pusher. A request asks as its principal, who must be able to open pull requests.
4. **Drafts wait (Dan, 2026-12-28), for CODEOWNERS too.** GitHub's docs say code owners "are not automatically requested to review draft pull requests"; they are asked when it is marked ready for review. Hagane does the same for code owners and for approval rules:
   - opening a draft asks nobody, and a push or new base while it is a draft asks nobody;
   - marking it ready asks its code owners (CODEOWNERS on the base as it is then) and each rule that applies then, sending `pull.review_requested` for each;
   - turning it back into a draft keeps the requests it has;
   - asking by hand works on a draft as before.

   CODEOWNERS had no record of whom it had asked: it asked only on opening, so it never needed one. Asking on ready made it ask again after a draft-ready cycle, so `pull_owner_requests` (00471) now records each CODEOWNERS entry (a login or `org/team`) a pull request has asked. As with rules, someone who withdrew isn't asked again on the next ready.
5. **Best effort after a move.** Asking after a head or base move runs in a savepoint. If it fails, the move stands and the failure is logged. The next push tries the rules again.

## API

| Operation | Permission |
|---|---|
| `GET /repos/{owner}/{repo}/approval-rules` (`listRepoApprovalRules`) | `repo.pulls.read` |
| `POST /repos/{owner}/{repo}/approval-rules` (`createRepoApprovalRule`) | `repo.rulesets.write` |
| `GET /repos/{owner}/{repo}/approval-rules/{rule_id}` (`getRepoApprovalRule`) | `repo.pulls.read` |
| `PATCH /repos/{owner}/{repo}/approval-rules/{rule_id}` (`updateRepoApprovalRule`) | `repo.rulesets.write` |
| `DELETE /repos/{owner}/{repo}/approval-rules/{rule_id}` (`deleteRepoApprovalRule`) | `repo.rulesets.write` |
| `GET /repos/{owner}/{repo}/pulls/{number}/approval-rules` (`getPullApprovalRules`) | `repo.pulls.read` |

| `GET /orgs/{org}/approval-rules` (`listOrgApprovalRules`) | `org.rulesets.read` |
| `POST /orgs/{org}/approval-rules` (`createOrgApprovalRule`) | `org.rulesets.write` |
| `GET /orgs/{org}/approval-rules/{rule_id}` (`getOrgApprovalRule`) | `org.rulesets.read` |
| `PATCH /orgs/{org}/approval-rules/{rule_id}` (`updateOrgApprovalRule`) | `org.rulesets.write` |
| `DELETE /orgs/{org}/approval-rules/{rule_id}` (`deleteOrgApprovalRule`) | `org.rulesets.write` |

Anyone who reads pull requests can read the rules, the repo's and those it inherits, since knowing who has to approve is part of getting a change merged. Writes are `x-agent: deny`, as ruleset writes are. A rule has `level`, `source` (the org, for an org's), `pusher_approvals`, and for an org's, `repository_name` and `repository_property`. A repo rule given either repository condition is 400. `getPullApprovalRules` lists the rules that apply to an open pull request. For each it gives the approvals that count, who gave them, whether the rule is satisfied, whether the caller bypasses it, and the paths that brought it in.

## SPA

- **Settings › Approval rules**, beside Rulesets: the list, and a form to add or change a rule (name, approvals needed, people, teams, branches, paths). Those who may read the repo's rulesets see it, and those with `repo.rulesets.write` can change it.
- **Org settings › Approval rules**, beside Rulesets: the org's rules, with the repositories they name. Property targets are set over the API and shown in the list.
- The form has the pusher setting. A repository's list marks inherited rules "From &lt;org&gt;", without Edit or Delete.
- **The merge box** lists the rules that apply, each with its count, who approved and who may, whether it is the org's, and whose approval it leaves out because they pushed. Their blockers show there instead of in the rulesets' list.

## Not doing, for now

- Approval rules in an org export (#12). The export brings rulesets, and it carries none of `approval_rules` (repo or org), `approval_rule_approvers`, `pull_pushes`, `branch_last_pushes`, `pull_rule_requests` or `pull_owner_requests`. These are left out until the export's next slice. On import the push records would come with their pull requests. `branch_last_pushes` needn't come at all.
- Rules at the enterprise level.
- A per-repo override of an inherited rule (GitLab's unlocked inheritance).

## Open questions

1. ~~GitHub's `require_last_push_approval` on the ruleset `pull_request` rule.~~ Built, 2026-12-28 (see [The ruleset's last-push bar](#the-rulesets-last-push-bar)). The importers bring no rulesets, so there is nothing to carry over yet.
2. Should `except_pushers` forget a pusher whose commits a later force-push removed? Today a push counts for as long as the pull request is open, which is the conservative choice.
