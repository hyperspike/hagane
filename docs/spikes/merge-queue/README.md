# Spike 4: speculative merge in gitdb (2026-12-20)

**Question:** can gitdb build a merge-queue batch on `merge-tree --write-tree`, through its normal write path (Compute, Promote, the CAS), so that the forge's queue needs no git of its own? This unblocks SpeculativeMerge in gitdb's M5.W3.

**Answer: yes.**
- **One RPC builds a batch.** `OperationService.SpeculativeMerge` takes up to 100 pull requests and builds them into a stack of candidate commits. Candidates are published at refs only the forge can write, or not published at all.
- **Landing is an existing RPC.** It is one `UpdateRefs`: a fast-forward of the target with its expected old value, and the same call deletes the batch's refs.
- **No git in the forge.** The forge never writes git objects. A target that moved under the queue is a clean ABORTED, which the forge answers by rebuilding the batch on the new tip.
- **Speed.** On llama.cpp:
  - one PR: 66 ms as a dry run, 138 ms published;
  - a batch of 20: about 690 ms.

The code is on gitdb branch `m5-r3-speculative-merge`, in the worktree `gitdb-spikes`, shared with [spike 3](../page-views/README.md). Not merged. The files are `proto/gitdb/git/v1/operation.proto` and `internal/gitapi/speculative.go`, plus `compute.go`, whose rebase replay is now shared.

## The RPC

```proto
rpc SpeculativeMerge(SpeculativeMergeRequest) returns (SpeculativeMergeResponse);

message SpeculativeMergeRequest {
  WriteHeader header = 1;            // idempotency key, act-as
  string target_branch = 2;          // main
  string expected_target = 3;        // the tip the batch is built on; required
  repeated SpeculativeEntry entries = 4;  // 1..100, queue order
  Signature committer = 5;
}
message SpeculativeEntry {
  string source = 1;                 // the PR's head commit id
  MergeMethod method = 2;            // MERGE (default), SQUASH, REBASE, FAST_FORWARD
  Signature author = 3;              // squash/merge author; default the committer
  bytes message = 4;                 // default "Merge <source> into <target>"
  string ref = 5;                    // refs/merge-queue/... or refs/pull/<n>/merge; "" = don't publish
  string ref_old_target = 6;         // ref's current target; "" = must not exist
}
message SpeculativeResult {
  string source_id = 1;
  string commit_id = 2;              // the candidate: target + every entry so far that went in
  string tree_id = 3;
  bool skipped = 4;                  // conflicts, or can't be applied as asked
  repeated Conflict conflicts = 5;   // W4's structured conflicts
  string reason = 6;
  bool up_to_date = 7;               // already in the stack: nothing to merge
}
```

Each candidate is built on the last candidate that went in, starting from `expected_target`. So candidate *k* is "target plus PRs 1..k", leaving out any skipped PR.
- **Merge and squash** run `merge-tree --write-tree --merge-base` and then `commit-tree`, with one parent for squash and two for merge.
- **Rebase** replays the PR's commits one by one, using the same code as `MergeBranch`. One budget of 1000 commits is shared by the whole call.
- **Fast-forward** works only for the first entry that still applies, and only if the PR head descends from the stack. Otherwise the entry is skipped.

**Skip, don't fail.** An entry that conflicts, can't be replayed (it contains a merge), or isn't a fast-forward is reported as skipped, with W4's structured conflicts or a reason, and the stack carries on without it. The batch still gets its CI run, and the forge removes that one PR from the queue and tells its author. Failing the whole call would cost every other PR in the batch a round trip. GitHub's and GitLab's queues behave the same way.

**Publishing.**
- The candidates are an ordinary gitdb write: the node's Compute builds them in a quarantine, then Prepare on the write quorum, RunHooks and the CAS. So the published refs appear in the ref event stream, the forge's CI fetches them like any ref, and a retry with the same idempotency key is `already_applied`.
- **Where refs can go.** The refs must be under `refs/merge-queue/`, or be a PR's `refs/pull/<n>/merge`. The router already keeps both namespaces for the forge's service account (`reservedRefs`). A user's token gets PermissionDenied, even with write access.
- **Dry runs.** A call with no refs publishes nothing and only reports. The forge uses that to answer "would this merge cleanly with the queue ahead of it?" on the PR page.
- **Each ref has an expected old target.** A queue ref must not exist yet, because batches use fresh names. A PR's test-merge ref is moved from its current value, which lets the forge keep `refs/pull/<n>/merge` current as main moves without deleting it first.
- **The target branch is never written by this RPC.** Only the landing step moves it.

## The forge's merge queue on top

