package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/slack"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The Slack app (docs/design/everyday.md, D12, 00260). Its operator
// registers one Slack app for this server and gives its id and secrets
// (HAGANE_SLACK_*); an org's admins install it in their workspace. In
// Slack it unfurls links to what anyone may read, and answers /hagane
// as the Slack user's linked account, to them alone.

const (
	slackFlow = time.Hour
	// SlackEventsPath and SlackCommandsPath are the Slack app's Event
	// Subscriptions and slash command URLs.
	SlackEventsPath   = "/integrations/slack/events"
	SlackCommandsPath = "/integrations/slack/commands"
)

// slackRedirect is the Slack app's redirect URL, the SPA's.
func (s *Server) slackRedirect() string { return s.baseURL + "/settings/slack/installed" }

func slackTokenAAD(org uuid.UUID) string {
	return secrets.AAD("slack_workspaces", "bot_token", org.String())
}

func randomState() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	st := base64.RawURLEncoding.EncodeToString(raw)
	h := sha256.Sum256([]byte(st))
	return st, h[:], nil
}

func (s *Server) orgSlack(ctx context.Context, oid uuid.UUID) (api.OrgSlack, error) {
	out := api.OrgSlack{Available: s.slack.Configured() && s.baseURL != ""}
	if out.Available {
		out.RedirectUri = s.slackRedirect()
	}
	ws, err := q(ctx).OrgSlack(ctx, oid)
	if err != nil {
		return out, internalError(err)
	}
	if len(ws) == 0 {
		return out, nil
	}
	w := ws[0]
	out.Connected, out.TeamId, out.TeamName, out.InstalledAt = true, w.TeamID, w.TeamName, w.InstalledAt
	if w.InstalledBy != nil {
		by, err := refs(ctx, []uuid.UUID{*w.InstalledBy})
		if err != nil {
			return out, internalError(err)
		}
		out.InstalledBy = refOf(by, w.InstalledBy)
	}
	return out, nil
}

func (s *Server) GetOrgSlack(ctx context.Context, req api.GetOrgSlackRequestObject) (api.GetOrgSlackResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.orgSlack(ctx, oid)
	if err != nil {
		return nil, err
	}
	return api.GetOrgSlack200JSONResponse(out), nil
}

func (s *Server) StartOrgSlackInstall(ctx context.Context, req api.StartOrgSlackInstallRequestObject) (api.StartOrgSlackInstallResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if !s.slack.Configured() || s.baseURL == "" {
		return nil, problem(http.StatusServiceUnavailable, "no_slack_app", "This server has no Slack app: its operator registers one and sets HAGANE_SLACK_CLIENT_ID, HAGANE_SLACK_CLIENT_SECRET, HAGANE_SLACK_SIGNING_SECRET and HAGANE_BASE_URL.")
	}
	st, hash, err := randomState()
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).BeginSlackInstall(ctx, db.BeginSlackInstallParams{StateHash: hash, OrgID: &oid, ExpiresAt: s.now().Add(slackFlow)}); err != nil {
		return nil, internalError(err)
	}
	// The org's login leads the state, so the page Slack sends back to
	// knows whose it is.
	state := req.Org + "." + st
	stateFrom(ctx).orgID = oid
	return api.StartOrgSlackInstall200JSONResponse{AuthorizeUrl: s.slack.AuthorizeURL(s.slackRedirect(), state), RedirectUri: s.slackRedirect()}, nil
}

