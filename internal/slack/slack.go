// Package slack is the little of Slack's Web API that Hagane's Slack app
// uses (docs/design/everyday.md, D12): installing it by OAuth, checking
// Slack's signature on what it sends, and unfurling links.
package slack

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Scopes are the bot's: slash commands, and reading and unfurling links.
const Scopes = "commands,links:read,links:write"

// App is a Slack app, as its operator registered it at api.slack.com.
type App struct {
	ClientID, ClientSecret, SigningSecret string
	// Base is Slack's address, https://slack.com by default: a test's fake
	// otherwise.
	Base string
	HTTP *http.Client
}

// Configured says whether there is an app at all.
func (a App) Configured() bool {
	return a.ClientID != "" && a.ClientSecret != "" && a.SigningSecret != ""
}

func (a App) base() string {
	if a.Base == "" {
		return "https://slack.com"
	}
	return strings.TrimSuffix(a.Base, "/")
}

func (a App) client() *http.Client {
	if a.HTTP == nil {
		return &http.Client{Timeout: 10 * time.Second}
	}
	return a.HTTP
}

// AuthorizeURL is where an installer's browser goes.
func (a App) AuthorizeURL(redirect, state string) string {
	v := url.Values{"client_id": {a.ClientID}, "scope": {Scopes}, "redirect_uri": {redirect}, "state": {state}}
	return a.base() + "/oauth/v2/authorize?" + v.Encode()
}

// ErrSignature is a request Slack didn't sign, or signed too long ago.
var ErrSignature = errors.New("slack: the request isn't Slack's")

// Verify checks a request's X-Slack-Signature over its body, and that it
// was made within five minutes of now.
func (a App) Verify(ts, sig string, body []byte, now time.Time) error {
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || now.Sub(time.Unix(n, 0)).Abs() > 5*time.Minute {
		return ErrSignature
	}
	if !hmac.Equal([]byte(sig), []byte(Sign(a.SigningSecret, ts, body))) {
		return ErrSignature
	}
	return nil
}

// Sign is Slack's signature: v0= and the HMAC-SHA256 of v0:ts:body.
func Sign(secret, ts string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("v0:" + ts + ":"))
	m.Write(body)
	return "v0=" + hex.EncodeToString(m.Sum(nil))
}

// Install is what an installation gives.
type Install struct {
	TeamID, TeamName, BotUserID, BotToken string
}

type apiError struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func (a App) call(ctx context.Context, method, token string, form url.Values, body any, out any) error {
	var req *http.Request
	var err error
	u := a.base() + "/api/" + method
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.client().Do(req)
	if err != nil {
		return fmt.Errorf("slack: %s: %w", method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack: %s: %s", method, resp.Status)
	}
	var e apiError
	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("slack: %s: %w", method, err)
	}
	if !e.OK {
		return fmt.Errorf("slack: %s: %s", method, e.Error)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// Exchange trades an installation's code for its bot token.
func (a App) Exchange(ctx context.Context, code, redirect string) (Install, error) {
	var r struct {
		AccessToken string `json:"access_token"`
		BotUserID   string `json:"bot_user_id"`
		Team        struct{ ID, Name string }
	}
	err := a.call(ctx, "oauth.v2.access", "", url.Values{"client_id": {a.ClientID}, "client_secret": {a.ClientSecret}, "code": {code},
		"redirect_uri": {redirect}}, nil, &r)
	if err != nil {
		return Install{}, err
	}
	if r.AccessToken == "" || r.Team.ID == "" {
		return Install{}, errors.New("slack: oauth.v2.access gave no token")
	}
	return Install{TeamID: r.Team.ID, TeamName: r.Team.Name, BotUserID: r.BotUserID, BotToken: r.AccessToken}, nil
}

// Attachment is an unfurl's, in Slack's legacy attachment shape, which
// chat.unfurl takes.
type Attachment struct {
	Title     string `json:"title"`
	TitleLink string `json:"title_link"`
	Text      string `json:"text,omitempty"`
	Footer    string `json:"footer,omitempty"`
	Color     string `json:"color,omitempty"`
}

// Unfurl shows the links of a message.
func (a App) Unfurl(ctx context.Context, token, channel, ts string, unfurls map[string]Attachment) error {
	return a.call(ctx, "chat.unfurl", token, nil, map[string]any{"channel": channel, "ts": ts, "unfurls": unfurls}, nil)
}

// Revoke ends a bot token, when its org disconnects.
func (a App) Revoke(ctx context.Context, token string) error {
	return a.call(ctx, "auth.revoke", token, url.Values{}, nil, nil)
}
