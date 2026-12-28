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
- **Approvals from those who pushed**: whether the approval of someone who
  pushed to the pull request counts. *Count them* is the default. *Don't
  count whoever pushed the head* is GitHub's "require approval of the most
  recent reviewable push": the person whose push made the head what it is
  needs someone else's approval. *Don't count anyone who pushed to it* is
  stricter. Hagane records each push as it happens, Update branch and
  applied suggestions included, rather than going by commit authors.

Over the API, the same rule is:

```
curl -X POST https://hagane.example/api/v1/repos/acme/widgets/approval-rules \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Security", "required_approvals": 2, "teams": ["security"],
       "branches": ["~DEFAULT_BRANCH"], "paths": ["auth/**"]}'
```

## Rules for every repository of an org

Org owners can make rules that the org's repositories inherit, under
**Org settings › Approval rules**. An org rule has the same fields, plus
the repositories it applies to: name patterns (`api-*`), and over the API,
custom properties (`repository_property`), as for an org ruleset. With
neither, it applies to every repository of the org. Its people must be
members of the org.

A repository's **Settings › Approval rules** lists the rules it inherits,
marked as the org's. Its admins can't change or delete them: the API
answers 409 `inherited_rule`. To ask for more than the org does, add a
rule of the repository's own. Every rule that applies has to be satisfied,
so a repository rule that needs two of the security team, next to the
org's rule that needs one, means two.

```
curl -X POST https://hagane.example/api/v1/orgs/acme/approval-rules \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Security", "teams": ["security"], "paths": ["auth/**"],
       "pusher_approvals": "except_last_pusher",
       "repository_name": {"include": ["~ALL"], "exclude": ["sandbox-*"]}}'
```

## On a pull request

Opening a pull request asks each rule that applies for a review: its
people (never the author) and its teams, as team requests. A later push,
or a new base, that brings a rule in asks that rule then. A rule asks
once, so a request someone withdraws isn't made again.

A draft pull request asks nobody, from its rules or from CODEOWNERS, as on
GitHub. Marking it ready asks both, as they stand then. Turning it back
into a draft keeps its requests, and you can still ask someone by hand on
a draft.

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
- not a pusher's, when the rule says so (the head's pusher, or anyone who
  pushed to it);
- only approvals of the latest commit, when a ruleset on the base branch
  dismisses stale reviews on push. Otherwise an approval survives pushes.

A ruleset's `pull_request` rule has its own version of the pusher bar,
GitHub's `require_last_push_approval` ("Don't count the approval of
whoever pushed the head" in the ruleset editor). It applies to that
rule's approval count and code owner review, and to review tiers, but not
to approval rules, which go by their own setting. When it leaves someone
out, the rule's blocker in the merge box names them.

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
as it was) and `repo.approvalrule.deleted`, and an org's rules as
`org.approvalrule.created`, `.updated` and `.deleted`.

An org export doesn't carry approval rules yet, the org's or its
repositories': make them again after an import.
