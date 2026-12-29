package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	client "github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// deviceHarness is a harness whose clock the test moves.
func deviceHarness(t *testing.T) (*harness, func(time.Duration)) {
	t.Helper()
	var now atomic.Int64
	now.Store(fixture.Now.UnixNano())
	git := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
	s := servertest.NewWith(t, git, func() time.Time { return time.Unix(0, now.Load()).UTC() })
	s.Git = git
	ts := httptest.NewServer(checkPerms(t, s.DB, newConformance(t).wrap(server.New(s.Server))))
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: s, ts: ts}, func(d time.Duration) { now.Add(int64(d)) }
}

type deviceCode struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	URI        string `json:"verification_uri"`
	Complete   string `json:"verification_uri_complete"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
	Error      string `json:"error"`
}

func (h *harness) deviceCode(t *testing.T, form url.Values) (deviceCode, int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, server.DeviceCodePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.srv.DeviceCode().ServeHTTP(rec, req)
	var out deviceCode
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("device code: %d %s", rec.Code, rec.Body)
	}
	return out, rec.Code
}

type deviceTokens struct {
	status  int
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expiry  int    `json:"expires_in"`
	Device  string `json:"device_id"`
	Error   string `json:"error"`
}

func (h *harness) deviceToken(t *testing.T, form url.Values) deviceTokens {
	t.Helper()
	form.Set("client_id", "hags")
	req := httptest.NewRequest(http.MethodPost, server.OAuthTokenPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.srv.OAuthToken().ServeHTTP(rec, req)
	var out deviceTokens
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("token endpoint: %d %s", rec.Code, rec.Body)
	}
	out.status = rec.Code
	return out
}

func poll(dc string) url.Values {
	return url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc}}
}

func refresh(rt string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}}
}

func TestDeviceFlow(t *testing.T) {
	t.Parallel()
	h, tick := deviceHarness(t)
	alice := h.ui(fixture.SessionAlice)

	// Only hags asks, for scopes that exist.
	if _, st := h.deviceCode(t, url.Values{"client_id": {"gh"}}); st != 400 {
		t.Fatalf("another client: %d", st)
	}
	if dc, st := h.deviceCode(t, url.Values{"client_id": {"hags"}, "scope": {"repo:nothing"}}); st != 400 || dc.Error != "invalid_scope" {
		t.Fatalf("a scope that isn't: %d %+v", st, dc)
	}
	dc, st := h.deviceCode(t, url.Values{"client_id": {"hags"}, "device_name": {"laptop"}, "scope": {"repo:read user:read"}})
	if st != 200 || len(dc.UserCode) != 9 || dc.UserCode[4] != '-' || dc.Interval != 5 || dc.ExpiresIn != 900 ||
		dc.URI != servertest.BaseURL+"/device" || dc.Complete != dc.URI+"?code="+dc.UserCode {
		t.Fatalf("device code: %d %+v", st, dc)
	}

	// Waiting; too soon again is slow_down.
	if r := h.deviceToken(t, poll(dc.DeviceCode)); r.status != 400 || r.Error != "authorization_pending" {
		t.Fatalf("first poll: %+v", r)
	}
	if r := h.deviceToken(t, poll(dc.DeviceCode)); r.Error != "slow_down" {
		t.Fatalf("too soon: %+v", r)
	}
	tick(5 * time.Second)

	// Only a session looks a code up; typed in lower case without its hyphen.
	typed := strings.ToLower(strings.ReplaceAll(dc.UserCode, "-", ""))
	tg, err := h.as(fixture.TokenAlice).GetDeviceAuthorizationWithResponse(ctx, typed)
	want(t, "a token looks up a code", tg, err, 404)
	g, err := alice.GetDeviceAuthorizationWithResponse(ctx, typed)
	want(t, "alice looks it up", g, err, 200)
	if g.JSON200.DeviceName != "laptop" || g.JSON200.Client != "hags" || len(g.JSON200.Scopes) != 2 {
		t.Fatalf("looked up %s", g.Body)
	}
	nf, err := alice.GetDeviceAuthorizationWithResponse(ctx, "BCDF-GHJK")
	want(t, "a code no one shows", nf, err, 404)

	a, err := alice.ApproveDeviceAuthorizationWithResponse(ctx, dc.UserCode)
	want(t, "alice approves", a, err, 204)
	if l := h.srv.Last(t); l.Event != "user.device.approved" || l.Resource != "principal:"+fixture.Alice {
		t.Fatalf("audit %+v", l)
	}
	a, err = alice.ApproveDeviceAuthorizationWithResponse(ctx, dc.UserCode)
	want(t, "approve it again", a, err, 404)

	// The next poll has the tokens, once.
	tok := h.deviceToken(t, poll(dc.DeviceCode))
	if tok.status != 200 || !strings.HasPrefix(tok.Access, "hguser_") || !strings.HasPrefix(tok.Refresh, "hgrefresh_") ||
		tok.Expiry != 8*3600 || tok.Device == "" {
		t.Fatalf("tokens: %+v", tok)
	}
	tick(5 * time.Second)
	if r := h.deviceToken(t, poll(dc.DeviceCode)); r.Error != "invalid_grant" {
		t.Fatalf("polled after: %+v", r)
	}
	me, err := h.as(tok.Access).GetAuthenticatedUserWithResponse(ctx)
	want(t, "the device's token", me, err, 200)
	if me.JSON200.Login != "alice" {
		t.Fatalf("signed in as %s", me.Body)
	}
	// Within its scopes: no tokens of its own to see.
	dl, err := h.as(tok.Access).ListUserDevicesWithResponse(ctx)
	want(t, "the device lists devices", dl, err, 403)

	// It's a device, not one of the personal tokens.
	ut, err := alice.ListUserTokensWithResponse(ctx)
	want(t, "alice's tokens", ut, err, 200)
	for _, x := range ut.JSON200.Items {
		if strings.HasPrefix(x.Name, "hags:") {
			t.Fatalf("the device's token is listed: %s", ut.Body)
		}
	}
	ld, err := alice.ListUserDevicesWithResponse(ctx)
	want(t, "alice's devices", ld, err, 200)
	if len(ld.JSON200.Items) != 1 || ld.JSON200.Items[0].Id.String() != tok.Device || ld.JSON200.Items[0].State != "signed_in" ||
		len(ld.JSON200.Items[0].Permissions) == 0 {
		t.Fatalf("devices: %s", ld.Body)
	}
	bd, err := h.ui(fixture.SessionBob).ListUserDevicesWithResponse(ctx)
	want(t, "bob's devices", bd, err, 200)
	if len(bd.JSON200.Items) != 0 {
		t.Fatalf("bob sees %s", bd.Body)
	}

	// Renewing: new tokens; the old access token stops a minute later.
	tick(7 * time.Hour)
	next := h.deviceToken(t, refresh(tok.Refresh))
	if next.status != 200 || next.Access == tok.Access || next.Refresh == tok.Refresh || next.Device != tok.Device {
		t.Fatalf("renewed: %+v", next)
	}
	me, err = h.as(tok.Access).GetAuthenticatedUserWithResponse(ctx)
	want(t, "the old token, just after", me, err, 200)
	tick(2 * time.Minute)
	me, err = h.as(tok.Access).GetAuthenticatedUserWithResponse(ctx)
	want(t, "the old token, later", me, err, 401)
	me, err = h.as(next.Access).GetAuthenticatedUserWithResponse(ctx)
	want(t, "the new token", me, err, 200)

	// The old refresh token again: someone has a copy, so the device ends.
	if r := h.deviceToken(t, refresh(tok.Refresh)); r.status != 400 || r.Error != "invalid_grant" {
		t.Fatalf("reused: %+v", r)
	}
	me, err = h.as(next.Access).GetAuthenticatedUserWithResponse(ctx)
	want(t, "the new token after a reuse", me, err, 401)
	if r := h.deviceToken(t, refresh(next.Refresh)); r.Error != "invalid_grant" {
		t.Fatalf("renewing after a reuse: %+v", r)
	}
	ld, err = alice.ListUserDevicesWithResponse(ctx)
	want(t, "alice's devices after", ld, err, 200)
	if d := ld.JSON200.Items[0]; d.State != "revoked" || d.RevokedBecause == nil || *d.RevokedBecause != "reused" {
		t.Fatalf("after a reuse: %s", ld.Body)
	}
}

func TestDeviceFlowEnds(t *testing.T) {
	t.Parallel()
	h, tick := deviceHarness(t)
	alice := h.ui(fixture.SessionAlice)
	signIn := func(name string) deviceTokens {
		t.Helper()
		dc, _ := h.deviceCode(t, url.Values{"client_id": {"hags"}, "device_name": {name}})
		a, err := alice.ApproveDeviceAuthorizationWithResponse(ctx, dc.UserCode)
		want(t, "approve "+name, a, err, 204)
		tok := h.deviceToken(t, poll(dc.DeviceCode))
		if tok.status != 200 {
			t.Fatalf("%s: %+v", name, tok)
		}
		tick(5 * time.Second)
		return tok
	}

	// Refused.
	dc, _ := h.deviceCode(t, url.Values{"client_id": {"hags"}})
	d, err := alice.DenyDeviceAuthorizationWithResponse(ctx, dc.UserCode)
	want(t, "alice refuses", d, err, 204)
	if l := h.srv.Last(t); l.Event != "user.device.denied" {
		t.Fatalf("audit %+v", l)
	}
	if r := h.deviceToken(t, poll(dc.DeviceCode)); r.Error != "access_denied" {
		t.Fatalf("refused: %+v", r)
	}

	// Expired.
	dc, _ = h.deviceCode(t, url.Values{"client_id": {"hags"}})
	tick(16 * time.Minute)
	if r := h.deviceToken(t, poll(dc.DeviceCode)); r.Error != "expired_token" {
		t.Fatalf("expired: %+v", r)
	}
	g, err := alice.GetDeviceAuthorizationWithResponse(ctx, dc.UserCode)
	want(t, "an expired code", g, err, 404)

	// Signed out from the device itself, as hags auth logout does.
	one := signIn("one")
	id := uuid.MustParse(one.Device)
	bob, err := h.ui(fixture.SessionBob).RevokeUserDeviceWithResponse(ctx, id)
	want(t, "bob signs out alice's", bob, err, 404)
	r, err := h.as(one.Access).RevokeUserDeviceWithResponse(ctx, id)
	want(t, "the device signs itself out", r, err, 204)
	r, err = alice.RevokeUserDeviceWithResponse(ctx, id)
	want(t, "sign it out again", r, err, 404)
	if l := h.srv.Last(t); l.Event != "user.device.revoked" {
		t.Fatalf("audit %+v", l)
	}
	me, err := h.as(one.Access).GetAuthenticatedUserWithResponse(ctx)
	want(t, "its token", me, err, 401)
	if x := h.deviceToken(t, refresh(one.Refresh)); x.Error != "invalid_grant" {
		t.Fatalf("renewing a signed-out device: %+v", x)
	}

	// Its token revoked another way (a finding's revoke-all) ends it too.
	two := signIn("two")
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE credentials SET revoked_at = $1 WHERE device_grant_id = $2`,
		fixture.Now.Add(time.Hour), two.Device); err != nil {
		t.Fatal(err)
	}
	if x := h.deviceToken(t, refresh(two.Refresh)); x.Error != "invalid_grant" {
		t.Fatalf("renewing after a revoke: %+v", x)
	}
	ld, err := alice.ListUserDevicesWithResponse(ctx)
	want(t, "devices", ld, err, 200)
	reasons := map[string]client.UserDeviceRevokedBecause{}
	for _, x := range ld.JSON200.Items {
		if x.RevokedBecause != nil {
			reasons[x.DeviceName] = *x.RevokedBecause
		}
	}
	if reasons["one"] != "person" || reasons["two"] != "credential" {
		t.Fatalf("devices: %s", ld.Body)
	}
}
