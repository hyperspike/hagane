package server_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

const (
	idpAcme  = "11111111-9999-4999-8999-999999999999"
	idpOther = "22222222-9999-4999-8999-999999999999"
)

type emailHarness struct {
	inboxHarness
}

// newEmailHarness gives bob and dave addresses, as an OIDC sign-in does;
// alice has none.
func newEmailHarness(t *testing.T) emailHarness {
	h := emailHarness{newInboxHarness(t)}
	h.exec(`INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id) VALUES ($1, $3, 'acme', 'https://a.example', 'x'), ($2, $3, 'other', 'https://b.example', 'x')`,
		idpAcme, idpOther, fixture.EnterpriseAcme)
	h.exec(`INSERT INTO external_identities (provider_id, subject, principal_id, email) VALUES ($1, 'bob', $2, 'bob@example.com'), ($1, 'dave', $3, 'dave@example.com'), ($1, 'alice', $4, '')`,
		idpAcme, fixture.Bob, fixture.Dave, fixture.Alice)
	return h
}

func (h emailHarness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
		h.t.Fatal(err)
	}
}

// sent is what is mailed once after passes.
func (h emailHarness) sent(after time.Duration) []mail.Message {
	h.t.Helper()
	h.notify()
	h.srv.Advance(after)
	if err := h.srv.Emails(ctx); err != nil {
		h.t.Fatal(err)
	}
	return h.srv.Mail.Take()
}

func field(m mail.Message, k string) string {
	for _, f := range m.Header {
		if f[0] == k {
			return f[1]
		}
	}
	return ""
}

func (h emailHarness) content(c client.OrgEmailSettingsContent) {
	h.t.Helper()
	r, err := h.as(fixture.TokenAlice).UpdateOrganizationEmailWithResponse(ctx, "acme", client.OrgEmailSettings{Content: c})
	want(h.t, "org email", r, err, 200)
}

const delay = 2 * time.Minute

// TestEmailLink: by default a message says who, where and why, and nothing
// of the text; it waits two minutes, and gathers what happens meanwhile.
func TestEmailLink(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	n := h.issue(alice, "site", "Zanzibar", "@bob the quokka")
	if got := h.sent(time.Minute); len(got) != 0 {
		t.Fatalf("sent at once: %+v", got)
	}
	h.comment(dave, "site", n, "@bob the wombat")
	got := h.sent(time.Minute)
	if len(got) != 1 {
		t.Fatalf("%d messages, want one: %+v", len(got), got)
	}
	m := got[0]
	link := fmt.Sprintf("%s/acme/site/issues/%d", servertest.BaseURL, n)
	if m.To != "bob@example.com" || m.Subject != fmt.Sprintf("[acme/site] Issue #%d", n) ||
		!strings.Contains(m.Text, "alice mentioned you.\ndave mentioned you.\n") || !strings.Contains(m.Text, link+"\n") ||
		!strings.Contains(m.Text, "because you were mentioned") {
		t.Errorf("message %+v", m)
	}
	for _, w := range []string{"Zanzibar", "quokka", "wombat"} {
		if strings.Contains(fmt.Sprint(m), w) {
			t.Errorf("a link message says %q: %+v", w, m)
		}
	}
	if got := h.sent(time.Hour); len(got) != 0 {
		t.Errorf("sent again: %+v", got)
	}
	// The thread's next message belongs with the first.
	h.comment(alice, "site", n, "@bob")
	next := h.sent(delay)
	if len(next) != 1 || field(next[0], "References") != field(m, "References") || field(next[0], "Message-ID") == field(m, "Message-ID") || next[0].Subject != m.Subject {
		t.Errorf("the next: %+v, after %+v", next, m)
	}
}

