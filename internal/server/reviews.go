package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Reviews and line comments (00040, 00042). Anyone who may open a pull
// request may review one and comment on its lines; its author only
// comments. A review is of the head commit it names (by default the tip):
// one whose commit the head has moved past is stale, a line comment
// outdated. A pending review, and its line comments, are its author's alone
// (row security) until submitted: nothing about them is in the timeline or
// the outbox before then.

// headNow is the head's tip, or the commit last seen when the branch is gone.
func (s *Server) headNow(ctx context.Context, sc scope, i db.Issue, p db.Pull) (string, error) {
	if p.MergedAt != nil {
		return p.HeadSha, nil
	}
	h, err := s.headTip(ctx, sc, i.Number, p)
	if err != nil {
		return "", err
	}
	if h == "" {
		return p.HeadSha, nil
	}
	return h, nil
}

func (s *Server) reviewsAPI(ctx context.Context, rs []db.PullReview, head string) ([]api.PullReview, error) {
	who := idSet{}
	for _, r := range rs {
		who.add(r.AuthorID, r.DismissedBy, r.ImportAuthorID, r.ImportDismissedBy)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.PullReview, 0, len(rs))
	for _, r := range rs {
		a := api.PullReview{Id: r.ID, Author: bylineOf(by, r.AuthorID, r.ImportAuthorID), State: api.PullReviewState(r.State), Body: r.Body, Imported: r.Imported,
			CommitSha: r.CommitSha, Stale: r.CommitSha != head, SubmittedAt: r.SubmittedAt, DismissMessage: r.DismissMessage}
		if r.DismissedAt != nil {
			a.State, a.DismissedAt, a.DismissedBy = api.ReviewDismissed, *r.DismissedAt, bylineOf(by, r.DismissedBy, r.ImportDismissedBy)
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Server) commentsOfReview(ctx context.Context, sc scope, i db.Issue, p db.Pull, cs []db.PullReviewComment, head string) ([]api.PullReviewComment, error) {
	who := idSet{}
	for _, c := range cs {
		who.add(c.AuthorID, c.ResolvedBy, c.ImportAuthorID, c.ImportResolvedBy)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	canWrite := sc.p != nil && !sc.repo.Archived && sc.has("repo.pulls.create")
	pullMine := sc.mine(i.AuthorID, i.OnBehalfOf)
	out := make([]api.PullReviewComment, 0, len(cs))
	for _, c := range cs {
		a := api.PullReviewComment{Id: c.ID, Author: bylineOf(by, c.AuthorID, c.ImportAuthorID), DiffHunk: c.DiffHunk, Path: c.Path, Line: int(c.Line),
			Side: api.PullReviewCommentSide(c.Side), CommitSha: c.CommitSha, Outdated: c.CommitSha != head, Body: c.Body,
			Resolved: c.ResolvedAt != nil, Pending: c.Pending, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
		if c.StartLine != nil {
			a.StartLine = int(*c.StartLine)
		}
		if repl, ok := parseSuggestion(c.Body); ok {
			a.Suggestion = api.Suggestion{Replacement: repl,
				Applicable: !c.Pending && c.Side == "right" && c.CommitSha == head && c.AppliedSha == nil && i.State == "open" && p.MergedAt == nil}
			if c.AppliedSha != nil {
				a.Suggestion.AppliedCommitSha = *c.AppliedSha
			}
		}
		if c.ReviewID != nil {
			a.ReviewId = *c.ReviewID
		}
		if c.InReplyTo != nil {
			a.InReplyTo = *c.InReplyTo
		}
		if c.EditedAt != nil {
			a.EditedAt = *c.EditedAt
		}
		if c.ResolvedAt != nil {
			a.ResolvedBy = bylineOf(by, c.ResolvedBy, c.ImportResolvedBy)
		}
		mine := sc.mine(c.AuthorID, c.OnBehalfOf)
		locked := i.LockedAt != nil && !sc.triage()
		a.ViewerCan.Edit = canWrite && mine && !locked
		a.ViewerCan.Delete = canWrite && (mine || sc.triage())
		a.ViewerCan.Resolve = canWrite && c.InReplyTo == nil && !c.Pending && (mine || pullMine || sc.triage())
		out = append(out, a)
	}
	return out, nil
}

func reviewEvent(ctx context.Context, typ string, number int64, extra map[string]any) {
	p := map[string]any{"pull": map[string]any{"number": number}}
	for k, v := range extra {
		p[k] = v
	}
	emit(ctx, typ, "repo.pulls.read", p)
}

// --- reviews ---

func (s *Server) ListPullReviews(ctx context.Context, req api.ListPullReviewsRequestObject) (api.ListPullReviewsResponseObject, error) {
	sc := s.issueScope(ctx)
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	head, err := s.headNow(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListPullReviews(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out, err := s.reviewsAPI(ctx, rows, head)
	if err != nil {
		return nil, err
	}
	return api.ListPullReviews200JSONResponse(api.PullReviewPage{Items: out}), nil
}

var reviewStates = map[api.CreatePullReviewEvent]string{api.ReviewEventApprove: "approved",
	api.ReviewEventRequestChanges: "changes_requested", api.ReviewEventComment: "commented", api.ReviewEventPending: "pending"}

// reviewable refuses a review state the caller may not submit, or a review
// without what it needs to say.
func reviewable(sc scope, i db.Issue, state, body string, comments int) error {
	if state != "commented" && state != "pending" && sc.mine(i.AuthorID, i.OnBehalfOf) {
		return problem(http.StatusBadRequest, "own_pull", "You can't approve or request changes on your own pull request; comment instead.")
	}
	if strings.TrimSpace(body) == "" && (state == "changes_requested" || (state == "commented" && comments == 0)) {
		return problem(http.StatusBadRequest, "invalid_request", "Say what: requesting changes, or a review with no line comments, needs a body.")
	}
	return nil
}

// lineRange checks a comment's lines: line, and start_line if it has one.
func lineRange(start, line int) (int32, *int32, error) {
	l, err := int32Field("line", line)
	if err != nil {
		return 0, nil, err
	}
	if start == 0 {
		return l, nil, nil
	}
	if start > line {
		return 0, nil, invalid("start_line", "start_line comes at or before line")
	}
	v, err := int32Field("start_line", start)
	if err != nil {
		return 0, nil, err
	}
	return l, &v, nil
}

// submitted is what a review's submission does besides the row: it answers
// the reviewer's request (and their teams'), records the head it saw, and
// goes in the timeline and the outbox.
func (s *Server) submitted(ctx context.Context, sc scope, i db.Issue, p db.Pull, r db.PullReview, head string) (api.PullReview, error) {
	if err := s.nudgeAutoMerge(ctx, sc.rid, ""); err != nil {
		return api.PullReview{}, internalError(err)
	}
	if actor, _ := sc.actor(); actor != nil {
		if _, err := q(ctx).RemoveReviewRequest(ctx, db.RemoveReviewRequestParams{IssueID: i.ID, PrincipalID: *actor}); err != nil {
			return api.PullReview{}, internalError(err)
		}
		teams, err := q(ctx).TeamReviewRequests(ctx, []uuid.UUID{i.ID})
		if err != nil {
			return api.PullReview{}, internalError(err)
		}
		for _, t := range teams {
			ms, err := q(ctx).RepoTeamMembers(ctx, db.RepoTeamMembersParams{RepoID: sc.rid, TeamID: t.TeamID})
			if err != nil {
				return api.PullReview{}, internalError(err)
			}
			if slices.Contains(ms, *actor) {
				if _, err := q(ctx).RemoveTeamReviewRequest(ctx, db.RemoveTeamReviewRequestParams{IssueID: i.ID, TeamID: t.TeamID}); err != nil {
					return api.PullReview{}, internalError(err)
				}
			}
		}
	}
	if head != p.HeadSha {
		if err := q(ctx).UpdatePull(ctx, db.UpdatePullParams{IssueID: i.ID, HeadSha: &head}); err != nil {
			return api.PullReview{}, internalError(err)
		}
	}
	if err := s.setReviewRefs(ctx, r); err != nil {
		return api.PullReview{}, err
	}
	if err := s.timeline(ctx, sc, i.ID, "reviewed", map[string]any{"state": r.State, "review_id": r.ID, "commit_sha": head}); err != nil {
		return api.PullReview{}, internalError(err)
	}
	out, err := s.reviewsAPI(ctx, []db.PullReview{r}, head)
	if err != nil {
		return api.PullReview{}, err
	}
	reviewEvent(ctx, "pull_review.submitted", i.Number, map[string]any{"review": out[0]})
	return out[0], nil
}

func (s *Server) CreatePullReview(ctx context.Context, req api.CreatePullReviewRequestObject) (api.CreatePullReviewResponseObject, error) {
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
	if i.LockedAt != nil && !sc.triage() {
		return nil, issueLocked()
	}
	b := req.Body
	state := reviewStates[b.Event]
	if err := reviewable(sc, i, state, b.Body, len(b.Comments)); err != nil {
		return nil, err
	}
	actor, behalf := sc.actor()
	if state == "pending" {
		if actor == nil {
			return nil, problem(http.StatusBadRequest, "invalid_request", "A pending review needs someone signed in.")
		}
		if _, err := q(ctx).MyPendingReview(ctx, db.MyPendingReviewParams{IssueID: i.ID, AuthorID: actor}); err == nil {
			return nil, problem(http.StatusConflict, "pending_review", "You have a pending review on this pull request already; submit or discard it.")
		} else if !store.NotFound(err) {
			return nil, internalError(err)
		}
	}
	// An agent can't comment on a file hidden from it: as for reading
	// one, the path isn't there.
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range b.Comments {
		if hid.Hidden(c.Path) {
			return nil, hiddenNotFound()
		}
	}
	head, err := s.headNow(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	if b.CommitSha != "" && b.CommitSha != head {
		return nil, headMoved(head)
	}
	r, err := q(ctx).CreatePullReview(ctx, db.CreatePullReviewParams{IssueID: i.ID, RepoID: sc.rid, AuthorID: actor, OnBehalfOf: behalf,
		State: state, Body: b.Body, CommitSha: head, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	for _, c := range b.Comments {
		side := string(c.Side)
		if side == "" {
			side = "right"
		}
		line, start, err := lineRange(c.StartLine, c.Line)
		if err != nil {
			return nil, err
		}
		row, err := q(ctx).CreateReviewComment(ctx, db.CreateReviewCommentParams{IssueID: i.ID, RepoID: sc.rid, ReviewID: &r.ID,
			AuthorID: actor, OnBehalfOf: behalf, Path: c.Path, Line: line, StartLine: start, Side: side, CommitSha: head,
			Body: c.Body, At: s.now(), Pending: state == "pending"})
		if err != nil {
			return nil, internalError(err)
		}
		if row.Pending {
			if err := s.setAttachments(ctx, i.ID, refPart{line: &row.ID}, row.Body); err != nil {
				return nil, err
			}
		}
	}
	pullAudited(ctx, i, map[string]any{"review": r.ID, "state": state, "commit_sha": head, "comments": len(b.Comments)})
	if state == "pending" {
		if err := s.setAttachments(ctx, i.ID, refPart{review: &r.ID}, r.Body); err != nil {
			return nil, err
		}
		out, err := s.reviewsAPI(ctx, []db.PullReview{r}, head)
		if err != nil {
			return nil, err
		}
		return api.CreatePullReview201JSONResponse(out[0]), nil
	}
	out, err := s.submitted(ctx, sc, i, p, r, head)
	if err != nil {
		return nil, err
	}
	return api.CreatePullReview201JSONResponse(out), nil
}

// pendingReview is the caller's pending review id on i.
func (s *Server) pendingReview(ctx context.Context, sc scope, i db.Issue, id uuid.UUID) (db.PullReview, error) {
	r, err := q(ctx).GetPullReview(ctx, db.GetPullReviewParams{ID: id, IssueID: i.ID})
	if store.NotFound(err) {
		return r, notFound()
	}
	if err != nil {
		return r, internalError(err)
	}
	if actor, _ := sc.actor(); r.State != "pending" || actor == nil || r.AuthorID == nil || *r.AuthorID != *actor {
		return r, problem(http.StatusConflict, "not_pending", "That isn't your pending review.")
	}
	return r, nil
}

func (s *Server) SubmitPullReview(ctx context.Context, req api.SubmitPullReviewRequestObject) (api.SubmitPullReviewResponseObject, error) {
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
	if i.LockedAt != nil && !sc.triage() {
		return nil, issueLocked()
	}
	r, err := s.pendingReview(ctx, sc, i, req.ReviewId)
	if err != nil {
		return nil, err
	}
	b := req.Body
	state := reviewStates[api.CreatePullReviewEvent(b.Event)]
	body := r.Body
	if b.Body != "" {
		body = b.Body
	}
	cs, err := q(ctx).PublishReviewComments(ctx, db.PublishReviewCommentsParams{ReviewID: &r.ID, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if err := reviewable(sc, i, state, body, int(cs)); err != nil {
		return nil, err
	}
	head, err := s.headNow(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	if b.CommitSha != "" && b.CommitSha != head {
		return nil, headMoved(head)
	}
	if r, err = q(ctx).SubmitPullReview(ctx, db.SubmitPullReviewParams{ID: r.ID, State: state, Body: body, CommitSha: head, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	out, err := s.submitted(ctx, sc, i, p, r, head)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"review": r.ID, "state": state, "commit_sha": head, "comments": cs})
	return api.SubmitPullReview200JSONResponse(out), nil
}

func (s *Server) DeletePullReview(ctx context.Context, req api.DeletePullReviewRequestObject) (api.DeletePullReviewResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, _, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	r, err := s.pendingReview(ctx, sc, i, req.ReviewId)
	if err != nil {
		return nil, err
	}
	if _, err := q(ctx).DeletePendingReview(ctx, r.ID); err != nil {
		return nil, internalError(err)
	}
	pullAudited(ctx, i, map[string]any{"review": r.ID})
	return api.DeletePullReview204Response{}, nil
}

func (s *Server) DismissPullReview(ctx context.Context, req api.DismissPullReviewRequestObject) (api.DismissPullReviewResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).GetPullReview(ctx, db.GetPullReviewParams{ID: req.ReviewId, IssueID: i.ID})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	switch {
	case r.DismissedAt != nil:
		return nil, problem(http.StatusConflict, "dismissed", "The review is dismissed already.")
	case r.State == "commented" || r.State == "pending":
		return nil, problem(http.StatusConflict, "not_dismissable", "Only an approval or a request for changes can be dismissed.")
	}
	actor, _ := sc.actor()
	if r, err = q(ctx).DismissPullReview(ctx, db.DismissPullReviewParams{ID: r.ID, IssueID: i.ID, At: s.now(), By: actor,
		Message: req.Body.Message}); err != nil {
		return nil, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "review_dismissed", map[string]any{"review_id": r.ID, "message": req.Body.Message}); err != nil {
		return nil, internalError(err)
	}
	head, err := s.headNow(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	out, err := s.reviewsAPI(ctx, []db.PullReview{r}, head)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"review": r.ID})
	reviewEvent(ctx, "pull_review.dismissed", i.Number, map[string]any{"review": out[0]})
	return api.DismissPullReview200JSONResponse(out[0]), nil
}

// --- line comments ---

func (s *Server) ListPullReviewComments(ctx context.Context, req api.ListPullReviewCommentsRequestObject) (api.ListPullReviewCommentsResponseObject, error) {
	sc := s.issueScope(ctx)
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	off, err := pageOffset(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListReviewComments(ctx, db.ListReviewCommentsParams{IssueID: i.ID, Off: int32(off), Lim: int32(lim + 1)}) // #nosec G115 -- pageOffset keeps off under MaxInt32 less a page; lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.PullReviewCommentPage{}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(off+lim))
	}
	head, err := s.headNow(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	if page.Items, err = s.commentsOfReview(ctx, sc, i, p, rows, head); err != nil {
		return nil, err
	}
	return api.ListPullReviewComments200JSONResponse(page), nil
}

func (s *Server) reviewComment(ctx context.Context, sc scope, i db.Issue, id uuid.UUID) (db.PullReviewComment, error) {
	c, err := q(ctx).GetReviewComment(ctx, db.GetReviewCommentParams{ID: id, IssueID: i.ID})
	if store.NotFound(err) {
		return c, notFound()
	}
	if err != nil {
		return c, internalError(err)
	}
	return c, nil
}

func (s *Server) oneComment(ctx context.Context, sc scope, i db.Issue, p db.Pull, c db.PullReviewComment) (api.PullReviewComment, error) {
	head, err := s.headNow(ctx, sc, i, p)
	if err != nil {
		return api.PullReviewComment{}, err
	}
	out, err := s.commentsOfReview(ctx, sc, i, p, []db.PullReviewComment{c}, head)
	if err != nil {
		return api.PullReviewComment{}, err
	}
	return out[0], nil
}

func (s *Server) CreatePullReviewComment(ctx context.Context, req api.CreatePullReviewCommentRequestObject) (api.CreatePullReviewCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if i.LockedAt != nil && !sc.triage() {
		return nil, issueLocked()
	}
	b := req.Body
	arg := db.CreateReviewCommentParams{IssueID: i.ID, RepoID: sc.rid, Body: b.Body, At: s.now()}
	arg.AuthorID, arg.OnBehalfOf = sc.actor()
	var zero uuid.UUID
	if b.ReviewId != zero {
		r, err := s.pendingReview(ctx, sc, i, b.ReviewId)
		if err != nil {
			return nil, err
		}
		arg.ReviewID, arg.Pending = &r.ID, true
	}
	if b.InReplyTo != zero {
		root, err := s.reviewComment(ctx, sc, i, b.InReplyTo)
		if err != nil {
			return nil, err
		}
		if root.InReplyTo != nil { // a reply to a reply joins the thread
			if root, err = s.reviewComment(ctx, sc, i, *root.InReplyTo); err != nil {
				return nil, err
			}
		}
		if root.Pending && !arg.Pending {
			return nil, problem(http.StatusConflict, "pending", "That thread is in your pending review; reply in it, or submit it first.")
		}
		arg.InReplyTo, arg.Path, arg.Line, arg.StartLine, arg.Side, arg.CommitSha = &root.ID, root.Path, root.Line, root.StartLine, root.Side, root.CommitSha
	} else {
		if b.Path == "" || b.Line == 0 {
			return nil, problem(http.StatusBadRequest, "invalid_request", "A new thread needs path and line.")
		}
		head, err := s.headNow(ctx, sc, i, p)
		if err != nil {
			return nil, err
		}
		sha := b.CommitSha
		if sha == "" {
			sha = head
		}
		side := string(b.Side)
		if side == "" {
			side = "right"
		}
		line, start, err := lineRange(b.StartLine, b.Line)
		if err != nil {
			return nil, err
		}
		arg.Path, arg.Line, arg.StartLine, arg.Side, arg.CommitSha = b.Path, line, start, side, sha
	}
	// A comment, a suggestion or a reply on a file hidden from an agent is
	// refused as reading the file is, so the path isn't shown to be there.
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid.Hidden(arg.Path) {
		return nil, hiddenNotFound()
	}
	c, err := q(ctx).CreateReviewComment(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	link := s.setRefs
	if c.Pending {
		link = s.setAttachments
	}
	if err := link(ctx, i.ID, refPart{line: &c.ID}, c.Body); err != nil {
		return nil, err
	}
	out, err := s.oneComment(ctx, sc, i, p, c)
	if err != nil {
		return nil, err
	}
	// A new thread outside a review has its own place in the timeline (a
	// review's threads are under its reviewed entry; replies, in their thread).
	if !c.Pending && c.ReviewID == nil && c.InReplyTo == nil {
		data := map[string]any{"comment_id": c.ID, "path": c.Path, "line": c.Line, "side": c.Side, "commit_sha": c.CommitSha}
		if c.StartLine != nil {
			data["start_line"] = *c.StartLine
		}
		if err := s.timeline(ctx, sc, i.ID, "line_commented", data); err != nil {
			return nil, internalError(err)
		}
	}
	pullAudited(ctx, i, map[string]any{"comment": c.ID, "path": c.Path, "line": c.Line, "pending": c.Pending})
	if !c.Pending {
		reviewEvent(ctx, "pull_review_comment.created", i.Number, map[string]any{"comment": out})
	}
	return api.CreatePullReviewComment201JSONResponse(out), nil
}

func (s *Server) UpdatePullReviewComment(ctx context.Context, req api.UpdatePullReviewCommentRequestObject) (api.UpdatePullReviewCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	c, err := s.reviewComment(ctx, sc, i, req.CommentId)
	if err != nil {
		return nil, err
	}
	switch {
	case !sc.mine(c.AuthorID, c.OnBehalfOf):
		return nil, problem(http.StatusForbidden, "forbidden", "Only its author edits a comment.")
	case i.LockedAt != nil && !sc.triage():
		return nil, issueLocked()
	}
	from := c.Body
	if c, err = q(ctx).UpdateReviewComment(ctx, db.UpdateReviewCommentParams{ID: c.ID, Body: req.Body.Body, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	link := s.setRefs
	if c.Pending {
		link = s.setAttachments
	}
	if err := link(ctx, i.ID, refPart{line: &c.ID}, c.Body); err != nil {
		return nil, err
	}
	out, err := s.oneComment(ctx, sc, i, p, c)
	if err != nil {
		return nil, err
	}
	pullAudited(ctx, i, map[string]any{"comment": c.ID})
	if !c.Pending {
		reviewEvent(ctx, "pull_review_comment.edited", i.Number, map[string]any{"comment": out, "changes": map[string]any{"body": map[string]any{"from": from}}})
	}
	return api.UpdatePullReviewComment200JSONResponse(out), nil
}

func (s *Server) DeletePullReviewComment(ctx context.Context, req api.DeletePullReviewCommentRequestObject) (api.DeletePullReviewCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, _, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	c, err := s.reviewComment(ctx, sc, i, req.CommentId)
	if err != nil {
		return nil, err
	}
	if !sc.mine(c.AuthorID, c.OnBehalfOf) && !sc.triage() {
		return nil, needTriage("Deleting someone else's comment")
	}
	if err := s.setAttachments(ctx, i.ID, refPart{line: &c.ID}, ""); err != nil {
		return nil, err
	}
	if err := q(ctx).DeleteReviewComment(ctx, db.DeleteReviewCommentParams{ID: c.ID, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	pullAudited(ctx, i, map[string]any{"comment": c.ID})
	if !c.Pending {
		reviewEvent(ctx, "pull_review_comment.deleted", i.Number, map[string]any{"comment": map[string]any{"id": c.ID}})
	}
	return api.DeletePullReviewComment204Response{}, nil
}

func (s *Server) resolve(ctx context.Context, number int64, id uuid.UUID, resolve bool) (api.PullReviewComment, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return api.PullReviewComment{}, err
	}
	i, p, err := s.getPull(ctx, sc, number)
	if err != nil {
		return api.PullReviewComment{}, err
	}
	c, err := s.reviewComment(ctx, sc, i, id)
	if err != nil {
		return api.PullReviewComment{}, err
	}
	if err := s.nudgeAutoMerge(ctx, sc.rid, ""); err != nil {
		return api.PullReviewComment{}, internalError(err)
	}
	switch {
	case c.InReplyTo != nil:
		return api.PullReviewComment{}, problem(http.StatusConflict, "not_thread", "Resolve a thread at its first comment.")
	case c.Pending:
		return api.PullReviewComment{}, problem(http.StatusConflict, "pending", "The thread is in a pending review.")
	case !sc.mine(c.AuthorID, c.OnBehalfOf) && !sc.mine(i.AuthorID, i.OnBehalfOf) && !sc.triage():
		return api.PullReviewComment{}, needTriage("Resolving someone else's thread on someone else's pull request")
	case (c.ResolvedAt != nil) == resolve:
		return s.oneComment(ctx, sc, i, p, c) // already so
	}
	arg := db.ResolveReviewThreadParams{ID: c.ID}
	if resolve {
		at := s.now()
		arg.At = &at
		arg.By, _ = sc.actor()
	}
	if c, err = q(ctx).ResolveReviewThread(ctx, arg); err != nil {
		return api.PullReviewComment{}, internalError(err)
	}
	out, err := s.oneComment(ctx, sc, i, p, c)
	if err != nil {
		return api.PullReviewComment{}, err
	}
	typ := "pull_review_thread.resolved"
	if !resolve {
		typ = "pull_review_thread.unresolved"
	}
	pullAudited(ctx, i, map[string]any{"comment": c.ID})
	reviewEvent(ctx, typ, i.Number, map[string]any{"comment": out})
	return out, nil
}

func (s *Server) ResolvePullReviewThread(ctx context.Context, req api.ResolvePullReviewThreadRequestObject) (api.ResolvePullReviewThreadResponseObject, error) {
	out, err := s.resolve(ctx, req.Number, req.CommentId, true)
	if err != nil {
		return nil, err
	}
	return api.ResolvePullReviewThread200JSONResponse(out), nil
}

func (s *Server) UnresolvePullReviewThread(ctx context.Context, req api.UnresolvePullReviewThreadRequestObject) (api.UnresolvePullReviewThreadResponseObject, error) {
	out, err := s.resolve(ctx, req.Number, req.CommentId, false)
	if err != nil {
		return nil, err
	}
	return api.UnresolvePullReviewThread200JSONResponse(out), nil
}
