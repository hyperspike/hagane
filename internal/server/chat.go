package server

// Chat, CH1 (00169, docs/design/chat.md): an issue's or pull request's
// thread, beside its comments. A thread's id is its issue's, so it exists
// as soon as the issue does. Reading it is reading the issue, in an org
// whose chat is on; writing it is commenting's permission, and a locked
// issue's only for triagers. The hagane_chat_* functions check the same
// and number the messages; every change wakes the thread's followers
// (NOTIFY hagane_chat), which streamChat and the SPA's socket serve.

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

// chatRow is a message as the queries read it; their rows are all alike.
type chatRow db.ChatChangesRow

func chatOff() error {
	return problem(http.StatusConflict, "chat_off", "The organization's chat is off.")
}

// chatRefused is what the hagane_chat_* functions' refusals say.
func chatRefused(err error) error {
	switch {
	case store.IsCode(err, "42501"):
		return problem(http.StatusForbidden, "forbidden", "You can't do that in this conversation.")
	case store.IsCode(err, "22023"):
		return invalid("reply_to", "Not a message of this conversation.")
	}
	return internalError(err)
}

// thread is the request's issue and what the caller may do in its thread.
type thread struct {
	sc     scope
	issue  db.Issue
	access string // '', write or triage
}

func (t thread) write() bool  { return t.access != "" }
func (t thread) triage() bool { return t.access == "triage" }

// chatThread finds issue number's thread, refusing one whose org's chat
// is off. A write also needs the caller signed in, the repo not archived,
// and the permission to write there.
func (s *Server) chatThread(ctx context.Context, number int64, writing bool) (thread, error) {
	sc := s.issueScope(ctx)
	if writing {
		if err := sc.writable(); err != nil {
			return thread{}, err
		}
	}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return thread{}, err
	}
	reads, err := q(ctx).ChatThreadReads(ctx, i.ID)
	if err != nil {
		return thread{}, internalError(err)
	}
	if !reads {
		return thread{}, chatOff()
	}
	access, err := q(ctx).ChatThreadAccess(ctx, i.ID)
	if err != nil {
		return thread{}, internalError(err)
	}
	t := thread{sc: sc, issue: i, access: access}
	if writing && !t.write() {
		if i.LockedAt != nil {
			return thread{}, issueLocked()
		}
		return thread{}, problem(http.StatusForbidden, "forbidden", "Writing here needs the permission to comment.")
	}
	return t, nil
}

func (t thread) audited(ctx context.Context, detail map[string]any) {
	issueAudited(ctx, t.issue, detail)
}

// getMessage is message id of the thread.
func (t thread) getMessage(ctx context.Context, id uuid.UUID) (chatRow, error) {
	rows, err := q(ctx).ChatMessagesByID(ctx, []uuid.UUID{id})
	if err != nil {
		return chatRow{}, internalError(err)
	}
	if len(rows) == 0 || rows[0].ConversationID != t.issue.ID {
		return chatRow{}, problem(http.StatusNotFound, "not_found", "The thread has no such message.")
	}
	return chatRow(rows[0]), nil
}

