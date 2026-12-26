package server_test

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func pngOf(w, h int) *bytes.Reader {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.NRGBA{uint8(x * 3), uint8(y * 5), 90, 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return bytes.NewReader(b.Bytes())
}

const octet = "application/octet-stream"

func TestUserAvatar(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, alice := h.as(fixture.TokenBob), h.as(fixture.TokenAlice)

	up, err := bob.SetAuthenticatedUserAvatarWithBodyWithResponse(ctx, octet, pngOf(400, 300))
	if err != nil {
		t.Fatal(err)
	}
	if up.StatusCode() != 200 || !strings.HasPrefix(up.JSON200.AvatarUrl, "/api/v1/users/bob/avatar?v=") {
		t.Fatalf("upload: %d %s", up.StatusCode(), up.Body)
	}
	v := strings.TrimPrefix(up.JSON200.AvatarUrl, "/api/v1/users/bob/avatar?v=")
	if me, _ := bob.GetAuthenticatedUserWithResponse(ctx); val(me.JSON200.AvatarUrl) != up.JSON200.AvatarUrl {
		t.Fatalf("me: %s", me.Body)
	}
	if p, _ := alice.GetUserWithResponse(ctx, "bob"); val(p.JSON200.AvatarUrl) != up.JSON200.AvatarUrl {
		t.Fatalf("profile: %s", p.Body)
	}
	if p, _ := alice.GetUserWithResponse(ctx, "alice"); p.JSON200.AvatarUrl != nil {
		t.Fatalf("alice has none: %s", p.Body)
	}

	// Served as a 256x256 PNG, inert, and cached for good under its hash.
	img, _ := alice.GetUserAvatarWithResponse(ctx, "bob", &client.GetUserAvatarParams{V: &v})
	hd := img.HTTPResponse.Header
	if img.StatusCode() != 200 || hd.Get("Content-Type") != "image/png" || hd.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(hd.Get("Content-Security-Policy"), "sandbox") || hd.Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Fatalf("image: %d %v", img.StatusCode(), hd)
	}
	if c, _, err := image.DecodeConfig(bytes.NewReader(img.Body)); err != nil || c.Width != 256 || c.Height != 256 {
		t.Fatalf("decoded: %+v %v", c, err)
	}
	if again, _ := alice.GetUserAvatarWithResponse(ctx, "bob", &client.GetUserAvatarParams{IfNoneMatch: ptr(hd.Get("ETag"))}); again.StatusCode() != 304 {
		t.Fatalf("If-None-Match: %d", again.StatusCode())
	}
	// Only the same enterprise sees it.
	for _, tok := range []string{fixture.TokenCarol, ""} {
		if r, _ := h.as(tok).GetUserAvatarWithResponse(ctx, "bob", &client.GetUserAvatarParams{}); r.StatusCode() != 404 {
			t.Errorf("as %q: %d", tok, r.StatusCode())
		}
	}

	// Refused: not an image, too small, and credentials that may not set it.
	for name, c := range map[string]struct {
		c    *client.ClientWithResponses
		body *bytes.Reader
		want int
		code string
	}{
		"svg":       {bob, bytes.NewReader([]byte("<svg xmlns='http://www.w3.org/2000/svg'/>")), 400, "invalid_image"},
		"tiny":      {bob, pngOf(8, 8), 400, "invalid_image"},
		"repo:read": {h.as(fixture.TokenBobReadOnly), pngOf(64, 64), 403, "insufficient_scope"},
		"agent":     {h.as(fixture.TokenAgentBob), pngOf(64, 64), 403, ""},
	} {
		r, _ := c.c.SetAuthenticatedUserAvatarWithBodyWithResponse(ctx, octet, c.body)
		if r.StatusCode() != c.want || (c.code != "" && code(t, r.Body) != c.code) {
			t.Errorf("%s: %d %s", name, r.StatusCode(), r.Body)
		}
	}

	var n int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'user.avatar.updated' AND actor_login = 'bob'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("audited: %d %v", n, err)
	}

	if d, _ := bob.DeleteAuthenticatedUserAvatarWithResponse(ctx); d.StatusCode() != 204 {
		t.Fatalf("delete: %d", d.StatusCode())
	}
	if r, _ := alice.GetUserAvatarWithResponse(ctx, "bob", &client.GetUserAvatarParams{}); r.StatusCode() != 404 {
		t.Fatalf("after delete: %d", r.StatusCode())
	}

	// Purging a principal erases its picture, though its tombstone row stays.
	if r, _ := h.as(fixture.TokenDave).SetAuthenticatedUserAvatarWithBodyWithResponse(ctx, octet, pngOf(64, 64)); r.StatusCode() != 200 {
		t.Fatalf("dave: %d %s", r.StatusCode(), r.Body)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET deleted_at = now(), purged_at = now() WHERE login = 'dave'`); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM avatars a JOIN principals p ON p.id = a.principal_id WHERE p.login = 'dave'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("after purge: %d %v", n, err)
	}
}

func TestOrgAvatar(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice) // acme's owner
	if r, _ := h.as(fixture.TokenBob).SetOrganizationAvatarWithBodyWithResponse(ctx, "acme", octet, pngOf(64, 64)); r.StatusCode() != 403 {
		t.Fatalf("bob, not an owner: %d %s", r.StatusCode(), r.Body)
	}
	up, _ := alice.SetOrganizationAvatarWithBodyWithResponse(ctx, "acme", octet, pngOf(64, 64))
	if up.StatusCode() != 200 || !strings.HasPrefix(up.JSON200.AvatarUrl, "/api/v1/orgs/acme/avatar?v=") {
		t.Fatalf("upload: %d %s", up.StatusCode(), up.Body)
	}
	// Anyone sees an org's, as they see the org.
	anon := h.as("")
	if o, _ := anon.GetOrganizationWithResponse(ctx, "acme"); val(o.JSON200.AvatarUrl) != up.JSON200.AvatarUrl {
		t.Fatalf("org: %s", o.Body)
	}
	v := strings.TrimPrefix(up.JSON200.AvatarUrl, "/api/v1/orgs/acme/avatar?v=")
	img, _ := anon.GetOrganizationAvatarWithResponse(ctx, "acme", &client.GetOrganizationAvatarParams{V: &v})
	if img.StatusCode() != 200 || img.HTTPResponse.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("image: %d %v", img.StatusCode(), img.HTTPResponse.Header)
	}
	if d, _ := alice.DeleteOrganizationAvatarWithResponse(ctx, "acme"); d.StatusCode() != 204 {
		t.Fatalf("delete: %d", d.StatusCode())
	}
	if r, _ := anon.GetOrganizationAvatarWithResponse(ctx, "acme", &client.GetOrganizationAvatarParams{}); r.StatusCode() != 404 {
		t.Fatalf("after delete: %d", r.StatusCode())
	}
}
