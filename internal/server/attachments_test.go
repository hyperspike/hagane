package server_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

const pngBytes = "\x89PNG\r\n\x1a\n not much of a picture"

type attachHarness struct {
	*harness
	t *testing.T
}

func (h attachHarness) upload(c *client.ClientWithResponses, repo, name, body string, code int) client.Attachment {
	h.t.Helper()
	r, err := c.CreateAttachmentWithBodyWithResponse(ctx, "acme", repo, &client.CreateAttachmentParams{Name: name}, "application/octet-stream", strings.NewReader(body))
	want(h.t, "upload "+name, r, err, code)
	if code != 201 {
		return client.Attachment{}
	}
	return *r.JSON201
}

// get is the status and headers of a download by token.
func (h attachHarness) get(token, repo string, id uuid.UUID, etag string) (int, http.Header, string) {
	h.t.Helper()
	req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/api/v1/repos/acme/"+repo+"/attachments/"+id.String(), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

// reads checks who can download it.
func (h attachHarness) reads(when, repo string, id uuid.UUID, wants map[string]bool) {
	h.t.Helper()
	for token, can := range wants {
		code, _, _ := h.get(token, repo, id, "")
		if want := map[bool]int{true: 200, false: 404}[can]; code != want {
			h.t.Errorf("%s: %q gets %d, want %d", when, token, code, want)
		}
	}
}

const (
	tAlice, tBob, tCarol, tDave = fixture.TokenAlice, fixture.TokenBob, fixture.TokenCarol, fixture.TokenDave
)

func TestAttachments(t *testing.T) {
	t.Parallel()
	h := attachHarness{newHarness(t), t}
	alice, carol, dave := h.as(tAlice), h.as(tCarol), h.as(tDave)

	pic := h.upload(carol, "site", `C:\my\sh[o]t.png`, pngBytes, 201)
	if pic.Name != "sh[o]t.png" || pic.ContentType != "image/png" || pic.Markdown != `![sh\[o\]t.png](/attachments/`+pic.Id.String()+")" {
		t.Errorf("uploaded: %+v", pic)
	}
	h.reads("before it's linked", "site", pic.Id, map[string]bool{tCarol: true, tAlice: false, tDave: false, "": false})

	// Someone who can't read it can't show it, to themselves or anyone.
	stolen, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x", Body: &pic.Markdown})
	want(t, "dave names it", stolen, err, 201)
	h.reads("named by another", "site", pic.Id, map[string]bool{tCarol: true, tDave: false, "": false})

	is, err := carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "It jams", Body: &pic.Markdown})
	want(t, "open", is, err, 201)
	n := is.JSON201.Number
	h.reads("linked", "site", pic.Id, map[string]bool{tCarol: true, tAlice: true, tDave: true, "": true})
	h.reads("through another repo", "widgets", pic.Id, map[string]bool{tAlice: false})
	code, hd, body := h.get("", "site", pic.Id, "")
	if code != 200 || body != pngBytes || hd.Get("Content-Type") != "image/png" || !strings.HasPrefix(hd.Get("Content-Disposition"), "inline;") ||
		!strings.Contains(hd.Get("Content-Security-Policy"), "sandbox") || hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Cache-Control") != "private, no-cache" {
		t.Errorf("download: %d %v", code, hd)
	}
	if code, _, _ := h.get("", "site", pic.Id, hd.Get("ETag")); code != 304 {
		t.Errorf("not modified: %d", code)
	}
	html := client.GetIssueParamsRenderRenderHTML
	g, err := dave.GetIssueWithResponse(ctx, "acme", "site", n, &client.GetIssueParams{Render: &html})
	want(t, "render", g, err, 200)
	if src := `src="/api/v1/repos/acme/site/attachments/` + pic.Id.String(); !strings.Contains(*g.JSON200.BodyHtml, src) {
		t.Errorf("rendered: %s", *g.JSON200.BodyHtml)
	}

	// Made confidential, it goes with the issue.
	yes := true
	up, err := carol.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Confidential: &yes})
	want(t, "hide", up, err, 200)
	h.reads("confidential", "site", pic.Id, map[string]bool{tCarol: true, tAlice: true, tDave: false, "": false})
	if code, _, _ := h.get(tDave, "site", pic.Id, hd.Get("ETag")); code != 404 {
		t.Errorf("a cached copy asked for again: %d", code)
	}

	// SVG and HTML are downloads.
	for _, b := range []string{"<svg xmlns='http://www.w3.org/2000/svg'><script/></svg>", "<html><script>1</script>"} {
		a := h.upload(alice, "site", "x.png", b, 201)
		_, hd, _ := h.get(tAlice, "site", a.Id, "")
		if hd.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(hd.Get("Content-Disposition"), "attachment;") || strings.HasPrefix(a.Markdown, "!") {
			t.Errorf("%.10q: %v", b, hd)
		}
	}

	// A comment's goes with the comment.
	a := h.upload(alice, "site", "log.txt", "jam", 201)
	pub, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "public"})
	want(t, "public issue", pub, err, 201)
	cm, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", pub.JSON201.Number, client.IssueCommentBody{Body: a.Markdown})
	want(t, "comment", cm, err, 201)
	h.reads("in a comment", "site", a.Id, map[string]bool{tDave: true, "": true})
	del, err := alice.DeleteIssueCommentWithResponse(ctx, "acme", "site", pub.JSON201.Number, cm.JSON201.Id)
	want(t, "delete", del, err, 204)
	h.reads("comment deleted", "site", a.Id, map[string]bool{tAlice: true, tDave: false, "": false})

	// Limits.
	h.upload(alice, "site", "empty", "", 400)
	h.upload(alice, "site", "big", strings.Repeat("x", 25<<20+1), 400)
	h.upload(alice, "site", "\u202e\n", "x", 400)
	h.upload(h.as(""), "site", "x", "x", 401)
	h.upload(dave, "widgets", "x", "x", 404)
	many := ""
	for range 11 {
		many += "/attachments/" + uuid.NewString() + " "
	}
	r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x", Body: &many})
	want(t, "11 in one text", r, err, 400)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE attachments SET size = 1 << 30 WHERE id = $1`, a.Id); err != nil {
		t.Fatal(err)
	}
	h.upload(alice, "site", "one too many", "x", 409)
}

func TestAttachmentDrafts(t *testing.T) {
	t.Parallel()
	h := attachHarness{newHarness(t), t}
	alice, bob := h.as(tAlice), h.as(tBob)
	p, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "p", Head: "feature/x", Base: "main"})
	want(t, "pull", p, err, 201)
	n := p.JSON201.Number
	draft := func(body string) uuid.UUID {
		t.Helper()
		r, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventPending, Body: &body})
		want(t, "draft", r, err, 201)
		return r.JSON201.Id
	}
	a := h.upload(alice, "widgets", "a.png", pngBytes, 201)
	id := draft(a.Markdown)
	h.srv.Advance(48 * time.Hour)
	if n, err := h.srv.ExpireAttachments(ctx); err != nil || n != 0 {
		t.Errorf("a draft's attachment expired: %d, %v", n, err)
	}
	h.reads("in a draft", "widgets", a.Id, map[string]bool{tAlice: true, tBob: false})
	d, err := alice.DeletePullReviewWithResponse(ctx, "acme", "widgets", n, id)
	want(t, "discard", d, err, 204)
	h.reads("draft discarded", "widgets", a.Id, map[string]bool{tAlice: true, tBob: false})
	id = draft(a.Markdown)
	s, err := alice.SubmitPullReviewWithResponse(ctx, "acme", "widgets", n, id, client.SubmitPullReview{Event: client.SubmitComment})
	want(t, "submit", s, err, 200)
	h.reads("submitted", "widgets", a.Id, map[string]bool{tAlice: true, tBob: true, tDave: false})
}

func TestAttachmentExpiry(t *testing.T) {
	t.Parallel()
	h := attachHarness{newHarness(t), t}
	alice := h.as(tAlice)
	left, held := h.upload(alice, "site", "left", "x", 201), h.upload(alice, "widgets", "held", "x", 201)
	used := h.upload(alice, "site", "used", "x", 201)
	is, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "x", Body: &used.Markdown})
	want(t, "open", is, err, 201)
	hold, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo, Org: ptr("acme"), Repo: ptr("widgets"), Reason: "case"})
	want(t, "hold", hold, err, 201)
	if n, err := h.srv.ExpireAttachments(ctx); err != nil || n != 0 {
		t.Errorf("at once: %d, %v", n, err)
	}
	h.srv.Advance(25 * time.Hour)
	if n, err := h.srv.ExpireAttachments(ctx); err != nil || n != 1 {
		t.Errorf("after a day: %d, %v; want left alone", n, err)
	}
	var key string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT key FROM blob_garbage`).Scan(&key); err != nil || !strings.HasSuffix(key, left.Id.String()) {
		t.Errorf("garbage: %q, %v", key, err)
	}
	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM attachments WHERE id = ANY($1)`, []uuid.UUID{held.Id, used.Id}).Scan(&n); err != nil || n != 2 {
		t.Errorf("held and used: %d, %v", n, err)
	}
}
