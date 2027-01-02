package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// GitLab by OAuth application (docs/design/importers.md §8). The admin
// makes the application on GitLab, gives its id and secret here, and
// authorizes it with PKCE; the connection then acts as them. Its secret is
// the application and the pair of tokens, sealed together.
//
// GitLab's tokens last two hours, and renewing a pair ends the old one at
// once, even mid-fetch. So a pair is renewed only under its row's lock,
// and only when nobody is using the token: each use says for how long
// (token_in_use_until). A token with less than oauthFresh left is lent to
// nobody new; once the last use ends it is renewed. A fetch needs it for
// oauthFetch, which is less than oauthFresh, so a fresh token outlasts it.

const (
	oauthFresh = 70 * time.Minute
	oauthFetch = 65 * time.Minute // gitdb's limit on a fetch is an hour
	oauthCall  = 10 * time.Minute // the API, renewed by the client as it goes
)

// gitlabOauth is what an OAuth connection keeps, sealed.
type gitlabOauth struct {
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret"`
	Redirect     string    `json:"redirect_uri"`
	Access       string    `json:"access"`
	Refresh      string    `json:"refresh"`
	Expires      time.Time `json:"expires"`
}

func (o gitlabOauth) app() gitlab.App {
	return gitlab.App{ID: o.ClientID, Secret: o.ClientSecret, Redirect: o.Redirect}
}

// gitlabFlow is what an authorization in progress keeps, sealed.
type gitlabFlow struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Verifier     string `json:"verifier"`
}

// gitlabRedirect is where GitLab sends an enterprise's admin back to.
func (s *Server) gitlabRedirect(enterprise string) string {
	return s.baseURL + "/enterprises/" + url.PathEscape(enterprise) + "/settings/imports/gitlab"
}

func flowAAD(hash []byte) string {
	return secrets.AAD("import_app_flows", "secret", hex.EncodeToString(hash))
}

