package server_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

const acmeKey = "arn:aws:kms:eu-west-1:111122223333:key/acme"

func keysHarness(t *testing.T) *harness {
	t.Helper()
	s := servertest.NewWithKeys(t)
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}
}

func (h *harness) sealed(table, column, where string) string {
	h.t.Helper()
	var v string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT `+column+` FROM `+table+` WHERE `+where).Scan(&v); err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *harness) checkKeys() {
	h.t.Helper()
	if _, err := h.srv.Keys.CheckAll(ctx, h.srv.DB.App); err != nil {
		h.t.Fatal(err)
	}
}

// An enterprise owner sets the enterprise's own key; secrets set after are
// sealed under its DEKs, and files written are encrypted; nobody else may
// see or change it.
func TestTenantKey(t *testing.T) {
	t.Parallel()
	h := keysHarness(t)
	alice, bob, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol)

	r, err := alice.GetTenantKeyWithResponse(ctx, "acme")
	want(t, "alice reads acme's key", r, err, 200)
	if r.JSON200.Provider != client.TenantKeyProviderNone {
		t.Fatalf("key %+v", r.JSON200)
	}
	rb, err := bob.GetTenantKeyWithResponse(ctx, "acme")
	want(t, "bob reads acme's key", rb, err, 403)
	rc, err := carol.GetTenantKeyWithResponse(ctx, "acme")
	want(t, "carol reads acme's key", rc, err, 404)

	set := client.SetTenantKey{Provider: client.SetTenantKeyProviderAws, Key: acmeKey}
	rs, err := bob.SetTenantKeyWithResponse(ctx, "acme", set)
	want(t, "bob sets acme's key", rs, err, 403)
	bad, err := alice.SetTenantKeyWithResponse(ctx, "acme", client.SetTenantKey{Provider: client.SetTenantKeyProviderAws, Key: "acme"})
	want(t, "alice sets a key that isn't an ARN", bad, err, 400)
	h.srv.KMS.Key(acmeKey).SetDisabled(true)
	off, err := alice.SetTenantKeyWithResponse(ctx, "acme", set)
	want(t, "alice sets a disabled key", off, err, 422)
	h.srv.KMS.Key(acmeKey).SetDisabled(false)
	rs, err = alice.SetTenantKeyWithResponse(ctx, "acme", set)
	want(t, "alice sets acme's key", rs, err, 200)
	if k := rs.JSON200; k.Provider != client.TenantKeyProviderAws || k.Key != acmeKey || k.State != client.TenantKeyState("available") {
		t.Fatalf("key %+v", k)
	}
	audit := h.srv.Audit(t)
	if last := audit[len(audit)-1]; last.Event != "tenantkey.set" || last.Detail["provider"] != "aws" {
		t.Fatalf("audit %+v", last)
	}

	// A webhook's secret is sealed under the org's DEK, and opens again.
	rh, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: "https://hooks.example/x", Events: []string{"issue.*"}})
	want(t, "alice hooks widgets", rh, err, 201)
	if v := h.sealed("webhooks", "secret", "id = '"+rh.JSON201.Id.String()+"'"); !strings.HasPrefix(v, "hgs1:dek:") {
		t.Fatalf("webhook secret %q", v)
	}
	// An attachment is stored encrypted.
	ra, err := alice.CreateAttachmentWithBodyWithResponse(ctx, "acme", "widgets", &client.CreateAttachmentParams{Name: "plain.txt"},
		"application/octet-stream", strings.NewReader("the plaintext of an attachment"))
	want(t, "alice attaches", ra, err, 201)
	found := false
	_ = filepath.Walk(strings.TrimPrefix(h.srv.Blobs.Name(), "file://"), func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "plaintext of an attachment") {
			t.Errorf("%s holds the plaintext", p)
		}
		found = found || strings.HasPrefix(string(b), "HGE1")
		return nil
	})
	if !found {
		t.Fatal("no encrypted blob")
	}
	ah := attachHarness{h, t}
	if code, _, body := ah.get(fixture.TokenAlice, "widgets", ra.JSON201.Id, ""); code != http.StatusOK || body != "the plaintext of an attachment" {
		t.Fatalf("attachment: %d %q", code, body)
	}

	// Rotating with new DEKs retires the old.
	rr, err := alice.RotateTenantKeyWithResponse(ctx, "acme", client.RotateTenantKey{Deks: ptr(true)})
	want(t, "alice rotates", rr, err, 200)
	if rr.JSON200.RetiredDeks == 0 {
		t.Fatalf("rotated %+v", rr.JSON200)
	}
	if n, err := h.srv.Keys.Reseal(ctx); err != nil || n == 0 {
		t.Fatalf("resealed %d, %v", n, err)
	}

	// Removing it puts the DEKs under the instance's key; the secret opens.
	rx, err := alice.DeleteTenantKeyWithResponse(ctx, "acme")
	want(t, "alice removes the key", rx, err, 200)
	if rx.JSON200.Provider != client.TenantKeyProviderInstance {
		t.Fatalf("removed %+v", rx.JSON200)
	}
	h.srv.KMS.Key(acmeKey).SetDisabled(true)
	if code, _, body := ah.get(fixture.TokenAlice, "widgets", ra.JSON201.Id, ""); code != http.StatusOK || body != "the plaintext of an attachment" {
		t.Fatalf("attachment after removal: %d %q", code, body)
	}
	rx, err = alice.DeleteTenantKeyWithResponse(ctx, "acme")
	want(t, "alice removes it again", rx, err, 404)
}

// While the enterprise's key is refused, its requests are 503
// tenant_key_unavailable, its owners may still see why, other enterprises
// are untouched, and it answers again once the key does.
func TestTenantKeyUnavailable(t *testing.T) {
	t.Parallel()
	h := keysHarness(t)
	alice, bob, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol)
	rs, err := alice.SetTenantKeyWithResponse(ctx, "acme", client.SetTenantKey{Provider: client.SetTenantKeyProviderAws, Key: acmeKey})
	want(t, "alice sets acme's key", rs, err, 200)

	h.srv.KMS.Key(acmeKey).SetDisabled(true)
	h.checkKeys()
	for _, c := range []struct {
		name string
		c    *client.ClientWithResponses
	}{{"bob", bob}, {"anonymous", h.as("")}, {"carol, of another enterprise", carol}} {
		r, err := c.c.GetRepositoryWithResponse(ctx, "acme", "site")
		if err != nil || r.StatusCode() != http.StatusServiceUnavailable || code(t, r.Body) != "tenant_key_unavailable" {
			t.Fatalf("%s reads site: %v %d %s", c.name, err, r.StatusCode(), r.Body)
		}
	}
	r, err := alice.GetTenantKeyWithResponse(ctx, "acme")
	want(t, "alice reads the key", r, err, 200)
	if k := r.JSON200; k.State != client.TenantKeyState("unavailable") || k.StateReason != client.TenantKeyStateReasonRefused {
		t.Fatalf("key %+v", k)
	}
	if rc, err := carol.GetAuthenticatedUserWithResponse(ctx); err != nil || rc.StatusCode() != 200 {
		t.Fatalf("carol: %v", err)
	}
	ra, err := alice.GetAuthenticatedUserWithResponse(ctx)
	if err != nil || ra.StatusCode() != 200 {
		t.Fatalf("alice reads herself: %v %d", err, ra.StatusCode())
	}
	var actions []string
	for _, a := range h.srv.Audit(t) {
		actions = append(actions, a.Event)
	}
	if !strings.Contains(strings.Join(actions, " "), "tenantkey.unavailable") {
		t.Fatalf("audit %v", actions)
	}

	h.srv.KMS.Key(acmeKey).SetDisabled(false)
	h.checkKeys()
	rb, err := bob.GetRepositoryWithResponse(ctx, "acme", "site")
	want(t, "bob reads site again", rb, err, 200)
}
