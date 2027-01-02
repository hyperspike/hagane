package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Pull requests (00040). A pull request is an issue of kind 'pull': its
// conversation is the issue's, through the issues API at the same number.
// Its branches are in the repo itself (forks come later). Hagane keeps the
// commits it last saw; getPull and every write read the branches afresh.
// A merge is gitdb's (OperationService.MergeBranch, as the caller), so it
// happens outside the request's transaction: every check comes before it,
// and only database writes after.

func noPull(number int64) error {
	return problem(http.StatusNotFound, "not_found", "The repository has no pull request "+strconv.FormatInt(number, 10)+".")
}

// getPull is the pull request numbered number: its issue and its row.
func (s *Server) getPull(ctx context.Context, sc scope, number int64) (db.Issue, db.Pull, error) {
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return i, db.Pull{}, noPull(number)
	}
	if i.Kind != "pull" {
		return i, db.Pull{}, noPull(number)
	}
	p, err := q(ctx).GetPull(ctx, i.ID)
	if store.NotFound(err) {
		return i, p, noPull(number)
	}
	if err != nil {
		return i, p, internalError(err)
	}
	return i, p, nil
}

// tips are a pull request's branches now: "" for one that's gone.
func (s *Server) tips(ctx context.Context, sc scope, i db.Issue, p db.Pull) (head, base string, err error) {
	if head, err = s.headTip(ctx, sc, i.Number, p); err != nil {
		return "", "", err
	}
	base, _, err = s.git.Branch(ctx, sc.repo.key(), p.BaseRef)
	if err != nil {
		return "", "", gitError(err)
	}
	return head, base, nil
}

func pullOpen(i db.Issue, p db.Pull) error {
	switch {
	case p.MergedAt != nil:
		return problem(http.StatusConflict, "merged", "The pull request is merged.")
	case i.State != "open":
		return problem(http.StatusConflict, "not_open", "The pull request is closed.")
	}
	return nil
}

// reviewDecision is from each reviewer's latest approval or request for
// changes that isn't dismissed. One that was imported is history, and decides
// nothing.
func reviewDecision(reviews []db.PullReview) api.ReviewDecision {
	latest := map[uuid.UUID]string{}
	for _, r := range reviews { // oldest first
		if r.AuthorID == nil || r.Imported || r.DismissedAt != nil || r.State == "commented" {
			continue
		}
		latest[*r.AuthorID] = r.State
	}
	out := api.DecisionNone
	for _, st := range latest {
		if st == "changes_requested" {
			return api.DecisionChangesRequested
		}
		out = api.DecisionApproved
	}
	return out
}

// live is a pull request with its branches read now: compare them, and
// for an open one with both branches, whether they merge.
type live struct{ head, base string }

