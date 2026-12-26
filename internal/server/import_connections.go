package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Connections to other forges (00111; docs/design/importers.md §8): the
// enterprise's owners make them, and say which orgs may import through
// each. A connection's secret, an App's private key or a person's token,
// is sealed and bound to its row, tried before it is kept, and never read
// back. GitHub, by App or token, and GitLab, by a group's or a person's
// token (import_gitlab_source.go).

// ImportOptions is how other forges are reached.
type ImportOptions struct {
	// HTTP calls their APIs. It must not follow redirects, or reach private
	// addresses but those the operator allows (internal/egress). Public
	// addresses only, by default.
	HTTP *http.Client
	// Handoff lends gitdb each fetch's credential; without one, nothing can
	// be imported.
	Handoff secrets.Handoff
	// Insecure takes http addresses too, for tests.
	Insecure bool
}

const (
	githubHost    = "https://github.com"
	importAppFlow = time.Hour // how long GitHub keeps a manifest's code
)

// importSource signs in to a source. secret is in the clear.
func (s *Server) importSource(host, auth string, appID int64, secret string) (*github.Client, error) {
	h, err := github.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, err
	}
	c := &github.Client{Host: h, HTTP: s.imports.HTTP, Now: s.now}
	if auth == "app" {
		return c.AsApp(appID, secret)
	}
	c.Auth = github.Token(secret)
	return c, nil
}

