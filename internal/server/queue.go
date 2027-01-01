package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The merge queue (00047). A merge_queue rule on a branch sends its pull
// requests through enqueuePull; the worker (MergeQueues) batches the head
// of each queue with SpeculativeMerge, waits for the branch's required
// statuses on each candidate, and lands the longest prefix that passed.

// queueRule is the merge_queue rule for merges into base, for the caller.
func (s *Server) queueRule(ctx context.Context, sc scope, base string) (*rules.QueueRule, error) {
	rows, err := q(ctx).RepoRulesets(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	return rules.Queue(repoRulesets(rows), rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}, fullRef(base)), nil
}

func queueRef(base string, entry uuid.UUID) string {
	return "refs/merge-queue/" + base + "/" + entry.String()
}

func (s *Server) EnqueuePull(ctx context.Context, req api.EnqueuePullRequestObject) (api.EnqueuePullResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if err := pullOpen(i, p); err != nil {
		return nil, err
	}
	if p.Draft {
		return nil, problem(http.StatusConflict, "draft", "The pull request is a draft: mark it ready for review first.")
	}
	qr, err := s.queueRule(ctx, sc, p.BaseRef)
	if err != nil {
		return nil, err
	}
	if qr == nil {
		return nil, problem(http.StatusConflict, "no_merge_queue", p.BaseRef+" has no merge queue: merge the pull request instead.")
	}
	if qr.Params.Method == string(api.MergeMethodMerge) {
		if err := s.linearCheck(ctx, sc.repo, fullRef(p.BaseRef), qr.Params.Method, "", "", "enqueuePull"); err != nil {
			return nil, err
		}
	}
	cur, err := s.pullAPI(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	var msgs []string
	for _, b := range blocking(cur.MergeBlockers) {
		if b.Kind != api.BlockerBehind { // the queue tests it on the tip
			msgs = append(msgs, b.Message+" ("+blockerSource(b)+")")
		}
	}
	if len(msgs) > 0 {
		return nil, problem(http.StatusConflict, "merge_blocked", strings.Join(msgs, " "))
	}
	if cur.Head.Sha == "" {
		return nil, problem(http.StatusConflict, "head_missing", "The branch "+p.HeadRef+" is gone.")
	}
	if err := s.hiddenRange(ctx, sc.repo, cur.Base.Sha, cur.Head.Sha); err != nil {
		return nil, err
	}
	e, err := q(ctx).EnqueuePull(ctx, db.EnqueuePullParams{RepoID: sc.rid, IssueID: i.ID, BaseRef: p.BaseRef, HeadSha: cur.Head.Sha,
		Method: qr.Params.Method, EnqueuedBy: ptrUUID(sc.p.ID), At: s.now()})
	if store.IsUniqueViolation(err, "merge_queue_entries_active") {
		return nil, problem(http.StatusConflict, "queued", "The pull request is in the merge queue already.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	entries, err := s.queueAPI(ctx, sc, p.BaseRef)
	if err != nil {
		return nil, err
	}
	out := api.MergeQueueEntry{}
	for _, x := range entries {
		if x.Id == e.ID {
			out = x
		}
	}
	if err := s.timeline(ctx, sc, i.ID, "added_to_merge_queue", map[string]any{"base": p.BaseRef, "position": out.Position}); err != nil {
		return nil, internalError(err)
	}
	pullAudited(ctx, i, map[string]any{"base": p.BaseRef, "head_sha": cur.Head.Sha, "method": qr.Params.Method})
	pullEvent(ctx, "pull.enqueued", cur, map[string]any{"entry": out})
	return api.EnqueuePull200JSONResponse(out), nil
}

func (s *Server) DequeuePull(ctx context.Context, req api.DequeuePullRequestObject) (api.DequeuePullResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	e, err := q(ctx).ActiveQueueEntry(ctx, i.ID)
	if store.NotFound(err) {
		pullAudited(ctx, i, map[string]any{"was_queued": false})
		return api.DequeuePull204Response{}, nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	now := s.now()
	if _, err := q(ctx).DequeuePull(ctx, db.DequeuePullParams{ID: e.ID, At: now}); err != nil {
		return nil, internalError(err)
	}
	if e.BatchID != nil {
		if err := q(ctx).FailQueueBatch(ctx, db.FailQueueBatchParams{ID: *e.BatchID, At: now}); err != nil {
			return nil, internalError(err)
		}
		if err := q(ctx).RequeueBatch(ctx, db.RequeueBatchParams{BatchID: e.BatchID, At: now}); err != nil {
			return nil, internalError(err)
		}
	}
	if err := s.timeline(ctx, sc, i.ID, "removed_from_merge_queue", map[string]any{"base": p.BaseRef, "reason": "dequeued"}); err != nil {
		return nil, internalError(err)
	}
	pullAudited(ctx, i, map[string]any{"was_queued": true, "base": p.BaseRef})
	emit(ctx, "pull.dequeued", "repo.pulls.read", map[string]any{"pull": map[string]any{"number": i.Number}, "base": p.BaseRef,
		"reason": "dequeued"})
	return api.DequeuePull204Response{}, nil
}

func (s *Server) ListMergeQueue(ctx context.Context, req api.ListMergeQueueRequestObject) (api.ListMergeQueueResponseObject, error) {
	sc := s.issueScope(ctx)
	branch := strings.TrimPrefix(req.Params.Branch, "refs/heads/")
	if branch == "" {
		branch = sc.repo.DefaultBranch
	}
	entries, err := s.queueAPI(ctx, sc, branch)
	if err != nil {
		return nil, err
	}
	return api.ListMergeQueue200JSONResponse(api.MergeQueue{Branch: branch, Entries: entries}), nil
}

// queueAPI is a branch's queue, in order.
func (s *Server) queueAPI(ctx context.Context, sc scope, branch string) ([]api.MergeQueueEntry, error) {
	rows, err := q(ctx).QueueEntries(ctx, db.QueueEntriesParams{RepoID: sc.rid, BaseRef: branch})
	if err != nil {
		return nil, internalError(err)
	}
	var ids []uuid.UUID
	for _, r := range rows {
		ids = append(ids, idsOf(r.EnqueuedBy)...)
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	out := []api.MergeQueueEntry{}
	for n, r := range rows {
		out = append(out, api.MergeQueueEntry{Id: r.ID, Number: r.Number, Title: r.Title, State: api.MergeQueueEntryState(r.State),
			Position: n + 1, Base: r.BaseRef, HeadSha: r.HeadSha, CandidateSha: r.CandidateSha, Method: api.MergeMethod(r.Method),
			EnqueuedBy: refOf(by, r.EnqueuedBy), EnqueuedAt: r.EnqueuedAt})
	}
	return out, nil
}

// RunMergeQueue works the merge queues every interval until ctx ends.
func (s *Server) RunMergeQueue(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := metrics.Run(ctx, "merge_queue", s.MergeQueues); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("merge queue", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// MergeQueues works each queue once: a batch being tested lands or fails
// on its statuses; a queue with none builds one.
func (s *Server) MergeQueues(ctx context.Context) error {
	qs := s.store.Queries()
	gctx := AsService(ctx)
	stale, err := qs.QueueStaleRefs(ctx)
	if err != nil {
		return err
	}
	for _, b := range stale {
		key := RepoKey{ID: b.RepoID.String(), GitdbID: b.GitdbID}
		var dels []RefUpdate
		for _, ref := range b.Refs {
			if cur, ok, err := s.git.Ref(gctx, key, ref); err == nil && ok {
				dels = append(dels, RefUpdate{Name: ref, Old: cur, Full: true})
			}
		}
		if len(dels) > 0 {
			if err := s.git.UpdateRefs(gctx, key, dels...); err != nil {
				slog.Warn("merge queue: delete a batch's refs", "repo", b.RepoID, "err", err)
				continue
			}
		}
		if err := qs.QueueRefsGone(ctx, b.BatchID); err != nil {
			return err
		}
	}
	rows, err := qs.QueueState(ctx)
	if err != nil {
		return err
	}
	for len(rows) > 0 {
		n := 1
		for n < len(rows) && rows[n].RepoID == rows[0].RepoID && rows[n].BaseRef == rows[0].BaseRef {
			n++
		}
		if err := s.workQueue(ctx, rows[:n]); err != nil {
			slog.Warn("merge queue", "repo", rows[0].Owner+"/"+rows[0].Repo, "branch", rows[0].BaseRef, "err", err)
		}
		rows = rows[n:]
	}
	return nil
}

// workQueue works one branch's queue, es in order.
func (s *Server) workQueue(ctx context.Context, es []db.QueueStateRow) error {
	qs := s.store.Queries()
	now := s.now()
	first := es[0]
	key := RepoKey{ID: first.RepoID.String(), GitdbID: first.GitdbID}
	remove := func(e db.QueueStateRow, state, reason string) error {
		return qs.QueueRemove(ctx, db.QueueRemoveParams{EntryID: e.EntryID, State: state, Reason: reason, At: now})
	}
	rows, err := qs.RepoRulesets(ctx, first.RepoID)
	if err != nil {
		return err
	}
	sets := repoRulesets(rows)
	repo, ref := rules.Repo{Name: first.Repo, DefaultBranch: first.DefaultBranch}, fullRef(first.BaseRef)
	qr := rules.Queue(sets, repo, ref)
	var checks rules.StatusCheckParams
	for _, r := range rules.PullRequests(sets, repo, ref) {
		if r.Checks != nil && !r.Evaluate {
			checks = checks.Merge(*r.Checks)
		}
	}
	var workflows []string
	for _, w := range rules.RequiredFor(sets, repo, ref) {
		if !w.Evaluate && !slices.Contains(workflows, w.Key()) {
			workflows = append(workflows, w.Key())
		}
	}
	// Entries whose pull request changed leave; a batch they were in ends.
	ended := map[uuid.UUID]bool{}
	live := es[:0:0]
	for _, e := range es {
		reason := ""
		switch {
		case qr == nil:
			reason = "no_merge_queue"
		case !e.Open:
			reason = "closed"
		case e.Draft:
			reason = "draft"
		case e.HeadSha != e.EntryHead:
			reason = "head_moved"
		}
		if reason == "" {
			live = append(live, e)
			continue
		}
		if err := remove(e, "removed", reason); err != nil {
			return err
		}
		if e.BatchID != uuid.Nil {
			ended[e.BatchID] = true
		}
	}
	for b := range ended {
		if err := qs.QueueEnd(ctx, db.QueueEndParams{BatchID: b, At: now}); err != nil {
			return err
		}
	}
	if len(ended) > 0 || len(live) == 0 {
		return nil // built again next time
	}
	if live[0].State == "batched" {
		var batch []db.QueueStateRow
		for _, e := range live {
			if e.State == "batched" && e.BatchID == live[0].BatchID {
				batch = append(batch, e)
			}
		}
		return s.testBatch(ctx, key, batch, checks, workflows)
	}
	return s.buildBatch(ctx, key, live, qr.Params)
}

// buildBatch batches the first entries of a queue on its branch's tip.
func (s *Server) buildBatch(ctx context.Context, key RepoKey, es []db.QueueStateRow, p rules.QueueParams) error {
	qs := s.store.Queries()
	gctx, now := AsService(ctx), s.now()
	base := es[0].BaseRef
	es = es[:min(len(es), p.MaxEntries)]
	tip, ok, err := s.git.Branch(gctx, key, base)
	if err != nil {
		return err
	}
	if !ok {
		for _, e := range es {
			if err := qs.QueueRemove(ctx, db.QueueRemoveParams{EntryID: e.EntryID, State: "removed", Reason: "base_missing", At: now}); err != nil {
				return err
			}
		}
		return nil
	}
	// An agent's entry that would change a file hidden from it leaves:
	// checked when it was enqueued, and again on the tip it would merge onto.
	keep := es[:0:0]
	for _, e := range es {
		hit, err := s.queueHidden(gctx, key, e, tip)
		if err != nil {
			return err
		}
		if hit {
			if err := qs.QueueRemove(ctx, db.QueueRemoveParams{EntryID: e.EntryID, State: "failed", Reason: "hidden_from_agents", At: now}); err != nil {
				return err
			}
			continue
		}
		keep = append(keep, e)
	}
	if es = keep; len(es) == 0 {
		return nil
	}
	specs := make([]SpecEntry, len(es))
	for n, e := range es {
		specs[n] = SpecEntry{Source: e.EntryHead, Method: e.Method, Message: queueMessage(e), Ref: queueRef(base, e.EntryID),
			Author: authorOf(&Principal{Login: e.EnqueuerLogin}, now)}
	}
	results, err := s.git.SpeculativeMerge(gctx, key, base, tip, specs)
	if errors.Is(err, ErrRefConflict) {
		return nil // the branch moved: next time
	}
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	var cands, refs []string
	for n, r := range results {
		if r.Skipped {
			reason := "conflicts"
			if r.Reason != "" {
				reason = r.Reason
			}
			if err := qs.QueueRemove(ctx, db.QueueRemoveParams{EntryID: es[n].EntryID, State: "failed", Reason: reason, At: now}); err != nil {
				return err
			}
			continue
		}
		ids, cands, refs = append(ids, es[n].EntryID), append(cands, r.Commit), append(refs, specs[n].Ref)
	}
	if len(ids) == 0 {
		return nil
	}
	_, err = qs.QueueBatch(ctx, db.QueueBatchParams{RepoID: es[0].RepoID, BaseRef: base, BaseSha: tip,
		Deadline: now.Add(time.Duration(p.TimeoutMinutes) * time.Minute), Entries: ids, Candidates: cands, Refs: refs, At: now})
	return err
}

func queueMessage(e db.QueueStateRow) string {
	n := strconv.FormatInt(e.Number, 10)
	if e.Method == "squash" {
		return e.Title + " (#" + n + ")\n"
	}
	return "Merge pull request #" + n + " from " + e.HeadRef + "\n\n" + e.Title + "\n"
}

// queueStatus is the state of a required context on a candidate, given its
// statuses by context. An Actions job's context ends in its event, and a
// candidate's jobs run for merge_group: "CI / test (pull_request)" or
// "(push)", which gated the pull request, is "CI / test (merge_group)" there.
func queueStatus(statuses map[string]string, context string) string {
	for _, ev := range []string{" (pull_request)", " (pull_request_target)", " (push)"} {
		if job, ok := strings.CutSuffix(context, ev); ok {
			if st := statuses[job+" (merge_group)"]; st != "" {
				return st
			}
		}
	}
	return statuses[context]
}

// testBatch lands the longest prefix of a batch whose candidate passed the
// required checks and required workflows, once that's known: a failed entry (or one timed out)
// leaves the queue, and those after it are batched again.
func (s *Server) testBatch(ctx context.Context, key RepoKey, es []db.QueueStateRow, checks rules.StatusCheckParams, workflows []string) error {
	qs := s.store.Queries()
	now := s.now()
	shas := make([]string, len(es))
	for n, e := range es {
		shas[n] = e.CandidateSha
	}
	rows, err := qs.QueueStatuses(ctx, db.QueueStatusesParams{RepoID: es[0].RepoID, Shas: shas})
	if err != nil {
		return err
	}
	latest := map[string]*checkStates{}
	for _, r := range rows {
		if latest[r.Sha] == nil {
			latest[r.Sha] = newCheckStates()
		}
		latest[r.Sha].add(r.Context, r.Source, r.State, r.Seq)
	}
	// Required workflows go by their runs, not statuses, as for a merge.
	ran := map[string]map[string]string{}
	if len(workflows) > 0 {
		rows, err := qs.QueueRequired(ctx, db.QueueRequiredParams{Repo: es[0].RepoID, Shas: shas, Workflows: workflows})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if ran[r.Sha] == nil {
				ran[r.Sha] = map[string]string{}
			}
			ran[r.Sha][r.Workflow] = r.Status
		}
	}
	timedOut := now.After(es[0].Deadline)
	failed, failReason, passed := -1, "", -1
	for n, e := range es {
		pending, bad := false, ""
		states := latest[e.CandidateSha]
		if states == nil {
			states = newCheckStates()
		}
		for _, c := range checks.Contexts {
			switch st := queueStatus(states.from(checks.Source(c)), c); st {
			case "success":
			case "failure", "error":
				bad = c + " is " + st
			default:
				pending = true
			}
			if bad != "" {
				break
			}
		}
		for _, w := range workflows {
			if bad != "" {
				break
			}
			switch st := ran[e.CandidateSha][w]; st {
			case "success", "skipped":
			case "", "waiting", "queued", "running":
				pending = true
			default:
				bad = "required workflow " + w + " ended " + st
			}
		}
		if bad == "" && pending && timedOut {
			bad = "the required checks timed out"
		}
		if bad != "" {
			failed, failReason = n, "checks failed: "+bad
			break
		}
		if !pending {
			passed = n
		}
	}
	if failed < 0 && passed < len(es)-1 {
		return nil // still waiting
	}
	batch := es[0].BatchID
	if passed >= 0 {
		err := s.git.UpdateRefs(AsService(ctx), key, RefUpdate{Name: es[0].BaseRef, Old: es[0].BatchBase, New: es[passed].CandidateSha})
		if errors.Is(err, ErrRefConflict) {
			slog.Info("merge queue: the branch moved under a batch; building again", "branch", es[0].BaseRef)
			return qs.QueueEnd(ctx, db.QueueEndParams{BatchID: batch, At: now})
		}
		if err != nil {
			return err
		}
		landed := make([]uuid.UUID, passed+1)
		for n := range landed {
			landed[n] = es[n].EntryID
		}
		if err := qs.QueueLand(ctx, db.QueueLandParams{BatchID: batch, Landed: landed, At: now}); err != nil {
			return fmt.Errorf("the branch moved to %s but the pull requests weren't marked merged: %w", es[passed].CandidateSha, err)
		}
		for _, e := range es[:passed+1] {
			if e.BaseRef != e.DefaultBranch {
				break
			}
			r := workerRepo(e.RepoID, e.GitdbID, e.Owner, e.Repo)
			closes, err := s.commitsClose(ctx, r, e.BatchBase, e.HeadSha)
			if err != nil {
				slog.Warn("refs: reading a queued pull request's commits", "repo", r.ID, "pull", e.Number, "err", err)
			}
			s.closePushed(ctx, qs, r, e.EnqueuedBy, &e.IssueID, closes, map[string]any{"pull": e.Number}, "mergeQueue")
		}
	}
	if failed >= 0 {
		if err := qs.QueueRemove(ctx, db.QueueRemoveParams{EntryID: es[failed].EntryID, State: "failed", Reason: failReason, At: now}); err != nil {
			return err
		}
	}
	return qs.QueueEnd(ctx, db.QueueEndParams{BatchID: batch, At: now})
}

// queueHidden says whether entry e, enqueued by an agent (its principal,
// or an agent's run's job token, as the entry recorded), would change a
// path the repo hides from agents, merged onto tip.
func (s *Server) queueHidden(ctx context.Context, key RepoKey, e db.QueueStateRow, tip string) (bool, error) {
	row, err := s.store.Queries().QueueAgentHidden(ctx, e.EntryID)
	if err != nil {
		return false, err
	}
	return s.rangeHidden(ctx, agenthide.New(row.OrgPatterns, row.RepoPatterns), key, tip, e.EntryHead)
}
