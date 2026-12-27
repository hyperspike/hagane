package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/slack"
)

// TestSlackApp: an org's admin installs the Slack app; Slack's signed
// requests unfurl what anyone may read, and /hagane answers a linked user
// with what they may.
func TestSlackApp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)

	var mu sync.Mutex
	var unfurls []map[string]any
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/api/oauth.v2.access":
			f, _ := url.ParseQuery(string(b))
			if f.Get("code") != "the-code" || f.Get("client_secret") != "cs" {
				_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_code"}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"xoxb-1","bot_user_id":"UBOT","team":{"id":"T1","name":"Acme"}}`)
		case "/api/chat.unfurl":
			if r.Header.Get("Authorization") != "Bearer xoxb-1" {
				_, _ = io.WriteString(w, `{"ok":false,"error":"not_authed"}`)
				return
			}
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			unfurls = append(unfurls, m)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fake.Close)

	g, err := alice.GetOrgSlackWithResponse(ctx, "acme")
	want(t, "before an app", g, err, 200)
	if g.JSON200.Available {
		t.Fatal("available without an app")
	}
	app := slack.App{ClientID: "cid", ClientSecret: "cs", SigningSecret: "signing", Base: fake.URL}
	h.srv.SetSlack(app)
	ds, err := dave.StartOrgSlackInstallWithResponse(ctx, "acme")
	want(t, "dave", ds, err, 403)
	st, err := alice.StartOrgSlackInstallWithResponse(ctx, "acme")
	want(t, "start", st, err, 200)
	au, _ := url.Parse(st.JSON200.AuthorizeUrl)
	state := au.Query().Get("state")
	if !strings.HasPrefix(state, "acme.") || au.Query().Get("redirect_uri") != "https://hagane.test/settings/slack/installed" {
		t.Fatalf("authorize %s", st.JSON200.AuthorizeUrl)
	}
	bad, err := alice.FinishOrgSlackInstallWithResponse(ctx, "acme", client.OauthFinish{Code: "wrong", State: state})
	want(t, "a wrong code", bad, err, 400)
	st, err = alice.StartOrgSlackInstallWithResponse(ctx, "acme")
	want(t, "again", st, err, 200)
	au, _ = url.Parse(st.JSON200.AuthorizeUrl)
	fin, err := alice.FinishOrgSlackInstallWithResponse(ctx, "acme", client.OauthFinish{Code: "the-code", State: au.Query().Get("state")})
	want(t, "finish", fin, err, 200)
	if !fin.JSON200.Connected || deref(fin.JSON200.TeamName) != "Acme" {
		t.Fatalf("connection %+v", fin.JSON200)
	}

	pub, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Public one", Body: ptr("Anyone sees")})
	want(t, "public issue", pub, err, 201)
	priv, err := alice.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Private one", Body: ptr("Secret plans")})
	want(t, "private issue", priv, err, 201)

	handler := h.srv.SlackHandler()
	slackReq := func(path, ctype string, body []byte, secret string) *httptest.ResponseRecorder {
		ts := strconv.FormatInt(fixture.Now.Unix(), 10)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
		r.Header.Set("Content-Type", ctype)
		r.Header.Set("X-Slack-Request-Timestamp", ts)
		r.Header.Set("X-Slack-Signature", slack.Sign(secret, ts, body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec
	}
	event := func(v any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(v)
		return slackReq(server.SlackEventsPath, "application/json", b, "signing")
	}
	if rec := slackReq(server.SlackEventsPath, "application/json", []byte(`{"type":"url_verification","challenge":"c1"}`), "forged"); rec.Code != 401 {
		t.Errorf("forged: %d", rec.Code)
	}
	if rec := event(map[string]any{"type": "url_verification", "challenge": "c1"}); rec.Code != 200 || rec.Body.String() != "c1" {
		t.Errorf("challenge: %d %q", rec.Code, rec.Body)
	}
	pubURL := "https://hagane.test/acme/site/issues/" + strconv.FormatInt(pub.JSON201.Number, 10)
	privURL := "https://hagane.test/acme/widgets/issues/" + strconv.FormatInt(priv.JSON201.Number, 10)
	rec := event(map[string]any{"type": "event_callback", "team_id": "T1", "event": map[string]any{"type": "link_shared", "channel": "C1",
		"message_ts": "1.2", "links": []map[string]string{{"url": pubURL}, {"url": privURL}, {"url": "https://elsewhere.test/x"}}}})
	if rec.Code != 200 {
		t.Fatalf("link_shared: %d", rec.Code)
	}
	mu.Lock()
	got := unfurls
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("unfurls %v", got)
	}
	u := got[0]["unfurls"].(map[string]any)
	if _, ok := u[pubURL]; !ok || len(u) != 1 || !strings.Contains(u[pubURL].(map[string]any)["title"].(string), "Public one") {
		t.Errorf("unfurled %v", u)
	}

	command := func(user, text string) string {
		t.Helper()
		f := url.Values{"team_id": {"T1"}, "user_id": {user}, "command": {"/hagane"}, "text": {text}}
		rec := slackReq(server.SlackCommandsPath, "application/x-www-form-urlencoded", []byte(f.Encode()), "signing")
		var m struct{ ResponseType, Text string }
		if err := json.Unmarshal(rec.Body.Bytes(), &m); rec.Code != 200 || err != nil {
			t.Fatalf("command %q: %d %s", text, rec.Code, rec.Body)
		}
		return m.Text
	}
	if s := command("U1", "acme/widgets#" + strconv.FormatInt(priv.JSON201.Number, 10)); !strings.Contains(s, "/hagane login") {
		t.Errorf("not linked: %q", s)
	}
	login := command("U1", "login")
	_, linkState, ok := strings.Cut(login, "/settings/slack/link?state=")
	if !ok {
		t.Fatalf("login %q", login)
	}
	linkState, _ = url.QueryUnescape(linkState)
	l, err := alice.LinkSlackUserWithResponse(ctx, client.SlackLink{State: linkState})
	want(t, "link", l, err, 200)
	again, err := alice.LinkSlackUserWithResponse(ctx, client.SlackLink{State: linkState})
	want(t, "used", again, err, 400)
	if s := command("U1", "whoami"); !strings.Contains(s, "*alice*") {
		t.Errorf("whoami %q", s)
	}
	if s := command("U1", privURL); !strings.Contains(s, "Private one") || !strings.Contains(s, "Secret plans") {
		t.Errorf("as alice %q", s)
	}
	if s := command("U1", "logout"); s != "Unlinked." {
		t.Errorf("logout %q", s)
	}
	d, err := alice.DisconnectOrgSlackWithResponse(ctx, "acme")
	want(t, "disconnect", d, err, 204)
	if s := command("U1", "help"); !strings.Contains(s, "isn't connected") {
		t.Errorf("after %q", s)
	}
}
