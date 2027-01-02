package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Comments, the timeline and reactions on issues (00036).

func (s *Server) commentsAPI(ctx context.Context, sc scope, issue db.Issue, cs []db.IssueComment) ([]api.IssueComment, error) {
	out := make([]api.IssueComment, 0, len(cs))
	if len(cs) == 0 {
		return out, nil
	}
	who, ids := idSet{}, make([]uuid.UUID, len(cs))
	for k, c := range cs {
		who.add(c.AuthorID, c.ImportAuthorID)
		ids[k] = c.ID
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	rrows, err := q(ctx).ReactionCounts(ctx, db.ReactionCountsParams{IssueIds: []uuid.UUID{issue.ID}, CommentIds: ids})
	if err != nil {
		return nil, internalError(err)
	}
	hidden, err := hiddenOf(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	can := sc.p != nil && !sc.repo.Archived && sc.has("repo.issues.create")
	for _, c := range cs {
		cid := c.ID
		a := api.IssueComment{Id: c.ID, Body: c.Body, Author: bylineOf(by, c.AuthorID, c.ImportAuthorID), Reactions: reactionsOf(rrows, issue.ID, &cid),
			Confidential: c.Confidential, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
		if c.EditedAt != nil {
			a.EditedAt = *c.EditedAt
		}
		a.Hidden = hidden[c.ID]
		mine := sc.mine(c.AuthorID, c.OnBehalfOf)
		a.ViewerCan.Edit = can && (sc.triage() || (mine && issue.LockedAt == nil))
		a.ViewerCan.Delete = can && (sc.triage() || mine)
		out = append(out, a)
	}
	return out, nil
}

func (s *Server) commentAPI(ctx context.Context, sc scope, issue db.Issue, c db.IssueComment) (api.IssueComment, error) {
	out, err := s.commentsAPI(ctx, sc, issue, []db.IssueComment{c})
	if err != nil {
		return api.IssueComment{}, err
	}
	return out[0], nil
}

func commentEvent(ctx context.Context, typ string, i db.Issue, c api.IssueComment, changes map[string]any) {
	p := map[string]any{"issue": map[string]any{"id": i.ID, "number": i.Number, "title": i.Title}, "comment": c}
	if changes != nil {
		p["changes"] = changes
	}
	emit(ctx, typ, issuePerm(i.Confidential || c.Confidential), p)
}

func (s *Server) getComment(ctx context.Context, i db.Issue, id uuid.UUID) (db.IssueComment, error) {
	c, err := q(ctx).GetComment(ctx, db.GetCommentParams{ID: id, IssueID: i.ID})
	if store.NotFound(err) {
		return c, problem(http.StatusNotFound, "not_found", "The issue has no such comment.")
	}
	if err != nil {
		return c, internalError(err)
	}
	return c, nil
}

func (s *Server) ListIssueComments(ctx context.Context, req api.ListIssueCommentsRequestObject) (api.ListIssueCommentsResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	off, err := pageOf32(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListComments(ctx, db.ListCommentsParams{IssueID: i.ID, Off: off, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.IssueCommentPage{}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(int(off)+lim))
	}
	if page.Items, err = s.commentsAPI(ctx, sc, i, rows); err != nil {
		return nil, err
	}
	return api.ListIssueComments200JSONResponse(page), nil
}

func (s *Server) CreateIssueComment(ctx context.Context, req api.CreateIssueCommentRequestObject) (api.CreateIssueCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if i.LockedAt != nil && !sc.triage() {
		return nil, issueLocked()
	}
	if strings.TrimSpace(req.Body.Body) == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The comment is blank.")
	}
	actor, behalf := sc.actor()
	conf := req.Body.Confidential != nil && *req.Body.Confidential
	if conf {
		sees, err := q(ctx).SeesConfidentialComment(ctx, db.SeesConfidentialCommentParams{RepoID: sc.rid, AuthorID: actor, OnBehalfOf: behalf})
		if err != nil {
			return nil, internalError(err)
		}
		if !sees {
			return nil, problem(http.StatusForbidden, "forbidden", "You couldn't see the comment once it is confidential: a token must name issues:confidential.")
		}
	}
	c, err := q(ctx).CreateComment(ctx, db.CreateCommentParams{IssueID: i.ID, RepoID: sc.rid, AuthorID: actor, OnBehalfOf: behalf,
		Body: req.Body.Body, Confidential: conf, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: i.ID, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.setRefs(ctx, i.ID, refPart{comment: &c.ID}, c.Body); err != nil {
		return nil, err
	}
	// /estimate and /spend (D10).
	if err := s.commentTime(ctx, sc, i, c.ID, c.Body); err != nil {
		return nil, err
	}
	out, err := s.commentAPI(ctx, sc, i, c)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"comment": c.ID})
	commentEvent(ctx, "issue_comment.created", i, out, nil)
	return api.CreateIssueComment201JSONResponse(out), nil
}

func (s *Server) UpdateIssueComment(ctx context.Context, req api.UpdateIssueCommentRequestObject) (api.UpdateIssueCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	c, err := s.getComment(ctx, i, req.CommentId)
	if err != nil {
		return nil, err
	}
	mine := sc.mine(c.AuthorID, c.OnBehalfOf)
	switch {
	case sc.triage():
	case mine && i.LockedAt != nil:
		return nil, issueLocked()
	case !mine:
		return nil, needTriage("Editing someone else's comment")
	}
	if strings.TrimSpace(req.Body.Body) == "" {
		return nil, problem(http.StatusBadRequest, "invalid_request", "The comment is blank.")
	}
	if req.Body.Confidential != nil && *req.Body.Confidential != c.Confidential {
		return nil, problem(http.StatusBadRequest, "invalid_request", "Whether a comment is confidential is set when it is written, and stays.")
	}
	from := c.Body
	if req.Body.Body != from {
		if c, err = q(ctx).UpdateComment(ctx, db.UpdateCommentParams{ID: c.ID, Body: req.Body.Body, At: s.now()}); err != nil {
			return nil, internalError(err)
		}
		if err := s.setRefs(ctx, i.ID, refPart{comment: &c.ID}, c.Body); err != nil {
			return nil, err
		}
	}
	out, err := s.commentAPI(ctx, sc, i, c)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"comment": c.ID})
	if req.Body.Body != from {
		commentEvent(ctx, "issue_comment.edited", i, out, map[string]any{"body": map[string]any{"from": from}})
	}
	return api.UpdateIssueComment200JSONResponse(out), nil
}

func (s *Server) DeleteIssueComment(ctx context.Context, req api.DeleteIssueCommentRequestObject) (api.DeleteIssueCommentResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	c, err := s.getComment(ctx, i, req.CommentId)
	if err != nil {
		return nil, err
	}
	if !sc.triage() && !sc.mine(c.AuthorID, c.OnBehalfOf) {
		return nil, needTriage("Deleting someone else's comment")
	}
	if err := s.setAttachments(ctx, i.ID, refPart{comment: &c.ID}, ""); err != nil {
		return nil, err
	}
	actor, _ := sc.actor()
	if _, err := q(ctx).DeleteComment(ctx, db.DeleteCommentParams{ID: c.ID, At: s.now(), By: actor}); err != nil {
		return nil, internalError(err)
	}
	issueAudited(ctx, i, map[string]any{"comment": c.ID})
	emit(ctx, "issue_comment.deleted", issuePerm(i.Confidential || c.Confidential), map[string]any{
		"issue": map[string]any{"id": i.ID, "number": i.Number, "title": i.Title}, "comment": map[string]any{"id": c.ID}})
	return api.DeleteIssueComment204Response{}, nil
}

func (s *Server) ListIssueTimeline(ctx context.Context, req api.ListIssueTimelineRequestObject) (api.ListIssueTimelineResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	off, err := pageOf32(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	rows, err := q(ctx).IssueTimeline(ctx, db.IssueTimelineParams{IssueID: i.ID, Off: off, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.TimelinePage{Items: []api.TimelineItem{}}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(int(off)+lim))
	}
	var cids []uuid.UUID
	who := idSet{}
	for _, r := range rows {
		if r.Kind == "comment" {
			cids = append(cids, r.ID)
		} else {
			who.add(r.ActorID, r.ImportActorID)
		}
	}
	comments := map[uuid.UUID]api.IssueComment{}
	if len(cids) > 0 {
		cs, err := q(ctx).CommentsByID(ctx, cids)
		if err != nil {
			return nil, internalError(err)
		}
		as, err := s.commentsAPI(ctx, sc, i, cs)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			comments[a.Id] = a
		}
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	others, err := timelineIssues(ctx, rows)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		it := api.TimelineItem{Id: r.ID, Kind: api.TimelineItemKind(r.Kind), At: r.At}
		if r.Kind == "comment" {
			it.Comment = comments[r.ID]
			it.Actor = it.Comment.Author
		} else {
			it.Actor = bylineOf(by, r.ActorID, r.ImportActorID)
			if err := json.Unmarshal(r.Data, &it.Data); err != nil {
				return nil, internalError(err)
			}
			if slices.Contains(relationKinds, r.Kind) {
				// The other issue as it is now, and only while the caller reads it.
				raw, _ := it.Data["issue_id"].(string)
				if raw == "" && it.Data["reason"] == "deleted" {
					page.Items = append(page.Items, it) // it names no issue
					continue
				}
				id, _ := uuid.Parse(raw)
				o, ok := others[id]
				if !ok {
					continue
				}
				delete(it.Data, "issue_id")
				it.Data["issue"] = o
			}
		}
		page.Items = append(page.Items, it)
	}
	return api.ListIssueTimeline200JSONResponse(page), nil
}

// react adds or takes back the caller's reaction to an issue, or to one of
// its comments (comment non-nil), and returns its reactions.
func (s *Server) react(ctx context.Context, number int64, comment *uuid.UUID, content api.ReactionContent, add bool) (api.Reactions, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return api.Reactions{}, err
	}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return api.Reactions{}, err
	}
	if comment != nil {
		if _, err := s.getComment(ctx, i, *comment); err != nil {
			return api.Reactions{}, err
		}
	}
	if add {
		if i.LockedAt != nil && !sc.triage() {
			return api.Reactions{}, issueLocked()
		}
		if err := q(ctx).AddReaction(ctx, db.AddReactionParams{RepoID: sc.rid, IssueID: i.ID, CommentID: comment,
			Content: string(content), At: s.now()}); err != nil {
			return api.Reactions{}, internalError(err)
		}
	} else {
		n, err := q(ctx).RemoveReaction(ctx, db.RemoveReactionParams{IssueID: i.ID, CommentID: comment, Content: string(content)})
		if err != nil {
			return api.Reactions{}, internalError(err)
		}
		if n == 0 {
			return api.Reactions{}, problem(http.StatusNotFound, "not_found", "You haven't given that reaction.")
		}
	}
	cids := []uuid.UUID{}
	if comment != nil {
		cids = append(cids, *comment)
	}
	rows, err := q(ctx).ReactionCounts(ctx, db.ReactionCountsParams{IssueIds: []uuid.UUID{i.ID}, CommentIds: cids})
	if err != nil {
		return api.Reactions{}, internalError(err)
	}
	detail := map[string]any{"content": string(content)}
	if comment != nil {
		detail["comment"] = *comment
	}
	issueAudited(ctx, i, detail)
	return reactionsOf(rows, i.ID, comment), nil
}

