package server_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestHoldExport: a legal hold's export of direct conversations (E4). A
// user hold's has its user's direct conversations and nobody else's, every
// message, deleted and edited ones too; only those who place holds ask for
// one and download it, with a reason, audited; an org's hold keeps none;
// and no org imports it.
func TestHoldExport(t *testing.T) {
	t.Parallel()
	h := newExportHarness(t, 0)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	start := func(c *client.ClientWithResponses, who string) uuid.UUID {
		t.Helper()
		r, err := c.StartDirectConversationWithResponse(ctx, client.StartDirectConversation{People: []string{who}})
		want(t, "start with "+who, r, err, 201)
		return r.JSON201.Id
	}
	post := func(c *client.ClientWithResponses, id uuid.UUID, body string) uuid.UUID {
		t.Helper()
		r, err := c.CreateConversationMessageWithResponse(ctx, id, nil, client.CreateChatMessage{Body: body})
		want(t, "post "+body, r, err, 201)
		return r.JSON201.Id
	}
	bd := start(bob, "dave")
	post(bob, bd, "hello dave")
	plan := post(bob, bd, "the secret plan")
	if r, err := bob.UpdateConversationMessageWithResponse(ctx, bd, plan, nil, client.EditChatMessage{Body: "the new plan"}); err != nil || r.StatusCode() != 200 {
		t.Fatalf("edit: %v %d", err, r.StatusCode())
	}
	oops := post(dave, bd, "oops, wrong chat")
	if r, err := dave.DeleteConversationMessageWithResponse(ctx, bd, oops); err != nil || r.StatusCode() != 204 {
		t.Fatalf("delete: %v %d", err, r.StatusCode())
	}
	ad := start(alice, "dave")
	post(alice, ad, "not bob's")

	hold := func(body client.CreateLegalHold) uuid.UUID {
		t.Helper()
		body.Reason = "Matter 2026-44"
		r, err := alice.CreateLegalHoldWithResponse(ctx, "acme", body)
		want(t, "hold "+string(body.Scope), r, err, 201)
		return r.JSON201.Id
	}
	onBob := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeUser, User: ptr("bob")})
	onAcme := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeOrg, Org: ptr("acme")})
	onAll := hold(client.CreateLegalHold{Scope: client.LegalHoldScopeEnterprise})
	ask := func(c *client.ClientWithResponses, hid uuid.UUID, body client.CreateHoldExport, status int) *client.HoldExport {
		t.Helper()
		r, err := c.CreateHoldExportWithResponse(ctx, "acme", hid, body)
		want(t, "export "+body.Reason, r, err, status)
		return r.JSON202
	}
	// Only those who place holds; never without a reason; only whom the
	// hold keeps; and an org's hold keeps no direct conversation.
	ask(bob, onBob, client.CreateHoldExport{Reason: "curious"}, 403)
	ask(alice, onBob, client.CreateHoldExport{Reason: " "}, 400)
	ask(alice, onBob, client.CreateHoldExport{Reason: "Matter 2026-44", Custodians: &[]string{"dave"}}, 400)
	ask(alice, onAcme, client.CreateHoldExport{Reason: "Matter 2026-44"}, 409)
	ask(alice, onAll, client.CreateHoldExport{Reason: "Matter 2026-44"}, 400)
	ask(alice, onAll, client.CreateHoldExport{Reason: "Matter 2026-44", Custodians: &[]string{"nobody-here"}}, 400)

	x := ask(alice, onBob, client.CreateHoldExport{Reason: "Matter 2026-44: bob's messages"}, 202)
	if !slices.Equal(x.Custodians, []string{"bob"}) || x.State != client.ExportQueued {
		t.Fatalf("export: %+v", x)
	}
	ask(alice, onAll, client.CreateHoldExport{Reason: "another", Custodians: &[]string{"dave"}}, 409) // one at a time
	h.run()
	g, err := alice.GetHoldExportWithResponse(ctx, "acme", onBob, x.Id)
	want(t, "get", g, err, 200)
	if g.JSON200.State != client.ExportFinished || len(g.JSON200.Parts) == 0 {
		t.Fatalf("export: %s", g.Body)
	}
	// The list has its parts, to download from it.
	if l, _ := alice.ListHoldExportsWithResponse(ctx, "acme", onBob, nil); l.JSON200 == nil || len(l.JSON200.Items) != 1 || len(l.JSON200.Items[0].Parts) != len(g.JSON200.Parts) {
		t.Errorf("the hold's exports: %s", l.Body)
	}
	// Not an org's: no org lists it.
	if l, _ := alice.ListOrgExportsWithResponse(ctx, "acme", nil); l.JSON200 == nil || len(l.JSON200.Items) != 0 {
		t.Errorf("acme's exports: %s", l.Body)
	}

	part := func(token string, n int) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/api/v1/enterprises/acme/legal-holds/"+onBob.String()+"/exports/"+x.Id.String()+"/parts/"+strconv.Itoa(n), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}
	if code, _ := part(fixture.TokenBob, 1); code == 200 {
		t.Fatal("bob downloaded his own hold's export")
	}
	files := map[string][]byte{}
	for _, p := range g.JSON200.Parts {
		code, b := part(fixture.TokenAlice, p.N)
		if code != 200 {
			t.Fatalf("part %d: %d %s", p.N, code, b)
		}
		tr := tar.NewReader(bytes.NewReader(b))
		for {
			hd, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			files[hd.Name], _ = io.ReadAll(tr)
		}
	}

	var m struct {
		Kind, Org string
		Counts    map[string]int64
	}
	var held struct {
		Reason     string   `json:"reason"`
		Custodians []string `json:"custodians"`
		Hold       struct {
			Scope, User string
		} `json:"hold"`
	}
	if err := json.Unmarshal(files["manifest.json"], &m); err != nil || m.Kind != "direct" || m.Org != "" || m.Counts["conversations"] != 1 {
		t.Fatalf("manifest: %v %s", err, files["manifest.json"])
	}
	if err := json.Unmarshal(files["hold.json"], &held); err != nil || held.Reason != "Matter 2026-44: bob's messages" ||
		!slices.Equal(held.Custodians, []string{"bob"}) || held.Hold.Scope != "user" || held.Hold.User != "bob" {
		t.Fatalf("hold.json: %v %s", err, files["hold.json"])
	}
	convs := strings.TrimSpace(string(files["chat/conversations.jsonl"]))
	if strings.Count(convs, "\n") != 0 || !strings.Contains(convs, bd.String()) {
		t.Fatalf("conversations: %s", convs)
	}
	msgs := string(files["chat/"+bd.String()+"/messages.jsonl"])
	for _, s := range []string{"hello dave", "the new plan", "the secret plan", "oops, wrong chat", `"deleted_by": "dave"`} {
		if !strings.Contains(msgs, s) {
			t.Errorf("messages lack %q: %s", s, msgs)
		}
	}
	for p, b := range files {
		if strings.Contains(string(b), "not bob's") || strings.Contains(p, ad.String()) {
			t.Errorf("%s has alice and dave's conversation", p)
		}
	}

	// Asked for and downloaded, each audited with the reason.
	var asked, took int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE event = 'legal.hold.exported' AND detail->>'reason' = $2),
		count(*) FILTER (WHERE event = 'legal.hold.export.downloaded' AND actor_login = 'alice')
		FROM audit_log WHERE resource = 'legal-hold:' || $1 || '/export:' || $3`, onBob.String(), "Matter 2026-44: bob's messages", x.Id.String()).Scan(&asked, &took); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || took != len(g.JSON200.Parts) {
		t.Errorf("audited: asked %d, downloaded %d", asked, took)
	}

	// No org imports it.
	co, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "acme-dm"})
	want(t, "new org", co, err, 201)
	im, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-dm", client.CreateOrgExportImport{FromExport: &x.Id})
	want(t, "import it", im, err, 404)

	d, err := alice.DeleteHoldExportWithResponse(ctx, "acme", onBob, x.Id)
	want(t, "delete", d, err, 204)
	if code, _ := part(fixture.TokenAlice, 1); code != 404 {
		t.Errorf("a deleted export's part: %d", code)
	}
}
