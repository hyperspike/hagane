package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// Stacked pull requests. One is stacked on another when its base is the
// other's head, a branch of this repo: nothing more is stored. When the
// one below merges, those above it are restacked: their base becomes its
// base, and when it merged by squash or rebase (its commits landing as
// other commits), their heads are rebased onto that base with its old
// head as upstream, so that only their own commits move (gitdb's
// MergeBranch upstream: git rebase --onto). Those stacked on a rebased
// head are rebased onto its new tip, and so on up.

// maxStack bounds a stack's walk, and a restack's cascade.
const maxStack = 50

// stackPull is an open pull request, as stacks see it.
type stackPull = db.StackPullsRow

// stackIndex is the repo's open pull requests by number, head and base.
type stackIndex struct {
	byNumber map[int64]stackPull
	byHead   map[string]stackPull // same-repo heads; the lowest number when two share one
	onBase   map[string][]stackPull
}

func (s *Server) stackIndex(ctx context.Context, sc scope) (stackIndex, error) {
	rows, err := q(ctx).StackPulls(ctx, sc.rid)
	if err != nil {
		return stackIndex{}, internalError(err)
	}
	x := stackIndex{byNumber: map[int64]stackPull{}, byHead: map[string]stackPull{}, onBase: map[string][]stackPull{}}
	for _, r := range rows { // by number
		x.byNumber[r.Number] = r
		if _, ok := x.byHead[r.HeadRef]; !ok && !r.CrossRepo {
			x.byHead[r.HeadRef] = r
		}
		x.onBase[r.BaseRef] = append(x.onBase[r.BaseRef], r)
	}
	return x, nil
}

// below is the chain under a pull request, nearest first.
func (x stackIndex) below(p stackPull) []stackPull {
	var out []stackPull
	seen := map[int64]bool{p.Number: true}
	for cur := p; len(out) < maxStack; {
		n, ok := x.byHead[cur.BaseRef]
		if !ok || seen[n.Number] {
			break
		}
		seen[n.Number] = true
		out = append(out, n)
		cur = n
	}
	return out
}

// above is every pull request stacked on p's head, depth first, each with
// its depth over p and the one it's on.
type aboveEntry struct {
	pull  stackPull
	depth int
	below int64
}

func (x stackIndex) above(p stackPull) []aboveEntry {
	var out []aboveEntry
	seen := map[int64]bool{p.Number: true}
	var walk func(n stackPull, depth int)
	walk = func(n stackPull, depth int) {
		if n.CrossRepo {
			return // its head is a fork's branch: nothing here is based on it
		}
		for _, u := range x.onBase[n.HeadRef] {
			if seen[u.Number] || len(out) >= maxStack {
				continue
			}
			seen[u.Number] = true
			out = append(out, aboveEntry{u, depth + 1, n.Number})
			walk(u, depth+1)
		}
	}
	walk(p, 0)
	return out
}

// mergedBelow is the merged pull request a pull request is still stacked
// on: one from its base (a branch of this repo), merged since it was
// opened, with no open pull request from that branch now.
func (s *Server) mergedBelow(ctx context.Context, sc scope, x stackIndex, base string, opened time.Time) (*db.MergedPullByHeadRow, error) {
	if _, live := x.byHead[base]; live {
		return nil, nil
	}
	m, err := q(ctx).MergedPullByHead(ctx, db.MergedPullByHeadParams{RepoID: sc.rid, HeadRef: base})
	if store.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	if m.MergedAt.Before(opened) {
		return nil, nil
	}
	return &m, nil
}