// pullsAPI converts pull requests; lv (nil for a list) are their branches
// now, by issue id.
func (s *Server) pullsAPI(ctx context.Context, sc scope, issues []db.Issue, lv map[uuid.UUID]live) ([]api.Pull, error) {
	out := make([]api.Pull, 0, len(issues))
	if len(issues) == 0 {
		return out, nil
	}
	is, err := s.issuesAPI(ctx, sc, issues)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(issues))
	for n, i := range issues {
		ids[n] = i.ID
	}
	prows, err := q(ctx).PullsByIssue(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	pulls := map[uuid.UUID]db.Pull{}
	who := idSet{}
	for _, p := range prows {
		pulls[p.IssueID] = p
		who.add(p.MergedBy, p.ImportMergedBy)
	}
	reviews, err := q(ctx).ReviewsByPull(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	reqs, err := q(ctx).ReviewRequests(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range reqs {
		who.add(&r.PrincipalID)
	}
	treqs, err := q(ctx).TeamReviewRequests(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	teams := map[uuid.UUID]api.PullTeamRef{}
	if len(treqs) > 0 {
		tids := make([]uuid.UUID, len(treqs))
		for n, t := range treqs {
			tids[n] = t.TeamID
		}
		trs, err := q(ctx).TeamRefs(ctx, db.TeamRefsParams{RepoID: sc.rid, Ids: tids})
		if err != nil {
			return nil, internalError(err)
		}
		for _, t := range trs {
			teams[t.ID] = api.PullTeamRef{Slug: t.Slug, Name: t.Name}
		}
	}
	asked, err := q(ctx).ImportPullReviewers(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range asked {
		who.add(&r.IdentityID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	heads, err := q(ctx).PullHeadRepos(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	headRepos := map[uuid.UUID]string{}
	for _, h := range heads {
		headRepos[h.IssueID] = h.OwnerLogin + "/" + h.Name
	}
	qrows, err := q(ctx).ActiveQueueEntries(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	queued := map[uuid.UUID]db.MergeQueueEntry{}
	for _, e := range qrows {
		queued[e.IssueID] = e
	}
	rsRows, err := q(ctx).RepoRulesets(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	sets := repoRulesets(rsRows)
	ams, err := q(ctx).AutoMerges(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	autos := map[uuid.UUID]db.PullAutoMerge{}
	var enablers []uuid.UUID
	for _, a := range ams {
		autos[a.IssueID] = a
		if _, ok := by[a.EnabledBy]; !ok {
			enablers = append(enablers, a.EnabledBy)
		}
	}
	for _, e := range qrows {
		if e.EnqueuedBy != nil {
			if _, ok := by[*e.EnqueuedBy]; !ok {
				enablers = append(enablers, *e.EnqueuedBy)
			}
		}
	}
	if len(enablers) > 0 {
		more, err := refs(ctx, enablers)
		if err != nil {
			return nil, internalError(err)
		}
		for id, r := range more {
			by[id] = r
		}
	}
	canWrite := sc.p != nil && !sc.repo.Archived
	hid, err := s.hiddenFor(ctx, sc.repo.ID)
	if err != nil {
		return nil, err
	}
	for n, i := range issues {
		p := pulls[i.ID]
		a := api.Pull{Number: i.Number, Issue: is[n], Head: api.PullBranch{Ref: p.HeadRef, Sha: p.HeadSha, CrossRepo: p.CrossRepo, Repo: headRepos[i.ID], ImportedRepo: p.ImportHeadRepo},
			Base: api.PullBranch{Ref: p.BaseRef, Sha: p.BaseSha}, Draft: p.Draft, Merged: p.MergedAt != nil,
			RequestedReviewers: []api.PrincipalRef{}, RequestedTeams: []api.PullTeamRef{}}
		if p.MergedAt != nil {
			a.MergedAt, a.MergedBy = *p.MergedAt, bylineOf(by, p.MergedBy, p.ImportMergedBy)
			a.MergeCommitSha = *p.MergeCommitSha
			if p.MergeMethod != nil { // none: merged outside Hagane
				a.MergeMethod = api.MergeMethod(*p.MergeMethod)
			}
		}
		var rs []db.PullReview
		for _, r := range reviews {
			if r.IssueID == i.ID {
				rs = append(rs, r)
			}
		}
		a.ReviewDecision = reviewDecision(rs)
		for _, r := range reqs {
			if r.IssueID == i.ID {
				a.RequestedReviewers = append(a.RequestedReviewers, refOf(by, &r.PrincipalID))
			}
		}
		for _, r := range asked {
			if r.IssueID == i.ID {
				a.ImportedReviewers = append(a.ImportedReviewers, refOf(by, &r.IdentityID).Imported)
			}
		}
		for _, t := range treqs {
			if t.IssueID == i.ID {
				if ref, ok := teams[t.TeamID]; ok {
					a.RequestedTeams = append(a.RequestedTeams, ref)
				}
			}
		}
		open := i.State == "open" && p.MergedAt == nil
		if l, ok := lv[i.ID]; ok {
			if open {
				a.Head.Sha, a.Base.Sha = l.head, l.base
			}
			if a.Head.Sha != "" && a.Base.Sha != "" {
				view, _, err := s.git.CompareView(ctx, sc.repo.key(), a.Base.Sha, a.Head.Sha, true, open)
				if err == nil {
					all := view.Files // the rules match every file
					if hid != nil {
						all = slices.Clone(all) // hideCompare filters in place
					}
					if err := s.hideCompare(ctx, hid, sc.repo.key(), a.Base.Sha, a.Head.Sha, &view); err != nil {
						return nil, gitError(err)
					}
					a.MergeBaseSha, a.Commits, a.Behind = view.MergeBaseId, view.Ahead, view.Behind
					a.ChangedFiles, a.Additions, a.Deletions = len(view.Files), view.Additions, view.Deletions
					if open {
						m := view.Mergeable.Mergeable
						a.Mergeable, a.ConflictedPaths = &m, view.Mergeable.ConflictedPaths
						if a.MergeBlockers, err = s.mergeBlockers(ctx, sc, i, p, a.Head.Sha, a.Base.Sha, a.Behind, all); err != nil {
							return nil, err
						}
					}
				} else if prob := (*Problem)(nil); !errors.As(err, &prob) {
					return nil, gitError(err) // a refusal (unrelated histories) leaves the comparison out
				}
			}
		}
		mine, locked := sc.mine(i.AuthorID, i.OnBehalfOf), i.LockedAt != nil
		a.ViewerCan.Edit = canWrite && sc.has("repo.pulls.create") && (sc.triage() || (mine && !locked))
		qr := rules.Queue(sets, rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}, fullRef(p.BaseRef))
		viaQueue := qr != nil && !qr.Bypassed
		a.ViewerCan.Merge = canWrite && open && !p.Draft && sc.has("repo.pulls.merge") && len(blocking(a.MergeBlockers)) == 0 && !viaQueue
		a.ViewerCan.Enqueue = canWrite && open && qr != nil && sc.has("repo.pulls.merge")
		if e, ok := queued[i.ID]; ok && open {
			a.MergeQueueEntry = api.MergeQueueEntry{Id: e.ID, Number: i.Number, Title: i.Title, State: api.MergeQueueEntryState(e.State),
				Base: e.BaseRef, HeadSha: e.HeadSha, CandidateSha: e.CandidateSha, Method: api.MergeMethod(e.Method),
				EnqueuedBy: refOf(by, e.EnqueuedBy), EnqueuedAt: e.EnqueuedAt}
			if pos, err := q(ctx).QueuePosition(ctx, e.ID); err == nil {
				a.MergeQueueEntry.Position = int(pos)
			}
		}
		a.ViewerCan.Review = canWrite && open && !mine && sc.has("repo.pulls.create") && (!locked || sc.triage())
		a.ViewerCan.UpdateBranch = canWrite && open && sc.has("repo.pulls.merge") && !(p.Imported && p.CrossRepo && p.HeadRepoID == nil)
		a.ViewerCan.AutoMerge = canWrite && open && sc.has("repo.pulls.merge") && sc.p.Kind != "agent"
		if am, ok := autos[i.ID]; ok && open {
			a.AutoMerge = autoMergeAPI(am, by)
		}
		out = append(out, a)
	}
	return out, nil
}

// pullAPI is one pull request, with its branches read now.
func (s *Server) pullAPI(ctx context.Context, sc scope, i db.Issue, p db.Pull) (api.Pull, error) {
	head, base, err := s.tips(ctx, sc, i, p)
	if err != nil {
		return api.Pull{}, err
	}
	out, err := s.pullsAPI(ctx, sc, []db.Issue{i}, map[uuid.UUID]live{i.ID: {head, base}})
	if err != nil {
		return api.Pull{}, err
	}
	return out[0], nil
}

// reread is the pull request as it is now, after a write.
func (s *Server) reread(ctx context.Context, sc scope, number int64) (api.Pull, error) {
	i, p, err := s.getPull(ctx, sc, number)
	if err != nil {
		return api.Pull{}, err
	}
	return s.pullAPI(ctx, sc, i, p)
}

// pullEvent queues an outbox event about a pull request.
func pullEvent(ctx context.Context, typ string, pr api.Pull, extra map[string]any) {
	p := map[string]any{"pull": pr}
	for k, v := range extra {
		p[k] = v
	}
	emit(ctx, typ, "repo.pulls.read", p)
}

func pullAudited(ctx context.Context, i db.Issue, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "pull:" + i.ID.String()
	if detail == nil {
		detail = map[string]any{}
	}
	detail["number"] = i.Number
	st.detail = detail
}

// renamePulls points open pull requests at a renamed branch.
func renamePulls(ctx context.Context, r *repoRow, from, to string) error {
	if err := q(ctx).RenamePullRefs(ctx, db.RenamePullRefsParams{RepoID: uuid.MustParse(r.ID), OldName: from, NewName: to}); err != nil {
		return internalError(err)
	}
	return nil
}

// --- handlers ---

func (s *Server) ListPulls(ctx context.Context, req api.ListPullsRequestObject) (api.ListPullsResponseObject, error) {
	sc := s.issueScope(ctx)
	pr := req.Params
	off, err := pageOffset(pr.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(pr.Limit)
	arg := db.ListPullsParams{RepoID: sc.rid, State: string(pr.State), Base: pr.Base, Head: pr.Head, Draft: pr.Draft,
		Sort: string(pr.Sort), Off: int32(off), Lim: int32(lim + 1)} // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if arg.State == "" {
		arg.State = "open"
	}
	if pr.Author != "" {
		id, err := q(ctx).PrincipalByLogin(ctx, pr.Author)
		if store.NotFound(err) {
			return api.ListPulls200JSONResponse(api.PullPage{Items: []api.Pull{}}), nil
		}
		if err != nil {
			return nil, internalError(err)
		}
		arg.AuthorID = &id
	}
	rows, err := q(ctx).ListPulls(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.PullPage{}
	if pr.Count {
		n, err := q(ctx).CountPulls(ctx, db.CountPullsParams{RepoID: arg.RepoID, State: arg.State, Base: arg.Base, Head: arg.Head, AuthorID: arg.AuthorID, Draft: arg.Draft})
		if err != nil {
			return nil, internalError(err)
		}
		total := int(n)
		page.TotalCount = &total
	}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	if page.Items, err = s.pullsAPI(ctx, sc, rows, nil); err != nil {
		return nil, err
	}
	return api.ListPulls200JSONResponse(page), nil
}

func (s *Server) GetPull(ctx context.Context, req api.GetPullRequestObject) (api.GetPullResponseObject, error) {
	sc := s.issueScope(ctx)
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if out.Closes, err = closingLinks(ctx, out.Issue.Id); err != nil {
		return nil, err
	}
	return api.GetPull200JSONResponse(out), nil
}

func noBranch(field, name string) error {
	return &Problem{Status: http.StatusBadRequest, Code: "no_such_branch", Title: "Bad Request",
		Detail: "The repository has no branch " + strconv.Quote(name) + ".", Errors: []FieldError{{Field: field, Message: "no such branch"}}}
}

func (s *Server) CreatePull(ctx context.Context, req api.CreatePullRequestObject) (api.CreatePullResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	title := strings.TrimSpace(b.Title)
	if title == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
	}
	var fork *repoRow
	if b.HeadRepo != "" {
		var err error
		if fork, err = s.forkHead(ctx, sc, b.HeadRepo); err != nil {
			return nil, err
		}
	}
	if fork == nil && b.Head == b.Base {
		return nil, problem(http.StatusBadRequest, "same_branch", "head and base are the same branch.")
	}
	headKey := sc.repo.key()
	var headRepoID *uuid.UUID
	if fork != nil {
		headKey, headRepoID = fork.key(), ptrUUID(fork.ID)
	}
	head, ok, err := s.git.Branch(ctx, headKey, b.Head)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, noBranch("head", b.Head)
	}
	base, ok, err := s.git.Branch(ctx, sc.repo.key(), b.Base)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok {
		return nil, noBranch("base", b.Base)
	}
	if n, err := q(ctx).OpenPullFor(ctx, db.OpenPullForParams{RepoID: sc.rid, HeadRef: b.Head, BaseRef: b.Base, HeadRepoID: headRepoID, CrossRepo: headRepoID != nil}); err == nil {
		return nil, problem(http.StatusConflict, "pull_exists", "Pull request "+strconv.FormatInt(n, 10)+" from "+b.Head+" into "+b.Base+" is open.")
	} else if !store.NotFound(err) {
		return nil, internalError(err)
	}
	n, err := q(ctx).NextIssueNumber(ctx, db.NextIssueNumberParams{RepoID: sc.rid, Kind: "pull"})
	if err != nil {
		return nil, internalError(err)
	}
	// A fork's head is mirrored into the base before the base can compare it.
	if fork != nil {
		if err := s.mirror(ctx, sc, n, headRepo{key: headKey, cross: true}, base, head); err != nil {
			return nil, err
		}
	}
	view, _, err := s.git.CompareView(ctx, sc.repo.key(), base, head, true, false)
	if err == nil && view.Ahead == 0 {
		err = problem(http.StatusBadRequest, "no_commits", b.Head+" has nothing that "+b.Base+" doesn't.")
	}
	if err != nil {
		if fork != nil {
			s.dropMirror(ctx, sc, n, head)
		}
		return nil, gitError(err)
	}
	actor, behalf := sc.actor()
	i, err := q(ctx).CreateIssue(ctx, db.CreateIssueParams{RepoID: sc.rid, Number: n, Kind: "pull", Title: title, Body: b.Body,
		AuthorID: actor, OnBehalfOf: behalf, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	p := db.Pull{IssueID: i.ID, RepoID: sc.rid, HeadRef: b.Head, BaseRef: b.Base, HeadSha: head, BaseSha: base, Draft: b.Draft,
		HeadRepoID: headRepoID, CrossRepo: fork != nil}
	if err := q(ctx).CreatePull(ctx, db.CreatePullParams{IssueID: i.ID, RepoID: sc.rid, HeadRef: b.Head, BaseRef: b.Base,
		HeadSha: head, BaseSha: base, Draft: b.Draft, HeadRepoID: headRepoID}); err != nil {
		return nil, internalError(err)
	}
	if err := s.setRefs(ctx, i.ID, refPart{}, i.Body); err != nil {
		return nil, err
	}
	files := make([]string, len(view.Files))
	for n, f := range view.Files {
		files[n] = f.Path
	}
	// Who pushed the head it opens with (00471).
	if err := q(ctx).PullOpenedPush(ctx, i.ID); err != nil {
		return nil, internalError(err)
	}
	// Its code owners and approval rules' approvers asked for their
	// reviews; a draft waits until it's marked ready.
	if !b.Draft {
		if _, err := s.requestOwners(ctx, sc, i, base, files); err != nil {
			return nil, err
		}
		if _, err := s.requestRuleReviews(ctx, sc, i, b.Base, base, head, view.Files); err != nil {
			return nil, err
		}
	}
	out, err := s.pullAPI(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"title": title, "head": b.Head, "head_repo": b.HeadRepo, "base": b.Base, "draft": b.Draft})
	pullEvent(ctx, "pull.opened", out, nil)
	return api.CreatePull201JSONResponse(out), nil
}

func (s *Server) UpdatePull(ctx context.Context, req api.UpdatePullRequestObject) (api.UpdatePullResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	b := req.Body
	mine, locked := sc.mine(i.AuthorID, i.OnBehalfOf), i.LockedAt != nil
	if !sc.triage() {
		switch {
		case !mine:
			return nil, needTriage("Changing someone else's pull request")
		case locked && (b.Title != nil || b.Body != nil):
			return nil, issueLocked()
		}
	}
	f := issueFields(i)
	f.At = s.now()
	changes := map[string]any{}
	var typs []string
	var tl []func() error
	pu := db.UpdatePullParams{IssueID: i.ID}
	if b.Title != nil {
		t := strings.TrimSpace(*b.Title)
		if t == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The title is blank.")
		}
		if t != i.Title {
			from := i.Title
			changes["title"] = map[string]any{"from": from}
			f.Title = t
			tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "renamed", map[string]any{"from": from, "to": t}) })
		}
	}
	if b.Body != nil && *b.Body != i.Body {
		changes["body"] = map[string]any{"from": i.Body}
		f.Body = *b.Body
	}
	if b.Base != nil && *b.Base != p.BaseRef {
		if err := pullOpen(i, p); err != nil {
			return nil, err
		}
		if *b.Base == p.HeadRef && !p.CrossRepo {
			return nil, problem(http.StatusBadRequest, "same_branch", "head and base are the same branch.")
		}
		sha, ok, err := s.git.Branch(ctx, sc.repo.key(), *b.Base)
		if err != nil {
			return nil, gitError(err)
		}
		if !ok {
			return nil, noBranch("base", *b.Base)
		}
		if n, err := q(ctx).OpenPullFor(ctx, db.OpenPullForParams{RepoID: sc.rid, HeadRef: p.HeadRef, BaseRef: *b.Base, HeadRepoID: p.HeadRepoID, CrossRepo: p.CrossRepo}); err == nil {
			return nil, problem(http.StatusConflict, "pull_exists", "Pull request "+strconv.FormatInt(n, 10)+" from "+p.HeadRef+" into "+*b.Base+" is open.")
		} else if !store.NotFound(err) {
			return nil, internalError(err)
		}
		from, to := p.BaseRef, *b.Base
		changes["base"] = map[string]any{"from": from}
		pu.BaseRef, pu.BaseSha = &to, &sha
		tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "base_changed", map[string]any{"from": from, "to": to}) })
	}
	if len(changes) > 0 {
		typs = append(typs, "pull.edited")
	}
	if b.Draft != nil && *b.Draft != p.Draft {
		if err := pullOpen(i, p); err != nil {
			return nil, err
		}
		d := *b.Draft
		pu.Draft = &d
		kind, typ := "ready_for_review", "pull.ready_for_review"
		if d {
			kind, typ = "converted_to_draft", "pull.converted_to_draft"
		}
		typs = append(typs, typ)
		tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, kind, map[string]any{}) })
		if !d {
			tl = append(tl, func() error { return s.nudgeAutoMerge(ctx, sc.rid, "") })
		}
	}
	if b.State != nil && string(*b.State) != i.State {
		actor, _ := sc.actor()
		now := s.now()
		if *b.State == api.Closed {
			reason := "completed"
			f.State, f.StateReason, f.ClosedAt, f.ClosedBy = "closed", &reason, &now, actor
			typs = append(typs, "pull.closed")
			tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "closed", map[string]any{"state_reason": reason}) })
		} else {
			if p.MergedAt != nil {
				return nil, problem(http.StatusConflict, "merged", "A merged pull request can't be reopened.")
			}
			if n, err := q(ctx).OpenPullFor(ctx, db.OpenPullForParams{RepoID: sc.rid, HeadRef: p.HeadRef, BaseRef: p.BaseRef, HeadRepoID: p.HeadRepoID, CrossRepo: p.CrossRepo}); err == nil {
				return nil, problem(http.StatusConflict, "pull_exists", "Pull request "+strconv.FormatInt(n, 10)+" from "+p.HeadRef+" into "+p.BaseRef+" is open.")
			} else if !store.NotFound(err) {
				return nil, internalError(err)
			}
			reason := "reopened"
			f.State, f.StateReason, f.ClosedAt, f.ClosedBy = "open", &reason, nil, nil
			typs = append(typs, "pull.reopened")
			tl = append(tl, func() error { return s.timeline(ctx, sc, i.ID, "reopened", map[string]any{}) })
		}
	}
	if len(typs) > 0 {
		if i, err = q(ctx).UpdateIssue(ctx, f); err != nil {
			return nil, internalError(err)
		}
		if err := q(ctx).UpdatePull(ctx, pu); err != nil {
			return nil, internalError(err)
		}
		for _, t := range tl {
			if err := t(); err != nil {
				return nil, internalError(err)
			}
		}
		if changes["body"] != nil {
			if err := s.setRefs(ctx, i.ID, refPart{}, i.Body); err != nil {
				return nil, err
			}
		}
	}
	// Marked ready: the reviews a draft held back. Otherwise a new base can
	// bring approval rules in (00471); a draft's asks nothing.
	var asked []db.RequestRuleReviewsRow
	baseRef := p.BaseRef
	if pu.BaseRef != nil {
		baseRef = *pu.BaseRef
	}
	if pu.Draft != nil && !*pu.Draft && i.State == "open" {
		if asked, err = s.readyRequests(ctx, sc, i, p, baseRef); err != nil {
			return nil, err
		}
	} else if pu.BaseRef != nil && i.State == "open" {
		head, err := s.headTip(ctx, sc, i.Number, p)
		if err != nil {
			return nil, err
		}
		asked = s.ruleRequestsLater(ctx, sc, i, *pu.BaseRef, head)
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"changed": typs})
	for _, t := range typs {
		var extra map[string]any
		if t == "pull.edited" {
			extra = map[string]any{"changes": changes}
		}
		pullEvent(ctx, t, out, extra)
	}
	ruleRequestEvents(ctx, out, asked)
	return api.UpdatePull200JSONResponse(out), nil
}