// TestEmailFull: an org's owners may have its mail carry the title and the
// text, but never a confidential issue's.
func TestEmailFull(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	r, err := bob.UpdateOrganizationEmailWithResponse(ctx, "acme", client.OrgEmailSettings{Content: client.EmailFull})
	want(t, "bob isn't an owner", r, err, 403)
	h.content(client.EmailFull)
	if a := h.srv.Last(t); a.Event != "org.email.updated" || a.Detail["was"] != "link" || a.Detail["content"] != "full" {
		t.Errorf("audit %+v", a)
	}
	g, err := alice.GetOrganizationEmailWithResponse(ctx, "acme")
	want(t, "get", g, err, 200)
	if g.JSON200.Content != client.EmailFull {
		t.Errorf("content %q", g.JSON200.Content)
	}

	n := h.issue(alice, "widgets", "Zanzibar", "@bob the quokka")
	// What is sent is the text as it is then.
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "widgets", n, client.UpdateIssue{Body: ptr("@bob the wombat")})
	want(t, "edit", u, err, 200)
	got := h.sent(delay)
	if len(got) != 1 || got[0].Subject != fmt.Sprintf("[acme/widgets] Zanzibar (#%d)", n) ||
		!strings.Contains(got[0].Text, "alice mentioned you:\n\n@bob the wombat\n") || strings.Contains(got[0].Text, "quokka") {
		t.Errorf("full: %+v", got)
	}

	c, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Zanzibar", Body: ptr("@bob the quokka"), Confidential: ptr(true)})
	want(t, "confidential", c, err, 201)
	got = h.sent(delay)
	if len(got) != 1 || got[0].Subject != fmt.Sprintf("[acme/widgets] Issue #%d", c.JSON201.Number) || strings.Contains(got[0].Text, "quokka") || strings.Contains(got[0].Text, "Zanzibar") {
		t.Errorf("confidential: %+v", got)
	}
	// Made confidential after it was queued: as if it always was.
	n = h.issue(alice, "widgets", "Zanzibar", "@bob the quokka")
	h.notify()
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "widgets", n, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "make confidential", u, err, 200)
	if got = h.sent(delay); len(got) != 1 || strings.Contains(fmt.Sprint(got), "quokka") || strings.Contains(fmt.Sprint(got), "Zanzibar") {
		t.Errorf("made confidential: %+v", got)
	}
}