func (s *Server) GetPullStack(ctx context.Context, req api.GetPullStackRequestObject) (api.GetPullStackResponseObject, error) {
	sc := s.issueScope(ctx)
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	self := stackPull{ID: i.ID, Number: i.Number, Title: i.Title, AuthorID: i.AuthorID, CreatedAt: i.CreatedAt, Draft: p.Draft,
		HeadRef: p.HeadRef, BaseRef: p.BaseRef, CrossRepo: p.CrossRepo}
	type entry struct {
		pull  stackPull
		depth int
		below *int64
	}
	var es []entry
	if i.State != "open" || p.MergedAt != nil {
		es = []entry{{pull: self}}
	} else {
		x, err := s.stackIndex(ctx, sc)
		if err != nil {
			return nil, err
		}
		down := x.below(self)
		for n := len(down) - 1; n >= 0; n-- {
			e := entry{pull: down[n], depth: len(down) - 1 - n}
			if n+1 < len(down) {
				e.below = &down[n+1].Number
			}
			es = append(es, e)
		}
		me := entry{pull: self, depth: len(down)}
		if len(down) > 0 {
			me.below = &down[0].Number
		}
		es = append(es, me)
		for _, a := range x.above(self) {
			b := a.below
			es = append(es, entry{pull: a.pull, depth: len(down) + a.depth, below: &b})
		}
	}
	ids := make([]uuid.UUID, len(es))
	who := idSet{}
	for n, e := range es {
		ids[n] = e.pull.ID
		who.add(e.pull.AuthorID, e.pull.ImportAuthorID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	reviews, err := q(ctx).ReviewsByPull(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.PullStack{Base: es[0].pull.BaseRef, Pulls: make([]api.PullStackEntry, len(es))}
	for n, e := range es {
		var rs []db.PullReview
		for _, r := range reviews {
			if r.IssueID == e.pull.ID {
				rs = append(rs, r)
			}
		}
		out.Pulls[n] = api.PullStackEntry{Number: e.pull.Number, Title: e.pull.Title, Draft: e.pull.Draft, Head: e.pull.HeadRef,
			Base: e.pull.BaseRef, Depth: e.depth, Below: e.below, Author: bylineOf(by, e.pull.AuthorID, e.pull.ImportAuthorID), ReviewDecision: reviewDecision(rs),
			Current: e.pull.Number == i.Number}
	}
	if i.State == "open" && p.MergedAt == nil {
		// The bottom one may still be on one that has merged.
		x, err := s.stackIndex(ctx, sc)
		if err != nil {
			return nil, err
		}
		bottom := es[0].pull
		if m, err := s.mergedBelow(ctx, sc, x, bottom.BaseRef, bottom.CreatedAt); err != nil {
			return nil, err
		} else if m != nil {
			out.Pulls[0].Restack = &m.Number
		}
	}
	return api.GetPullStack200JSONResponse(out), nil
}

// --- restacking ---

// rebased is one head's rebase: its new tip, or why it stayed.
type rebased struct {
	sha       string
	reason    string
	conflicts []string
}

// rebaseHead replays the pull request's own commits (those upstream
// doesn't reach) onto onto, a commit of this repo: the head's rules
// apply, and a fork's head is written there, as for updatePullBranch. A
// conflict, a rule's refusal, or a head that moved meanwhile leaves it as
// it was, with the reason.
func (s *Server) rebaseHead(ctx context.Context, sc scope, number int64, p db.Pull, head, onto, upstream string) (rebased, error) {
	if head == "" {
		return rebased{reason: "its head branch is gone"}, nil
	}
	hr, err := s.headForWrite(ctx, sc, p)
	if err != nil {
		var prob *Problem
		if errors.As(err, &prob) {
			return rebased{reason: prob.Detail}, nil
		}
		return rebased{}, err
	}
	from := upstream
	if from == "" {
		from = onto
	}
	if err := s.hiddenRange(ctx, sc.repo, from, head); err != nil {
		var prob *Problem
		if errors.As(err, &prob) && prob.Status < 500 {
			return rebased{reason: prob.Detail}, nil
		}
		return rebased{}, err
	}
	m := Merge{Target: p.HeadRef, ExpectedTarget: head, Source: onto, Method: "rebase_onto_source", Upstream: upstream}
	if hr.ID != sc.repo.ID {
		if ok, err := s.canPush(ctx, sc, hr); err != nil {
			return rebased{}, err
		} else if !ok {
			return rebased{reason: "its head is in " + hr.Owner + "/" + hr.Name + ", where you can't push"}, nil
		}
		m.SourceRepo = new(sc.repo.key())
	}
	if err := s.checkRules(ctx, hr, fullRef(p.HeadRef), rules.ForcePush, "restackPull"); err != nil {
		var prob *Problem
		if errors.As(err, &prob) && prob.Status < 500 {
			return rebased{reason: prob.Detail}, nil
		}
		return rebased{}, err
	}
	sha, err := s.git.Merge(ctx, hr.key(), m)
	var c *MergeConflict
	switch {
	case errors.As(err, &c):
		return rebased{reason: "conflicts", conflicts: c.Paths}, nil
	case errors.Is(err, ErrRefConflict):
		return rebased{reason: "its head moved meanwhile"}, nil
	case err != nil:
		return rebased{}, gitError(err)
	}
	if p.CrossRepo {
		s.giveLFS(ctx, sc.repo.key(), hr.key(), p.HeadSha, sha)
		if err := s.mirror(ctx, sc, number, headRepo{key: hr.key(), cross: true}, p.BaseSha, sha); err != nil {
			return rebased{}, err
		}
	}
	return rebased{sha: sha}, nil
}

// restackAbove restacks the open pull requests based on p's head after p
// merged: mergePull's part, done as the merger. One that can't move (an
// open pull request already goes from its head into the new base) stays.
// The merge is in git by now, so a restack failing doesn't fail it: that
// one is undone, and the restack worker, which the merge queued it for
// (pull_restacks), tries it again.
func (s *Server) restackAbove(ctx context.Context, sc scope, p db.Pull) ([]api.PullRestack, error) {
	if p.CrossRepo {
		return nil, nil
	}
	x, err := s.stackIndex(ctx, sc)
	if err != nil {
		return nil, err
	}
	var out []api.PullRestack
	for _, u := range x.onBase[p.HeadRef] {
		var r api.PullRestack
		if err := savepoint(ctx, func(ctx context.Context) error {
			ui, up, err := s.getPull(ctx, sc, u.Number)
			if err != nil {
				return err
			}
			r, err = s.restack(ctx, sc, ui, up)
			return err
		}); err != nil {
			slog.Warn("pulls: a restack after a merge", "repo", sc.repo.ID, "pull", u.Number, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// restack moves a pull request off the merged one it's stacked on: its
// base becomes that one's base, its head is rebased when that one merged
// by squash or rebase, and those stacked on it follow its head.
func (s *Server) restack(ctx context.Context, sc scope, i db.Issue, p db.Pull) (api.PullRestack, error) {
	if err := pullOpen(i, p); err != nil {
		return api.PullRestack{}, err
	}
	x, err := s.stackIndex(ctx, sc)
	if err != nil {
		return api.PullRestack{}, err
	}
	m, err := s.mergedBelow(ctx, sc, x, p.BaseRef, i.CreatedAt)
	if err != nil {
		return api.PullRestack{}, err
	}
	if m == nil {
		return api.PullRestack{}, problem(http.StatusConflict, "not_stacked", "Its base, "+p.BaseRef+", is no merged pull request's head.")
	}
	to := m.BaseRef
	baseTip, ok, err := s.git.Branch(ctx, sc.repo.key(), to)
	if err != nil {
		return api.PullRestack{}, gitError(err)
	}
	if !ok {
		return api.PullRestack{}, problem(http.StatusConflict, "base_missing", "The branch "+to+", which #"+strconv.FormatInt(m.Number, 10)+" merged into, is gone.")
	}
	if n, err := q(ctx).OpenPullFor(ctx, db.OpenPullForParams{RepoID: sc.rid, HeadRef: p.HeadRef, BaseRef: to, HeadRepoID: p.HeadRepoID, CrossRepo: p.CrossRepo}); err == nil {
		return api.PullRestack{}, problem(http.StatusConflict, "pull_exists", "Pull request "+strconv.FormatInt(n, 10)+" from "+p.HeadRef+" into "+to+" is open.")
	} else if !store.NotFound(err) {
		return api.PullRestack{}, internalError(err)
	}
	head, err := s.headTip(ctx, sc, i.Number, p)
	if err != nil {
		return api.PullRestack{}, err
	}
	out := api.PullRestack{Merged: m.Number, FromBase: p.BaseRef, ToBase: to, Conflicts: []string{}, Above: []api.RestackStep{}}
	data := map[string]any{"pull": m.Number, "base_from": p.BaseRef, "base_to": to}
	pu := db.UpdatePullParams{IssueID: i.ID, BaseRef: &to, BaseSha: &baseTip}
	newHead := ""
	// Merged by squash or rebase, its commits are in the base as others:
	// only this one's own commits go onto it.
	if mm := m.MergeMethod; mm != nil && (*mm == string(api.MergeMethodSquash) || *mm == string(api.MergeMethodRebase)) {
		r, err := s.rebaseHead(ctx, sc, i.Number, p, head, baseTip, m.HeadSha)
		if err != nil {
			return api.PullRestack{}, err
		}
		if r.sha != "" {
			newHead, out.Rebased = r.sha, true
			pu.HeadSha = &newHead
			data["head_from"], data["head_to"] = head, newHead
		} else {
			out.Reason, out.Conflicts = r.reason, nonNil(r.conflicts)
			data["reason"], data["conflicts"] = r.reason, out.Conflicts
		}
	}
	if err := q(ctx).UpdatePull(ctx, pu); err != nil {
		return api.PullRestack{}, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "restacked", data); err != nil {
		return api.PullRestack{}, internalError(err)
	}
	if newHead != "" && !p.CrossRepo {
		if out.Above, err = s.cascade(ctx, sc, x, p.HeadRef, i.Number, head, newHead, 0); err != nil {
			return api.PullRestack{}, err
		}
	}
	if out.Pull, err = s.reread(ctx, sc, i.Number); err != nil {
		return api.PullRestack{}, err
	}
	pullEvent(ctx, "pull.edited", out.Pull, map[string]any{"changes": map[string]any{"base": map[string]any{"from": p.BaseRef}}})
	if newHead != "" {
		pullEvent(ctx, "pull.synchronize", out.Pull, map[string]any{"before": head, "after": newHead})
	}
	return out, nil
}

// cascade rebases the pull requests based on branch, whose head moved
// from old to tip by a restack of pull request below, onto tip: their own
// commits, not old's, and so on up.
func (s *Server) cascade(ctx context.Context, sc scope, x stackIndex, branch string, below int64, old, tip string, depth int) ([]api.RestackStep, error) {
	var out []api.RestackStep
	if depth >= maxStack {
		return out, nil
	}
	for _, u := range x.onBase[branch] {
		ui, up, err := s.getPull(ctx, sc, u.Number)
		if err != nil {
			return nil, err
		}
		head, err := s.headTip(ctx, sc, ui.Number, up)
		if err != nil {
			return nil, err
		}
		r, err := s.rebaseHead(ctx, sc, ui.Number, up, head, tip, old)
		if err != nil {
			return nil, err
		}
		step := api.RestackStep{Number: ui.Number, Rebased: r.sha != "", Reason: r.reason, Conflicts: nonNil(r.conflicts)}
		data := map[string]any{"pull": below}
		if r.sha == "" {
			data["reason"], data["conflicts"] = r.reason, step.Conflicts
		} else {
			data["head_from"], data["head_to"] = head, r.sha
			if err := q(ctx).UpdatePull(ctx, db.UpdatePullParams{IssueID: ui.ID, HeadSha: &r.sha, BaseSha: &tip}); err != nil {
				return nil, internalError(err)
			}
		}
		if err := s.timeline(ctx, sc, ui.ID, "restacked", data); err != nil {
			return nil, internalError(err)
		}
		out = append(out, step)
		if r.sha == "" {
			continue
		}
		pr, err := s.reread(ctx, sc, ui.Number)
		if err != nil {
			return nil, err
		}
		pullEvent(ctx, "pull.synchronize", pr, map[string]any{"before": head, "after": r.sha})
		if !up.CrossRepo {
			more, err := s.cascade(ctx, sc, x, up.HeadRef, ui.Number, head, r.sha, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, more...)
		}
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Server) RestackPull(ctx context.Context, req api.RestackPullRequestObject) (api.RestackPullResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	out, err := s.restack(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	above := make([]int64, len(out.Above))
	for n, a := range out.Above {
		above[n] = a.Number
	}
	pullAudited(ctx, i, map[string]any{"merged": out.Merged, "from": out.FromBase, "to": out.ToBase, "rebased": out.Rebased,
		"reason": out.Reason, "above": above})
	return api.RestackPull200JSONResponse(out), nil
}

// --- merging a stack ---

func (s *Server) MergePullStack(ctx context.Context, req api.MergePullStackRequestObject) (api.MergePullStackResponseObject, error) {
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
	b := api.MergePullStack{}
	if req.Body != nil {
		b = *req.Body
	}
	method := api.MergeMethodMerge
	if b.Method != nil {
		method = *b.Method
	}
	x, err := s.stackIndex(ctx, sc)
	if err != nil {
		return nil, err
	}
	self := x.byNumber[i.Number]
	down := x.below(self)
	if len(down) == 0 {
		return nil, problem(http.StatusConflict, "not_stacked", "No pull request is below this one: merge it with mergePull.")
	}
	chain := make([]stackPull, 0, len(down)+1) // bottom first
	for n := len(down) - 1; n >= 0; n-- {
		chain = append(chain, down[n])
	}
	chain = append(chain, self)
	onto := chain[0].BaseRef
	if qr, err := s.queueRule(ctx, sc, onto); err != nil {
		return nil, err
	} else if qr != nil && !qr.Bypassed {
		return nil, problem(http.StatusConflict, "merge_queue", onto+" merges through its merge queue (ruleset "+qr.Ruleset+
			"): queue the stack's pull requests one by one with enqueuePull, bottom first.")
	}
	ontoTip, ok, err := s.git.Branch(ctx, sc.repo.key(), onto)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, problem(http.StatusConflict, "base_missing", "The branch "+onto+" is gone.")
	}
	if err := s.checkRules(ctx, sc.repo, fullRef(onto), rules.Merge, "mergePullStack"); err != nil {
		return nil, err
	}
	// Each must merge into the stack's base as mergePull would have it
	// there, at its head now.
	for _, c := range chain {
		ci, cp, err := s.getPull(ctx, sc, c.Number)
		if err != nil {
			return nil, err
		}
		pfx := "#" + strconv.FormatInt(c.Number, 10) + ": "
		if cp.Draft {
			return nil, problem(http.StatusConflict, "draft", pfx+"the pull request is a draft.")
		}
		head, err := s.headTip(ctx, sc, c.Number, cp)
		if err != nil {
			return nil, err
		}
		switch {
		case head == "":
			return nil, problem(http.StatusConflict, "head_missing", pfx+"the branch "+cp.HeadRef+" is gone.")
		case c.Number == i.Number && b.Sha != "" && b.Sha != head:
			return nil, headMoved(head)
		case b.DeleteBranches && cp.CrossRepo:
			return nil, problem(http.StatusBadRequest, "fork_head", pfx+"delete_branches doesn't reach a fork's branch.")
		case b.DeleteBranches && cp.HeadRef == sc.repo.DefaultBranch:
			return nil, problem(http.StatusConflict, "default_branch", pfx+"the default branch can't be deleted.")
		}
		view, _, err := s.git.CompareView(ctx, sc.repo.key(), ontoTip, head, true, false)
		if err != nil {
			return nil, gitError(err)
		}
		there := cp
		there.BaseRef, there.BaseSha = onto, ontoTip
		bl, err := s.mergeBlockers(ctx, sc, ci, there, head, ontoTip, view.Behind, view.Files)
		if err != nil {
			return nil, err
		}
		if bs := blocking(bl); len(bs) > 0 {
			msgs := make([]string, len(bs))
			for n, x := range bs {
				msgs[n] = x.Message + " (" + blockerSource(x) + ")"
			}
			return nil, problem(http.StatusConflict, "merge_blocked", pfx+strings.Join(msgs, " "))
		}
		if err := s.linearCheck(ctx, sc.repo, fullRef(onto), string(method), ontoTip, head, "mergePullStack"); err != nil {
			return nil, err
		}
		if b.DeleteBranches {
			if err := s.checkRules(ctx, sc.repo, fullRef(cp.HeadRef), rules.Delete, "mergePullStack"); err != nil {
				return nil, err
			}
		}
	}
	out := api.PullStackMerge{Merged: []api.Pull{}}
	numbers := []int64{}
	for n, c := range chain {
		// Each merge is in git for good, so one failing, in whatever way,
		// stops the stack there and keeps the records of those before it.
		var merged api.Pull
		var restacks []api.PullRestack
		err := savepoint(ctx, func(ctx context.Context) error {
			// Merged, the one below restacked this one: read it again.
			ci, cp, err := s.getPull(ctx, sc, c.Number)
			if err != nil {
				return err
			}
			if n > 0 && cp.BaseRef != onto {
				return problem(http.StatusConflict, "not_restacked", "It wasn't moved onto "+onto+" when #"+
					strconv.FormatInt(chain[n-1].Number, 10)+" merged.")
			}
			head, base, err := s.tips(ctx, sc, ci, cp)
			if err != nil {
				return err
			}
			if base == "" {
				return problem(http.StatusConflict, "base_missing", "The branch "+onto+" is gone.")
			}
			merged, restacks, err = s.mergeOne(ctx, sc, ci, cp, mergeArgs{method: method, deleteBranch: b.DeleteBranches, head: head, base: base})
			return err
		})
		if err != nil {
			var prob *Problem
			if !errors.As(err, &prob) {
				prob = internalError(err)
			}
			if prob.Status >= 500 && len(out.Merged) == 0 {
				return nil, err // nothing merged: the request failed
			}
			out.Stopped = api.StackStop{Number: c.Number, Code: prob.Code, Detail: prob.Detail}
			break
		}
		out.Merged = append(out.Merged, merged)
		numbers = append(numbers, c.Number)
		// The next one has to have moved, its own commits rebased when this
		// one went in as other commits.
		if n+1 < len(chain) {
			next := chain[n+1].Number
			for _, r := range restacks {
				if r.Pull.Number == next && r.Reason != "" {
					out.Stopped = api.StackStop{Number: next, Code: "restack_failed", Detail: "Its head couldn't be rebased onto " + onto + ": " + r.Reason + "."}
				}
			}
			if out.Stopped.Number != 0 {
				break
			}
		}
	}
	detail := map[string]any{"method": method, "base": onto, "merged": numbers}
	if out.Stopped.Number != 0 {
		detail["stopped"] = map[string]any{"number": out.Stopped.Number, "code": out.Stopped.Code}
	}
	pullAudited(ctx, i, detail)
	return api.MergePullStack200JSONResponse(out), nil
}

// --- the worker ---

// RunRestacks restacks after merges by the merge queue or by a push every
// interval until ctx ends: mergePull restacks at once.
func (s *Server) RunRestacks(ctx context.Context, interval time.Duration) {
	p := s.wake.Subscribe(wake.Restacks)
	for {
		if err := metrics.Run(ctx, "restacks", func(ctx context.Context) error { _, err := s.Restacks(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("restack", "err", err)
		}
		if !p.Wait(ctx, interval) {
			return
		}
	}
}

// Restacks works the restacks due now, as whoever merged each pull
// request, and says how many pull requests moved.
func (s *Server) Restacks(ctx context.Context) (int, error) {
	qs := s.store.Queries()
	due, err := qs.RestackDue(ctx, db.RestackDueParams{At: s.now(), Lim: 50})
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, d := range due {
		if !d.MergerLive || d.MergedBy == uuid.Nil {
			// No one to do it as: restackPull is left to whoever comes.
			if err := qs.RestackDone(ctx, d.IssueID); err != nil {
				return moved, err
			}
			continue
		}
		p := &Principal{ID: d.MergedBy.String(), Login: d.Login, Kind: d.Kind, Enterprise: d.EnterpriseID.String(), GitdbUser: d.GitdbUser}
		if d.Kind == "agent" {
			p.OnBehalfOf, p.OnBehalfLogin = d.OnBehalfOf.String(), d.OnBehalfLogin
		}
		var retry string
		for _, number := range d.Uppers {
			call := pullCall{owner: d.Owner, repo: d.Repo, number: number}
			_, err := s.runAs(ctx, p, call, "RestackPull", func(ctx context.Context) (any, error) {
				return s.RestackPull(ctx, api.RestackPullRequestObject{Owner: d.Owner, Repo: d.Repo, Number: number})
			})
			var prob *Problem
			switch {
			case err == nil:
				moved++
			case errors.As(err, &prob) && prob.Status < 500:
				// Not stacked any more, or not theirs to move: done with.
				slog.Info("restack: skipped", "pull", d.Owner+"/"+d.Repo+"#"+strconv.FormatInt(number, 10), "err", prob.Detail)
			default:
				slog.Warn("restack: failed", "pull", d.Owner+"/"+d.Repo+"#"+strconv.FormatInt(number, 10), "err", err)
				retry = "internal error"
			}
		}
		if retry != "" && d.Attempts < 5 {
			err = qs.RestackRetry(ctx, db.RestackRetryParams{IssueID: d.IssueID, Err: retry, NextAt: s.now().Add(backoff(d.Attempts))})
		} else {
			err = qs.RestackDone(ctx, d.IssueID)
		}
		if err != nil {
			return moved, err
		}
	}
	return moved, nil
}