```
             enqueue                 build batch                  CI green on candidate k
  PR ready ───────────▶ queued ───────────────────▶ testing ─────────────────────────────▶ landing
                          ▲  SpeculativeMerge(expected_target=main@T,       │                │
                          │    entries=[PR1..PRn],                          │ CI red on k    │ UpdateRefs:
                          │    ref=refs/merge-queue/main/<batch>/<i>)       ▼                │  main: T → c_k
                          │                                          bisect / drop PR k      │  delete batch refs
                          │                                                 │                │
                          └──────────── rebuild on new tip ◀────────────────┴── ABORTED ◀────┘
                                           (main moved: hotfix, another queue)    (main ≠ T)
```

1. **Build.** Take the next n queued PRs and call SpeculativeMerge on main's current tip T, with one ref per entry: `refs/merge-queue/main/<batch-id>/<i>`. Each skipped PR leaves the queue with its conflicts attached. CI starts on each published candidate. Testing only the last one is cheaper, and bisects when it fails.
2. **Land.** When candidate k is green, call `UpdateRefs` with `refs/heads/main: T → c_k` and the deletion of the batch's refs, all in one atomic write. A fast-forward passes the force-push check, and every ref rule and PolicyHook still applies: the queue gets no bypass. PRs 1..k are merged, and the forge records each one's own candidate `c_i` as its merge commit. PRs after k stay in the queue for the next batch.
3. **Main moved.** If someone pushed to main in the meantime (a hotfix, or an admin), the landing write is ABORTED because main is no longer T. The forge rebuilds the batch on the new tip and reruns CI. Nothing half-lands, because the CAS is the only gate. This was tested end to end in gitdb (`TestPageViewsAndMergeQueue`).
4. **Idempotency.** Each SpeculativeMerge and each landing carries an idempotency key derived from (batch id, attempt), so a forge that crashes between sending and recording retries safely. A retried SpeculativeMerge answers `already_applied` with no results. The forge then reads the candidate refs back with `ListRefs`, since publishing them is exactly what the first call did. A dry run has no side effects and needs no key.

The PR page uses the same RPC with one entry and `ref: refs/pull/<n>/merge`, published on every push to the PR or to main. This is the "test merge" commit that GitHub-style CI checks out.

## Measurements

These come from the same single-node setup as spike 3 (`TestPageLatency`, Xcode's git binary). There are 20 PR branches, each of which changes its own file on top of main through `CommitFiles`. "Published" includes Prepare, the hooks and the CAS for the new refs.

| Batch | llama.cpp dry run | llama.cpp published | forge-operator dry run | forge-operator published |
|---|---|---|---|---|
| 1 PR | 66 ms | 138 ms | 60 ms | 131 ms |
| 5 PRs | 201 ms | 221 ms | 186 ms | 204 ms |
| 20 PRs | 693 ms | 674 ms | 623 ms | 618 ms |

All values are warm p50. The first published call of each size took 40–145 ms more.

- **Cost grows linearly at about 33 ms per entry**: one `merge-tree` and one `commit-tree`, each about 4 ms of spawn cost plus the merge itself. The repo's size barely matters, because `merge-tree` works on trees, not on the working copy.
- **Publishing costs about 70 ms more** at 1 entry, and less as the batch grows, because the push path's fixed costs are shared by the whole batch.
- **What dominates:** a queue of 20 builds in under a second, against CI runs measured in minutes, so the RPC's cost is never the bottleneck.
- **What to do if it ever is:** git ≥ 2.45's `git replay` and `merge-tree --stdin`, which do many merges in one process, would remove most of the per-entry spawns.

## Findings

1. **Promote and the CAS needed nothing new.** The candidates are just new refs in a compute's result, and landing is an existing `UpdateRefs`. The only new rule lives in the node (`candidateRef`), together with the router's existing reservation of the namespaces.
2. **Skipping is the right failure mode for a batch.** If the call failed on the first conflict, the forge would have to drop that PR and call again, once per conflicting PR, before CI could start. With skipping, one call finds every conflicting PR in the batch.
3. **`refs/pull/<n>/merge` needs `ref_old_target`.** A queue's refs are always new, but a PR's test-merge ref is long-lived. Without an expected old value, the forge would have to delete it and recreate it, which makes two writes and two events per update.
4. **Rebase shares a budget.** Replaying 20 PRs of 50 commits each is 1000 `merge-tree` calls. The budget (1000 commits per call) bounds a batch's cost the same way `MergeBranch` bounds a single rebase.
5. **The candidate commits are deterministic given the committer's date.** If the forge sets `committer.when` explicitly, a rebuilt batch with the same inputs gets the same ids, so "did CI already test this commit?" is a lookup. (Not tested in the spike.)

## Not done

- **The queue itself.** The forge's merge-queue service (its state machine, how batches are sized, bisecting, and the UI) is application code for later. This spike only shows that gitdb gives it everything it needs.
- **Required checks on the landed commit.** GitHub's queue requires checks on the candidate, not on the PR head. That is a forge policy, recorded here for the PR design (`research/inventory/pull-requests.md`).
- **Batches beyond 100 entries**, and a streaming response for very large ones.
