package server

// Conversations of any kind, by id (CH2, 00184, docs/design/chat.md): a
// thread's id is its issue's, and channels (and CH3's direct
// conversations) have their own. What the caller may do in one is
// hagane_chat_access's (nothing, write or moderate), and who manages one
// hagane_chat_manages's, decided by kind in the database; the handlers
// here only find the conversation, say why a write is refused, and render.
// The issue-path endpoints of chat.go stay for threads.

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// conv is a conversation as the caller may see it.
type conv struct {
	row  db.ChatConversationRow
	sc   scope     // the caller; a thread's repo too
	repo *repoRow  // a thread's
	iss  *db.Issue // a thread's
}

func (c conv) write() bool    { return c.row.Access != "" }
func (c conv) moderate() bool { return c.row.Access == "moderate" }
func (c conv) thread() bool   { return c.row.Kind == "thread" }

func noConversation() error {
	return problem(http.StatusNotFound, "not_found", "There is no such conversation, or you can't read it.")
}

// conversation finds conversation id for the caller. reading needs it
// readable (an org owner managing a private channel can't read it);
// writing also needs the caller to be able to write there now.
func (s *Server) conversation(ctx context.Context, id uuid.UUID, reading, writing bool) (conv, error) {
	p := principalFrom(ctx)
	if p == nil {
		return conv{}, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	row, err := q(ctx).ChatConversation(ctx, id)
	if store.NotFound(err) {
		return conv{}, noConversation()
	}
	if err != nil {
		return conv{}, internalError(err)
	}
	c := conv{row: row, sc: scope{p: p}}
	if c.thread() {
		r, err := q(ctx).GetRepo(ctx, row.RepoID)
		if err != nil {
			return conv{}, noConversation()
		}
		c.repo = fromGetRepo(r)
		c.sc.repo, c.sc.rid = c.repo, row.RepoID
		i, err := q(ctx).IssueByID(ctx, row.IssueID)
		if err != nil {
			return conv{}, noConversation()
		}
		c.iss = &i
		// Its messages render as the issue's comments do.
		stateFrom(ctx).renderRepo = c.repo
	}
	if row.Kind == "task" {
		// A task's own thread (CH5): its repo, for rendering and archiving.
		r, err := q(ctx).GetRepo(ctx, row.RepoID)
		if err != nil {
			return conv{}, noConversation()
		}
		c.repo = fromGetRepo(r)
		c.sc.repo, c.sc.rid = c.repo, row.RepoID
		stateFrom(ctx).renderRepo = c.repo
	}
	if (reading || writing) && !row.Reads {
		return conv{}, problem(http.StatusForbidden, "forbidden", "You manage this channel, but only its members read it.")
	}
	if writing && !c.write() {
		switch {
		case c.repo != nil && c.repo.Archived:
			return conv{}, problem(http.StatusConflict, "archived", "The repository is archived: it is read-only.")
		case c.iss != nil && c.iss.LockedAt != nil:
			return conv{}, issueLocked()
		case !row.ArchivedAt.Equal(epoch):
			return conv{}, problem(http.StatusConflict, "archived", "The channel is archived: it can be read, not written.")
		case c.thread():
			return conv{}, problem(http.StatusForbidden, "forbidden", "Writing here needs the permission to comment.")
		}
		return conv{}, problem(http.StatusForbidden, "forbidden", "You can't write in this conversation.")
	}
	if writing && c.repo != nil && c.repo.Archived {
		return conv{}, problem(http.StatusConflict, "archived", "The repository is archived: it is read-only.")
	}
	return c, nil
}

// epoch is what the queries say for a time that isn't.
var epoch = time.Unix(0, 0).UTC()

func notEpoch(t time.Time) time.Time {
	if t.Equal(epoch) {
		return time.Time{}
	}
	return t
}

// audited names the conversation, and the message in detail, never text.
func (c conv) audited(ctx context.Context, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "conversation:" + c.row.ID.String()
	if c.row.OrgID != uuid.Nil {
		st.orgID = c.row.OrgID
	}
	if detail == nil {
		detail = map[string]any{}
	}
	if c.row.Kind != "" {
		detail["kind"] = c.row.Kind
	}
	if c.iss != nil {
		detail["number"] = c.iss.Number
		if c.iss.Confidential {
			detail["confidential"] = true
		}
	}
	st.detail = detail
}

func (c conv) getMessage(ctx context.Context, id uuid.UUID) (chatRow, error) {
	rows, err := q(ctx).ChatMessagesByID(ctx, []uuid.UUID{id})
	if err != nil {
		return chatRow{}, internalError(err)
	}
	if len(rows) == 0 || rows[0].ConversationID != c.row.ID {
		return chatRow{}, problem(http.StatusNotFound, "not_found", "The conversation has no such message.")
	}
	return chatRow(rows[0]), nil
}

func (c conv) messageAPI(ctx context.Context, id uuid.UUID) (api.ChatMessage, error) {
	m, err := c.getMessage(ctx, id)
	if err != nil {
		return api.ChatMessage{}, err
	}
	out, err := chatMessagesAPI(ctx, c.sc, c.row.Access, []chatRow{m})
	if err != nil {
		return api.ChatMessage{}, err
	}
	return out[0], nil
}

// conversationAPI is c as the caller sees it.
func (s *Server) conversationAPI(ctx context.Context, c conv) (api.Conversation, error) {
	r := c.row
	d, err := q(ctx).ChatConversationDetail(ctx, db.ChatConversationDetailParams{Org: nilless(r.OrgID), Team: nilless(r.TeamID),
		Repo: nilless(r.RepoID), Issue: nilless(r.IssueID), Conversation: r.ID})
	if err != nil {
		return api.Conversation{}, internalError(err)
	}
	out := api.Conversation{Id: r.ID, Kind: api.ConversationKind(r.Kind), Org: d.Org, Team: d.Team, Repository: d.Repository,
		IssueNumber: d.IssueNumber, Name: r.Name, Topic: r.Topic, Private: r.Private, CreatedAt: r.CreatedAt,
		ArchivedAt: notEpoch(r.ArchivedAt), Archived: !r.ArchivedAt.Equal(epoch), LastMessageAt: notEpoch(d.LastMessageAt),
		Role: api.ConversationRole(d.Role), Members: int(d.Members), Muted: d.Muted}
	if r.Reads {
		out.LastPos, out.ReadPos, out.Unread = r.LastPos, d.ReadPos, max(r.LastPos-d.ReadPos, 0)
	}
	out.ViewerCan.Read, out.ViewerCan.Write, out.ViewerCan.Moderate, out.ViewerCan.Manage = r.Reads, c.write(), c.moderate(), r.Manages
	out.ViewerCan.Join = r.Kind == "channel" && r.Reads && !r.Private && d.Role == "" && out.Archived == false
	if r.Kind == "task" {
		n, err := q(ctx).ChatTaskNumber(ctx, r.ID)
		if err != nil {
			return api.Conversation{}, internalError(err)
		}
		out.AgentTaskNumber = n
	}
	if r.Kind == "direct" && r.Reads {
		if err := s.directPeople(ctx, &out); err != nil {
			return api.Conversation{}, err
		}
	}
	return out, nil
}

// nilless is a zero id as none.
func nilless(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func (s *Server) GetConversation(ctx context.Context, req api.GetConversationRequestObject) (api.GetConversationResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, false, false)
	if err != nil {
		return nil, err
	}
	out, err := s.conversationAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	return api.GetConversation200JSONResponse(out), nil
}

// conversationsCursor is a page's last (active_at, id).
func conversationsCursor(at time.Time, id uuid.UUID) string {
	return encodeCursor(at.UTC().Format(time.RFC3339Nano) + "|" + id.String())
}

func (s *Server) ListUserConversations(ctx context.Context, req api.ListUserConversationsRequestObject) (api.ListUserConversationsResponseObject, error) {
	if principalFrom(ctx) == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	lim := limitOr(req.Params.Limit)
	arg := db.ChatMyConversationsParams{Lim: int32(lim + 1)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if req.Params.Cursor != "" {
		key, err := decodeCursor(string(req.Params.Cursor))
		if err != nil {
			return nil, err
		}
		at, id, ok := strings.Cut(key, "|")
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if !ok || terr != nil || uerr != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.BeforeAt, arg.BeforeID = &t, &u
	}
	rows, err := q(ctx).ChatMyConversations(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListUserConversations200JSONResponse{Items: []api.Conversation{}}
	if len(rows) > lim {
		rows = rows[:lim]
		last := rows[lim-1]
		out.NextCursor = conversationsCursor(last.ActiveAt, last.ID)
	}
	for _, r := range rows {
		c := api.Conversation{Id: r.ID, Kind: api.ConversationKind(r.Kind), Org: r.Org, Team: r.Team, Name: r.Name, Topic: r.Topic,
			Private: r.Private, CreatedAt: r.CreatedAt, Archived: r.ArchivedAt != nil, LastPos: r.LastPos, ReadPos: r.ReadPos,
			Unread: max(r.LastPos-r.ReadPos, 0), Role: api.ConversationRole(r.Role), Members: int(r.Members)}
		if r.ArchivedAt != nil {
			c.ArchivedAt = *r.ArchivedAt
		}
		if r.LastMessageAt != nil {
			c.LastMessageAt = *r.LastMessageAt
		}
		// Listing is reading: what each allows comes with getConversation.
		c.ViewerCan.Read = true
		out.Items = append(out.Items, c)
	}
	if err := s.conversationsCan(ctx, out.Items); err != nil {
		return nil, err
	}
	if err := directPeopleOf(ctx, out.Items); err != nil {
		return nil, err
	}
	return out, nil
}

// conversationsCan fills in what the caller may do in each of items.
func (s *Server) conversationsCan(ctx context.Context, items []api.Conversation) error {
	for i := range items {
		row, err := q(ctx).ChatConversation(ctx, items[i].Id)
		if store.NotFound(err) {
			continue
		}
		if err != nil {
			return internalError(err)
		}
		items[i].ViewerCan.Read, items[i].ViewerCan.Manage = row.Reads, row.Manages
		items[i].ViewerCan.Write, items[i].ViewerCan.Moderate = row.Access != "", row.Access == "moderate"
	}
	return nil
}

func (s *Server) ListConversationMessages(ctx context.Context, req api.ListConversationMessagesRequestObject) (api.ListConversationMessagesResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, false)
	if err != nil {
		return nil, err
	}
	items, more, err := messagePage(ctx, c.sc, c.row.Access, c.row.ID, int64(req.Params.Before), int64(req.Params.After), limitOr(req.Params.Limit))
	if err != nil {
		return nil, err
	}
	return api.ListConversationMessages200JSONResponse{Items: items, More: more}, nil
}

// messagePage is a page of conversation id's messages, oldest first: the
// newest, or those before or after a position.
func messagePage(ctx context.Context, sc scope, access string, id uuid.UUID, before, after int64, lim int) ([]api.ChatMessage, bool, error) {
	if before != 0 && after != 0 {
		return nil, false, invalid("after", "Give before or after, not both.")
	}
	var rows []chatRow
	if after != 0 {
		rs, err := q(ctx).ChatMessagesAfter(ctx, db.ChatMessagesAfterParams{Conversation: id, After: after, Lim: int32(lim + 1)}) // #nosec G115 -- lim is limitOr's, at most 100
		if err != nil {
			return nil, false, internalError(err)
		}
		for _, r := range rs {
			rows = append(rows, chatRow(r))
		}
	} else {
		rs, err := q(ctx).ChatMessagesBefore(ctx, db.ChatMessagesBeforeParams{Conversation: id, Before: before, Lim: int32(lim + 1)}) // #nosec G115 -- lim is limitOr's, at most 100
		if err != nil {
			return nil, false, internalError(err)
		}
		for _, r := range slices.Backward(rs) {
			rows = append(rows, chatRow(r))
		}
	}
	more := len(rows) > lim
	if more {
		if after != 0 {
			rows = rows[:lim]
		} else {
			rows = rows[1:]
		}
	}
	items, err := chatMessagesAPI(ctx, sc, access, rows)
	return items, more, err
}

func (s *Server) CreateConversationMessage(ctx context.Context, req api.CreateConversationMessageRequestObject) (api.CreateConversationMessageResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, true)
	if err != nil {
		return nil, err
	}
	if err := blank(req.Body.Body); err != nil {
		return nil, err
	}
	if err := pageAllowed(ctx, c, "", req.Body.Body); err != nil {
		return nil, err
	}
	var reply *uuid.UUID
	if req.Body.ReplyTo != uuid.Nil {
		reply = &req.Body.ReplyTo
	}
	m, err := q(ctx).ChatPost(ctx, db.ChatPostParams{Conversation: c.row.ID, Body: req.Body.Body, ReplyTo: reply, At: s.now()})
	if err != nil {
		return nil, chatRefused(err)
	}
	if err := s.setConversationAttachments(ctx, c, m.ID, req.Body.Body); err != nil {
		return nil, err
	}
	if err := s.mentionTask(ctx, m.ID, req.Body.Body); err != nil {
		return nil, err
	}
	out, err := c.messageAPI(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	c.audited(ctx, map[string]any{"message": m.ID, "pos": m.Pos})
	return api.CreateConversationMessage201JSONResponse(out), nil
}

// setConversationAttachments links a message's attachments: a thread's
// are its repo's, a channel's or direct conversation's its own (00201).
func (s *Server) setConversationAttachments(ctx context.Context, c conv, message uuid.UUID, body string) error {
	named := attachmentsNamed(body)
	if len(named) > maxAttachmentsPerPost {
		return problem(http.StatusBadRequest, "too_many_attachments", "A text links to at most "+strconv.Itoa(maxAttachmentsPerPost)+" attachments.")
	}
	seen := []uuid.UUID{}
	if len(named) > 0 {
		var err error
		if c.thread() {
			seen, err = q(ctx).SeenAttachments(ctx, db.SeenAttachmentsParams{RepoID: c.row.RepoID, Ids: named})
		} else {
			seen, err = q(ctx).SeenChatAttachments(ctx, db.SeenChatAttachmentsParams{ConversationID: c.row.ID, Ids: named})
		}
		if err != nil {
			return internalError(err)
		}
	}
	if err := q(ctx).SetChatAttachments(ctx, db.SetChatAttachmentsParams{Message: message, Named: named, Seen: seen}); err != nil {
		return chatRefused(err)
	}
	return nil
}

func (s *Server) UpdateConversationMessage(ctx context.Context, req api.UpdateConversationMessageRequestObject) (api.UpdateConversationMessageResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, true)
	if err != nil {
		return nil, err
	}
	m, err := c.getMessage(ctx, req.MessageId)
	if err != nil {
		return nil, err
	}
	if m.DeletedAt != nil {
		return nil, problem(http.StatusConflict, "deleted", "The message is deleted.")
	}
	if !c.sc.mine(m.AuthorID, m.OnBehalfOf) {
		return nil, problem(http.StatusForbidden, "forbidden", "Only its author edits a message.")
	}
	if err := blank(req.Body.Body); err != nil {
		return nil, err
	}
	if err := pageAllowed(ctx, c, m.Body, req.Body.Body); err != nil {
		return nil, err
	}
	if _, err := q(ctx).ChatEdit(ctx, db.ChatEditParams{ID: m.ID, Body: req.Body.Body, At: s.now()}); err != nil {
		return nil, chatRefused(err)
	}
	if err := s.setConversationAttachments(ctx, c, m.ID, req.Body.Body); err != nil {
		return nil, err
	}
	out, err := c.messageAPI(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	c.audited(ctx, map[string]any{"message": m.ID, "pos": m.Pos})
	return api.UpdateConversationMessage200JSONResponse(out), nil
}

func (s *Server) DeleteConversationMessage(ctx context.Context, req api.DeleteConversationMessageRequestObject) (api.DeleteConversationMessageResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, true)
	if err != nil {
		return nil, err
	}
	m, err := c.getMessage(ctx, req.MessageId)
	if err != nil {
		return nil, err
	}
	if m.DeletedAt != nil {
		return api.DeleteConversationMessage204Response{}, nil
	}
	mine := c.sc.mine(m.AuthorID, m.OnBehalfOf)
	if !mine && !c.moderate() {
		return nil, problem(http.StatusForbidden, "forbidden", "Deleting someone else's message needs moderating the conversation.")
	}
	if _, err := q(ctx).ChatDelete(ctx, db.ChatDeleteParams{ID: m.ID, At: s.now()}); err != nil {
		return nil, chatRefused(err)
	}
	c.audited(ctx, map[string]any{"message": m.ID, "pos": m.Pos, "own": mine})
	return api.DeleteConversationMessage204Response{}, nil
}

func (s *Server) ListConversationMessageEdits(ctx context.Context, req api.ListConversationMessageEditsRequestObject) (api.ListConversationMessageEditsResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, false)
	if err != nil {
		return nil, err
	}
	m, err := c.getMessage(ctx, req.MessageId)
	if err != nil {
		return nil, err
	}
	out := api.ListConversationMessageEdits200JSONResponse{Items: []api.ChatMessageEdit{}}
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

func (s *Server) conversationReact(ctx context.Context, id, message uuid.UUID, content string, on bool) (api.Reactions, error) {
	c, err := s.conversation(ctx, id, true, true)
	if err != nil {
		return api.Reactions{}, err
	}
	m, err := c.getMessage(ctx, message)
	if err != nil {
		return api.Reactions{}, err
	}
	if m.DeletedAt != nil {
		return api.Reactions{}, problem(http.StatusConflict, "deleted", "The message is deleted.")
	}
	if _, err := q(ctx).ChatReact(ctx, db.ChatReactParams{ID: m.ID, Content: content, On: on, At: s.now()}); err != nil {
		return api.Reactions{}, chatRefused(err)
	}
	out, err := c.messageAPI(ctx, m.ID)
	if err != nil {
		return api.Reactions{}, err
	}
	c.audited(ctx, map[string]any{"message": m.ID, "content": content})
	return out.Reactions, nil
}

func (s *Server) AddConversationReaction(ctx context.Context, req api.AddConversationReactionRequestObject) (api.AddConversationReactionResponseObject, error) {
	r, err := s.conversationReact(ctx, req.ConversationId, req.MessageId, string(req.Body.Content), true)
	if err != nil {
		return nil, err
	}
	return api.AddConversationReaction200JSONResponse(r), nil
}

func (s *Server) RemoveConversationReaction(ctx context.Context, req api.RemoveConversationReactionRequestObject) (api.RemoveConversationReactionResponseObject, error) {
	r, err := s.conversationReact(ctx, req.ConversationId, req.MessageId, string(req.Content), false)
	if err != nil {
		return nil, err
	}
	return api.RemoveConversationReaction200JSONResponse(r), nil
}

func (s *Server) MarkConversationRead(ctx context.Context, req api.MarkConversationReadRequestObject) (api.MarkConversationReadResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, false)
	if err != nil {
		return nil, err
	}
	// A thread nobody has written in has nothing to read, and no row yet.
	if c.row.LastPos == 0 {
		return api.MarkConversationRead200JSONResponse{Pos: 0}, nil
	}
	pos, err := q(ctx).ChatMarkRead(ctx, db.ChatMarkReadParams{Conversation: c.row.ID, Pos: req.Body.Pos, At: s.now()})
	if err != nil {
		return nil, chatRefused(err)
	}
	c.audited(ctx, map[string]any{"pos": pos})
	return api.MarkConversationRead200JSONResponse{Pos: pos}, nil
}
