# Emergency override (roadmap #10)

A rule that blocks the fix for an outage, such as a required check that can't run or a review nobody can give tonight, today means editing the ruleset, which then stays edited. Forgejo gives instance admins `force_merge` and lets them bypass protections, silently. Hagane decided for v1 to replace both with one emergency override (architecture §4.9): only people the enterprise trusts with it, never bots or agents, with a written reason, for a set time, always audited, and org owners told.

## Decisions

1. **Who.** A new enterprise permission, `enterprise.overrides.write`. Enterprise owners have it. Custom roles are for repos and orgs only (`roles_custom_level`), so for now only owners have it; a team on call having it without owning the enterprise waits for custom enterprise roles. Seeing an enterprise's overrides needs `enterprise.overrides.read`. Both are read through the request's credential: a token has them only with the `overrides` scope. Only a person (a principal of kind `user`) may start one: `x-agent: deny` refuses agents' tokens, and the database refuses any principal that isn't a user, so bots can't either.
2. **For one person, one repo, for a while.** An override names a repo of the enterprise and the issue or pull request it's for, in that repo: where the reason is discussed. It has a written reason of at least 20 characters, and lasts 1 to 240 minutes, 60 if none is given. It can't be extended: you start another, with a reason again. At most one is active for a person on a repo.
3. **What it overrides: rulesets, not permissions.** While it's active, its holder counts as a bypass actor of every ruleset on the repo, at every level, the enterprise's too, for both merges and pushes. It doesn't change what they can do: they still need write access to push, and to merge. It never lifts secret scanning's push protection, which nothing bypasses. An agent acting for its holder gets none of it, as with any bypass.
4. **How it ends.** At its end time, or earlier when its holder, or anyone else with `enterprise.overrides.write`, ends it. Ending one is a write like starting one: audited, with a timeline event.
5. **What's recorded.**
   - The audit log: `override.started` and `override.ended`.
   - Every audited write its holder makes on the repo while it's active carries the override's id in its detail, so a merge done under it is found by it.
   - Each push over git under it is audited as `override.used`, with the ref, before and after, as a push over git has no request of its own to carry it.
   - The thread's timeline: `override_started` and `override_ended`, with the reason and the end time.
6. **Who's told.** The repo's org owners are told in their inbox, and by email, as if mentioned on the thread the override names, and so is everyone who takes part in or follows that thread.
7. **Confidential issues.** An override names only a thread its starter can read: one they can't, a confidential issue included, is as one that doesn't exist. Those who read the repo's issues see an override, and its reason, only if they see the issue it names, as its reason may say what a confidential issue does; its holder and the enterprise's readers always do. Its `override.started` event is read as the thread's events are, and the inbox tells only those who read the thread. Each override keeps the repo's name and the issue's number as they were at its start, so the enterprise's readers list it whether or not they read that repo.

## Slices

1. **Overrides** (00167): the table and its functions, bypass while active (`hagane_ruleset_bypassed`), the API (start, end, list an enterprise's, list a repo's active ones), audit, the timeline events and the notification.
2. **The SPA**: start one from a blocked pull request's merge box (for those with `enterprise.overrides.write`), a banner on every page of a repo while one is active (ending it there for its holder and those who may), the two timeline events, and the enterprise's list under Enterprise settings › Emergency overrides. Starting one for an issue, rather than a pull request, is API-only for now; so is starting one from a repo's rulesets page.

## Time

An override's start and end are the database's clock (`now()`), which `hagane_ruleset_bypassed` reads too: the check is in SQL, where the merge, the hook and the API all reach it, and it has no clock of the request's to read.

## Not doing

- Overriding permissions, or impersonating someone: an override is about rules. Admin impersonation (research/enterprise.md) would reuse this model later.
- Approval of an override by a second person: it's an emergency, and the record, the timeline and the owners being told stand in for it. An enterprise that wants two people can keep `enterprise.overrides.write` in a role that only an on-call group holds.
