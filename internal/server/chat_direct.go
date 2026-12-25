package server

// Direct conversations (CH3, 00185, docs/design/chat.md): two to nine
// people of one enterprise, read and written only by their members. Who
// may bring you into one at once is your setting (direct_from); everyone
// else of the enterprise invites you. Blocking stops starting and adding
// either way, stops the blocked writing where you both are, and hides
// their messages there from you. The hagane_chat_direct_* functions
// decide all of it; these handlers find people by login, say why
// something was refused without telling a block from anything else, and
// render. Reading and writing messages are the generic conversation
// endpoints'.

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// maxDirectOthers is how many others a direct conversation has at most:
// nine people with you.
const maxDirectOthers = 8

func signedIn(ctx context.Context) error {
	if principalFrom(ctx) == nil {
		return problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	return nil
}

// person is login's id among the people the caller can see (its
// enterprise's), or a 404 that says nothing more.
func person(ctx context.Context, field, login string) (uuid.UUID, error) {
	id, err := q(ctx).PrincipalByLogin(ctx, login)
	if store.NotFound(err) {
		return uuid.Nil, &Problem{Status: http.StatusNotFound, Code: "not_found", Title: http.StatusText(http.StatusNotFound),
			Detail: "There is no such person in your enterprise: " + login + ".", Errors: []FieldError{{Field: field, Message: "No such person."}}}
	}
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return id, nil
}

// directRefused is what the hagane_chat_direct_* functions' refusals say.
// A refusal never says why: a block reads as anything else.
func directRefused(err error, field, cant string) error {
	var pe *pgconn.PgError
	switch {
	case store.IsCode(err, "42501"):
		return problem(http.StatusForbidden, "forbidden", cant)
	case store.IsCode(err, "P0002"):
		return problem(http.StatusNotFound, "not_found", "There is no such invitation, or it isn't yours.")
	case errors.As(err, &pe) && pe.Code == "22023":
		return invalid(field, pe.Message)
	}
	return internalError(err)
}

func (s *Server) StartDirectConversation(ctx context.Context, req api.StartDirectConversationRequestObject) (api.StartDirectConversationResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	logins := req.Body.People
	if len(logins) < 1 || len(logins) > maxDirectOthers {
		return nil, invalid("people", "A direct conversation has two to nine people: name one to eight others.")
	}
	ids := make([]uuid.UUID, 0, len(logins))
	for _, l := range logins {
		id, err := person(ctx, "people", l)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	r, err := q(ctx).ChatStartDirect(ctx, db.ChatStartDirectParams{People: ids, At: s.now()})
	if err != nil {
		return nil, directRefused(err, "people", "You can't start a direct conversation with everyone named.")
	}
	c, err := s.conversation(ctx, r.ID, true, false)
	if err != nil {
		return nil, err
	}
	out, err := s.conversationAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	c.audited(ctx, map[string]any{"existing": r.Existing, "people": len(ids) + 1})
	if r.Existing {
		return api.StartDirectConversation200JSONResponse(out), nil
	}
	return api.StartDirectConversation201JSONResponse(out), nil
}

// direct finds direct conversation id for a member.
func (s *Server) direct(ctx context.Context, id uuid.UUID) (conv, error) {
	c, err := s.conversation(ctx, id, true, false)
	if err != nil {
		return conv{}, err
	}
	if c.row.Kind != "direct" {
		return conv{}, problem(http.StatusNotFound, "not_found", "There is no such direct conversation, or you aren't in it.")
	}
	return c, nil
}

func (s *Server) AddDirectConversationPerson(ctx context.Context, req api.AddDirectConversationPersonRequestObject) (api.AddDirectConversationPersonResponseObject, error) {
	c, err := s.direct(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	p, err := person(ctx, "login", req.Body.Login)
	if err != nil {
		return nil, err
	}
	inv, err := q(ctx).ChatDirectAdd(ctx, db.ChatDirectAddParams{Conversation: c.row.ID, Principal: p, At: s.now()})
	if err != nil {
		return nil, directRefused(err, "login", "You can't add them to this conversation.")
	}
	out := api.DirectAddition{Joined: inv == uuid.Nil}
	detail := map[string]any{"principal": p, "joined": out.Joined}
	if !out.Joined {
		out.InvitationId = inv
		detail["invitation"] = inv
	}
	c.audited(ctx, detail)
	return api.AddDirectConversationPerson200JSONResponse(out), nil
}

func (s *Server) LeaveDirectConversation(ctx context.Context, req api.LeaveDirectConversationRequestObject) (api.LeaveDirectConversationResponseObject, error) {
	c, err := s.direct(ctx, req.ConversationId)
	if err != nil {
		return nil, err
	}
	if _, err := q(ctx).ChatDirectLeave(ctx, db.ChatDirectLeaveParams{Conversation: c.row.ID, At: s.now()}); err != nil {
		return nil, directRefused(err, "conversation_id", "You can't leave this conversation with this credential.")
	}
	c.audited(ctx, nil)
	return api.LeaveDirectConversation204Response{}, nil
}

func (s *Server) ListDirectInvitations(ctx context.Context, _ api.ListDirectInvitationsRequestObject) (api.ListDirectInvitationsResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	rows, err := q(ctx).ChatDirectInvitations(ctx, s.now())
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for _, r := range rows {
		who.add(&r.InviterID)
		for i := range r.Members {
			who.add(&r.Members[i])
		}
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListDirectInvitations200JSONResponse{Items: []api.DirectInvitation{}}
	for _, r := range rows {
		d := api.DirectInvitation{Id: r.ID, ConversationId: r.ConversationID, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
			People: make([]api.PrincipalRef, 0, len(r.Members))}
		if r.InviterID != uuid.Nil {
			d.Inviter = refOf(names, &r.InviterID)
		}
		for i := range r.Members {
			d.People = append(d.People, refOf(names, &r.Members[i]))
		}
		out.Items = append(out.Items, d)
	}
	return out, nil
}

// invitationAudited names the invitation's conversation, as conv.audited
// does for one the caller reads.
func invitationAudited(ctx context.Context, conversation uuid.UUID, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "conversation:" + conversation.String()
	detail["kind"] = "direct"
	st.detail = detail
}

func (s *Server) AnswerDirectInvitation(ctx context.Context, req api.AnswerDirectInvitationRequestObject) (api.AnswerDirectInvitationResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	r, err := q(ctx).ChatDirectAnswer(ctx, db.ChatDirectAnswerParams{ID: req.InvitationId, Accept: req.Body.Accept, At: s.now()})
	if err != nil {
		return nil, directRefused(err, "accept", "You can't join this conversation.")
	}
	invitationAudited(ctx, r.ConversationID, map[string]any{"invitation": r.ID, "accepted": req.Body.Accept})
	return api.AnswerDirectInvitation200JSONResponse{Joined: r.State == "accepted"}, nil
}

func (s *Server) WithdrawDirectInvitation(ctx context.Context, req api.WithdrawDirectInvitationRequestObject) (api.WithdrawDirectInvitationResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	r, err := q(ctx).ChatDirectWithdraw(ctx, db.ChatDirectWithdrawParams{ID: req.InvitationId, At: s.now()})
	if err != nil {
		return nil, directRefused(err, "invitation_id", "You can't withdraw this invitation.")
	}
	invitationAudited(ctx, r.ConversationID, map[string]any{"invitation": r.ID, "principal": r.InviteeID})
	return api.WithdrawDirectInvitation204Response{}, nil
}

// directPeople fills in a direct conversation's people and, for its
// members, its pending invitations.
func (s *Server) directPeople(ctx context.Context, out *api.Conversation) error {
	ms, err := q(ctx).ChatDirectMembers(ctx, []uuid.UUID{out.Id})
	if err != nil {
		return internalError(err)
	}
	ps, err := q(ctx).ChatDirectPending(ctx, db.ChatDirectPendingParams{Conversation: out.Id, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	who := idSet{}
	for i := range ms {
		who.add(&ms[i].PrincipalID)
	}
	for i := range ps {
		who.add(&ps[i].InviteeID, &ps[i].InviterID)
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return internalError(err)
	}
	out.People = make([]api.PrincipalRef, 0, len(ms))
	for i := range ms {
		out.People = append(out.People, refOf(names, &ms[i].PrincipalID))
	}
	out.Invitations = make([]api.ConversationInvitation, 0, len(ps))
	for i, p := range ps {
		ci := api.ConversationInvitation{Id: p.ID, Invitee: refOf(names, &ps[i].InviteeID), CreatedAt: p.CreatedAt, ExpiresAt: p.ExpiresAt}
		if p.InviterID != uuid.Nil {
			ci.Inviter = refOf(names, &ps[i].InviterID)
		}
		out.Invitations = append(out.Invitations, ci)
	}
	return nil
}

// directPeopleOf fills in the people of the direct conversations among
// items, for the chat list: a direct conversation is named by them.
func directPeopleOf(ctx context.Context, items []api.Conversation) error {
	var ids []uuid.UUID
	for _, c := range items {
		if c.Kind == api.ConversationKindDirect {
			ids = append(ids, c.Id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	ms, err := q(ctx).ChatDirectMembers(ctx, ids)
	if err != nil {
		return internalError(err)
	}
	who := idSet{}
	for i := range ms {
		who.add(&ms[i].PrincipalID)
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return internalError(err)
	}
	for i := range items {
		if items[i].Kind != api.ConversationKindDirect {
			continue
		}
		items[i].People = []api.PrincipalRef{}
		for j := range ms {
			if ms[j].ConversationID == items[i].Id {
				items[i].People = append(items[i].People, refOf(names, &ms[j].PrincipalID))
			}
		}
	}
	return nil
}

// --- blocking ---

func (s *Server) ListChatBlocks(ctx context.Context, _ api.ListChatBlocksRequestObject) (api.ListChatBlocksResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	rows, err := q(ctx).ChatBlocks(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	who := idSet{}
	for i := range rows {
		who.add(&rows[i].BlockedID)
	}
	names, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ListChatBlocks200JSONResponse{Items: []api.ChatBlock{}}
	for i, r := range rows {
		out.Items = append(out.Items, api.ChatBlock{User: refOf(names, &rows[i].BlockedID), CreatedAt: r.CreatedAt})
	}
	return out, nil
}

func blockAudited(ctx context.Context, login string, p uuid.UUID, changed bool) {
	st := stateFrom(ctx)
	st.resource = "user:" + login
	st.detail = map[string]any{"principal": p, "changed": changed}
}

func (s *Server) BlockUser(ctx context.Context, req api.BlockUserRequestObject) (api.BlockUserResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	p, err := person(ctx, "login", req.Login)
	if err != nil {
		return nil, err
	}
	if p.String() == principalFrom(ctx).ID {
		return nil, invalid("login", "You can't block yourself.")
	}
	added, err := q(ctx).ChatBlock(ctx, db.ChatBlockParams{Principal: p, At: s.now()})
	if store.IsCode(err, "P0002") {
		return nil, problem(http.StatusNotFound, "not_found", "Only a person of your enterprise can be blocked.")
	}
	if err != nil {
		return nil, directRefused(err, "login", "You can't block people with this credential.")
	}
	blockAudited(ctx, req.Login, p, added)
	return api.BlockUser204Response{}, nil
}

func (s *Server) UnblockUser(ctx context.Context, req api.UnblockUserRequestObject) (api.UnblockUserResponseObject, error) {
	if err := signedIn(ctx); err != nil {
		return nil, err
	}
	p, err := person(ctx, "login", req.Login)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).ChatUnblock(ctx, p)
	if err != nil {
		return nil, directRefused(err, "login", "You can't unblock people with this credential.")
	}
	blockAudited(ctx, req.Login, p, was)
	return api.UnblockUser204Response{}, nil
}
