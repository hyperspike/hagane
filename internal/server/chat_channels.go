package server

// Channels of orgs and teams (CH2, 00184, docs/design/chat.md): creating
// them, their settings, members and invitations. Who may is decided by
// the hagane_chat_* functions; the handlers resolve names, map refusals
// and audit. A channel is addressed by its conversation id, as any
// conversation is.

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

var channelName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)

// channelRefused is what the channel functions' refusals say.
func channelRefused(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return internalError(err)
	}
	switch pe.Code {
	case "42501":
		if pe.Message != "insufficient privilege" {
			return problem(http.StatusForbidden, "forbidden", pe.Message)
		}
		return problem(http.StatusForbidden, "forbidden", "You can't do that in this channel.")
	case "22023":
		return problem(http.StatusBadRequest, "invalid_request", pe.Message)
	case "23505":
		return problem(http.StatusConflict, "name_taken", "A channel of the org has that name.")
	case "23514":
		return invalid("name", "Lower-case letters, digits, - and _, at most 80.")
	case "P0002":
		return problem(http.StatusNotFound, "not_found", "There is no such invitation.")
	}
	return internalError(err)
}

// channel is conversation id, which must be a channel the caller reads or
// manages.
func (s *Server) channel(ctx context.Context, id uuid.UUID) (conv, error) {
	c, err := s.conversation(ctx, id, false, false)
	if err != nil {
		return conv{}, err
	}
	if c.row.Kind != "channel" {
		return conv{}, problem(http.StatusConflict, "not_a_channel", "Only a channel has settings, members and invitations.")
	}
	return c, nil
}

// principalNamed is login's id, of the caller's enterprise.
func principalNamed(ctx context.Context, login string) (uuid.UUID, error) {
	id, err := q(ctx).PrincipalByLogin(ctx, login)
	if store.NotFound(err) {
		return uuid.Nil, problem(http.StatusNotFound, "not_found", "There is nobody called "+login+".")
	}
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return id, nil
}

func (s *Server) ListOrgChannels(ctx context.Context, req api.ListOrgChannelsRequestObject) (api.ListOrgChannelsResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	rows, err := q(ctx).ChatOrgChannels(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListOrgChannels200JSONResponse{Items: []api.Conversation{}}
	for _, r := range rows {
		c := api.Conversation{Id: r.ID, Kind: api.ConversationKindChannel, Org: req.Org, Team: r.Team, Name: r.Name, Topic: r.Topic,
			Private: r.Private, CreatedAt: r.CreatedAt, ArchivedAt: notEpoch(r.ArchivedAt), Archived: !r.ArchivedAt.Equal(epoch),
			LastPos: r.LastPos, Members: int(r.Members), Role: api.ConversationRole(r.Role)}
		c.ViewerCan.Read, c.ViewerCan.Write, c.ViewerCan.Moderate, c.ViewerCan.Manage = r.Reads, r.Access != "", r.Access == "moderate", r.Manages
		c.ViewerCan.Join = r.Reads && !r.Private && r.Role == "" && !c.Archived
		out.Items = append(out.Items, c)
	}
	return out, nil
}

func (s *Server) CreateOrgChannel(ctx context.Context, req api.CreateOrgChannelRequestObject) (api.CreateOrgChannelResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	b := req.Body
	b.Name = strings.ToLower(strings.TrimSpace(b.Name))
	if !channelName.MatchString(b.Name) {
		return nil, invalid("name", "Lower-case letters, digits, - and _, at most 80.")
	}
	id, err := q(ctx).ChatCreateChannel(ctx, db.ChatCreateChannelParams{Org: a.OrgID, Team: b.Team, Name: b.Name, Topic: strings.TrimSpace(b.Topic),
		Private: b.Private, Repo: b.Repository, At: s.now()})
	if err != nil {
		return nil, channelRefused(err)
	}
	c, err := s.conversation(ctx, id, false, false)
	if err != nil {
		return nil, err
	}
	out, err := s.conversationAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	c.audited(ctx, map[string]any{"org": req.Org, "name": b.Name, "private": b.Private, "team": b.Team})
	return api.CreateOrgChannel201JSONResponse(out), nil
}

func (s *Server) UpdateConversation(ctx context.Context, req api.UpdateConversationRequestObject) (api.UpdateConversationResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b.Name != nil {
		n := strings.ToLower(strings.TrimSpace(*b.Name))
		if !channelName.MatchString(n) {
			return nil, invalid("name", "Lower-case letters, digits, - and _, at most 80.")
		}
		b.Name = &n
	}
	was, err := q(ctx).ChatUpdateChannel(ctx, db.ChatUpdateChannelParams{ID: c.row.ID, Name: b.Name, Topic: b.Topic, Private: b.Private,
		Repo: b.Repository, Archived: b.Archived, At: s.now()})
	if err != nil {
		return nil, channelRefused(err)
	}
	if c, err = s.conversation(ctx, c.row.ID, false, false); err != nil {
		return nil, err
	}
	out, err := s.conversationAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	// What changed, and from what; the topic's text is the channel's, not
	// the record's.
	detail := map[string]any{}
	if b.Name != nil && *b.Name != was.Name {
		detail["name"], detail["was_name"] = *b.Name, was.Name
	}
	if b.Topic != nil && *b.Topic != was.Topic {
		detail["topic"] = true
	}
	if b.Private != nil && *b.Private != was.Private {
		detail["private"] = *b.Private
	}
	if b.Repository != nil {
		detail["repository"] = *b.Repository
	}
	if b.Archived != nil && *b.Archived != (was.ArchivedAt != nil) {
		detail["archived"] = *b.Archived
	}
	c.audited(ctx, detail)
	return api.UpdateConversation200JSONResponse(out), nil
}

func (s *Server) DeleteConversation(ctx context.Context, req api.DeleteConversationRequestObject) (api.DeleteConversationResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).ChatDeleteChannel(ctx, db.ChatDeleteChannelParams{ID: c.row.ID, At: s.now()}); err != nil {
		return nil, channelRefused(err)
	}
	c.audited(ctx, map[string]any{"name": c.row.Name})
	return api.DeleteConversation204Response{}, nil
}