// openSource is importSource for a stored connection.
func (s *Server) openSource(ctx context.Context, id uuid.UUID, host, auth string, appID int64, sealed string) (*github.Client, error) {
	v, err := s.seal.Open(ctx, sealed, secrets.AAD("import_connections", "secret", id.String()))
	if err != nil {
		slog.Error("imports: open a connection's secret", "connection", id, "err", err)
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	return s.importSource(host, auth, appID, v)
}

// sourceError is a sentence for a source that refused, or didn't answer.
func sourceError(err error) string {
	var limited *github.RateLimited
	var refused *github.Error
	var p *Problem
	var u *url.Error
	switch {
	case errors.As(err, &limited):
		return limited.Forge + "'s rate limit is used up until " + limited.Until.UTC().Format("15:04 UTC on 2 January") + "."
	case errors.As(err, &refused):
		switch {
		case refused.Status == http.StatusUnauthorized:
			return refused.Forge + " refused the credential: it is wrong, expired or revoked."
		case refused.Location != "":
			return refused.Forge + " says it has been renamed or moved. Use its new name."
		}
		return refused.Error() + "."
	case errors.As(err, &p):
		return p.Detail
	case errors.As(err, &u):
		return "The server couldn't be reached: " + u.Err.Error() + "."
	}
	return err.Error()
}

// under is u if it is a page of host's, else "": a server's answer is
// never shown as a link to elsewhere.
func under(host, u string) string {
	if strings.HasPrefix(u, host+"/") {
		return u
	}
	return ""
}

type sourceAccount struct {
	account, appURL string
	expires         *time.Time
}

// trySource signs in, and says as whom.
func trySource(ctx context.Context, c *github.Client, auth string, appID int64) (sourceAccount, error) {
	if auth == "app" {
		a, err := c.GetApp(ctx)
		if err != nil {
			return sourceAccount{}, err
		}
		if a.ID != appID {
			return sourceAccount{}, errors.New("The key is for another App, number " + strconv.FormatInt(a.ID, 10) + ".") //nolint:staticcheck // shown to a person
		}
		return sourceAccount{account: a.Owner, appURL: under(c.Host.Web(), a.URL)}, nil
	}
	login, expires, err := c.User(ctx)
	return sourceAccount{account: login, expires: expires}, err
}

func timeOrNil(t time.Time) *time.Time {
	if t.Unix() == 0 {
		return nil
	}
	return &t
}

func connectionAPI(c db.ImportConnectionsRow) api.ImportConnection {
	return api.ImportConnection{Id: c.ID, Name: c.Name, Kind: api.ImportSourceKind(c.Kind), Host: c.Host, Auth: api.ImportAuth(c.Auth),
		Account: c.Account, AppId: c.AppID, AppUrl: c.AppUrl, Orgs: orEmpty(c.Orgs), CreatedAt: c.CreatedAt, ExpiresAt: timeOrNil(c.ExpiresAt),
		CheckedAt: c.CheckedAt, LastUsedAt: timeOrNil(c.LastUsedAt), Problem: c.CheckError, InUse: c.InUse}
}

func importConnection(ctx context.Context, eid, id uuid.UUID) (api.ImportConnection, error) {
	rows, err := q(ctx).ImportConnections(ctx, db.ImportConnectionsParams{EnterpriseID: eid, ID: &id})
	if err != nil {
		return api.ImportConnection{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.ImportConnection{}, problem(http.StatusNotFound, "not_found", "The enterprise has no such connection.")
	}
	return connectionAPI(rows[0]), nil
}

func (s *Server) ListImportConnections(ctx context.Context, req api.ListImportConnectionsRequestObject) (api.ListImportConnectionsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ImportConnections(ctx, db.ImportConnectionsParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ImportConnectionPage{Items: []api.ImportConnection{}}
	for _, r := range rows {
		page.Items = append(page.Items, connectionAPI(r))
	}
	return api.ListImportConnections200JSONResponse(page), nil
}

func (s *Server) GetImportConnection(ctx context.Context, req api.GetImportConnectionRequestObject) (api.GetImportConnectionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	c, err := importConnection(ctx, eid, req.ConnectionId)
	if err != nil {
		return nil, err
	}
	return api.GetImportConnection200JSONResponse(c), nil
}

// addConnection keeps a connection that has been tried.
func (s *Server) addConnection(ctx context.Context, eid uuid.UUID, name, kind, host, auth, secret string, app *int64, who sourceAccount, orgs []string) (api.ImportConnection, error) {
	id := uuid.New()
	sealed, err := s.sealSecret(ctx, "import_connections", "secret", id, secret)
	if err != nil {
		return api.ImportConnection{}, err
	}
	err = q(ctx).CreateImportConnection(ctx, db.CreateImportConnectionParams{EnterpriseID: eid, ID: id, Name: name, Kind: kind, Host: host,
		Auth: auth, Account: who.account, AppID: app, AppUrl: who.appURL, Sealed: sealed, ExpiresAt: who.expires, Now: s.now()})
	if store.IsUniqueViolation(err, "import_connections_name") {
		return api.ImportConnection{}, problem(http.StatusConflict, "already_exists", "Another connection has that name.")
	}
	if err != nil {
		return api.ImportConnection{}, internalError(err)
	}
	if err := grantConnection(ctx, eid, id, orgs); err != nil {
		return api.ImportConnection{}, err
	}
	c, err := importConnection(ctx, eid, id)
	if err != nil {
		return api.ImportConnection{}, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "import_connection:"+id.String(), map[string]any{"connection": c}
	return c, nil
}

func grantConnection(ctx context.Context, eid, id uuid.UUID, orgs []string) error {
	unknown, err := q(ctx).GrantImportConnection(ctx, db.GrantImportConnectionParams{EnterpriseID: eid, ID: id, Orgs: orEmpty(orgs)})
	if err != nil {
		return internalError(err)
	}
	if unknown != "" {
		return invalid("orgs", "the enterprise has no org "+unknown)
	}
	return nil
}

func (s *Server) CreateImportConnection(ctx context.Context, req api.CreateImportConnectionRequestObject) (api.CreateImportConnectionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b.Kind == api.ImportSourceGitlab {
		return s.createGitlabConnection(ctx, eid, b)
	}
	if giteaKind(string(b.Kind)) {
		return s.createGiteaConnection(ctx, eid, b)
	}
	host, auth, secret := b.Host, string(b.Auth), b.Token
	if host == "" {
		host = githubHost
	}
	h, err := github.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, invalid("host", err.Error())
	}
	var app *int64
	switch {
	case auth == "app":
		if b.AppId == 0 || b.PrivateKey == "" || b.Token != "" {
			return nil, invalid("auth", "an App is connected with its app_id and private_key")
		}
		app, secret = &b.AppId, b.PrivateKey
	case b.Token == "" || b.AppId != 0 || b.PrivateKey != "":
		return nil, invalid("auth", "a token is connected with token alone")
	}
	c, err := s.importSource(h.Web(), auth, b.AppId, secret)
	if err != nil {
		return nil, invalid("private_key", err.Error())
	}
	who, err := trySource(ctx, c, auth, b.AppId)
	if err != nil {
		return nil, invalid("auth", sourceError(err))
	}
	out, err := s.addConnection(ctx, eid, b.Name, "github", h.Web(), auth, secret, app, who, b.Orgs)
	if err != nil {
		return nil, err
	}
	return api.CreateImportConnection201JSONResponse(out), nil
}

func (s *Server) UpdateImportConnection(ctx context.Context, req api.UpdateImportConnectionRequestObject) (api.UpdateImportConnectionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	was, err := importConnection(ctx, eid, req.ConnectionId)
	if err != nil {
		return nil, err
	}
	b := req.Body
	arg := db.UpdateImportConnectionParams{EnterpriseID: eid, ID: was.Id, Name: b.Name, Now: s.now()}
	secret := b.Token
	if was.Auth == api.ImportAuthApp {
		secret = b.PrivateKey
	}
	if (b.Token != nil || b.PrivateKey != nil) && (secret == nil || (b.Token != nil && b.PrivateKey != nil)) {
		return nil, invalid("auth", "how a connection signs in can't change: make another")
	}
	if secret != nil && was.Auth == api.ImportAuthOauth {
		return nil, invalid("token", "An OAuth connection gets its tokens from GitLab: connect it again instead.")
	}
	if secret != nil {
		who, err := s.tryConnection(ctx, string(was.Kind), was.Host, string(was.Auth), was.AppId, *secret)
		if err != nil {
			return nil, err
		}
		sealed, err := s.sealSecret(ctx, "import_connections", "secret", was.Id, *secret)
		if err != nil {
			return nil, err
		}
		arg.Sealed, arg.Account, arg.ExpiresAt = &sealed, who.account, who.expires
	}
	err = q(ctx).UpdateImportConnection(ctx, arg)
	if store.IsUniqueViolation(err, "import_connections_name") {
		return nil, problem(http.StatusConflict, "already_exists", "Another connection has that name.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	if b.Orgs != nil {
		if err := grantConnection(ctx, eid, was.Id, *b.Orgs); err != nil {
			return nil, err
		}
	}
	out, err := importConnection(ctx, eid, was.Id)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "import_connection:"+was.Id.String(), map[string]any{"connection": out, "was": was, "secret_changed": secret != nil}
	return api.UpdateImportConnection200JSONResponse(out), nil
}

func (s *Server) DeleteImportConnection(ctx context.Context, req api.DeleteImportConnectionRequestObject) (api.DeleteImportConnectionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	was, err := importConnection(ctx, eid, req.ConnectionId)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).DeleteImportConnection(ctx, db.DeleteImportConnectionParams{EnterpriseID: eid, ID: was.Id})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusConflict, "in_use", "An import that isn't over uses the connection. Finish or cancel it first.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "import_connection:"+was.Id.String(), map[string]any{"connection": was}
	return api.DeleteImportConnection204Response{}, nil
}

func (s *Server) TestImportConnection(ctx context.Context, req api.TestImportConnectionRequestObject) (api.TestImportConnectionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	conn, err := importConnection(ctx, eid, req.ConnectionId)
	if err != nil {
		return nil, err
	}
	use, err := q(ctx).UseImportConnection(ctx, db.UseImportConnectionParams{ID: conn.Id})
	if err != nil {
		return nil, internalError(err)
	}
	if len(use) == 0 {
		return nil, notFound()
	}
	out := api.ImportConnectionTest{Installations: []api.ImportInstallation{}}
	var who sourceAccount
	var c *github.Client
	if use[0].Kind == "gitlab" {
		var gc *gitlab.Client
		if gc, _, err = s.openGitlab(ctx, conn.Id, use[0].Host, use[0].Auth, use[0].Secret, 0); err != nil {
			return nil, apiLater(err)
		}
		who, err = tryGitlab(ctx, gc)
	} else if giteaKind(use[0].Kind) {
		gc, err := s.openGitea(ctx, conn.Id, use[0].Kind, use[0].Host, use[0].Secret)
		if err != nil {
			return nil, err
		}
		who, err = tryGitea(ctx, gc)
	} else {
		if c, err = s.openSource(ctx, conn.Id, use[0].Host, use[0].Auth, use[0].AppID, use[0].Secret); err != nil {
			return nil, err
		}
		who, err = trySource(ctx, c, use[0].Auth, use[0].AppID)
	}
	out.Account = who.account
	if err == nil && use[0].Auth == "app" {
		if who.appURL != "" {
			out.InstallUrl = who.appURL + "/installations/new"
		}
		out.Installations, err = installations(ctx, c)
	}
	if err != nil {
		out.Problem = sourceError(err)
	}
	if err := q(ctx).ImportConnectionChecked(ctx, db.ImportConnectionCheckedParams{ID: conn.Id, Account: who.account, ExpiresAt: who.expires,
		Err: out.Problem, Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "import_connection:"+conn.Id.String(), map[string]any{"problem": out.Problem}
	return api.TestImportConnection200JSONResponse(out), nil
}

func installations(ctx context.Context, c *github.Client) ([]api.ImportInstallation, error) {
	out := []api.ImportInstallation{}
	ins, err := c.Installations(ctx)
	for _, i := range ins {
		x := api.ImportInstallation{Account: i.Account.Login, AllRepos: i.Selection == "all", Suspended: i.SuspendedAt != nil,
			MissingPermissions: []string{}, Url: under(c.Host.Web(), i.HTMLURL)}
		for p := range github.Permissions {
			if i.Permissions[p] == "" {
				x.MissingPermissions = append(x.MissingPermissions, p)
			}
		}
		slices.Sort(x.MissingPermissions)
		out = append(out, x)
	}
	return out, err
}

// --- registering an App on GitHub ---

func (s *Server) StartGithubApp(ctx context.Context, req api.StartGithubAppRequestObject) (api.StartGithubAppResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if s.baseURL == "" {
		return nil, problem(http.StatusServiceUnavailable, "no_base_url", "This server doesn't know its own address (HAGANE_BASE_URL), so GitHub couldn't send you back.")
	}
	host := b.Host
	if host == "" {
		host = githubHost
	}
	h, err := github.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, invalid("host", err.Error())
	}
	// The page may post a form there and nowhere else (web.CSP).
	if w := h.Web(); w != githubHost && !s.imports.Insecure {
		return nil, invalid("host", "only github.com can be used here; make the App at your own address, and connect it with its id and key")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, internalError(err)
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	optional := make([]string, len(b.OptionalPermissions))
	for i, p := range b.OptionalPermissions {
		optional[i] = string(p)
	}
	form, err := h.Register(b.Organization, b.Name, s.baseURL, s.baseURL+"/enterprises/"+url.PathEscape(req.Enterprise)+"/settings/imports/github", state, optional...)
	if err != nil {
		return nil, invalid("organization", err.Error())
	}
	hash := sha256.Sum256([]byte(state))
	if err := q(ctx).BeginImportApp(ctx, db.BeginImportAppParams{EnterpriseID: eid, StateHash: hash[:], Kind: "github", Name: b.Name, Host: h.Web(),
		ExpiresAt: s.now().Add(importAppFlow), Now: s.now()}); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "enterprise:"+eid.String(), map[string]any{"name": b.Name, "host": h.Web(), "organization": b.Organization}
	return api.StartGithubApp200JSONResponse{Action: form.Action, Manifest: form.Manifest}, nil
}

func (s *Server) FinishGithubApp(ctx context.Context, req api.FinishGithubAppRequestObject) (api.FinishGithubAppResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256([]byte(req.Body.State))
	flows, err := q(ctx).TakeImportApp(ctx, db.TakeImportAppParams{EnterpriseID: eid, StateHash: hash[:], Kind: "github", Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if len(flows) == 0 {
		return nil, invalid("state", "this didn't begin in your session, or was used already, or is over an hour old: begin again")
	}
	f := flows[0]
	h, err := github.ParseHost(f.Host, s.imports.Insecure)
	if err != nil {
		return nil, internalError(err)
	}
	// Tried before the code is spent, as the key comes only once.
	if _, err := s.sealSecret(ctx, "import_connections", "secret", uuid.New(), "x"); err != nil {
		return nil, err
	}
	a, err := (&github.Client{Host: h, HTTP: s.imports.HTTP, Now: s.now}).Convert(ctx, req.Body.Code)
	if err != nil {
		return nil, invalid("code", sourceError(err))
	}
	name := f.Name
	rows, err := q(ctx).ImportConnections(ctx, db.ImportConnectionsParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	// Nor is it lost to a name taken meanwhile.
	if slices.ContainsFunc(rows, func(c db.ImportConnectionsRow) bool { return strings.EqualFold(c.Name, name) }) {
		name = fmt.Sprintf("%s (App %d)", name, a.ID)
	}
	out, err := s.addConnection(ctx, eid, name, "github", h.Web(), "app", a.PEM, &a.ID, sourceAccount{account: a.Owner, appURL: under(h.Web(), a.URL)}, nil)
	if err != nil {
		return nil, err
	}
	return api.FinishGithubApp201JSONResponse(out), nil
}

// --- what an org may import ---

func (s *Server) ListOrgImportConnections(ctx context.Context, req api.ListOrgImportConnectionsRequestObject) (api.ListOrgImportConnectionsResponseObject, error) {
	org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	rows, err := q(ctx).OrgImportConnections(ctx, org.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.OrgImportConnectionPage{Items: []api.OrgImportConnection{}}
	for _, r := range rows {
		page.Items = append(page.Items, api.OrgImportConnection{Id: r.ID, Name: r.Name, Kind: api.ImportSourceKind(r.Kind), Host: r.Host,
			Account: r.Account, Problem: r.Problem})
	}
	return api.ListOrgImportConnections200JSONResponse(page), nil
}

func (s *Server) ListImportSources(ctx context.Context, req api.ListImportSourcesRequestObject) (api.ListImportSourcesResponseObject, error) {
	org, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	use, err := q(ctx).UseImportConnection(ctx, db.UseImportConnectionParams{ID: req.ConnectionId, OrgID: &org.OrgID})
	if err != nil {
		return nil, internalError(err)
	}
	if len(use) == 0 {
		return nil, notFound()
	}
	// The cursor is an installation, by its place, and a page of its repos.
	at, page := 0, 1
	if c := string(req.Params.Cursor); c != "" {
		v, err := decodeCursor(c)
		if err != nil {
			return nil, err
		}
		if n, err := fmt.Sscanf(v, "%d:%d", &at, &page); err != nil || n != 2 || at < 0 || page < 1 {
			return nil, invalid("cursor", "not a cursor of this list")
		}
	}
	if giteaKind(use[0].Kind) {
		return s.giteaSources(ctx, req.ConnectionId, use[0].Kind, use[0].Host, use[0].Secret, string(req.Params.Cursor))
	}
	if use[0].Kind == "gitlab" {
		return s.gitlabSources(ctx, req.ConnectionId, use[0].Host, use[0].Auth, use[0].Secret, string(req.Params.Cursor))
	}
	c, err := s.openSource(ctx, req.ConnectionId, use[0].Host, use[0].Auth, use[0].AppID, use[0].Secret)
	if err != nil {
		return nil, err
	}
	repos, next, err := sourceRepos(ctx, c, use[0].Auth == "app", at, page)
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "source_unavailable", sourceError(err))
	}
	out := api.ImportSourcePage{Items: []api.ImportSource{}, NextCursor: next}
	for _, r := range repos {
		out.Items = append(out.Items, api.ImportSource{Source: r.FullName, Name: r.Name, Description: r.Description, Private: r.Private,
			Archived: r.Archived, Fork: r.Fork, SizeKib: r.SizeKiB})
	}
	return api.ListImportSources200JSONResponse(out), nil
}

func sourceRepos(ctx context.Context, c *github.Client, app bool, at, page int) ([]github.Repo, string, error) {
	if !app {
		repos, more, err := c.ReposPage(ctx, false, page)
		if err != nil || !more {
			return repos, "", err
		}
		return repos, encodeCursor(fmt.Sprintf("0:%d", page+1)), nil
	}
	ins, err := c.Installations(ctx)
	if err != nil {
		return nil, "", err
	}
	ins = slices.DeleteFunc(ins, func(i github.Installation) bool { return i.SuspendedAt != nil })
	if at >= len(ins) {
		return nil, "", nil
	}
	tok, _, err := c.InstallationToken(ctx, ins[at].ID, nil, map[string]string{"metadata": "read"})
	if err != nil {
		return nil, "", err
	}
	as := *c
	as.Auth = github.Token(tok)
	repos, more, err := as.ReposPage(ctx, true, page)
	switch {
	case err != nil:
		return nil, "", err
	case more:
		return repos, encodeCursor(fmt.Sprintf("%d:%d", at, page+1)), nil
	case at+1 < len(ins):
		return repos, encodeCursor(fmt.Sprintf("%d:1", at+1)), nil
	}
	return repos, "", nil
}
