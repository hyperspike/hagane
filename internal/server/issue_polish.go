package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Pinned issues, saved replies, edit history and bulk edit
// (docs/design/everyday.md, D4).

const maxPins = 3

func (s *Server) pinned(ctx context.Context, sc scope) (api.PinnedIssueList, error) {
	is, err := q(ctx).PinnedIssues(ctx, sc.rid)
	if err != nil {
		return api.PinnedIssueList{}, internalError(err)
	}
	out, err := s.issuesAPI(ctx, sc, is)
	if err != nil {
		return api.PinnedIssueList{}, err
	}
	return api.PinnedIssueList{Items: out}, nil
}

func (s *Server) ListPinnedIssues(ctx context.Context, _ api.ListPinnedIssuesRequestObject) (api.ListPinnedIssuesResponseObject, error) {
	l, err := s.pinned(ctx, s.issueScope(ctx))
	if err != nil {
		return nil, err
	}
	return api.ListPinnedIssues200JSONResponse(l), nil
}

// repin writes a repo's pins as order, keeping each one's time and pinner.
func (s *Server) repin(ctx context.Context, sc scope, order []uuid.UUID) error {
	was, err := q(ctx).IssuePinsSince(ctx, sc.rid)
	if err != nil {
		return internalError(err)
	}
	if err := q(ctx).ClearIssuePins(ctx, sc.rid); err != nil {
		return internalError(err)
	}
	for n, id := range order {
		at := s.now()
		for _, w := range was {
			if w.IssueID == id {
				at = w.At
			}
		}
		if err := q(ctx).InsertIssuePin(ctx, db.InsertIssuePinParams{IssueID: id, RepoID: sc.rid, Position: int16(n), At: at}); err != nil {
			return internalError(err)
		}
	}
	return nil
}

func (s *Server) PinIssue(ctx context.Context, req api.PinIssueRequestObject) (api.PinIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if !sc.triage() {
		return nil, needTriage("Pinning an issue")
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	switch {
	case i.Kind == "pull":
		return nil, problem(http.StatusBadRequest, "pull_request", "Only issues are pinned, not pull requests.")
	case i.Confidential:
		return nil, problem(http.StatusBadRequest, "confidential", "A confidential issue can't be pinned: everyone who reads the repository's issues sees the pins.")
	}
	order, err := q(ctx).PinnedIssueIDs(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	order = slices.DeleteFunc(order, func(id uuid.UUID) bool { return id == i.ID })
	if len(order) >= maxPins {
		return nil, problem(http.StatusConflict, "too_many_pins", "Three issues are pinned already; unpin one first.")
	}
	at := len(order)
	if req.Body != nil && req.Body.Position != nil && *req.Body.Position < at {
		at = *req.Body.Position
	}
	order = slices.Insert(order, at, i.ID)
	if err := s.repin(ctx, sc, order); err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"position": at})
	l, err := s.pinned(ctx, sc)
	if err != nil {
		return nil, err
	}
	return api.PinIssue200JSONResponse(l), nil
}

