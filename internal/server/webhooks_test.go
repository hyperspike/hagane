package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

type received struct {
	path   string
	header http.Header
	body   []byte
}

// receiver is a TLS endpoint that records deliveries; /fail answers 500
// until failing is cleared, and /argo takes only pushes, as Argo CD does.
type receiver struct {
	*httptest.Server
	mu      sync.Mutex
	got     []received
	failing atomic.Bool
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.failing.Store(true)
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, received{req.URL.Path, req.Header.Clone(), b})
		r.mu.Unlock()
		if req.URL.Path == "/fail" && r.failing.Load() {
			http.Error(w, "down for maintenance", http.StatusInternalServerError)
		}
		if ev := req.Header.Get("X-Gogs-Event"); req.URL.Path == "/argo" && ev != "push" {
			http.Error(w, "Webhook processing failed: "+ev, http.StatusBadRequest)
		}
	}))
	t.Cleanup(r.Close)
	return r
}

// take is what path received since the last take.
func (r *receiver) take(path string) []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out, rest []received
	for _, g := range r.got {
		if g.path == path {
			out = append(out, g)
		} else {
			rest = append(rest, g)
		}
	}
	r.got = rest
	return out
}

// TestWebhooks: repo and org hooks, who may manage them, fan-out by event
// pattern and by what the hook's creator may read, signatures, retries
// to a dead letter, redelivery, rotation, deactivation and deletion.
func TestWebhooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	rcv := newReceiver(t)
	now := fixture.Now
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, Now: func() time.Time { return now }})
	tick := func(want int) {
		t.Helper()
		n, err := w.Tick(ctx)
		if err != nil || n != want {
			t.Fatalf("tick: sent %d, %v; want %d", n, err, want)
		}
	}

	// Before any hook: not delivered later.
	_, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bug", Color: "#d73a4a"})
	if err != nil {
		t.Fatal(err)
	}

	rh, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/repo",
		Events: []string{"issue.opened", "issue.*", "issue.opened"}})
	want(t, "alice hooks widgets", rh, err, 201)
	repoHook := *rh.JSON201
	if !strings.HasPrefix(*repoHook.Secret, "whsec_") || !repoHook.Active || repoHook.CreatedBy.Login != "alice" ||
		len(repoHook.Events) != 2 || repoHook.Events[0] != "issue.*" {
		t.Fatalf("hook %+v", repoHook)
	}
	if a := h.srv.Last(t); a.Event != "webhook.created" || a.Resource != "webhook:"+repoHook.Id.String() {
		t.Fatalf("audit %+v", a)
	}
	var detail string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT detail::text FROM audit_log ORDER BY seq DESC LIMIT 1`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(detail, "whsec_") {
		t.Fatalf("the secret is in the audit log: %s", detail)
	}
	g, err := alice.GetRepoWebhookWithResponse(ctx, "acme", "widgets", repoHook.Id)
	want(t, "get", g, err, 200)
	if g.JSON200.Secret != nil {
		t.Fatal("the secret is shown again")
	}
	orgSecret := "sixteen-chars-or-more"
	oh, err := alice.CreateOrgWebhookWithResponse(ctx, "acme", client.CreateWebhook{Url: rcv.URL + "/org",
		Events: []string{"issue_comment.created"}, Secret: &orgSecret})
	want(t, "alice hooks the org", oh, err, 201)
	orgHook := *oh.JSON201

	// Who may manage them.
	for what, c := range map[string]struct {
		c      *client.ClientWithResponses
		status int
	}{"bob (write)": {bob, 403}, "dave (no access)": {dave, 404}, "bob's agent (admin)": {h.as(fixture.TokenAgentBob), 403}} {
		r, err := c.c.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL, Events: []string{"*"}})
		want(t, what, r, err, c.status)
	}
	l, err := bob.ListRepoWebhooksWithResponse(ctx, "acme", "widgets", nil)
	want(t, "bob lists", l, err, 403)
	ol, err := dave.ListOrgWebhooksWithResponse(ctx, "acme", nil)
	want(t, "dave (member) lists the org's", ol, err, 403)
	ol, err = carol.ListOrgWebhooksWithResponse(ctx, "acme", nil)
	want(t, "carol (another enterprise)", ol, err, 403)
	for what, b := range map[string]client.CreateWebhook{
		"http":           {Url: "http://example.com/hook", Events: []string{"*"}},
		"userinfo":       {Url: "https://u:p@example.com/hook", Events: []string{"*"}},
		"a bad pattern":  {Url: "https://example.com/hook", Events: []string{"Issue.Opened"}},
		"no events":      {Url: "https://example.com/hook", Events: []string{}},
		"a short secret": {Url: "https://example.com/hook", Events: []string{"*"}, Secret: ptr("short")},
	} {
		r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", b)
		want(t, what, r, err, 400)
	}
	l, err = alice.ListRepoWebhooksWithResponse(ctx, "acme", "widgets", nil)
	want(t, "alice lists", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("hooks %+v", l.JSON200.Items)
	}

	// Events: the repo hook takes issue.* on widgets, the org hook
	// comments on every repo in acme, carol's on public site included.
	wi, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "It breaks"})
	want(t, "bob opens one", wi, err, 201)
	_, err = bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", 1, client.IssueCommentBody{Body: "on widgets"})
	if err != nil {
		t.Fatal(err)
	}
	si, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Typo"})
	want(t, "dave opens one on site", si, err, 201)
	c, err := carol.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "from elsewhere"})
	want(t, "carol comments on site", c, err, 201)
	tick(3)
	tick(0)
	got := rcv.take("/repo")
	if len(got) != 1 {
		t.Fatalf("the repo hook got %d", len(got))
	}
	r := got[0]
	var ev struct {
		Id, Type   string
		Seq        int64
		Repository struct {
			FullName string `json:"full_name"`
		}
		Actor   struct{ Login string }
		Payload map[string]any
	}
	if err := json.Unmarshal(r.body, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "issue.opened" || ev.Repository.FullName != "acme/widgets" || ev.Actor.Login != "bob" ||
		ev.Payload["issue"].(map[string]any)["title"] != "It breaks" {
		t.Fatalf("event %s", r.body)
	}
	hd := r.header
	if hd.Get("webhook-id") != ev.Id || hd.Get("X-Hagane-Event") != "issue.opened" || hd.Get("X-Hagane-Delivery") == "" {
		t.Fatalf("headers %v", hd)
	}
	if s := webhook.Sign(*repoHook.Secret, ev.Id, hd.Get("webhook-timestamp"), r.body); hd.Get("webhook-signature") != s {
		t.Fatalf("signature %q, want %q", hd.Get("webhook-signature"), s)
	}
	if s := webhook.HubSignature(*repoHook.Secret, r.body); hd.Get("X-Hub-Signature-256") != s {
		t.Fatalf("hub signature %q, want %q", hd.Get("X-Hub-Signature-256"), s)
	}
	got = rcv.take("/org")
	if len(got) != 2 || !strings.Contains(string(got[0].body)+string(got[1].body), `"full_name":"acme/site"`) {
		t.Fatalf("the org hook got %d", len(got))
	}
	if s := webhook.HubSignature(orgSecret, got[0].body); got[0].header.Get("X-Hub-Signature-256") != s {
		t.Fatal("the org hook's signature")
	}

	// A hook is delivered only what its creator may read: give the org
	// hook to dave, who can't see widgets.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE webhooks SET created_by = $1 WHERE id = $2`, fixture.Dave, orgHook.Id); err != nil {
		t.Fatal(err)
	}
	_, _ = bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", 1, client.IssueCommentBody{Body: "private"})
	_, _ = carol.CreateIssueCommentWithResponse(ctx, "acme", "site", 1, client.IssueCommentBody{Body: "public"})
	tick(1)
	if got := rcv.take("/org"); len(got) != 1 || !strings.Contains(string(got[0].body), "acme/site") {
		t.Fatalf("dave's org hook got %d", len(got))
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE webhooks SET created_by = $1 WHERE id = $2`, fixture.Alice, orgHook.Id); err != nil {
		t.Fatal(err)
	}

	// Failures retry with backoff, then fail for good; redelivery revives.
	fh, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/fail",
		Events: []string{"issue.edited"}})
	want(t, "a failing hook", fh, err, 201)
	failHook := fh.JSON201.Id
	_, err = bob.UpdateIssueWithResponse(ctx, "acme", "widgets", 1, client.UpdateIssue{Body: ptr("more")})
	if err != nil {
		t.Fatal(err)
	}
	tick(2) // the repo hook's issue.edited, and the failing one's
	if got := rcv.take("/repo"); len(got) != 1 || got[0].header.Get("X-Hagane-Event") != "issue.edited" {
		t.Fatalf("the repo hook got %d", len(got))
	}
	deliveries := func() []client.WebhookDelivery {
		t.Helper()
		d, err := alice.ListRepoWebhookDeliveriesWithResponse(ctx, "acme", "widgets", failHook, nil)
		want(t, "deliveries", d, err, 200)
		return d.JSON200.Items
	}
	d := deliveries()
	if len(d) != 1 || d[0].State != client.DeliveryPending || d[0].Attempts != 1 || *d[0].LastStatus != 500 ||
		!d[0].NextAttemptAt.Equal(now.Add(10*time.Second)) || d[0].LastError == nil || !strings.Contains(*d[0].LastError, "down for maintenance") {
		t.Fatalf("after one failure %+v", d)
	}
	tick(0) // not yet due
	for range webhook.Backoff {
		now = now.Add(13 * time.Hour)
		tick(1)
	}
	d = deliveries()
	if d[0].State != client.DeliveryFailed || d[0].Attempts != 8 || d[0].NextAttemptAt != nil {
		t.Fatalf("after the last retry %+v", d[0])
	}
	if n := len(rcv.take("/fail")); n != 8 {
		t.Fatalf("%d attempts reached the receiver", n)
	}
	tick(0)
	rd, err := bob.RedeliverRepoWebhookDeliveryWithResponse(ctx, "acme", "widgets", failHook, d[0].Id)
	want(t, "bob redelivers", rd, err, 403)
	rcv.failing.Store(false)
	rd, err = alice.RedeliverRepoWebhookDeliveryWithResponse(ctx, "acme", "widgets", failHook, d[0].Id)
	want(t, "alice redelivers", rd, err, 200)
	if rd.JSON200.State != client.DeliveryPending || rd.JSON200.Attempts != 0 {
		t.Fatalf("redelivered %+v", rd.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "webhook.redelivered" {
		t.Fatalf("audit %+v", a)
	}
	now = now.Add(time.Hour) // the server's clock queued it at fixture.Now
	tick(1)
	if d = deliveries(); d[0].State != client.DeliveryDelivered || d[0].DeliveredAt == nil || d[0].Attempts != 1 {
		t.Fatalf("after redelivery %+v", d[0])
	}
	if got := rcv.take("/fail"); len(got) != 1 || got[0].header.Get("webhook-id") != d[0].EventId.String() {
		t.Fatal("the redelivery isn't the same event")
	}
	rd, err = alice.RedeliverRepoWebhookDeliveryWithResponse(ctx, "acme", "widgets", repoHook.Id, d[0].Id)
	want(t, "another hook's delivery", rd, err, 404)
	ro, err := alice.RedeliverOrgWebhookDeliveryWithResponse(ctx, "acme", failHook, d[0].Id)
	want(t, "a repo hook, as the org's", ro, err, 404)

	// Rotation, deactivation, deletion.
	u, err := alice.UpdateRepoWebhookWithResponse(ctx, "acme", "widgets", repoHook.Id, client.UpdateWebhook{RotateSecret: ptr(true)})
	want(t, "rotate", u, err, 200)
	newSecret := *u.JSON200.Secret
	if newSecret == *repoHook.Secret || !strings.HasPrefix(newSecret, "whsec_") {
		t.Fatalf("rotated %q", newSecret)
	}
	u, err = alice.UpdateRepoWebhookWithResponse(ctx, "acme", "widgets", repoHook.Id, client.UpdateWebhook{Active: ptr(false)})
	want(t, "deactivate", u, err, 200)
	if u.JSON200.Active || u.JSON200.Secret != nil {
		t.Fatalf("deactivated %+v", u.JSON200)
	}
	_, _ = bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "While it's off"})
	tick(0)
	u, err = alice.UpdateRepoWebhookWithResponse(ctx, "acme", "widgets", repoHook.Id, client.UpdateWebhook{Active: ptr(true),
		Events: &[]string{"*"}})
	want(t, "reactivate for everything", u, err, 200)
	_, _ = alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "chore", Color: "#cccccc"})
	tick(1)
	got = rcv.take("/repo")
	if len(got) != 1 || got[0].header.Get("X-Hagane-Event") != "label.created" {
		t.Fatalf("after reactivating %d", len(got))
	}
	if got[0].header.Get("X-Hub-Signature-256") != webhook.HubSignature(newSecret, got[0].body) {
		t.Fatal("not signed with the rotated secret")
	}
	rd2, err := alice.ListRepoWebhookDeliveriesWithResponse(ctx, "acme", "widgets", repoHook.Id, &client.ListRepoWebhookDeliveriesParams{Limit: ptr(2)})
	want(t, "the repo hook's deliveries", rd2, err, 200)
	if len(rd2.JSON200.Items) != 2 || rd2.JSON200.Items[0].EventType != "label.created" || rd2.JSON200.NextCursor == nil {
		t.Fatalf("deliveries %+v", rd2.JSON200)
	}
	rd2, err = alice.ListRepoWebhookDeliveriesWithResponse(ctx, "acme", "widgets", repoHook.Id,
		&client.ListRepoWebhookDeliveriesParams{Limit: ptr(2), Cursor: rd2.JSON200.NextCursor})
	want(t, "page 2", rd2, err, 200)
	if len(rd2.JSON200.Items) != 1 || rd2.JSON200.Items[0].EventType != "issue.opened" {
		t.Fatalf("page 2 %+v", rd2.JSON200)
	}
	dl, err := alice.DeleteRepoWebhookWithResponse(ctx, "acme", "widgets", repoHook.Id)
	want(t, "delete", dl, err, 204)
	g, err = alice.GetRepoWebhookWithResponse(ctx, "acme", "widgets", repoHook.Id)
	want(t, "gone", g, err, 404)
	do, err := alice.DeleteOrgWebhookWithResponse(ctx, "acme", failHook)
	want(t, "a repo hook, as the org's", do, err, 404)

	// Pruning keeps 30 days.
	now = now.Add(31 * 24 * time.Hour)
	if n, err := w.Prune(ctx); err != nil || n == 0 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	if d = deliveries(); len(d) != 0 {
		t.Fatalf("after pruning %+v", d)
	}
}