// chatMessagesAPI renders messages with their bylines, replies and
// reactions in a few queries for the lot; access is what the caller may do
// in their conversation: nothing (""), write, or moderate (a thread's triage).
func chatMessagesAPI(ctx context.Context, sc scope, access string, rows []chatRow) ([]api.ChatMessage, error) {
	out := make([]api.ChatMessage, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids, replies := make([]uuid.UUID, len(rows)), []uuid.UUID{}
	who := idSet{}
	for i, m := range rows {
		ids[i] = m.ID
		who.add(m.AuthorID, m.OnBehalfOf)
		if m.ReplyTo != nil && !slices.Contains(replies, *m.ReplyTo) {
			replies = append(replies, *m.ReplyTo)
		}
	}
	quoted := map[uuid.UUID]db.ChatRepliesRow{}
	if len(replies) > 0 {
		rs, err := q(ctx).ChatReplies(ctx, replies)
		if err != nil {
			return nil, internalError(err)
		}
		for _, r := range rs {
			quoted[r.ID] = r
			who.add(r.AuthorID)
		}
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	counts, err := q(ctx).ChatReactionCounts(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	// A task's token is told whose messages steer it (CH5).
	steers, err := chatSteers(ctx, rows)
	if err != nil {
		return nil, err
	}
	tasks, err := q(ctx).ChatMessageTasks(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	for _, m := range rows {
		a := api.ChatMessage{Id: m.ID, ConversationId: m.ConversationID, Pos: m.Pos, Author: refOf(names, m.AuthorID),
			Body: m.Body, CreatedAt: m.CreatedAt, Deleted: m.DeletedAt != nil, Edits: int(m.Edits),
			Reactions: api.Reactions{Counts: map[string]int{}, Viewer: []api.ReactionContent{}}}
		if m.OnBehalfOf != nil {
			a.OnBehalfOf = refOf(names, m.OnBehalfOf)
		}
		a.Notice = m.Notice
		if m.Notice {
			b, err := q(ctx).ChatNoticeBudget(ctx, m.ID)
			if err != nil {
				return nil, internalError(err)
			}
			if b.Scope != "" {
				a.Budget.Outcome, a.Budget.Scope, a.Budget.Limit = api.ChatMessageBudgetOutcome(b.Outcome), api.ChatMessageBudgetScope(b.Scope), b.Lim
				a.Budget.Org, a.Budget.Agent, a.Budget.CanRaise = b.Org, b.Agent, b.CanRaise
			}
		}
		for _, t := range tasks {
			if t.MessageID == m.ID {
				a.AgentTask.Number, a.AgentTask.Repository = t.Number, t.Repository
			}
		}
		if steers != nil {
			v := m.AuthorID != nil && steers[*m.AuthorID]
			a.Steers = &v
		}
		if m.EditedAt != nil {
			a.EditedAt = *m.EditedAt
		}
		if m.ReplyTo != nil {
			if r, ok := quoted[*m.ReplyTo]; ok {
				a.ReplyTo = api.ChatReply{Id: r.ID, Pos: r.Pos, Author: refOf(names, r.AuthorID), Excerpt: r.Excerpt}
			}
		}
		for _, c := range counts {
			if c.MessageID == m.ID {
				a.Reactions.Counts[c.Content] = int(c.N)
				if c.Mine {
					a.Reactions.Viewer = append(a.Reactions.Viewer, api.ReactionContent(c.Content))
				}
			}
		}
		if m.DeletedAt == nil {
			mine := sc.mine(m.AuthorID, m.OnBehalfOf)
			a.ViewerCan.Edit = mine && access != ""
			a.ViewerCan.Delete = (mine && access != "") || access == "triage" || access == "moderate"
		}
		out = append(out, a)
	}
	return out, nil
}

func (t thread) messageAPI(ctx context.Context, id uuid.UUID) (api.ChatMessage, error) {
	m, err := t.getMessage(ctx, id)
	if err != nil {
		return api.ChatMessage{}, err
	}
	out, err := chatMessagesAPI(ctx, t.sc, t.access, []chatRow{m})
	if err != nil {
		return api.ChatMessage{}, err
	}
	return out[0], nil
}

func (s *Server) GetIssueChat(ctx context.Context, req api.GetIssueChatRequestObject) (api.GetIssueChatResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	reads, err := q(ctx).ChatThreadReads(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.GetIssueChat200JSONResponse{ConversationId: i.ID, Enabled: reads}
	if !reads {
		return out, nil
	}
	st, err := q(ctx).ChatConversationState(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	access, err := q(ctx).ChatThreadAccess(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out.LastPos, out.ReadPos, out.Unread = st.LastPos, st.ReadPos, max(st.LastPos-st.ReadPos, 0)
	out.ViewerCan.Write, out.ViewerCan.Moderate = access != "", access == "triage"
	return out, nil
}

func (s *Server) ListIssueChatMessages(ctx context.Context, req api.ListIssueChatMessagesRequestObject) (api.ListIssueChatMessagesResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, false)
	if err != nil {
		return nil, err
	}
	lim := limitOr(req.Params.Limit)
	if req.Params.Before != 0 && req.Params.After != 0 {
		return nil, invalid("after", "Give before or after, not both.")
	}
	var rows []chatRow
	if req.Params.After != 0 {
		rs, err := q(ctx).ChatMessagesAfter(ctx, db.ChatMessagesAfterParams{Conversation: t.issue.ID, After: req.Params.After, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
		if err != nil {
			return nil, internalError(err)
		}
		for _, r := range rs {
			rows = append(rows, chatRow(r))
		}
	} else {
		rs, err := q(ctx).ChatMessagesBefore(ctx, db.ChatMessagesBeforeParams{Conversation: t.issue.ID, Before: req.Params.Before, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
		if err != nil {
			return nil, internalError(err)
		}
		for _, r := range slices.Backward(rs) {
			rows = append(rows, chatRow(r))
		}
	}
	more := len(rows) > lim
	if more {
		if req.Params.After != 0 {
			rows = rows[:lim]
		} else {
			rows = rows[1:]
		}
	}
	items, err := chatMessagesAPI(ctx, t.sc, t.access, rows)
	if err != nil {
		return nil, err
	}
	return api.ListIssueChatMessages200JSONResponse{Items: items, More: more}, nil
}

func blank(body string) error {
	if strings.TrimSpace(body) == "" {
		return problem(http.StatusBadRequest, "invalid_request", "The message is blank.")
	}
	return nil
}

func (s *Server) CreateIssueChatMessage(ctx context.Context, req api.CreateIssueChatMessageRequestObject) (api.CreateIssueChatMessageResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, true)
	if err != nil {
		return nil, err
	}
	if err := blank(req.Body.Body); err != nil {
		return nil, err
	}
	var reply *uuid.UUID
	if req.Body.ReplyTo != uuid.Nil {
		reply = &req.Body.ReplyTo
	}
	m, err := q(ctx).ChatPost(ctx, db.ChatPostParams{Conversation: t.issue.ID, Body: req.Body.Body, ReplyTo: reply, At: s.now()})
	if err != nil {
		return nil, chatRefused(err)
	}
	if err := s.setChatAttachments(ctx, m.ID, req.Body.Body); err != nil {
		return nil, err
	}
	if err := s.mentionTask(ctx, m.ID, req.Body.Body); err != nil {
		return nil, err
	}
	out, err := t.messageAPI(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	t.audited(ctx, map[string]any{"message": m.ID, "pos": m.Pos})
	return api.CreateIssueChatMessage201JSONResponse(out), nil
}

func (s *Server) UpdateIssueChatMessage(ctx context.Context, req api.UpdateIssueChatMessageRequestObject) (api.UpdateIssueChatMessageResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, true)
	if err != nil {
		return nil, err
	}
	m, err := t.getMessage(ctx, req.MessageId)
	if err != nil {
		return nil, err
	}
	if m.DeletedAt != nil {
		return nil, problem(http.StatusConflict, "deleted", "The message is deleted.")
	}
	if !t.sc.mine(m.AuthorID, m.OnBehalfOf) {
		return nil, problem(http.StatusForbidden, "forbidden", "Only its author edits a message.")
	}
	if err := blank(req.Body.Body); err != nil {
		return nil, err
	}
	if _, err := q(ctx).ChatEdit(ctx, db.ChatEditParams{ID: m.ID, Body: req.Body.Body, At: s.now()}); err != nil {
		return nil, chatRefused(err)
	}
	if err := s.setChatAttachments(ctx, m.ID, req.Body.Body); err != nil {
		return nil, err
	}
	out, err := t.messageAPI(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	t.audited(ctx, map[string]any{"message": m.ID, "pos": m.Pos})
	return api.UpdateIssueChatMessage200JSONResponse(out), nil
}

func (s *Server) DeleteIssueChatMessage(ctx context.Context, req api.DeleteIssueChatMessageRequestObject) (api.DeleteIssueChatMessageResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, true)
	if err != nil {
		return nil, err
	}
	m, err := t.getMessage(ctx, req.MessageId)
	if err != nil {
		return nil, err
	}
	if m.DeletedAt != nil {
		return api.DeleteIssueChatMessage204Response{}, nil
	}
	mine := t.sc.mine(m.AuthorID, m.OnBehalfOf)
	if !mine && !t.triage() {
		return nil, needTriage("Deleting someone else's message")
	}
	if _, err := q(ctx).ChatDelete(ctx, db.ChatDeleteParams{ID: m.ID, At: s.now()}); err != nil {
		return nil, chatRefused(err)
	}
	t.audited(ctx, map[string]any{"message": m.ID, "pos": m.Pos, "own": mine})
	return api.DeleteIssueChatMessage204Response{}, nil
}

func (s *Server) ListIssueChatMessageEdits(ctx context.Context, req api.ListIssueChatMessageEditsRequestObject) (api.ListIssueChatMessageEditsResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, false)
	if err != nil {
		return nil, err
	}
	m, err := t.getMessage(ctx, req.MessageId)
	if err != nil {
		return nil, err
	}
	out := api.ListIssueChatMessageEdits200JSONResponse{Items: []api.ChatMessageEdit{}}
	if m.DeletedAt != nil {
		return out, nil
	}
	es, err := q(ctx).ChatMessageEdits(ctx, m.ID)
	if err != nil {
		return nil, internalError(err)
	}
	for _, e := range es {
		out.Items = append(out.Items, api.ChatMessageEdit{Body: e.Body, ReplacedAt: e.ReplacedAt})
	}
	return out, nil
}

func (s *Server) chatReact(ctx context.Context, number int64, id uuid.UUID, content string, on bool) (api.Reactions, error) {
	t, err := s.chatThread(ctx, number, true)
	if err != nil {
		return api.Reactions{}, err
	}
	m, err := t.getMessage(ctx, id)
	if err != nil {
		return api.Reactions{}, err
	}
	if m.DeletedAt != nil {
		return api.Reactions{}, problem(http.StatusConflict, "deleted", "The message is deleted.")
	}
	if _, err := q(ctx).ChatReact(ctx, db.ChatReactParams{ID: m.ID, Content: content, On: on, At: s.now()}); err != nil {
		return api.Reactions{}, chatRefused(err)
	}
	out, err := t.messageAPI(ctx, m.ID)
	if err != nil {
		return api.Reactions{}, err
	}
	t.audited(ctx, map[string]any{"message": m.ID, "content": content})
	return out.Reactions, nil
}

func (s *Server) AddIssueChatReaction(ctx context.Context, req api.AddIssueChatReactionRequestObject) (api.AddIssueChatReactionResponseObject, error) {
	r, err := s.chatReact(ctx, req.Number, req.MessageId, string(req.Body.Content), true)
	if err != nil {
		return nil, err
	}
	return api.AddIssueChatReaction200JSONResponse(r), nil
}

func (s *Server) RemoveIssueChatReaction(ctx context.Context, req api.RemoveIssueChatReactionRequestObject) (api.RemoveIssueChatReactionResponseObject, error) {
	r, err := s.chatReact(ctx, req.Number, req.MessageId, string(req.Content), false)
	if err != nil {
		return nil, err
	}
	return api.RemoveIssueChatReaction200JSONResponse(r), nil
}

func (s *Server) MarkIssueChatRead(ctx context.Context, req api.MarkIssueChatReadRequestObject) (api.MarkIssueChatReadResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, false)
	if err != nil {
		return nil, err
	}
	if t.sc.p == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	pos, err := q(ctx).ChatMarkRead(ctx, db.ChatMarkReadParams{Conversation: t.issue.ID, Pos: req.Body.Pos, At: s.now()})
	if err != nil {
		return nil, chatRefused(err)
	}
	t.audited(ctx, map[string]any{"pos": pos})
	return api.MarkIssueChatRead200JSONResponse{Pos: pos}, nil
}

// maxChatCopy is the most a copy's comment quotes: comments' own limit,
// less room for the note and the links.
const maxChatCopy = 60000

func (s *Server) CopyIssueChatToComment(ctx context.Context, req api.CopyIssueChatToCommentRequestObject) (api.CopyIssueChatToCommentResponseObject, error) {
	t, err := s.chatThread(ctx, req.Number, true)
	if err != nil {
		return nil, err
	}
	// Commenting is the issue's rule, not the thread's: the same, checked
	// again for the comment.
	if t.issue.LockedAt != nil && !t.sc.triage() {
		return nil, issueLocked()
	}
	rows, err := q(ctx).ChatMessagesByID(ctx, req.Body.Messages)
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	var keep []db.ChatMessagesByIDRow
	for _, m := range rows {
		if m.ConversationID != t.issue.ID {
			return nil, invalid("messages", "Every message must be of this thread.")
		}
		if m.DeletedAt == nil {
			keep = append(keep, m)
			who.add(m.AuthorID)
		}
	}
	if len(rows) != len(req.Body.Messages) {
		return nil, invalid("messages", "Every message must be of this thread.")
	}
	if len(keep) == 0 {
		return nil, invalid("messages", "Every message named is deleted.")
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	at := s.baseURL + "/" + t.sc.repo.Owner + "/" + t.sc.repo.Name + "/issues/" + strconv.FormatInt(t.issue.Number, 10)
	var b strings.Builder
	if n := strings.TrimSpace(req.Body.Note); n != "" {
		b.WriteString(n + "\n\n")
	}
	for i, m := range keep {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("> **@" + refOf(names, m.AuthorID).Login + "** [in chat](" + at + "#chat-" + strconv.FormatInt(m.Pos, 10) + "):\n")
		for _, line := range strings.Split(m.Body, "\n") {
			b.WriteString(">" + strings.TrimRight(" "+line, " ") + "\n")
		}
	}
	body := strings.TrimRight(b.String(), "\n")
	if len(body) > maxChatCopy {
		return nil, invalid("messages", "Too much to quote in one comment: choose fewer messages.")
	}
	actor, behalf := t.sc.actor()
	c, err := q(ctx).CreateComment(ctx, db.CreateCommentParams{IssueID: t.issue.ID, RepoID: t.sc.rid, AuthorID: actor, OnBehalfOf: behalf,
		Body: body, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: t.issue.ID, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	if err := s.setRefs(ctx, t.issue.ID, refPart{comment: &c.ID}, c.Body); err != nil {
		return nil, err
	}
	out, err := s.commentAPI(ctx, t.sc, t.issue, c)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(keep))
	for i, m := range keep {
		ids[i] = m.ID
	}
	t.audited(ctx, map[string]any{"comment": c.ID, "messages": ids})
	commentEvent(ctx, "issue_comment.created", t.issue, out, nil)
	return api.CopyIssueChatToComment201JSONResponse(out), nil
}

// setChatAttachments records which of the repo's attachments a message
// links to, as setAttachments does for a comment.
func (s *Server) setChatAttachments(ctx context.Context, message uuid.UUID, body string) error {
	named := attachmentsNamed(body)
	if len(named) > maxAttachmentsPerPost {
		return problem(http.StatusBadRequest, "too_many_attachments", "A text links to at most "+strconv.Itoa(maxAttachmentsPerPost)+" attachments.")
	}
	seen := []uuid.UUID{}
	if len(named) > 0 {
		var err error
		if seen, err = q(ctx).SeenAttachments(ctx, db.SeenAttachmentsParams{RepoID: uuid.MustParse(s.repoFrom(ctx).ID), Ids: named}); err != nil {
			return internalError(err)
		}
	}
	if err := q(ctx).SetChatAttachments(ctx, db.SetChatAttachmentsParams{Message: message, Named: named, Seen: seen}); err != nil {
		return chatRefused(err)
	}
	return nil
}

// --- the org's switch ---

func (s *Server) GetOrganizationChat(ctx context.Context, req api.GetOrganizationChatRequestObject) (api.GetOrganizationChatResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	on, err := q(ctx).ChatOrgEnabled(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	outside, err := q(ctx).ChatOrgOutsideDirect(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	private, err := q(ctx).ChatOrgPrivateTasks(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrganizationChat200JSONResponse{Enabled: on, OutsideCollaboratorsDirect: &outside, PrivateChannelTasks: &private}, nil
}

func (s *Server) UpdateOrganizationChat(ctx context.Context, req api.UpdateOrganizationChatRequestObject) (api.UpdateOrganizationChatResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	was, err := q(ctx).SetOrgChat(ctx, db.SetOrgChatParams{OrgID: a.OrgID, Enabled: req.Body.Enabled})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + req.Org
	st.detail = map[string]any{"org": req.Org, "enabled": req.Body.Enabled, "was": was}
	// CH3: whether the org's outside collaborators message directly.
	if o := req.Body.OutsideCollaboratorsDirect; o != nil {
		was, err := q(ctx).SetOrgChatOutsideDirect(ctx, db.SetOrgChatOutsideDirectParams{OrgID: a.OrgID, Allowed: *o})
		if err != nil {
			return nil, internalError(err)
		}
		st.detail["outside_collaborators_direct"], st.detail["outside_was"] = *o, was
	}
	// CH5: whether its private channels start agent tasks.
	if o := req.Body.PrivateChannelTasks; o != nil {
		was, err := q(ctx).SetOrgChatPrivateTasks(ctx, db.SetOrgChatPrivateTasksParams{OrgID: a.OrgID, Allowed: *o})
		if err != nil {
			return nil, internalError(err)
		}
		st.detail["private_channel_tasks"], st.detail["private_tasks_was"] = *o, was
	}
	outside, err := q(ctx).ChatOrgOutsideDirect(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	private, err := q(ctx).ChatOrgPrivateTasks(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	return api.UpdateOrganizationChat200JSONResponse{Enabled: req.Body.Enabled, OutsideCollaboratorsDirect: &outside,
		PrivateChannelTasks: &private}, nil
}

// --- your settings ---

func (s *Server) GetChatSettings(ctx context.Context, _ api.GetChatSettingsRequestObject) (api.GetChatSettingsResponseObject, error) {
	if principalFrom(ctx) == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	r, err := q(ctx).ChatUserSettings(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	from, err := q(ctx).ChatDirectFrom(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	delay, err := q(ctx).ChatEmailDelay(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	df, d := api.ChatSettingsDirectFrom(from), int(delay)
	reasons := make([]api.NotificationReason, len(r.ChatReasons))
	for i, x := range r.ChatReasons {
		reasons[i] = api.NotificationReason(x)
	}
	return api.GetChatSettings200JSONResponse{EnterSends: r.EnterSends, InlineImages: r.InlineImages, ChatOff: r.ChatOff, DirectFrom: &df,
		EmailDelay: &d, ChatReasons: &reasons}, nil
}

func (s *Server) SetChatSettings(ctx context.Context, req api.SetChatSettingsRequestObject) (api.SetChatSettingsResponseObject, error) {
	if principalFrom(ctx) == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	b := req.Body
	if err := q(ctx).SetChatUserSettings(ctx, db.SetChatUserSettingsParams{EnterSends: b.EnterSends, InlineImages: b.InlineImages,
		ChatOff: b.ChatOff, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.detail = map[string]any{"enter_sends": b.EnterSends, "inline_images": b.InlineImages, "chat_off": b.ChatOff}
	// CH3: who may message you directly; left out, it stays.
	if b.DirectFrom != nil {
		if !b.DirectFrom.Valid() {
			return nil, invalid("direct_from", "One of orgs, enterprise or nobody.")
		}
		if err := q(ctx).SetChatDirectFrom(ctx, db.SetChatDirectFromParams{DirectFrom: string(*b.DirectFrom), At: s.now()}); err != nil {
			return nil, internalError(err)
		}
		st.detail["direct_from"] = string(*b.DirectFrom)
	}
	// CH4: how long chat's mail waits; left out, it stays.
	if b.EmailDelay != nil {
		if *b.EmailDelay < 0 || *b.EmailDelay > 3600 {
			return nil, invalid("email_delay", "From 0 to 3600 seconds.")
		}
		if err := q(ctx).SetChatEmailDelay(ctx, db.SetChatEmailDelayParams{EmailDelay: int32(*b.EmailDelay), At: s.now()}); err != nil {
			return nil, internalError(err)
		}
		st.detail["email_delay"] = *b.EmailDelay
	}
	// CH4 part two: what your Hagane conversation shows; left out, it stays.
	if b.ChatReasons != nil {
		names := []string{}
		for _, r := range *b.ChatReasons {
			if !r.Valid() {
				return nil, invalid("chat_reasons", "Notification reasons only.")
			}
			if !slices.Contains(names, string(r)) {
				names = append(names, string(r))
			}
		}
		if err := q(ctx).SetChatReasons(ctx, db.SetChatReasonsParams{Reasons: names, At: s.now()}); err != nil {
			return nil, internalError(err)
		}
		st.detail["chat_reasons"] = names
	}
	from, err := q(ctx).ChatDirectFrom(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	delay, err := q(ctx).ChatEmailDelay(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	cur, err := q(ctx).ChatUserSettings(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	reasons := make([]api.NotificationReason, len(cur.ChatReasons))
	for i, x := range cur.ChatReasons {
		reasons[i] = api.NotificationReason(x)
	}
	out := *b
	out.ChatReasons = &reasons
	df, d := api.ChatSettingsDirectFrom(from), int(delay)
	out.DirectFrom, out.EmailDelay = &df, &d
	return api.SetChatSettings200JSONResponse(out), nil
}

// chatSteers is, for a task's token, which of rows' authors could have
// started the task; nil for any other caller, who isn't told.
func chatSteers(ctx context.Context, rows []chatRow) (map[uuid.UUID]bool, error) {
	task, err := q(ctx).ChatTaskScope(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if task == uuid.Nil {
		return nil, nil
	}
	who := idSet{}
	for _, m := range rows {
		who.add(m.AuthorID)
	}
	ids, err := q(ctx).ChatSteerers(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// mentionTask starts the agent task a just-posted message asks for by
// naming an agent, in the same request (CH5, 00219). The message's
// agent_task then says which.
func (s *Server) mentionTask(ctx context.Context, message uuid.UUID, body string) error {
	names := mentionsOf(body)
	if len(names) == 0 {
		return nil
	}
	if _, err := q(ctx).ChatMentionTask(ctx, db.ChatMentionTaskParams{Message: message, Mentions: names, At: s.now()}); err != nil {
		return internalError(err)
	}
	return nil
}
