package server

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/i18n"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/store/db"
)

// TestMailPseudo: written in the pseudo-locale, every email's subject and
// text is the catalogue's (bracketed) and the values put in it, and no
// English of its own.
func TestMailPseudo(t *testing.T) {
	t.Parallel()
	s := &Server{baseURL: "https://h.test", mailLocale: i18n.Pseudo, clock: func() time.Time { return time.Unix(0, 0) }}
	values := []string{"https://h.test", "o1/r1", "o1", "r1", "#c1", "c1", "u1", "u2", "B1", "T1", "42", "high", "R1", "@", "--",
		"/unsubscribe/", "/pulls/", "/issues/", "/settings/notifications", "/settings/security", "/chat/"}
	check := func(name string, m mail.Message) {
		t.Helper()
		for _, part := range []string{m.Subject, m.Text} {
			rest := part
			for inner := regexp.MustCompile(`⟦[^⟦⟧]*⟧`); inner.MatchString(rest); {
				rest = inner.ReplaceAllString(rest, "")
			}
			rest = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}`).ReplaceAllString(rest, "")
			for _, v := range values {
				rest = strings.ReplaceAll(rest, v, "")
			}
			if regexp.MustCompile(`[A-Za-z]{2,}`).MatchString(rest) {
				t.Errorf("%s: English outside the catalogue: %q (from %q)", name, rest, part)
			}
		}
	}
	id := uuid.New()
	for _, r := range []db.EmailTakeRow{
		{Reason: "mention", Event: "issue.comment", Actor: "u1", Part: "comment", Body: "B1"},
		{Reason: "participating", Event: "pull.merged", Actor: "u2"},
		{Reason: "watching", Event: "issue.labeled"},
		{Reason: "review_requested", Event: "pull.review_requested", Actor: "u1"},
	} {
		r.ID, r.Token, r.IssueID, r.Owner, r.Repo, r.Number, r.Kind = id, id, id, "o1", "r1", 42, "pull"
		check("notification "+r.Reason, s.emailMessage([]db.EmailTakeRow{r}))
		r.Kind, r.Title = "issue", "T1"
		check("titled "+r.Reason, s.emailMessage([]db.EmailTakeRow{r}))
	}
	for _, r := range []db.EmailTakeChatRow{
		{Reason: "direct", Actor: "u1", Body: "B1", Kind: "direct"},
		{Reason: "mention", Actor: "u2", Kind: "channel", Name: "c1", Owner: "o1"},
		{Reason: "channel", Kind: "channel", Name: "c1", Owner: "o1"},
	} {
		r.ID, r.Token, r.ConversationID = id, id, id
		check("chat "+r.Reason, s.chatEmailMessage([]db.EmailTakeChatRow{r}))
	}
	for _, reason := range []string{"appeal", "subject", "human", "responsible"} {
		check("security "+reason, s.securityMessage(t.Context(), db.SecurityNoticesDueRow{ID: id, Reason: reason, Severity: "high", RuleID: "R1", AppealLogin: "u1"}))
	}
}