// mergeProblem says why gitdb refused a merge.
func mergeProblem(err error, onto string) error {
	var c *MergeConflict
	switch {
	case errors.As(err, &c) && len(c.Paths) == 0:
		return problem(http.StatusConflict, "not_fast_forward", onto+" has commits the head doesn't: it can't fast-forward.")
	case errors.As(err, &c):
		return problem(http.StatusConflict, "merge_conflict", "The branches conflict in "+strings.Join(c.Paths, ", ")+".")
	case errors.Is(err, ErrRefConflict):
		return problem(http.StatusConflict, "base_moved", onto+" moved meanwhile; try again.")
	}
	return gitError(err)
}

func headMoved(sha string) error {
	return problem(http.StatusConflict, "head_moved", "The head is at "+sha+" now: review it again.")
}

func (s *Server) MergePull(ctx context.Context, req api.MergePullRequestObject) (api.MergePullResponseObject, error) {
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
	b := req.Body
	method := api.MergeMethodMerge
	if b.Method != nil {
		method = *b.Method
	}
	head, base, err := s.tips(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	switch {
	case head == "":
		return nil, problem(http.StatusConflict, "head_missing", "The branch "+p.HeadRef+" is gone.")
	case base == "":
		return nil, problem(http.StatusConflict, "base_missing", "The branch "+p.BaseRef+" is gone.")
	case b.Sha != "" && b.Sha != head:
		return nil, headMoved(head)
	case b.DeleteBranch && p.CrossRepo:
		return nil, problem(http.StatusBadRequest, "fork_head", "delete_branch doesn't reach a fork's branch; delete it there.")
	}
	// The base's pull_request rules: what they still need blocks the merge
	// (evaluate-mode ones are audited instead).
	cur, err := s.pullAPI(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	if qr, err := s.queueRule(ctx, sc, p.BaseRef); err != nil {
		return nil, err
	} else if qr != nil && !qr.Bypassed {
		return nil, problem(http.StatusConflict, "merge_queue", p.BaseRef+" merges through its merge queue (ruleset "+qr.Ruleset+
			"): add the pull request to it with enqueuePull.")
	}
	if bl := blocking(cur.MergeBlockers); len(bl) > 0 {
		msgs := make([]string, len(bl))
		for n, x := range bl {
			msgs[n] = x.Message + " (" + blockerSource(x) + ")"
		}
		return nil, problem(http.StatusConflict, "merge_blocked", strings.Join(msgs, " "))
	}
	for _, x := range cur.MergeBlockers {
		if x.Evaluate && !x.Bypassed {
			if err := s.record(ctx, AuditRecord{Event: "ruleset.evaluated", Operation: "mergePull", Resource: "repo:" + sc.repo.ID,
				Detail: map[string]any{"ruleset": x.RulesetId, "op": "merge", "ref": fullRef(p.BaseRef), "rule": rules.PullRequest,
					"blocker": x.Kind}}, ""); err != nil {
				return nil, internalError(err)
			}
		}
	}
	if err := s.checkRules(ctx, sc.repo, fullRef(p.BaseRef), rules.Merge, "mergePull"); err != nil {
		return nil, err
	}
	if err := s.linearCheck(ctx, sc.repo, fullRef(p.BaseRef), string(method), base, head, "mergePull"); err != nil {
		return nil, err
	}
	if b.DeleteBranch {
		if p.HeadRef == sc.repo.DefaultBranch {
			return nil, problem(http.StatusConflict, "default_branch", "The default branch can't be deleted.")
		}
		if err := s.checkRules(ctx, sc.repo, fullRef(p.HeadRef), rules.Delete, "mergePull"); err != nil {
			return nil, err
		}
	}
	out, _, err := s.mergeOne(ctx, sc, i, p, mergeArgs{method: method, title: b.CommitTitle, message: b.CommitMessage,
		deleteBranch: b.DeleteBranch, head: head, base: base})
	if err != nil {
		return nil, err
	}
	return api.MergePull200JSONResponse(out), nil
}

// mergeArgs is how to merge a pull request whose checks have passed: at
// head into base, the tips read when they were.
type mergeArgs struct {
	method         api.MergeMethod
	title, message string
	deleteBranch   bool
	head, base     string
}

// mergeOne merges a pull request that mergePull (or mergePullStack) has
// checked, closes it, restacks the pull requests stacked on it, and
// deletes its head if asked: the merged pull request, and the restacks.
func (s *Server) mergeOne(ctx context.Context, sc scope, i db.Issue, p db.Pull, a mergeArgs) (api.Pull, []api.PullRestack, error) {
	method, head, base := a.method, a.head, a.base
	if err := s.hiddenRange(ctx, sc.repo, base, head); err != nil {
		return api.Pull{}, nil, err
	}
	msg := ""
	switch method {
	case api.MergeMethodMerge:
		t := a.title
		if t == "" {
			t = "Merge pull request #" + strconv.FormatInt(i.Number, 10) + " from " + p.HeadRef
		}
		body := a.message
		if body == "" {
			body = i.Title
		}
		msg = t + "\n\n" + body + "\n"
	case api.MergeMethodSquash:
		t := a.title
		if t == "" {
			t = i.Title + " (#" + strconv.FormatInt(i.Number, 10) + ")"
		}
		msg = t + "\n"
		if a.message != "" {
			msg += "\n" + a.message + "\n"
		}
	}
	// What its commits close, read while its head is sure to be there.
	var closes []int64
	if p.BaseRef == sc.repo.DefaultBranch {
		var err error
		if closes, err = s.commitsClose(ctx, sc.repo, base, head, msg); err != nil {
			slog.Warn("refs: reading a pull request's commits", "repo", sc.repo.ID, "pull", i.Number, "err", err)
		}
	}
	now := s.now()
	who := authorOf(sc.p, now)
	// The merge commits in gitdb now, outside this transaction, as the
	// service account: Hagane has checked the caller and the rules (gitdb
	// would refuse the pull_request rule's branch to the caller).
	sha, err := s.git.Merge(AsService(ctx), sc.repo.key(), Merge{Target: p.BaseRef, ExpectedTarget: base, Source: head, Method: string(method),
		Message: msg, Author: who})
	if err != nil {
		return api.Pull{}, nil, mergeProblem(err, p.BaseRef)
	}
	actor, _ := sc.actor()
	if err := q(ctx).MarkPullMerged(ctx, db.MarkPullMergedParams{IssueID: i.ID, At: now, MergedBy: actor, Sha: sha,
		Method: string(method), HeadSha: head, BaseSha: base}); err != nil {
		return api.Pull{}, nil, internalError(err)
	}
	f := issueFields(i)
	reason := "completed"
	f.At, f.State, f.StateReason, f.ClosedAt, f.ClosedBy = now, "closed", &reason, &now, actor
	if i, err = q(ctx).UpdateIssue(ctx, f); err != nil {
		return api.Pull{}, nil, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "merged", map[string]any{"sha": sha, "method": method, "base": p.BaseRef}); err != nil {
		return api.Pull{}, nil, internalError(err)
	}
	if _, err := q(ctx).DisableAutoMerge(ctx, i.ID); err != nil { // done with
		return api.Pull{}, nil, internalError(err)
	}
	s.closeMerged(ctx, sc, i, p, closes)
	// Those stacked on it move to its base before its head can go.
	restacks, err := s.restackAbove(ctx, sc, p)
	if err != nil {
		return api.Pull{}, nil, err
	}
	if a.deleteBranch {
		// The merge stands even if this fails: the branch just stays.
		if err := s.git.UpdateRefs(ctx, sc.repo.key(), RefUpdate{Name: p.HeadRef, Old: head}); err != nil {
			slog.Warn("pulls: delete the merged head", "repo", sc.repo.ID, "branch", p.HeadRef, "err", err)
		}
	}
	out, err := s.reread(ctx, sc, i.Number)
	if err != nil {
		return api.Pull{}, nil, err
	}
	detail := map[string]any{"method": method, "sha": sha, "base": p.BaseRef, "head": p.HeadRef, "head_sha": head}
	if autoMerging(ctx) {
		detail["auto_merge"] = true
	}
	pullAudited(ctx, i, detail)
	// The push the merge made, which the trigger worker runs as the
	// merger's (gitdb records the merge as Hagane's own).
	pullEvent(ctx, "pull.merged", out, map[string]any{"push": map[string]any{"ref": fullRef(p.BaseRef), "before": base, "after": sha}})
	return out, restacks, nil
}

func (s *Server) UpdatePullBranch(ctx context.Context, req api.UpdatePullBranchRequestObject) (api.UpdatePullBranchResponseObject, error) {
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
	b := req.Body
	head, base, err := s.tips(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	switch {
	case head == "":
		return nil, problem(http.StatusConflict, "head_missing", "The branch "+p.HeadRef+" is gone.")
	case base == "":
		return nil, problem(http.StatusConflict, "base_missing", "The branch "+p.BaseRef+" is gone.")
	case b.Sha != nil && *b.Sha != head:
		return nil, headMoved(head)
	}
	rebase := b.Method != nil && *b.Method == api.UpdateByRebase
	// A rebase writes the head's own commits anew; a merge, what base has
	// that head doesn't.
	if rebase {
		err = s.hiddenRange(ctx, sc.repo, base, head)
	} else {
		err = s.hiddenRange(ctx, sc.repo, head, base)
	}
	if err != nil {
		return nil, err
	}
	m := Merge{Target: p.HeadRef, ExpectedTarget: head, Source: base, Method: "merge",
		Message: "Merge branch '" + p.BaseRef + "' into " + p.HeadRef + "\n", Author: authorOf(sc.p, s.now())}
	op := rules.Update
	if rebase {
		m.Method, m.Message, op = "rebase_onto_source", "", rules.ForcePush
	}
	// A fork's head is written in the fork, as the caller, from the base.
	hr, err := s.headForWrite(ctx, sc, p)
	if err != nil {
		return nil, err
	}
	if !rebase {
		if err := s.linearCheck(ctx, hr, fullRef(p.HeadRef), string(api.MergeMethodMerge), "", "", "updatePullBranch"); err != nil {
			return nil, err
		}
	}
	if hr.ID != sc.repo.ID {
		if ok, err := s.canPush(ctx, sc, hr); err != nil {
			return nil, err
		} else if !ok {
			return nil, &Problem{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden",
				Detail: "Updating the head writes to " + hr.Owner + "/" + hr.Name + ", which needs repo.branches.write there."}
		}
		m.SourceRepo = new(sc.repo.key())
	}
	if err := s.checkRules(ctx, hr, fullRef(p.HeadRef), op, "updatePullBranch"); err != nil {
		return nil, err
	}
	sha, err := s.git.Merge(ctx, hr.key(), m)
	if err != nil {
		return nil, mergeProblem(err, p.HeadRef)
	}
	if p.CrossRepo {
		s.giveLFS(ctx, sc.repo.key(), hr.key(), p.HeadSha, sha)
		if err := s.mirror(ctx, sc, i.Number, headRepo{key: hr.key(), cross: true}, base, sha); err != nil {
			return nil, err
		}
	}
	if err := q(ctx).UpdatePull(ctx, db.UpdatePullParams{IssueID: i.ID, HeadSha: &sha, BaseSha: &base}); err != nil {
		return nil, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "head_updated", map[string]any{"method": m.Method, "from": head, "to": sha}); err != nil {
		return nil, internalError(err)
	}
	asked, err := s.ownHeadWrite(ctx, sc, i, p, head, sha, "update_branch")
	if err != nil {
		return nil, err
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"method": m.Method, "from": head, "to": sha})
	pullEvent(ctx, "pull.synchronize", out, map[string]any{"before": head, "after": sha})
	ruleRequestEvents(ctx, out, asked)
	return api.UpdatePullBranch200JSONResponse(out), nil
}

// --- review requests ---

func (s *Server) RequestPullReviewers(ctx context.Context, req api.RequestPullReviewersRequestObject) (api.RequestPullReviewersResponseObject, error) {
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
	if len(req.Body.Reviewers) == 0 && len(req.Body.TeamReviewers) == 0 {
		return nil, invalid("reviewers", "name a reviewer or a team")
	}
	var added, addedTeams []string
	for _, slug := range req.Body.TeamReviewers {
		n, err := s.requestTeam(ctx, sc, i, slug, nil)
		if err != nil {
			return nil, err
		}
		if n {
			addedTeams = append(addedTeams, slug)
		}
	}
	for _, l := range req.Body.Reviewers {
		id, err := q(ctx).PullReviewer(ctx, db.PullReviewerParams{RepoID: sc.rid, Login: l})
		if err != nil {
			return nil, internalError(err)
		}
		if id == "" {
			return nil, &Problem{Status: http.StatusBadRequest, Code: "unreviewable", Title: "Bad Request",
				Detail: l + " isn't a user who can read the pull request.", Errors: []FieldError{{Field: "reviewers", Message: l}}}
		}
		pid := uuid.MustParse(id)
		if (i.AuthorID != nil && *i.AuthorID == pid) || (i.OnBehalfOf != nil && *i.OnBehalfOf == pid) {
			return nil, problem(http.StatusBadRequest, "own_pull", l+" wrote the pull request.")
		}
		actor, _ := sc.actor()
		n, err := q(ctx).RequestReview(ctx, db.RequestReviewParams{IssueID: i.ID, PrincipalID: pid, RequestedBy: actor, At: s.now()})
		if err != nil {
			return nil, internalError(err)
		}
		if n > 0 {
			added = append(added, l)
			if err := s.timeline(ctx, sc, i.ID, "review_requested", map[string]any{"reviewer": l}); err != nil {
				return nil, internalError(err)
			}
		}
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"reviewers": added, "teams": addedTeams})
	for _, l := range added {
		pullEvent(ctx, "pull.review_requested", out, map[string]any{"reviewer": l})
	}
	for _, t := range addedTeams {
		pullEvent(ctx, "pull.review_requested", out, map[string]any{"team": t})
	}
	return api.RequestPullReviewers200JSONResponse(out), nil
}

// requestTeam asks a team of the repo's org for a review, and says whether
// it wasn't asked already. extra goes in the timeline entry.
func (s *Server) requestTeam(ctx context.Context, sc scope, i db.Issue, slug string, extra map[string]any) (bool, error) {
	id, err := q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: sc.rid, Slug: slug})
	if err != nil {
		return false, internalError(err)
	}
	if id == "" {
		return false, &Problem{Status: http.StatusBadRequest, Code: "unreviewable", Title: "Bad Request",
			Detail: slug + " isn't a team of the repo's org.", Errors: []FieldError{{Field: "team_reviewers", Message: slug}}}
	}
	actor, _ := sc.actor()
	n, err := q(ctx).RequestTeamReview(ctx, db.RequestTeamReviewParams{IssueID: i.ID, TeamID: uuid.MustParse(id), RequestedBy: actor, At: s.now()})
	if err != nil {
		return false, internalError(err)
	}
	if n == 0 {
		return false, nil
	}
	tl := map[string]any{"team": slug}
	for k, v := range extra {
		tl[k] = v
	}
	if err := s.timeline(ctx, sc, i.ID, "review_requested", tl); err != nil {
		return false, internalError(err)
	}
	return true, nil
}