func (s *Server) FinishOrgSlackInstall(ctx context.Context, req api.FinishOrgSlackInstallRequestObject) (api.FinishOrgSlackInstallResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if !s.slack.Configured() {
		return nil, problem(http.StatusServiceUnavailable, "no_slack_app", "This server has no Slack app.")
	}
	_, st, _ := strings.Cut(req.Body.State, ".")
	hash := sha256.Sum256([]byte(st))
	flows, err := q(ctx).TakeSlackInstall(ctx, db.TakeSlackInstallParams{StateHash: hash[:], OrgID: &oid, Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if len(flows) == 0 {
		return nil, invalid("state", "this didn't begin here, or was used already, or is over an hour old: begin again")
	}
	in, err := s.slack.Exchange(ctx, req.Body.Code, s.slackRedirect())
	if err != nil {
		return nil, invalid("code", err.Error())
	}
	sealed, err := s.seal.Seal(ctx, in.BotToken, slackTokenAAD(oid))
	if errors.Is(err, secrets.ErrNoStore) {
		return nil, problem(http.StatusServiceUnavailable, "no_secret_store", "This server has no secret store to keep Slack's token in (HAGANE_BAO_ADDR).")
	}
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Begin again.")
	}
	err = q(ctx).SaveSlackWorkspace(ctx, db.SaveSlackWorkspaceParams{OrgID: oid, TeamID: in.TeamID, TeamName: in.TeamName, BotUserID: in.BotUserID,
		BotToken: sealed, At: s.now()})
	if store.IsUniqueViolation(err, "slack_workspaces_team_id_key") {
		return nil, problem(http.StatusConflict, "slack_taken", "That Slack workspace is connected to another organization.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st2 := stateFrom(ctx)
	st2.orgID, st2.resource, st2.detail = oid, "org:"+oid.String(), map[string]any{"team_id": in.TeamID, "team_name": in.TeamName}
	out, err := s.orgSlack(ctx, oid)
	if err != nil {
		return nil, err
	}
	return api.FinishOrgSlackInstall200JSONResponse(out), nil
}

func (s *Server) DisconnectOrgSlack(ctx context.Context, req api.DisconnectOrgSlackRequestObject) (api.DisconnectOrgSlackResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteSlackWorkspace(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The organization has no Slack workspace.")
	}
	st := stateFrom(ctx)
	st.orgID, st.resource = oid, "org:"+oid.String()
	return api.DisconnectOrgSlack204Response{}, nil
}

func (s *Server) LinkSlackUser(ctx context.Context, req api.LinkSlackUserRequestObject) (api.LinkSlackUserResponseObject, error) {
	hash := sha256.Sum256([]byte(req.Body.State))
	r, err := q(ctx).SlackLinkFinish(ctx, db.SlackLinkFinishParams{Hash: hash[:], At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !r.Linked {
		return nil, invalid("state", "the link is used already, over an hour old, or for a workspace of another enterprise: ask /hagane login again")
	}
	return api.LinkSlackUser200JSONResponse{TeamName: r.TeamName}, nil
}

// --- Slack's requests ---

// SlackHandler answers Slack: its events and the /hagane command, signed
// with the app's signing secret.
func (s *Server) SlackHandler() http.Handler {
	mux := http.NewServeMux()
	read := func(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || !s.slack.Configured() ||
			s.slack.Verify(r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), body, s.now()) != nil {
			http.Error(w, "not Slack's", http.StatusUnauthorized)
			return nil, false
		}
		return body, true
	}
	mux.HandleFunc("POST "+SlackEventsPath, func(w http.ResponseWriter, r *http.Request) {
		body, ok := read(w, r)
		if !ok {
			return
		}
		var ev struct {
			Type      string
			Challenge string
			TeamID    string `json:"team_id"`
			Event     struct {
				Type      string
				Channel   string
				MessageTS string `json:"message_ts"`
				Links     []struct{ URL string }
			}
		}
		if err := json.Unmarshal(body, &ev); err != nil {
			http.Error(w, "not JSON", http.StatusBadRequest)
			return
		}
		if ev.Type == "url_verification" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, ev.Challenge)
			return
		}
		if ev.Type == "event_callback" && ev.Event.Type == "link_shared" {
			urls := make([]string, 0, len(ev.Event.Links))
			for _, l := range ev.Event.Links {
				urls = append(urls, l.URL)
			}
			if err := s.slackUnfurl(r.Context(), ev.TeamID, ev.Event.Channel, ev.Event.MessageTS, urls); err != nil {
				slog.WarnContext(r.Context(), "slack: unfurling", "team", ev.TeamID, "err", err)
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST "+SlackCommandsPath, func(w http.ResponseWriter, r *http.Request) {
		body, ok := read(w, r)
		if !ok {
			return
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "not a form", http.StatusBadRequest)
			return
		}
		text := s.slackCommand(r.Context(), form.Get("team_id"), form.Get("user_id"), strings.TrimSpace(form.Get("text")))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"response_type": "ephemeral", "text": text})
	})
	return mux
}

// slackWorkspace is a team's connection, its token opened.
func (s *Server) slackWorkspace(ctx context.Context, team string) (db.SlackWorkspaceRow, string, error) {
	var w db.SlackWorkspaceRow
	err := s.serviceTx(ctx, func(qs *db.Queries) error {
		ws, err := qs.SlackWorkspace(ctx, team)
		if err != nil || len(ws) == 0 {
			return err
		}
		w = ws[0]
		return nil
	})
	if err != nil || w.OrgID == uuid.Nil {
		return w, "", err
	}
	tok, err := s.seal.Open(ctx, w.BotToken, slackTokenAAD(w.OrgID))
	return w, tok, err
}

// threadRef is what a Slack link or command names: a repo, or one of its
// issues or pull requests.
type threadRef struct {
	owner, repo string
	number      int64
}

var (
	slackPathRE = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9._-]+)(?:/(?:issues|pulls)/([1-9][0-9]{0,17}))?/?$`)
	slackRefRE  = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9._-]+)(?:#([1-9][0-9]{0,17}))?$`)
)