func (s *Server) ListConversationMembers(ctx context.Context, req api.ListConversationMembersRequestObject) (api.ListConversationMembersResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, false)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ChatMembers(ctx, c.row.ID)
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for _, r := range rows {
		who.add(&r.PrincipalID)
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListConversationMembers200JSONResponse{Items: []api.ConversationMember{}}
	for _, r := range rows {
		out.Items = append(out.Items, api.ConversationMember{Principal: refOf(names, &r.PrincipalID), Role: api.ConversationMemberRole(r.Role),
			JoinedAt: r.JoinedAt})
	}
	return out, nil
}

func (s *Server) SetConversationMember(ctx context.Context, req api.SetConversationMemberRequestObject) (api.SetConversationMemberResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	p, err := principalNamed(ctx, req.Login)
	if err != nil {
		return nil, err
	}
	role := "member"
	if req.Body != nil && req.Body.Role != "" {
		role = string(req.Body.Role)
	}
	was, err := q(ctx).ChatSetMember(ctx, db.ChatSetMemberParams{ID: c.row.ID, Principal: p, Role: role, At: s.now()})
	if err != nil {
		return nil, channelRefused(err)
	}
	names, err := refs(ctx, []uuid.UUID{p})
	if err != nil {
		return nil, internalError(err)
	}
	c.audited(ctx, map[string]any{"member": p, "login": req.Login, "role": role, "was": was, "self": c.sc.mine(&p, nil)})
	return api.SetConversationMember200JSONResponse{Principal: refOf(names, &p), Role: api.ConversationMemberRole(role), JoinedAt: s.now()}, nil
}

func (s *Server) RemoveConversationMember(ctx context.Context, req api.RemoveConversationMemberRequestObject) (api.RemoveConversationMemberResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	p, err := principalNamed(ctx, req.Login)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).ChatRemoveMember(ctx, db.ChatRemoveMemberParams{ID: c.row.ID, Principal: p})
	if err != nil {
		return nil, channelRefused(err)
	}
	if !was {
		return nil, problem(http.StatusNotFound, "not_found", req.Login+" isn't in the channel.")
	}
	c.audited(ctx, map[string]any{"member": p, "login": req.Login, "self": c.sc.mine(&p, nil)})
	return api.RemoveConversationMember204Response{}, nil
}