func (s *Server) RemovePullTeamReviewRequest(ctx context.Context, req api.RemovePullTeamReviewRequestRequestObject) (api.RemovePullTeamReviewRequestResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, _, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	id, err := q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: sc.rid, Slug: req.Team})
	if err != nil {
		return nil, internalError(err)
	}
	if id == "" {
		return nil, notFound()
	}
	n, err := q(ctx).RemoveTeamReviewRequest(ctx, db.RemoveTeamReviewRequestParams{IssueID: i.ID, TeamID: uuid.MustParse(id)})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", req.Team+"'s review isn't requested.")
	}
	if err := s.timeline(ctx, sc, i.ID, "review_request_removed", map[string]any{"team": req.Team}); err != nil {
		return nil, internalError(err)
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"team": req.Team})
	pullEvent(ctx, "pull.review_request_removed", out, map[string]any{"team": req.Team})
	return api.RemovePullTeamReviewRequest200JSONResponse(out), nil
}

func (s *Server) RemovePullReviewRequest(ctx context.Context, req api.RemovePullReviewRequestRequestObject) (api.RemovePullReviewRequestResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, _, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	id, err := q(ctx).PrincipalByLogin(ctx, req.Login)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	n, err := q(ctx).RemoveReviewRequest(ctx, db.RemoveReviewRequestParams{IssueID: i.ID, PrincipalID: id})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", req.Login+"'s review isn't requested.")
	}
	if err := s.timeline(ctx, sc, i.ID, "review_request_removed", map[string]any{"reviewer": req.Login}); err != nil {
		return nil, internalError(err)
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"reviewer": req.Login})
	pullEvent(ctx, "pull.review_request_removed", out, map[string]any{"reviewer": req.Login})
	return api.RemovePullReviewRequest200JSONResponse(out), nil
}
