package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/i18n"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Chat in the inbox and email (00212, docs/design/chat.md, CH4 part one).
// Chat writes no events: a post, and an edit that changes a message's
// text, queue the message (chat_notify_queue), and the notifications
// worker tells people of it after the outbox. A thread's messages are told
// on its issue's entry; a channel's and a direct conversation's on their
// own.

// maxChannelPage is how many members a channel may have for anyone to page
// it with @channel or @here; beyond it only who manages it may.
const maxChannelPage = 50

// paging is "channel" when texts say @channel, "here" when they say only
// @here, and "" when neither. Those are reserved logins: nobody has them.
func paging(text string) string {
	here := false
	for _, m := range mentionsOf(text) {
		switch {
		case m == "channel":
			return "channel"
		case m == "here":
			here = true
		}
	}
	if here {
		return "here"
	}
	return ""
}

// newPaging is what text pages that old didn't: "" when it pages no more.
func newPaging(old, text string) string {
	now, was := paging(text), paging(old)
	if now == "" || now == was || was == "channel" {
		return ""
	}
	return now
}

// mentionsOf are the logins text names, in lower case.
func mentionsOf(text string) []string {
	people, _ := mentioned("", text)
	return people
}

// pageAllowed refuses a message to channel c that newly pages it when the
// caller may not: an agent never may, and in a channel of more than 50
// members only who manages it.
func pageAllowed(ctx context.Context, c conv, old, text string) error {
	if c.row.Kind != "channel" || newPaging(old, text) == "" {
		return nil
	}
	may, err := q(ctx).ChatMayPage(ctx, c.row.ID)
	if err != nil {
		return internalError(err)
	}
	if !may {
		return problem(http.StatusUnprocessableEntity, "channel_mention",
			fmt.Sprintf("Only who manages a channel of more than %d members uses @channel or @here in it, and an agent never does.", maxChannelPage))
	}
	return nil
}

// chatNotifications tells people of the queued messages until it has
// caught up. Each is told once: hagane_chat_notify_message takes it off
// the queue as it tells.
func (s *Server) chatNotifications(ctx context.Context, qs *db.Queries) error {
	for {
		rows, err := qs.ChatNotifyNext(ctx, 100)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, r := range rows {
			people, teams := mentioned(r.OldBody, r.Body)
			// @here and @channel are pages, not people.
			people = slicesDelete(people, "here", "channel")
			paged := ""
			if r.Kind == "channel" && r.AuthorKind != "agent" {
				paged = newPaging(r.OldBody, r.Body)
			}
			if r.AuthorKind == "agent" {
				teams = []string{} // an agent's team mentions notify no one
			}
			if _, err := qs.ChatNotifyMessage(ctx, db.ChatNotifyMessageParams{Message: r.MessageID, People: people, Teams: teams,
				Paged: paged, Edit: r.OldBody != "", At: s.now()}); err != nil {
				return fmt.Errorf("chat message %s: %w", r.MessageID, err)
			}
		}
	}
}

// slicesDelete is xs without any of drop.
func slicesDelete(xs []string, drop ...string) []string {
	out := xs[:0]
	for _, x := range xs {
		keep := true
		for _, d := range drop {
			if x == d {
				keep = false
			}
		}
		if keep {
			out = append(out, x)
		}
	}
	return out
}

func (s *Server) MuteConversation(ctx context.Context, req api.MuteConversationRequestObject) (api.MuteConversationResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, false)
	if err != nil {
		return nil, err
	}
	if c.row.Kind == "thread" {
		return nil, problem(http.StatusConflict, "thread", "A thread is muted through its issue's subscription.")
	}
	was, err := q(ctx).ChatMute(ctx, db.ChatMuteParams{Conversation: c.row.ID, Muted: req.Body.Muted})
	if store.IsCode(err, "55000") {
		return nil, problem(http.StatusConflict, "not_member", "Only a member mutes a conversation.")
	}
	if err != nil {
		return nil, chatRefused(err)
	}
	c.audited(ctx, map[string]any{"muted": req.Body.Muted, "was": was})
	return api.MuteConversation200JSONResponse{Muted: req.Body.Muted}, nil
}

