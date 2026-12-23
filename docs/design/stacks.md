# Stacked pull requests

A pull request is **stacked** on another when its base is the other's head,
a branch of the same repo. Nothing more is stored: the stack is read from the
open pull requests' branches (`getPullStack`), bottom first.

## Restacking

When the pull request below merges, those stacked on it **restack**
(`restackPull`): their base becomes its base. How the head moves depends on
how the lower pull request merged:

| Merged by | What happens to the head |
|---|---|
| merge commit, fast-forward, or a push | nothing: its commits are in the base as they are |
| squash or rebase | rebased onto the base with the lower head as upstream (`git rebase --onto base lower-head`), so only its own commits move |

The rebase uses gitdb's `MergeBranch` `upstream` field, with method
`REBASE_ONTO_SOURCE`. A plain rebase after a squash would replay the lower
pull request's commits again and conflict with its squash. Pull requests
stacked on a rebased head follow it: each is rebased onto the new tip, with
the old tip as upstream, all the way up (at most 50).

A head that can't be rebased (a conflict, a ruleset refusing the force-push,
a fork where the merger can't push, a head that moved meanwhile) is still
retargeted. Its `restacked` timeline entry records the reason and any
conflicting paths, and the author resolves it by updating the branch.

**Who restacks:**

- `mergePull` restacks at once, in the merge's transaction, as the merger.
- A merge by the merge queue or by a push leaves a row in `pull_restacks`,
  queued by a trigger on `pulls.merged_at`, so every merge path is covered.
  The restack worker runs `restackPull` as whoever merged, through the same
  middleware as auto-merge. With no live merger it does nothing, and the
  stack view offers **Restack** to anyone who can merge.

## Merging a stack

`mergePullStack` on a pull request merges it and every pull request below
it, bottom first, into the stack's base. Before anything merges, each is
checked as if it were based on the stack's base: draft, head present,
rulesets (`mergeBlockers`), linear history, and branch deletion. A base that
merges through a merge queue is refused; queue the pull requests one by one
instead. Each merge restacks the one above, which then merges at its new
head. If one fails partway, the stack stops there and the response's
`stopped` says which one and why. Those below it stay merged.

A merge in git can't be undone, so each one has a savepoint of its own in the
request's transaction. A later merge failing, even with gitdb down, stops the
stack there and keeps the records of those already merged. Only when the first
one fails that way does the request itself fail. A restack failing after a
merge is undone the same way, for `mergePull` too, and the restack worker
tries it again.
