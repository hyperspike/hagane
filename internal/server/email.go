package server

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/i18n"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Email (00107, docs/design/collaboration.md §6): the inbox's threads, for
// those who want them mailed. hagane_email_take decides who gets what, just
// before it's sent.

// maxEmailText is the most of one text a message carries, in bytes.
const maxEmailText = 20_000

// RunEmails sends what is due until ctx ends, every interval.
func (s *Server) RunEmails(ctx context.Context, every time.Duration) {
	for {
		if err := metrics.Run(ctx, "emails", s.Emails); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("email", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Emails sends every message that is due. One the mail server refuses for
// good is dropped; when sending fails otherwise it stops, and what it took
// is tried again later (hagane_email_take put it off). Without a mail
// server it empties the queue.
func (s *Server) Emails(ctx context.Context) error {
	qs := s.store.Queries()
	if s.mail == nil {
		if _, err := s.leader(ctx, "email.security", func(ctx context.Context) error { return s.securityEmails(ctx, qs) }); err != nil {
			return err
		}
		return qs.EmailDiscard(ctx)
	}
	defer s.mail.Close()
	// One replica at a time, so that none is mailed twice.
	if _, err := s.leader(ctx, "email.security", func(ctx context.Context) error { return s.securityEmails(ctx, qs) }); err != nil {
		return err
	}
	for ctx.Err() == nil {
		rows, err := qs.EmailTake(ctx, s.now())
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			// Then chat's (CH4).
			return s.chatEmails(ctx, qs)
		}
		if err := s.sendTaken(ctx, qs, s.emailMessage(rows), len(rows), func(i int) uuid.UUID { return rows[i].ID }); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// sendTaken sends msg, made of n taken rows whose ids id gives, and
// removes them once it's sent or refused for good.
func (s *Server) sendTaken(ctx context.Context, qs *db.Queries, msg mail.Message, n int, id func(int) uuid.UUID) error {
	err := s.mail.Send(ctx, msg)
	if errors.Is(err, mail.ErrRejected) {
		slog.Warn("email: a message was refused, and is dropped", "err", err)
	} else if err != nil {
		return err
	}
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = id(i)
	}
	// Sent: say so even if we're stopping.
	return qs.EmailDone(context.WithoutCancel(ctx), ids)
}

// emailDid is what happened, said with who did it.
func emailDid(loc string, r db.EmailTakeRow) string {
	who := r.Actor
	if who == "" {
		who = i18n.T(loc, "email.someone", nil)
	}
	key := "updated"
	_, verb, _ := strings.Cut(r.Event, ".")
	switch reason := api.NotificationReason(r.Reason); {
	case reason == api.ReasonMention, reason == api.ReasonTeamMention, reason == api.ReasonReviewRequested, reason == api.ReasonAssigned:
		key = string(reason)
	case r.Part == "review", r.Part == "chat":
		key = r.Part
	case r.Part != "":
		key = "comment"
	case verb == "opened", verb == "closed", verb == "reopened", verb == "merged", verb == "edited":
		key = verb
	}
	return i18n.T(loc, "email.did."+key, i18n.Args{"who": who})
}

// emailMessage is one message for rows, which are one person's of one
// thread, oldest first. Its title and texts are empty unless they may be
// sent.
func (s *Server) emailMessage(rows []db.EmailTakeRow) mail.Message {
	loc := s.mailLocale
	r := rows[0]
	kind, tab := "issue", "issues"
	if r.Kind == "pull" {
		kind, tab = "pull", "pulls"
	}
	where := r.Owner + "/" + r.Repo
	link := fmt.Sprintf("%s/%s/%s/%s/%d", s.baseURL, url.PathEscape(r.Owner), url.PathEscape(r.Repo), tab, r.Number)
	unsubscribe := s.baseURL + "/unsubscribe/" + r.Token.String()

	// The subject is the same for all of a thread's messages: some clients
	// group by it.
	subject := i18n.T(loc, "email."+kind+".subject", i18n.Args{"where": where, "number": r.Number})
	var b strings.Builder
	if r.Title != "" {
		subject = i18n.T(loc, "email.thread.subject", i18n.Args{"where": where, "title": r.Title, "number": r.Number})
		fmt.Fprintf(&b, "%s\n\n", r.Title)
	}
	why := rows[0].Reason
	last := ""
	for _, x := range rows {
		if rank(x.Reason) < rank(why) {
			why = x.Reason
		}
		did := emailDid(loc, x)
		if x.Body != "" {
			fmt.Fprintf(&b, "%s\n\n%s\n\n", i18n.T(loc, "email.said", i18n.Args{"did": did}), clip(strings.TrimSpace(x.Body), maxEmailText))
			last = ""
		} else if did != last {
			fmt.Fprintf(&b, "%s\n", i18n.T(loc, "email.done", i18n.Args{"did": did}))
			last = did
		}
	}
	fmt.Fprintf(&b, "\n%s\n%s\n", i18n.T(loc, "email."+kind+".link", i18n.Args{"where": where, "number": r.Number}), link)
	b.WriteString(s.emailFooter(loc, why, unsubscribe))

	host := "hagane.invalid"
	if u, err := url.Parse(s.baseURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	thread := fmt.Sprintf("<thread.%s@%s>", r.IssueID, host)
	return mail.Message{To: r.Address, Subject: subject, Date: s.now(), Text: b.String(), Header: [][2]string{
		// The same when it's sent again, so a client can drop the copy.
		{"Message-ID", fmt.Sprintf("<%s@%s>", r.ID, host)},
		{"In-Reply-To", thread},
		{"References", thread},
		{"List-ID", fmt.Sprintf("<%s.%s.%s>", strings.ToLower(r.Repo), strings.ToLower(r.Owner), host)},
		{"List-Unsubscribe", "<" + unsubscribe + ">"},
		{"List-Unsubscribe-Post", "List-Unsubscribe=One-Click"},
		{"Auto-Submitted", "auto-generated"},
		{"X-Hagane-Reason", why},
	}}
}

// emailFooter is a notification's signature: why it was sent, and how to
// mute the thread or choose what is mailed.
func (s *Server) emailFooter(loc, why, unsubscribe string) string {
	return "\n-- \n" + i18n.T(loc, "email.footer", i18n.Args{"why": i18n.T(loc, "email.why."+why, nil), "mute": unsubscribe,
		"settings": s.baseURL + "/settings/notifications"}) + "\n"
}

// emailReasons are all the reasons, the most personal first.
// here is never mailed, so it isn't one.
var emailReasons = []api.NotificationReason{api.ReasonMention, api.ReasonTeamMention, api.ReasonDirect, api.ReasonReviewRequested,
	api.ReasonAssigned, api.ReasonChannel, api.ReasonAuthor, api.ReasonParticipating, api.ReasonSubscribed, api.ReasonWatching}

func rank(reason string) int { return slices.Index(emailReasons, api.NotificationReason(reason)) }

// clip is s, cut between runes when it's over n bytes.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// --- the unsubscribe link ---

var unsubscribePage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>{{.Title}} · Hagane</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem}button{font:inherit;padding:.4rem 1rem}</style>
</head>
<body>
<h1>{{.Title}}</h1>
<p>{{.Text}}</p>
{{if .Ask}}<form method="post"><button type="submit">Mute this conversation</button></form>
{{end}}</body>
</html>
`))

// Unsubscribe serves /unsubscribe/{token}, the link in a message that mutes
// its thread. Opening it asks first, since mail scanners open links; a mail
// client's one-click unsubscribe (RFC 8058) posts to it. It needs no
// sign-in, and says nothing of the thread.
func (s *Server) Unsubscribe() http.Handler {
	type page struct {
		Title, Text string
		Ask         bool
	}
	show := func(w http.ResponseWriter, code int, p page) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		_ = unsubscribePage.Execute(w, p)
	}
	gone := page{Title: "This link doesn't work", Text: "It may be cut short, or its conversation may be gone."}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /unsubscribe/{token}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := uuid.Parse(r.PathValue("token")); err != nil {
			show(w, http.StatusNotFound, gone)
			return
		}
		show(w, http.StatusOK, page{Title: "Mute this conversation?", Ask: true,
			Text: "You won't be notified of it again, by email or in your inbox. You can undo this on its page."})
	})
	mux.HandleFunc("POST /unsubscribe/{token}", func(w http.ResponseWriter, r *http.Request) {
		tok, err := uuid.Parse(r.PathValue("token"))
		if err != nil {
			show(w, http.StatusNotFound, gone)
			return
		}
		ok, err := s.store.Queries().EmailUnsubscribe(r.Context(), db.EmailUnsubscribeParams{Token: tok,
			SourceIp: sourceIP(r), UserAgent: r.UserAgent(), At: s.now()})
		switch {
		case err != nil:
			slog.Error("email: unsubscribe", "err", err)
			show(w, http.StatusInternalServerError, page{Title: "That didn't work", Text: "Try again in a moment."})
		case !ok:
			show(w, http.StatusNotFound, gone)
		default:
			show(w, http.StatusOK, page{Title: "Muted", Text: "You won't be notified of this conversation again. You can undo this on its page."})
		}
	})
	return mux
}

// --- settings ---

func (s *Server) emailSettings(ctx context.Context) (api.EmailSettings, error) {
	if err := subscriber(ctx); err != nil {
		return api.EmailSettings{}, err
	}
	r, err := q(ctx).MyEmail(ctx)
	if err != nil {
		return api.EmailSettings{}, internalError(err)
	}
	out := api.EmailSettings{Enabled: s.mail != nil, Address: r.Address, Reasons: []api.NotificationReason{}}
	for _, x := range emailReasons {
		if slices.Contains(r.Reasons, string(x)) {
			out.Reasons = append(out.Reasons, x)
		}
	}
	return out, nil
}

func (s *Server) GetEmailSettings(ctx context.Context, _ api.GetEmailSettingsRequestObject) (api.GetEmailSettingsResponseObject, error) {
	out, err := s.emailSettings(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetEmailSettings200JSONResponse(out), nil
}

func (s *Server) SetEmailSettings(ctx context.Context, req api.SetEmailSettingsRequestObject) (api.SetEmailSettingsResponseObject, error) {
	if err := subscriber(ctx); err != nil {
		return nil, err
	}
	reasons := []string{}
	for _, x := range req.Body.Reasons {
		if !slices.Contains(emailReasons, x) {
			return nil, invalid("reasons", "a reason a notification can have")
		}
		if !slices.Contains(reasons, string(x)) {
			reasons = append(reasons, string(x))
		}
	}
	if err := q(ctx).SetEmailReasons(ctx, reasons); err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).detail = map[string]any{"reasons": reasons}
	out, err := s.emailSettings(ctx)
	if err != nil {
		return nil, err
	}
	return api.SetEmailSettings200JSONResponse(out), nil
}

func (s *Server) GetOrganizationEmail(ctx context.Context, req api.GetOrganizationEmailRequestObject) (api.GetOrganizationEmailResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	c, err := q(ctx).OrgEmailContent(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrganizationEmail200JSONResponse{Content: api.OrgEmailSettingsContent(c)}, nil
}

func (s *Server) UpdateOrganizationEmail(ctx context.Context, req api.UpdateOrganizationEmailRequestObject) (api.UpdateOrganizationEmailResponseObject, error) {
	c := req.Body.Content
	if c != api.EmailLink && c != api.EmailFull {
		return nil, invalid("content", "link or full")
	}
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	was, err := q(ctx).SetOrgEmailContent(ctx, db.SetOrgEmailContentParams{OrgID: a.OrgID, Content: string(c)})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + req.Org
	st.detail = map[string]any{"org": req.Org, "content": c, "was": was}
	return api.UpdateOrganizationEmail200JSONResponse{Content: c}, nil
}

// --- security notices ---

// securityEmails mails the security notices that are due (high and
// critical findings, and appeals: security-signals.md §5.3), one message
// each, saying only what happened and where to look: what was seen stays
// on the forge. Without a mail server they're marked sent unsent.
func (s *Server) securityEmails(ctx context.Context, qs *db.Queries) error {
	for ctx.Err() == nil {
		rows, err := qs.SecurityNoticesDue(ctx, 50)
		if err != nil || len(rows) == 0 {
			return err
		}
		ids := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			if s.mail != nil && r.Address != "" {
				err := s.mail.Send(ctx, s.securityMessage(ctx, r))
				if errors.Is(err, mail.ErrRejected) {
					slog.Warn("email: a security notice was refused, and is dropped", "err", err)
				} else if err != nil {
					if len(ids) > 0 {
						_ = qs.SecurityNoticesSent(context.WithoutCancel(ctx), ids)
					}
					return err
				}
			}
			ids = append(ids, r.ID)
		}
		if err := qs.SecurityNoticesSent(context.WithoutCancel(ctx), ids); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Server) securityMessage(ctx context.Context, r db.SecurityNoticesDueRow) mail.Message {
	loc := s.mailLocale
	link := s.baseURL + "/settings/security"
	key := "other"
	switch r.Reason {
	case "appeal", "subject", "human", "impersonation":
		key = r.Reason
	case "passkey":
		key = "passkey." + r.PasskeyEvent
		switch r.PasskeyEvent {
		case "approval":
			link = s.baseURL + "/settings/passkeys#approvals"
		case "local_inactive", "local_reset_owner":
			// The enterprise's local accounts, where owners act on them.
			slug, err := s.store.Queries().SecurityNoticeEnterprise(ctx, r.ID)
			if err == nil && slug != "" {
				link = s.baseURL + "/enterprises/" + url.PathEscape(slug) + "/settings/local-accounts"
			} else {
				link = s.baseURL + "/settings/passkeys"
			}
		default:
			link = s.baseURL + "/settings/passkeys"
		}
	}
	args := i18n.Args{"login": r.AppealLogin, "severity": r.Severity, "rule": r.RuleID, "actor": r.ActorLogin}
	subject, what := i18n.T(loc, "email.security."+key+".subject", args), i18n.T(loc, "email.security."+key, args)
	host := "hagane.invalid"
	if u, err := url.Parse(s.baseURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	text := fmt.Sprintf("%s\n\n%s\n\n-- \n%s\n", what, i18n.T(loc, "email.security.see", i18n.Args{"link": link}), i18n.T(loc, "email.security.footer", nil))
	return mail.Message{To: r.Address, Subject: subject, Date: s.now(), Text: text, Header: [][2]string{
		{"Message-ID", fmt.Sprintf("<security.%s@%s>", r.ID, host)},
		{"Auto-Submitted", "auto-generated"},
		{"X-Hagane-Reason", "security-" + r.Reason},
	}}
}