func (s *Server) AddIssueReaction(ctx context.Context, req api.AddIssueReactionRequestObject) (api.AddIssueReactionResponseObject, error) {
	out, err := s.react(ctx, req.Number, nil, req.Body.Content, true)
	if err != nil {
		return nil, err
	}
	return api.AddIssueReaction200JSONResponse(out), nil
}

func (s *Server) RemoveIssueReaction(ctx context.Context, req api.RemoveIssueReactionRequestObject) (api.RemoveIssueReactionResponseObject, error) {
	out, err := s.react(ctx, req.Number, nil, req.Content, false)
	if err != nil {
		return nil, err
	}
	return api.RemoveIssueReaction200JSONResponse(out), nil
}

func (s *Server) AddIssueCommentReaction(ctx context.Context, req api.AddIssueCommentReactionRequestObject) (api.AddIssueCommentReactionResponseObject, error) {
	id := req.CommentId
	out, err := s.react(ctx, req.Number, &id, req.Body.Content, true)
	if err != nil {
		return nil, err
	}
	return api.AddIssueCommentReaction200JSONResponse(out), nil
}

func (s *Server) RemoveIssueCommentReaction(ctx context.Context, req api.RemoveIssueCommentReactionRequestObject) (api.RemoveIssueCommentReactionResponseObject, error) {
	id := req.CommentId
	out, err := s.react(ctx, req.Number, &id, req.Content, false)
	if err != nil {
		return nil, err
	}
	return api.RemoveIssueCommentReaction200JSONResponse(out), nil
}

// timelineIssues are the issues the relation entries of rows name, that
// the caller reads.
func timelineIssues(ctx context.Context, rows []db.IssueTimelineRow) (map[uuid.UUID]api.RelatedIssue, error) {
	ids := idSet{}
	for _, r := range rows {
		if !slices.Contains(relationKinds, r.Kind) {
			continue
		}
		var d struct {
			IssueID uuid.UUID `json:"issue_id"`
		}
		if json.Unmarshal(r.Data, &d) == nil && d.IssueID != uuid.Nil {
			ids.add(&d.IssueID)
		}
	}
	return relatedByID(ctx, ids.list())
}
