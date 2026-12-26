package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestChatAttachments: a channel's and a direct conversation's messages
// link attachments of their own (00201). Until one does only its uploader
// reads it; then whoever reads the message, and nobody else: not an org
// owner outside a private channel, not someone outside the org, not the
// readers of another conversation that names it. Deleting the message
// unlinks it, and it expires. Channels count toward the org's quota,
// direct conversations toward each uploader's.
func TestChatAttachments(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, erinTok := addErin(t, h)
	alice, bob, dave, erin := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(erinTok)
	upload := func(c *client.ClientWithResponses, conv uuid.UUID, name, body string, status int) *client.Attachment {
		t.Helper()
		r, err := c.CreateConversationAttachmentWithBodyWithResponse(ctx, conv, &client.CreateConversationAttachmentParams{Name: name},
			"application/octet-stream", strings.NewReader(body))
		want(t, "upload "+name, r, err, status)
		return r.JSON201
	}
	reads := func(what string, conv, id uuid.UUID, who map[string]*client.ClientWithResponses, ok map[string]bool) {
		t.Helper()
		for name, c := range who {
			r, err := c.GetConversationAttachmentWithResponse(ctx, conv, id, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.StatusCode() == 200; got != ok[name] {
				t.Errorf("%s: %s reads it: %d", what, name, r.StatusCode())
			}
			if r.StatusCode() == 200 && string(r.Body) != pngBytes {
				t.Errorf("%s: %s read %q", what, name, r.Body)
			}
		}
	}
	everyone := map[string]*client.ClientWithResponses{"alice": alice, "bob": bob, "dave": dave, "erin": erin}
	post := func(c *client.ClientWithResponses, conv uuid.UUID, body string) *client.ChatMessage {
		t.Helper()
		r, err := c.CreateConversationMessageWithResponse(ctx, conv,
			&client.CreateConversationMessageParams{Render: ptr(client.CreateConversationMessageParamsRenderRenderHTML)}, client.CreateChatMessage{Body: body})
		want(t, "post", r, err, 201)
		return r.JSON201
	}

	// bob's private channel, with dave in it: alice, an org owner, isn't.
	fc, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "files", Private: ptr(true)})
	want(t, "files", fc, err, 201)
	files := fc.JSON201.Id
	inv, err := bob.CreateConversationInvitationWithResponse(ctx, files, client.CreateChatInvitation{Login: "dave"})
	want(t, "invite dave", inv, err, 201)
	acc, err := dave.AcceptChatInvitationWithResponse(ctx, inv.JSON201.Id)
	want(t, "dave accepts", acc, err, 200)

	a := upload(bob, files, "a.png", pngBytes, 201)
	if a.ContentType != "image/png" || a.Markdown != "![a.png](/attachments/"+a.Id.String()+")" {
		t.Fatalf("upload: %+v", a)
	}
	if last := h.srv.Last(t); last.Event != "attachment.created" {
		t.Errorf("audit: %+v", last)
	}
	upload(alice, files, "b.png", pngBytes, 403) // she manages it, but only members read it
	upload(erin, files, "b.png", pngBytes, 404)
	reads("unlinked", files, a.Id, everyone, map[string]bool{"bob": true})

	m := post(bob, files, "Here: "+a.Markdown)
	reads("linked", files, a.Id, everyone, map[string]bool{"bob": true, "dave": true})
	if want := "/conversations/" + files.String() + "/attachments/" + a.Id.String(); m.BodyHtml == nil || !strings.Contains(*m.BodyHtml, want) {
		t.Errorf("rendered: %v, want a link to %s", m.BodyHtml, want)
	}

	// Another conversation naming it links nothing: its readers don't read it.
	oc, err := bob.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "open"})
	want(t, "open", oc, err, 201)
	post(bob, oc.JSON201.Id, "Look: "+a.Markdown)
	reads("named elsewhere", oc.JSON201.Id, a.Id, everyone, nil)

	// Deleting the message unlinks it; a day later it expires.
	if r, err := bob.DeleteConversationMessageWithResponse(ctx, files, m.Id); err != nil || r.StatusCode() != 204 {
		t.Fatalf("delete: %v %v", r, err)
	}
	reads("deleted", files, a.Id, everyone, map[string]bool{"bob": true})
	// The unlinking trigger stamps the database's clock; the test server's
	// runs days behind it.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE attachments SET unlinked_at = $2 WHERE id = $1 AND unlinked_at IS NOT NULL`, a.Id, h.srv.Clock()); err != nil {
		t.Fatal(err)
	}
	h.srv.Advance(25 * time.Hour)
	if n, err := h.srv.ExpireAttachments(ctx); err != nil || n != 1 {
		t.Errorf("expired: %d, %v", n, err)
	}
	reads("expired", files, a.Id, everyone, nil)

	// A direct conversation: its people read what it links, nobody else.
	dr, err := bob.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{"dave"}})
	want(t, "bob and dave", dr, err, 201)
	bd := dr.JSON201.Id
	d := upload(dave, bd, "d.png", pngBytes, 201)
	upload(alice, bd, "x.png", pngBytes, 404)
	post(dave, bd, d.Markdown)
	reads("direct", bd, d.Id, everyone, map[string]bool{"bob": true, "dave": true})

	// A hold on the org keeps its channels' unlinked uploads.
	z := upload(bob, oc.JSON201.Id, "z.png", pngBytes, 201)
	hold, err := alice.CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("acme"), Reason: "case"})
	want(t, "hold", hold, err, 201)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE attachments SET unlinked_at = $2 WHERE id = $1`, z.Id, h.srv.Clock().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := h.srv.ExpireAttachments(ctx); err != nil || n != 0 {
		t.Errorf("expired under a hold: %d, %v", n, err)
	}

	// Quotas: the org's channels together; each person's direct uploads.
	fill := func(conv uuid.UUID, uploader string, size int64) {
		t.Helper()
		id := uuid.New()
		if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO attachments (id, conversation_id, uploader_id, name, content_type, size, blob_key, created_at)
			VALUES ($1, $2, $3, 'big', 'application/octet-stream', $4, $5, now())`, id, conv, uploader, size, "test/"+id.String()); err != nil {
			t.Fatal(err)
		}
	}
	fill(oc.JSON201.Id, fixture.Bob, 10<<30)
	if r := upload(dave, files, "c.png", pngBytes, 409); r != nil {
		t.Fatal("over the org's quota")
	}
	fill(bd, fixture.Dave, 1<<30)
	upload(dave, bd, "e.png", pngBytes, 409)
	upload(bob, bd, "e.png", pngBytes, 201)

	// A thread's attachments are its repo's.
	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "x"})
	want(t, "issue", is, err, 201)
	th, err := bob.CreateIssueChatMessageWithResponse(ctx, "acme", "widgets", is.JSON201.Number, nil, client.CreateChatMessage{Body: "hi"})
	want(t, "thread", th, err, 201)
	upload(bob, th.JSON201.ConversationId, "t.png", pngBytes, 409)
}
