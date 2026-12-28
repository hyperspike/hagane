# Named approval rules

*Design, 2026-12-27. Built the same day: migration 00280, `internal/server/approval_rules.go`, the SPA's Settings › Approval rules and the merge box's rule list.*

A ruleset's `pull_request` rule counts approvals from anyone who may merge. CODEOWNERS asks for an owner of each file it covers, and review tiers raise the count as the change gets riskier. None of them says "two of the security team, and one of legal for the licence files", with the security team's approvals counted separately from everyone else's. GitLab's approval rules do. This is that: a rule has a name, its own approvers, a count, and the branches and paths it applies to.

## Decisions

1. **Where rules live: the repo.** A rule belongs to one repo (`approval_rules`), managed by those who manage its rulesets (`repo.rulesets.write`, so repo admins). Rulesets aren't their home. Approvers are people and teams, kept by id, so a rename doesn't break a rule the way it breaks a CODEOWNERS line. An org or enterprise ruleset can't name a repo's people. Org-level rules, inherited by repos the way org rulesets are, wait for someone to ask for them (see the open questions).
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
6. **Self-approval.** An author can't approve their own pull request (`own_pull`), and the count leaves the author out regardless, so a rule that names its author needs someone else. Hagane doesn't block approval by people who pushed commits to the pull request, which GitLab offers. That is an open question.
7. **Bypass.** A rule has no bypass actors of its own. The emergency override (roadmap #10) gets its holder past a rule as it gets them past every ruleset: the blocker is marked `bypassed` for them. Agents never bypass.
8. **Audit.** `repo.approvalrule.created`, `.updated` (with the rule before and after) and `.deleted`, on the repo. A merge made under an override carries the override's id, as before.

## API

| Operation | Permission |
|---|---|
| `GET /repos/{owner}/{repo}/approval-rules` (`listRepoApprovalRules`) | `repo.pulls.read` |
| `POST /repos/{owner}/{repo}/approval-rules` (`createRepoApprovalRule`) | `repo.rulesets.write` |
| `GET /repos/{owner}/{repo}/approval-rules/{rule_id}` (`getRepoApprovalRule`) | `repo.pulls.read` |
| `PATCH /repos/{owner}/{repo}/approval-rules/{rule_id}` (`updateRepoApprovalRule`) | `repo.rulesets.write` |
| `DELETE /repos/{owner}/{repo}/approval-rules/{rule_id}` (`deleteRepoApprovalRule`) | `repo.rulesets.write` |
| `GET /repos/{owner}/{repo}/pulls/{number}/approval-rules` (`getPullApprovalRules`) | `repo.pulls.read` |

Anyone who reads pull requests can read the rules, since knowing who has to approve is part of getting a change merged. Writes are `x-agent: deny`, as ruleset writes are. `getPullApprovalRules` lists the rules that apply to an open pull request. For each it gives the approvals that count, who gave them, whether the rule is satisfied, whether the caller bypasses it, and the paths that brought it in.

## SPA

- **Settings › Approval rules**, beside Rulesets: the list, and a form to add or change a rule (name, approvals needed, people, teams, branches, paths). Those who may read the repo's rulesets see it, and those with `repo.rulesets.write` can change it.
- **The merge box** lists the rules that apply, each with its count, who approved and who may. Their blockers show there instead of in the rulesets' list.

## Not doing, for now

- Asking a rule's approvers for their review when a pull request opens. CODEOWNERS does this, but a rule's approvers can be a large team, and a request to every member would be noise. Someone requests the team instead.
- Approval rules in an org export (#12). The export brings rulesets, and these are left out until the export's next slice.
- Rules at the org or enterprise level.

## Open questions

1. Org-level rules that repos inherit, as GitLab's group-level approval settings and its security policies' approval rules do?
2. Should a commit's pusher's approval not count, as GitLab's "prevent approvals by users who add commits" does? Hagane doesn't record who pushed each commit of a pull request. It could use the push events.
3. Should a pull request automatically ask a rule's approvers, or their team, for a review when it opens?