func (s *Server) StartGitlabOauth(ctx context.Context, req api.StartGitlabOauthRequestObject) (api.StartGitlabOauthResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if s.baseURL == "" {
		return nil, problem(http.StatusServiceUnavailable, "no_base_url", "This server doesn't know its own address (HAGANE_BASE_URL), so GitLab couldn't send you back.")
	}
	host := b.Host
	if host == "" {
		host = gitlabHost
	}
	h, err := gitlab.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, invalid("host", err.Error())
	}
	raw := make([]byte, 64)
	if _, err := rand.Read(raw); err != nil {
		return nil, internalError(err)
	}
	state, verifier := base64.RawURLEncoding.EncodeToString(raw[:32]), base64.RawURLEncoding.EncodeToString(raw[32:])
	hash := sha256.Sum256([]byte(state))
	f, err := json.Marshal(gitlabFlow{ClientID: strings.TrimSpace(b.ClientId), ClientSecret: strings.TrimSpace(b.ClientSecret), Verifier: verifier})
	if err != nil {
		return nil, internalError(err)
	}
	sealed, err := s.seal.Seal(ctx, string(f), flowAAD(hash[:]))
	if errors.Is(err, secrets.ErrNoStore) {
		return nil, problem(http.StatusServiceUnavailable, "no_secret_store", "This server has no secret store to keep the secret in (HAGANE_BAO_ADDR).")
	}
	if err != nil {
		slog.Error("imports: seal an OAuth flow", "err", err)
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	if err := q(ctx).BeginImportApp(ctx, db.BeginImportAppParams{EnterpriseID: eid, StateHash: hash[:], Kind: "gitlab", Name: b.Name, Host: h.Web(),
		Sealed: sealed, ExpiresAt: s.now().Add(importAppFlow), Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	challenge := sha256.Sum256([]byte(verifier))
	redirect := s.gitlabRedirect(req.Enterprise)
	st := stateFrom(ctx)
	st.resource, st.detail = "enterprise:"+eid.String(), map[string]any{"name": b.Name, "host": h.Web(), "client_id": b.ClientId}
	return api.StartGitlabOauth200JSONResponse{RedirectUri: redirect,
		AuthorizeUrl: h.AuthorizeURL(gitlab.App{ID: b.ClientId, Redirect: redirect}, state, base64.RawURLEncoding.EncodeToString(challenge[:]))}, nil
}

func (s *Server) FinishGitlabOauth(ctx context.Context, req api.FinishGitlabOauthRequestObject) (api.FinishGitlabOauthResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256([]byte(req.Body.State))
	flows, err := q(ctx).TakeImportApp(ctx, db.TakeImportAppParams{EnterpriseID: eid, StateHash: hash[:], Kind: "gitlab", Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if len(flows) == 0 {
		return nil, invalid("state", "this didn't begin in your session, or was used already, or is over an hour old: begin again")
	}
	fl := flows[0]
	v, err := s.seal.Open(ctx, fl.Secret, flowAAD(hash[:]))
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Begin again.")
	}
	var f gitlabFlow
	if err := json.Unmarshal([]byte(v), &f); err != nil {
		return nil, internalError(err)
	}
	h, err := gitlab.ParseHost(fl.Host, s.imports.Insecure)
	if err != nil {
		return nil, internalError(err)
	}
	o := gitlabOauth{ClientID: f.ClientID, ClientSecret: f.ClientSecret, Redirect: s.gitlabRedirect(req.Enterprise)}
	c := &gitlab.Client{Host: h, HTTP: s.imports.HTTP, Now: s.now}
	g, err := c.Exchange(ctx, o.app(), req.Body.Code, f.Verifier)
	if err != nil {
		return nil, invalid("code", sourceError(err))
	}
	o.Access, o.Refresh, o.Expires = g.Access, g.Refresh, g.Expires
	c.Auth = func(context.Context) (string, error) { return o.Access, nil }
	who, err := tryGitlab(ctx, c)
	if err != nil {
		return nil, invalid("code", sourceError(err))
	}
	who.expires = nil              // the pair is renewed; the connection doesn't end
	secret, err := json.Marshal(o) // #nosec G117 -- the client secret is kept on purpose; addConnection seals it
	if err != nil {
		return nil, internalError(err)
	}
	name := fl.Name
	rows, err := q(ctx).ImportConnections(ctx, db.ImportConnectionsParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	if slices.ContainsFunc(rows, func(c db.ImportConnectionsRow) bool { return strings.EqualFold(c.Name, name) }) {
		name = fmt.Sprintf("%s (%s)", name, who.account)
	}
	out, err := s.addConnection(ctx, eid, name, "gitlab", h.Web(), "oauth", string(secret), nil, who, nil)
	if err != nil {
		return nil, err
	}
	return api.FinishGitlabOauth201JSONResponse(out), nil
}

// gitlabOauthToken lends an OAuth connection's token for need, renewing
// the pair first if it must and nobody is using it. When it can't yet,
// it says when to try again.
func (s *Server) gitlabOauthToken(ctx context.Context, id uuid.UUID, host string, need time.Duration) (string, time.Time, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	qs := db.New(tx)
	held, err := qs.HoldImportOauth(ctx, id)
	if err != nil {
		return "", time.Time{}, err
	}
	if len(held) == 0 {
		return "", time.Time{}, importFatal("The connection is gone.")
	}
	aad := secrets.AAD("import_connections", "secret", id.String())
	v, err := s.seal.Open(ctx, held[0].Secret, aad)
	if err != nil {
		slog.Error("imports: open a connection's secret", "connection", id, "err", err)
		return "", time.Time{}, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	var o gitlabOauth
	if err := json.Unmarshal([]byte(v), &o); err != nil {
		return "", time.Time{}, err
	}
	now, inUse := s.now(), held[0].InUseUntil
	var sealed *string
	if o.Expires.Sub(now) < oauthFresh {
		if inUse.After(now) {
			return "", time.Time{}, importLater{at: inUse, why: "GitLab's token is due to be renewed once it is no longer in use."}
		}
		h, err := gitlab.ParseHost(host, s.imports.Insecure)
		if err != nil {
			return "", time.Time{}, err
		}
		g, err := (&gitlab.Client{Host: h, HTTP: s.imports.HTTP, Now: s.now}).Renew(ctx, o.app(), o.Refresh)
		if n := importer.Status(err); err != nil && n != http.StatusBadRequest && n != http.StatusUnauthorized {
			return "", time.Time{}, importLater{at: now.Add(time.Minute), why: "GitLab didn't answer to renew the connection's token."}
		}
		if err != nil {
			why := "GitLab didn't renew the connection's token: " + sourceError(err) + " Connect it again."
			if e := qs.SetImportOauth(ctx, db.SetImportOauthParams{ID: id, InUse: inUse, Err: &why, Now: now}); e == nil {
				_ = tx.Commit(ctx)
			}
			return "", time.Time{}, importFatal(why)
		}
		o.Access, o.Refresh, o.Expires = g.Access, g.Refresh, g.Expires
		b, err := json.Marshal(o) // #nosec G117 -- the client secret is kept on purpose; it is sealed below
		if err != nil {
			return "", time.Time{}, err
		}
		x, err := s.seal.Seal(ctx, string(b), aad)
		if err != nil {
			// The old pair is dead, and the new one can't be kept.
			slog.Error("imports: seal a renewed GitLab token; the connection must be connected again", "connection", id, "err", err)
			return "", time.Time{}, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
		}
		sealed = &x
	}
	until := now.Add(need)
	if until.After(o.Expires) {
		until = o.Expires
	}
	if inUse.After(until) {
		until = inUse
	}
	if err := qs.SetImportOauth(ctx, db.SetImportOauthParams{ID: id, Sealed: sealed, InUse: until, Now: now}); err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", time.Time{}, err
	}
	return o.Access, now.Add(need), nil
}

// gitlabOauthAuth gives a client its token, borrowing it again before
// each loan runs out.
func (s *Server) gitlabOauthAuth(id uuid.UUID, host, tok string, until time.Time) func(context.Context) (string, error) {
	var mu sync.Mutex
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if s.now().Add(time.Minute).Before(until) {
			return tok, nil
		}
		t, u, err := s.gitlabOauthToken(ctx, id, host, oauthCall)
		if err != nil {
			return "", err
		}
		tok, until = t, u
		return tok, nil
	}
}

// apiLater is a wait as an API's answer.
func apiLater(err error) error {
	var later importLater
	if errors.As(err, &later) {
		return problem(http.StatusServiceUnavailable, "source_unavailable", "The connection's GitLab token is being renewed. Try again in a few minutes.")
	}
	var fatal importFatal
	if errors.As(err, &fatal) {
		return problem(http.StatusServiceUnavailable, "source_unavailable", string(fatal))
	}
	return err
}