func (s *Server) UnpinIssue(ctx context.Context, req api.UnpinIssueRequestObject) (api.UnpinIssueResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if !sc.triage() {
		return nil, needTriage("Unpinning an issue")
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	order, err := q(ctx).PinnedIssueIDs(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	if !slices.Contains(order, i.ID) {
		return nil, problem(http.StatusNotFound, "not_found", "Issue "+strconv.FormatInt(i.Number, 10)+" isn't pinned.")
	}
	if err := s.repin(ctx, sc, slices.DeleteFunc(order, func(id uuid.UUID) bool { return id == i.ID })); err != nil {
		return nil, err
	}
	issueAudited(ctx, i, nil)
	l, err := s.pinned(ctx, sc)
	if err != nil {
		return nil, err
	}
	return api.UnpinIssue200JSONResponse(l), nil
}

// --- saved replies ---

func savedReplyAPI(r db.SavedReply) api.SavedReply {
	return api.SavedReply{Id: r.ID, Title: r.Title, Body: r.Body, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func savedReplier(ctx context.Context) error {
	p := principalFrom(ctx)
	if p == nil {
		return problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	if p.Kind != "user" {
		return problem(http.StatusForbidden, "forbidden", "Only users have saved replies.")
	}
	return nil
}

func savedReplyBody(b *api.SavedReplyBody) (string, string, error) {
	if b == nil {
		return "", "", problem(http.StatusBadRequest, "invalid_request", "A title and a body are needed.")
	}
	t := strings.TrimSpace(b.Title)
	if t == "" || strings.TrimSpace(b.Body) == "" {
		return "", "", problem(http.StatusBadRequest, "invalid_request", "The title or the body is blank.")
	}
	return t, b.Body, nil
}

func (s *Server) ListSavedReplies(ctx context.Context, _ api.ListSavedRepliesRequestObject) (api.ListSavedRepliesResponseObject, error) {
	if err := savedReplier(ctx); err != nil {
		return nil, err
	}
	rs, err := q(ctx).SavedReplies(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.SavedReplyList{Items: make([]api.SavedReply, 0, len(rs))}
	for _, r := range rs {
		out.Items = append(out.Items, savedReplyAPI(r))
	}
	return api.ListSavedReplies200JSONResponse(out), nil
}

func (s *Server) CreateSavedReply(ctx context.Context, req api.CreateSavedReplyRequestObject) (api.CreateSavedReplyResponseObject, error) {
	if err := savedReplier(ctx); err != nil {
		return nil, err
	}
	t, b, err := savedReplyBody(req.Body)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).CreateSavedReply(ctx, db.CreateSavedReplyParams{Title: t, Body: b, At: s.now()})
	if store.IsConstraint(err, "saved_replies_limit") {
		return nil, problem(http.StatusConflict, "too_many", "You have 100 saved replies; delete one first.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "saved_reply:" + r.ID.String()
	return api.CreateSavedReply201JSONResponse(savedReplyAPI(r)), nil
}

func (s *Server) UpdateSavedReply(ctx context.Context, req api.UpdateSavedReplyRequestObject) (api.UpdateSavedReplyResponseObject, error) {
	if err := savedReplier(ctx); err != nil {
		return nil, err
	}
	t, b, err := savedReplyBody(req.Body)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).UpdateSavedReply(ctx, db.UpdateSavedReplyParams{ID: req.ReplyId, Title: t, Body: b, At: s.now()})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "You have no such saved reply.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "saved_reply:" + r.ID.String()
	return api.UpdateSavedReply200JSONResponse(savedReplyAPI(r)), nil
}

func (s *Server) DeleteSavedReply(ctx context.Context, req api.DeleteSavedReplyRequestObject) (api.DeleteSavedReplyResponseObject, error) {
	if err := savedReplier(ctx); err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteSavedReply(ctx, req.ReplyId)
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "You have no such saved reply.")
	}
	stateFrom(ctx).resource = "saved_reply:" + req.ReplyId.String()
	return api.DeleteSavedReply204Response{}, nil
}

// --- edit history ---

// editsAPI are a body's versions, newest first. Version k was written by
// whoever replaced version k-1, the oldest by first.
func editsAPI(ctx context.Context, es []db.IssueEdit, first *uuid.UUID) (api.IssueEditList, error) {
	ids := idSet{}
	ids.add(first)
	for _, e := range es {
		ids.add(e.EditedBy)
	}
	m, err := refs(ctx, ids.list())
	if err != nil {
		return api.IssueEditList{}, err
	}
	out := api.IssueEditList{Items: make([]api.IssueEdit, 0, len(es))}
	for n, e := range es {
		author := first
		if n+1 < len(es) {
			author = es[n+1].EditedBy
		}
		v := api.IssueEdit{Id: e.ID, Author: refOf(m, author), ReplacedBy: refOf(m, e.EditedBy), ReplacedAt: e.At, Deleted: e.DeletedAt != nil}
		if e.Body != nil {
			v.Body = *e.Body
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

func (s *Server) ListIssueEdits(ctx context.Context, req api.ListIssueEditsRequestObject) (api.ListIssueEditsResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	es, err := q(ctx).IssueEdits(ctx, db.IssueEditsParams{IssueID: i.ID})
	if err != nil {
		return nil, internalError(err)
	}
	out, err := editsAPI(ctx, es, i.AuthorID)
	if err != nil {
		return nil, err
	}
	return api.ListIssueEdits200JSONResponse(out), nil
}

func (s *Server) ListIssueCommentEdits(ctx context.Context, req api.ListIssueCommentEditsRequestObject) (api.ListIssueCommentEditsResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	c, err := q(ctx).CommentAny(ctx, db.CommentAnyParams{ID: req.CommentId, IssueID: i.ID})
	if store.NotFound(err) || err == nil && c.DeletedAt != nil && !sc.triage() {
		return nil, problem(http.StatusNotFound, "not_found", "The issue has no such comment.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	es, err := q(ctx).IssueEdits(ctx, db.IssueEditsParams{IssueID: i.ID, CommentID: &c.ID})
	if err != nil {
		return nil, internalError(err)
	}
	out, err := editsAPI(ctx, es, c.AuthorID)
	if err != nil {
		return nil, err
	}
	return api.ListIssueCommentEdits200JSONResponse(out), nil
}

func (s *Server) DeleteIssueEdit(ctx context.Context, req api.DeleteIssueEditRequestObject) (api.DeleteIssueEditResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	e, err := q(ctx).IssueEdit(ctx, db.IssueEditParams{ID: req.EditId, IssueID: i.ID})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The issue has no such earlier version.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if e.DeletedAt == nil {
		ok, err := q(ctx).DeleteIssueEdit(ctx, e.ID)
		if err != nil {
			return nil, internalError(err)
		}
		if !ok {
			return nil, problem(http.StatusForbidden, "forbidden", "Deleting an earlier version needs repo.issues.delete.")
		}
	}
	d := map[string]any{"edit": e.ID.String()}
	if e.CommentID != nil {
		d["comment"] = e.CommentID.String()
	}
	issueAudited(ctx, i, d)
	return api.DeleteIssueEdit204Response{}, nil
}

// --- bulk edit ---

// BulkUpdateIssues changes each issue through the operations a person
// would call, in the request's one transaction: a failure rolls back all.
func (s *Server) BulkUpdateIssues(ctx context.Context, req api.BulkUpdateIssuesRequestObject) (api.BulkUpdateIssuesResponseObject, error) {
	b := req.Body
	if b == nil || len(b.Numbers) == 0 {
		return nil, problem(http.StatusBadRequest, "invalid_request", "Name the issues to change.")
	}
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	upd := api.UpdateIssue{State: b.State, Milestone: b.Milestone, ClearMilestone: b.ClearMilestone, Type: b.Type, ClearType: b.ClearType}
	if b.StateReason != nil {
		r := api.UpdateIssueStateReason(*b.StateReason)
		upd.StateReason = &r
	}
	plain := upd.State != nil || upd.Milestone != nil || upd.ClearMilestone != nil || upd.Type != nil || upd.ClearType != nil
	adds, removes := deref(b.AddLabels), deref(b.RemoveLabels)
	for _, l := range adds {
		if slices.ContainsFunc(removes, func(r string) bool { return strings.EqualFold(r, l) }) {
			return nil, problem(http.StatusBadRequest, "invalid_request", "Label "+l+" is both added and removed.")
		}
	}
	out := api.BulkUpdateIssuesResult{Items: make([]api.Issue, 0, len(b.Numbers))}
	for _, n := range b.Numbers {
		fail := func(err error) (api.BulkUpdateIssuesResponseObject, error) {
			var p *Problem
			if errors.As(err, &p) {
				p.Detail = "Issue " + strconv.FormatInt(n, 10) + ": " + p.Detail
			}
			return nil, err
		}
		if plain {
			if _, err := s.UpdateIssue(ctx, api.UpdateIssueRequestObject{Owner: req.Owner, Repo: req.Repo, Number: n, Body: &upd}); err != nil {
				return fail(err)
			}
		}
		if len(adds)+len(removes) > 0 {
			if _, err := s.relabel(ctx, n, func(sc scope, have []db.Label) ([]db.Label, error) {
				add, err := labelsByName(ctx, sc, adds)
				if err != nil {
					return nil, err
				}
				want := slices.DeleteFunc(slices.Clone(have), func(l db.Label) bool {
					return slices.ContainsFunc(removes, func(r string) bool { return strings.EqualFold(r, l.Name) }) ||
						slices.ContainsFunc(add, func(a db.Label) bool { return a.ID == l.ID })
				})
				return append(want, add...), nil
			}); err != nil {
				return fail(err)
			}
		}
		if as := deref(b.AddAssignees); len(as) > 0 {
			if _, err := s.AddIssueAssignees(ctx, api.AddIssueAssigneesRequestObject{Owner: req.Owner, Repo: req.Repo, Number: n,
				Body: &api.IssueAssigneeLogins{Assignees: as}}); err != nil {
				return fail(err)
			}
		}
		for _, login := range deref(b.RemoveAssignees) {
			if _, err := s.RemoveIssueAssignee(ctx, api.RemoveIssueAssigneeRequestObject{Owner: req.Owner, Repo: req.Repo, Number: n, Login: login}); err != nil {
				return fail(err)
			}
		}
		i, err := s.getIssue(ctx, sc, n)
		if err != nil {
			return fail(err)
		}
		a, err := s.issueAPI(ctx, sc, i)
		if err != nil {
			return fail(err)
		}
		out.Items = append(out.Items, a)
	}
	st := stateFrom(ctx)
	st.resource = "repo:" + sc.rid.String()
	st.detail = map[string]any{"numbers": b.Numbers}
	return api.BulkUpdateIssues200JSONResponse(out), nil
}