func (s *Server) ListConversationMentionable(ctx context.Context, req api.ListConversationMentionableRequestObject) (api.ListConversationMentionableResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, false)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ChatMentionable(ctx, db.ChatMentionableParams{Conversation: c.row.ID, Term: req.Params.Q, Lim: 8})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.MentionableList{Items: []api.Mentionable{}}
	for _, r := range rows {
		out.Items = append(out.Items, api.Mentionable{Login: r.Login, Name: r.Name, Kind: api.MentionableKind(r.Kind)})
	}
	return api.ListConversationMentionable200JSONResponse(out), nil
}

// --- email ---

// chatEmails sends the chat mail that is due, as Emails does an issue's.
func (s *Server) chatEmails(ctx context.Context, qs *db.Queries) error {
	for ctx.Err() == nil {
		rows, err := qs.EmailTakeChat(ctx, s.now())
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		if err := s.sendTaken(ctx, qs, s.chatEmailMessage(rows), len(rows), func(i int) uuid.UUID { return rows[i].ID }); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// chatEmailMessage is one message for rows, one person's of one channel or
// direct conversation, oldest first. Texts are empty unless they may be
// sent.
func (s *Server) chatEmailMessage(rows []db.EmailTakeChatRow) mail.Message {
	loc := s.mailLocale
	r := rows[0]
	link := s.baseURL + "/chat/" + r.ConversationID.String()
	unsubscribe := s.baseURL + "/unsubscribe/" + r.Token.String()
	where, subject := i18n.T(loc, "email.chat.direct.where", nil), i18n.T(loc, "email.chat.direct", nil)
	here := i18n.T(loc, "email.chat.direct.link", nil)
	if r.Kind == "channel" {
		args := i18n.Args{"name": r.Name, "org": r.Owner}
		where, here = i18n.T(loc, "email.chat.channel.where", args), i18n.T(loc, "email.chat.channel.link", args)
		subject = fmt.Sprintf("[%s] #%s", r.Owner, r.Name)
	}
	var b strings.Builder
	why, last := r.Reason, ""
	for _, x := range rows {
		if rank(x.Reason) < rank(why) {
			why = x.Reason
		}
		who := x.Actor
		if who == "" {
			who = i18n.T(loc, "email.someone", nil)
		}
		did := i18n.T(loc, "email.chat.wrote", i18n.Args{"who": who})
		if x.Reason == "mention" {
			did = i18n.T(loc, "email.chat.mentioned", i18n.Args{"who": who})
		}
		if x.Body != "" {
			fmt.Fprintf(&b, "%s\n\n%s\n\n", i18n.T(loc, "email.said", i18n.Args{"did": did}), clip(strings.TrimSpace(x.Body), maxEmailText))
			last = ""
		} else if did != last {
			fmt.Fprintf(&b, "%s\n", i18n.T(loc, "email.chat.done", i18n.Args{"did": did, "where": where}))
			last = did
		}
	}
	fmt.Fprintf(&b, "\n%s\n%s\n", here, link)
	b.WriteString(s.emailFooter(loc, why, unsubscribe))

	host := "hagane.invalid"
	if u, err := url.Parse(s.baseURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	thread := fmt.Sprintf("<conversation.%s@%s>", r.ConversationID, host)
	list := fmt.Sprintf("<direct.%s>", host)
	if r.Kind == "channel" {
		list = fmt.Sprintf("<%s.%s.%s>", strings.ToLower(r.Name), strings.ToLower(r.Owner), host)
	}
	return mail.Message{To: r.Address, Subject: subject, Date: s.now(), Text: b.String(), Header: [][2]string{
		{"Message-ID", fmt.Sprintf("<%s@%s>", r.ID, host)},
		{"In-Reply-To", thread},
		{"References", thread},
		{"List-ID", list},
		{"List-Unsubscribe", "<" + unsubscribe + ">"},
		{"List-Unsubscribe-Post", "List-Unsubscribe=One-Click"},
		{"Auto-Submitted", "auto-generated"},
		{"X-Hagane-Reason", why},
	}}
}