// TestEmailDropped: what was read, muted, deleted, or may no longer be read
// isn't sent, nor what goes to nobody.
func TestEmailDropped(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	h.issue(alice, "widgets", "Read", "@bob")
	h.unread(bob)
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("read: %+v", got)
	}
	n := h.issue(alice, "widgets", "Muted", "@bob")
	h.notify()
	h.follow(bob, "widgets", n, client.ThreadMuted)
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("muted: %+v", got)
	}
	n = h.issue(alice, "widgets", "Deleted", "")
	c := h.comment(alice, "widgets", n, "@bob")
	h.notify()
	d, err := alice.DeleteIssueCommentWithResponse(ctx, "acme", "widgets", n, c)
	want(t, "delete", d, err, 204)
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("deleted: %+v", got)
	}
	// Alice's provider gives no address.
	h.comment(bob, "widgets", n, "@alice")
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("no address: %+v", got)
	}
	h.issue(alice, "widgets", "Lost", "@bob")
	h.notify()
	h.exec(`DELETE FROM repo_grants WHERE principal_id = $1`, fixture.Bob)
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("may no longer read: %+v", got)
	}
	var left int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM email_queue`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d left in the queue (%v)", left, err)
	}
}

// TestEmailAddress: SCIM's address before the sign-in's, its primary first,
// and for an org that requires a provider, only that provider's.
func TestEmailAddress(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	to := func(what, addr string) {
		t.Helper()
		h.issue(alice, "site", what, "@bob")
		got := h.sent(delay)
		if addr == "" && len(got) != 0 || addr != "" && (len(got) != 1 || got[0].To != addr) {
			t.Errorf("%s: %+v, want %q", what, got, addr)
		}
	}
	h.exec(`INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, name, emails, created_at, updated_at)
		VALUES ($1, $2, 'bob', 'bob', '{}', '[{"value": "second@example.com"}, {"value": "first@example.com", "primary": true}]', now(), now())`, fixture.Bob, idpAcme)
	to("scim", "first@example.com")
	s, err := bob.GetEmailSettingsWithResponse(ctx)
	want(t, "settings", s, err, 200)
	if s.JSON200.Address != "first@example.com" || !s.JSON200.Enabled {
		t.Errorf("settings %+v", s.JSON200)
	}
	h.issue(alice, "site", "Behind a provider", "@bob")
	h.notify()
	h.exec(`UPDATE orgs SET sso_provider_id = $1 WHERE login = 'acme'`, idpOther)
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("the required provider gives none: %+v", got)
	}
}

func TestEmailPreferences(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	s, err := bob.GetEmailSettingsWithResponse(ctx)
	want(t, "settings", s, err, 200)
	if !slices.Equal(s.JSON200.Reasons, []client.NotificationReason{client.ReasonMention, client.ReasonTeamMention, client.ReasonDirect, client.ReasonReviewRequested, client.ReasonAssigned}) {
		t.Errorf("by default %v", s.JSON200.Reasons)
	}
	// Bob is mentioned, and it stays unread; a later comment is only one he
	// takes part in, which isn't mailed by default.
	n := h.issue(alice, "site", "One", "")
	h.comment(bob, "site", n, "Hi")
	h.comment(alice, "site", n, "@bob")
	if got := h.sent(delay); len(got) != 1 {
		t.Errorf("mentioned: %+v", got)
	}
	h.comment(alice, "site", n, "More")
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("taking part: %+v", got)
	}
	p, err := bob.SetEmailSettingsWithResponse(ctx, client.SetEmailSettings{Reasons: []client.NotificationReason{client.ReasonParticipating}})
	want(t, "set", p, err, 200)
	if a := h.srv.Last(t); a.Event != "user.email.updated" {
		t.Errorf("audit %+v", a)
	}
	h.comment(alice, "site", n, "More")
	if got := h.sent(delay); len(got) != 1 || !strings.Contains(got[0].Text, "alice commented.\n") {
		t.Errorf("taking part, chosen: %+v", got)
	}
	h.comment(alice, "site", n, "@bob")
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("mentioned, not chosen: %+v", got)
	}
	bad, err := bob.SetEmailSettingsWithResponse(ctx, client.SetEmailSettings{Reasons: []client.NotificationReason{"boredom"}})
	want(t, "no such reason", bad, err, 400)
	agent, err := h.as(fixture.TokenAgentBob).GetEmailSettingsWithResponse(ctx)
	want(t, "an agent", agent, err, 403)
}

// TestEmailRetry: a server that is down is tried again, later each time; a
// refused message isn't.
func TestEmailRetry(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice := h.as(fixture.TokenAlice)
	h.issue(alice, "site", "One", "@bob")
	h.notify()
	h.srv.Advance(delay)
	h.srv.Mail.Err = errors.New("down")
	if err := h.srv.Emails(ctx); err == nil {
		t.Error("a failure isn't reported")
	}
	h.srv.Mail.Err = nil
	if got := h.sent(time.Minute); len(got) != 0 {
		t.Errorf("too soon: %+v", got)
	}
	if got := h.sent(4 * time.Minute); len(got) != 1 {
		t.Errorf("later: %+v", got)
	}
	h.issue(alice, "site", "Two", "@bob")
	h.notify()
	h.srv.Mail.Err = fmt.Errorf("%w: 550", mail.ErrRejected)
	if got := h.sent(delay); len(got) != 0 {
		t.Errorf("refused: %+v", got)
	}
	h.srv.Mail.Err = nil
	if got := h.sent(24 * time.Hour); len(got) != 0 {
		t.Errorf("refused, sent anyway: %+v", got)
	}
}

// TestUnsubscribe: opening the link does nothing; posting to it mutes the
// one thread.
func TestUnsubscribe(t *testing.T) {
	t.Parallel()
	h := newEmailHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	n, other := h.issue(alice, "site", "Zanzibar", "@bob"), h.issue(alice, "site", "Two", "")
	got := h.sent(delay)
	if len(got) != 1 || field(got[0], "List-Unsubscribe-Post") != "List-Unsubscribe=One-Click" {
		t.Fatalf("%+v", got)
	}
	link := regexp.MustCompile(`^<` + regexp.QuoteMeta(servertest.BaseURL) + `(/unsubscribe/[0-9a-f-]{36})>$`).FindStringSubmatch(field(got[0], "List-Unsubscribe"))
	if link == nil {
		t.Fatalf("List-Unsubscribe %q", field(got[0], "List-Unsubscribe"))
	}
	ts := httptest.NewServer(h.srv.Unsubscribe())
	defer ts.Close()
	do := func(method, path string, status int) string {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader("List-Unsubscribe=One-Click"))
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		if r.StatusCode != status || r.Header.Get("Referrer-Policy") != "no-referrer" || strings.Contains(string(b), "Zanzibar") {
			t.Errorf("%s %s: %d %v %s", method, path, r.StatusCode, r.Header, b)
		}
		return string(b)
	}
	level := func(n int64) client.IssueSubscriptionStateLevel {
		t.Helper()
		r, err := bob.GetIssueSubscriptionWithResponse(ctx, "acme", "site", n)
		want(t, "subscription", r, err, 200)
		return r.JSON200.Level
	}
	if b := do("GET", link[1], 200); !strings.Contains(b, "<form method=\"post\">") || level(n) == client.ThreadStateMuted {
		t.Errorf("opened: %s, %s", level(n), b)
	}
	do("POST", link[1], 200)
	do("POST", link[1], 200) // again is fine
	if level(n) != client.ThreadStateMuted || level(other) == client.ThreadStateMuted {
		t.Errorf("after: %s, and the other %s", level(n), level(other))
	}
	if a := h.srv.Last(t); a.Event != "user.subscription.updated" || a.Actor != "bob" || a.Detail["via"] != "email" {
		t.Errorf("audit %+v", a)
	}
	do("POST", "/unsubscribe/00000000-0000-4000-8000-000000000000", 404)
	do("POST", "/unsubscribe/x", 404)
}