// parseThreadURL is a link to this server's repo, issue or pull request.
func (s *Server) parseThreadURL(raw string) (threadRef, bool) {
	u, err := url.Parse(raw)
	base, berr := url.Parse(s.baseURL)
	if err != nil || berr != nil || !strings.EqualFold(u.Host, base.Host) {
		return threadRef{}, false
	}
	m := slackPathRE.FindStringSubmatch(strings.TrimPrefix(u.Path, strings.TrimSuffix(base.Path, "/")))
	if m == nil {
		return threadRef{}, false
	}
	n, _ := strconv.ParseInt(m[3], 10, 64)
	return threadRef{m[1], m[2], n}, true
}

// slackSummary is what principal (nil: anyone) may read of t, as a Slack
// attachment.
func (s *Server) slackSummary(ctx context.Context, principal *uuid.UUID, t threadRef) (slack.Attachment, bool, error) {
	c := store.Caller{}
	if principal != nil {
		c.PrincipalID = principal.String()
	}
	tx, qs, err := s.store.Tx(ctx, c, true)
	if err != nil {
		return slack.Attachment{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	r, err := qs.RepoByName(ctx, db.RepoByNameParams{Owner: t.owner, Name: t.repo})
	if store.NotFound(err) {
		return slack.Attachment{}, false, nil
	}
	if err != nil {
		return slack.Attachment{}, false, err
	}
	// Anyone's, unless asked as someone: a repo that isn't public is
	// nobody's to unfurl into a channel.
	if principal == nil && r.Visibility != "public" {
		return slack.Attachment{}, false, nil
	}
	full := r.OwnerLogin + "/" + r.Name
	page := s.baseURL + "/" + url.PathEscape(r.OwnerLogin) + "/" + url.PathEscape(r.Name)
	if t.number == 0 {
		return slack.Attachment{Title: full, TitleLink: page, Text: slackExcerpt(r.Description), Footer: "Hagane"}, true, nil
	}
	i, err := qs.GetIssue(ctx, db.GetIssueParams{RepoID: r.ID, Number: t.number})
	if store.NotFound(err) {
		return slack.Attachment{}, false, nil
	}
	if err != nil {
		return slack.Attachment{}, false, err
	}
	if principal == nil && i.Confidential {
		return slack.Attachment{}, false, nil
	}
	kind, path, color := "Issue", "issues", "#1a7f37"
	if i.Kind == "pull" {
		kind, path = "Pull request", "pulls"
	}
	if i.State != "open" {
		color = "#8250df"
	}
	return slack.Attachment{Title: fmt.Sprintf("%s #%d: %s", kind, i.Number, i.Title), TitleLink: fmt.Sprintf("%s/%s/%d", page, path, i.Number),
		Text: slackExcerpt(i.Body), Footer: full + " · " + i.State, Color: color}, true, nil
}

func slackExcerpt(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 280 {
		s = string(r[:280]) + "…"
	}
	return s
}

// slackUnfurl shows the links to this server in a message, as anyone
// would see them.
func (s *Server) slackUnfurl(ctx context.Context, team, channel, ts string, urls []string) error {
	_, tok, err := s.slackWorkspace(ctx, team)
	if err != nil || tok == "" {
		return err
	}
	out := map[string]slack.Attachment{}
	for _, u := range urls[:min(len(urls), 5)] {
		t, ok := s.parseThreadURL(u)
		if !ok {
			continue
		}
		a, ok, err := s.slackSummary(ctx, nil, t)
		if err != nil {
			return err
		}
		if ok {
			out[u] = a
		}
	}
	if len(out) == 0 {
		return nil
	}
	return s.slack.Unfurl(ctx, tok, channel, ts, out)
}

const slackHelp = "*/hagane* answers you alone, with what your Hagane account may read.\n" +
	"• `/hagane owner/repo#12`, or a link: an issue or pull request\n" +
	"• `/hagane login`: link your Slack user to your Hagane account\n" +
	"• `/hagane logout`: unlink it\n" +
	"• `/hagane whoami`: which account is linked"

// slackCommand answers /hagane text, from user of team.
func (s *Server) slackCommand(ctx context.Context, team, user, text string) string {
	w, _, err := s.slackWorkspaceRow(ctx, team)
	if err != nil {
		slog.WarnContext(ctx, "slack: a command", "team", team, "err", err)
		return "Hagane couldn't answer just now. Try again."
	}
	if w.OrgID == uuid.Nil {
		return "This Slack workspace isn't connected to Hagane: an organization's admin connects it in its settings."
	}
	var who uuid.UUID
	if err := s.serviceTx(ctx, func(qs *db.Queries) (err error) {
		who, err = qs.SlackUser(ctx, db.SlackUserParams{Team: team, SlackUser: user})
		return err
	}); err != nil {
		return "Hagane couldn't answer just now. Try again."
	}
	verb, _, _ := strings.Cut(text, " ")
	switch strings.ToLower(verb) {
	case "", "help":
		return slackHelp
	case "login":
		st, hash, err := randomState()
		if err == nil {
			err = s.serviceTx(ctx, func(qs *db.Queries) error {
				return qs.SlackLinkBegin(ctx, db.SlackLinkBeginParams{Team: team, SlackUser: user, Hash: hash, Until: s.now().Add(slackFlow)})
			})
		}
		if err != nil {
			return "Hagane couldn't answer just now. Try again."
		}
		return "Open this within an hour, signed in to Hagane, to link your account: " + s.baseURL + "/settings/slack/link?state=" + url.QueryEscape(st)
	case "logout":
		var gone bool
		if err := s.serviceTx(ctx, func(qs *db.Queries) (err error) {
			gone, err = qs.SlackUnlink(ctx, db.SlackUnlinkParams{Team: team, SlackUser: user})
			return err
		}); err != nil {
			return "Hagane couldn't answer just now. Try again."
		}
		if !gone {
			return "Your Slack user isn't linked to a Hagane account."
		}
		return "Unlinked."
	}
	if who == uuid.Nil {
		return "Link your Hagane account first: `/hagane login`."
	}
	if strings.EqualFold(verb, "whoami") {
		tx, qs, err := s.store.Tx(ctx, store.Caller{PrincipalID: who.String()}, true)
		if err != nil {
			return "Hagane couldn't answer just now. Try again."
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		p, err := qs.CurrentPrincipal(ctx, who)
		if err != nil {
			return "Hagane couldn't answer just now. Try again."
		}
		return "You're *" + p.Login + "* on Hagane."
	}
	t, ok := s.parseThreadURL(text)
	if !ok {
		m := slackRefRE.FindStringSubmatch(text)
		if m == nil {
			return slackHelp
		}
		n, _ := strconv.ParseInt(m[3], 10, 64)
		t = threadRef{m[1], m[2], n}
	}
	a, ok, err := s.slackSummary(ctx, &who, t)
	switch {
	case err != nil:
		return "Hagane couldn't answer just now. Try again."
	case !ok:
		return "Nothing there that you can read."
	}
	out := "*<" + a.TitleLink + "|" + a.Title + ">*\n" + a.Footer
	if a.Text != "" {
		out += "\n>" + strings.ReplaceAll(a.Text, "\n", "\n>")
	}
	return out
}

// slackWorkspaceRow is a team's connection, without opening its token.
func (s *Server) slackWorkspaceRow(ctx context.Context, team string) (db.SlackWorkspaceRow, bool, error) {
	var w db.SlackWorkspaceRow
	err := s.serviceTx(ctx, func(qs *db.Queries) error {
		ws, err := qs.SlackWorkspace(ctx, team)
		if err != nil || len(ws) == 0 {
			return err
		}
		w = ws[0]
		return nil
	})
	return w, w.OrgID != uuid.Nil, err
}
