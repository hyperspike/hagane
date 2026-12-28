# Approval rules

An approval rule says who has to approve a pull request before it merges:
for example, two of the security team for anything under `auth/`, or one
of legal for licence files. Each rule has its own approvers and count, and
every rule that applies has to be satisfied, as well as what the base
branch's rulesets need. The design is
[named approval rules](../design/approval-rules.md).

## Making a rule

In the repository, open **Settings › Approval rules** and choose **New
rule**. You need to be able to change the repository's rulesets (repo
admins can).

- **Name**: what the pull request shows, as in "Security: 1 of 2
  approvals".
- **Approvals needed**: 0 to 20. With 0 the rule is optional. It shows who
  is expected to look, and it never blocks.
- **People**: logins of people who can review the repository's pull
  requests. They don't need to be able to merge.
- **Teams**: slugs of the org's teams. Members of the teams below a team
  count too.
- **Branches**: the base branches the rule applies to, with rulesets'
  patterns: `~DEFAULT_BRANCH`, `release/*`. Leave it empty for every
  branch.
- **Paths**: globs, one a line: `auth/**`, `**/*.sql`, `LICENSE`. The rule
  applies when a pull request changes a matching file. Leave it empty for
  every pull request.

Over the API, the same rule is:

```
curl -X POST https://hagane.example/api/v1/repos/acme/widgets/approval-rules \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Security", "required_approvals": 2, "teams": ["security"],
       "branches": ["~DEFAULT_BRANCH"], "paths": ["auth/**"]}'
```

## On a pull request

The merge box lists each rule that applies, how many approvals it has,
who gave them and who else may. Until a rule has its approvals, merging,
the merge queue and auto-merge wait. Over the API, merging answers 409
`merge_blocked`, naming the rule. `GET
/repos/{owner}/{repo}/pulls/{number}/approval-rules` gives each rule's
state.

Which approvals count:

- an approver's latest review, if it is an approval that hasn't been
  dismissed;
- never the author's own;
- only approvals of the latest commit, when a ruleset on the base branch
  dismisses stale reviews on push. Otherwise an approval survives pushes.

When you change a rule, approvals already given count again under the
rule as it is now.

## In an emergency

A rule has no bypass list. Someone with an
[emergency override](../design/emergency-override.md) on the repository
gets past approval rules as they get past rulesets, and the merge is
audited under the override.

## Audit

Making, changing and deleting a rule is audited as
`repo.approvalrule.created`, `repo.approvalrule.updated` (with the rule
as it was) and `repo.approvalrule.deleted`.