func (s *Server) ListConversationInvitations(ctx context.Context, req api.ListConversationInvitationsRequestObject) (api.ListConversationInvitationsResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	if !c.row.Reads || !c.row.Manages {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the channel's managers who read it see its invitations.")
	}
	rows, err := q(ctx).ChatConversationInvitations(ctx, db.ChatConversationInvitationsParams{ID: c.row.ID, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for _, r := range rows {
		who.add(&r.InviteeID, r.InviterID)
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListConversationInvitations200JSONResponse{Items: []api.ChatInvitation{}}
	for _, r := range rows {
		out.Items = append(out.Items, api.ChatInvitation{Id: r.ID, ConversationId: c.row.ID, Kind: api.ChatInvitationKindChannel, Name: c.row.Name,
			Invitee: refOf(names, &r.InviteeID), Inviter: refOf(names, r.InviterID), Role: api.ChatInvitationRole(r.Role),
			State: api.ChatInvitationState(r.State), CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt})
	}
	return out, nil
}

// invitationOut renders an invitation row as its sender or invitee sees it.
func invitationOut(ctx context.Context, c conv, x db.ChatInviteRow) (api.ChatInvitation, error) {
	names, err := refs(ctx, []uuid.UUID{x.InviteeID})
	if err != nil {
		return api.ChatInvitation{}, internalError(err)
	}
	if x.InviterID != nil {
		more, err := refs(ctx, []uuid.UUID{*x.InviterID})
		if err != nil {
			return api.ChatInvitation{}, internalError(err)
		}
		names[*x.InviterID] = more[*x.InviterID]
	}
	return api.ChatInvitation{Id: x.ID, ConversationId: x.ConversationID, Kind: api.ChatInvitationKindChannel, Name: c.row.Name,
		Topic: c.row.Topic, Invitee: refOf(names, &x.InviteeID), Inviter: refOf(names, x.InviterID), Role: api.ChatInvitationRole(x.Role),
		State: api.ChatInvitationState(x.State), CreatedAt: x.CreatedAt, ExpiresAt: x.ExpiresAt}, nil
}

func (s *Server) CreateConversationInvitation(ctx context.Context, req api.CreateConversationInvitationRequestObject) (api.CreateConversationInvitationResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	p, err := principalNamed(ctx, req.Body.Login)
	if err != nil {
		return nil, err
	}
	role := "member"
	if req.Body.Role != "" {
		role = string(req.Body.Role)
	}
	x, err := q(ctx).ChatInvite(ctx, db.ChatInviteParams{ID: c.row.ID, Principal: p, Role: role, At: s.now()})
	if err != nil {
		return nil, channelRefused(err)
	}
	out, err := invitationOut(ctx, c, x)
	if err != nil {
		return nil, err
	}
	c.audited(ctx, map[string]any{"invitation": x.ID, "invitee": p, "login": req.Body.Login, "role": role})
	return api.CreateConversationInvitation201JSONResponse(out), nil
}

func (s *Server) WithdrawConversationInvitation(ctx context.Context, req api.WithdrawConversationInvitationRequestObject) (api.WithdrawConversationInvitationResponseObject, error) {
	c, err := s.channel(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	x, err := q(ctx).ChatWithdrawInvitation(ctx, db.ChatWithdrawInvitationParams{ID: req.InvitationId, At: s.now()})
	if err != nil {
		return nil, channelRefused(err)
	}
	if x.ConversationID != c.row.ID {
		// Withdrawn through another conversation's path: refuse it whole.
		return nil, problem(http.StatusNotFound, "not_found", "The channel has no such invitation.")
	}
	c.audited(ctx, map[string]any{"invitation": x.ID, "invitee": x.InviteeID})
	return api.WithdrawConversationInvitation204Response{}, nil
}

func (s *Server) ListChatInvitations(ctx context.Context, _ api.ListChatInvitationsRequestObject) (api.ListChatInvitationsResponseObject, error) {
	if principalFrom(ctx) == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	rows, err := q(ctx).ChatMyInvitations(ctx, s.now())
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for _, r := range rows {
		who.add(nilless(r.InviterID))
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListChatInvitations200JSONResponse{Items: []api.ChatInvitation{}}
	me := uuid.MustParse(principalFrom(ctx).ID)
	mine, err := refs(ctx, []uuid.UUID{me})
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		out.Items = append(out.Items, api.ChatInvitation{Id: r.ID, ConversationId: r.ConversationID, Kind: api.ChatInvitationKind(r.Kind),
			Org: r.Org, Team: r.Team, Name: r.Name, Topic: r.Topic, Invitee: refOf(mine, &me), Inviter: refOf(names, nilless(r.InviterID)),
			Role: api.ChatInvitationRole(r.Role), State: api.ChatInvitationPending, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt})
	}
	return out, nil
}

func (s *Server) answerInvitation(ctx context.Context, id uuid.UUID, accept bool) (api.ChatInvitation, error) {
	if principalFrom(ctx) == nil {
		return api.ChatInvitation{}, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	x, err := q(ctx).ChatAnswerInvitation(ctx, db.ChatAnswerInvitationParams{ID: id, Accept: accept, At: s.now()})
	if err != nil {
		return api.ChatInvitation{}, channelRefused(err)
	}
	// A declined invitation leaves the conversation unreadable, so its kind is unknown here: the
	// audit record carries no kind rather than a guess.
	c := conv{row: db.ChatConversationRow{ID: x.ConversationID}}
	if accept {
		if got, err := s.conversation(ctx, x.ConversationID, false, false); err == nil {
			c = got
		}
	}
	out, err := invitationOut(ctx, c, db.ChatInviteRow(x))
	if err != nil {
		return api.ChatInvitation{}, err
	}
	c.audited(ctx, map[string]any{"invitation": x.ID, "accepted": accept})
	return out, nil
}

func (s *Server) AcceptChatInvitation(ctx context.Context, req api.AcceptChatInvitationRequestObject) (api.AcceptChatInvitationResponseObject, error) {
	out, err := s.answerInvitation(ctx, req.InvitationId, true)
	if err != nil {
		return nil, err
	}
	return api.AcceptChatInvitation200JSONResponse(out), nil
}

func (s *Server) DeclineChatInvitation(ctx context.Context, req api.DeclineChatInvitationRequestObject) (api.DeclineChatInvitationResponseObject, error) {
	out, err := s.answerInvitation(ctx, req.InvitationId, false)
	if err != nil {
		return nil, err
	}
	return api.DeclineChatInvitation200JSONResponse(out), nil
}
