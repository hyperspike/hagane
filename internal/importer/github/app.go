package github

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Permissions are what the importer's App may do: read, and nothing else.
// The optional ones are asked for only when the admin wants what they give.
// An App installed without organization_projects imports no projects, and
// one without repository_advisories no security advisories; the report and
// the plan say so.
var (
	Permissions = map[string]string{"contents": "read", "issues": "read", "metadata": "read", "organization_projects": "read", "pull_requests": "read",
		"repository_advisories": "read"}
	OptionalPermissions = map[string]string{
		"administration": "read", // report branch protection
		"members":        "read", // help suggest who is who
	}
)

var orgName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

// Registration is a form the admin's browser posts to GitHub, which then
// makes the App (GitHub's manifest flow).
type Registration struct {
	// Action is where to post, state included.
	Action string
	// Manifest is the form's one field, "manifest".
	Manifest string
}

// Register fills in the form for an App of org's own. GitHub sends the
// browser to redirect with a code, for Convert, and state. The App has no
// webhook, so GitHub never has to reach Hagane, and is private, so only
// org can install it.
func (h Host) Register(org, name, home, redirect, state string, optional ...string) (Registration, error) {
	if !orgName.MatchString(org) {
		return Registration{}, errors.New("that isn't a GitHub organization's name")
	}
	perms := map[string]string{}
	for k, v := range Permissions {
		perms[k] = v
	}
	for _, k := range optional {
		v, ok := OptionalPermissions[k]
		if !ok {
			return Registration{}, errors.New("the importer has no use for the permission " + k)
		}
		perms[k] = v
	}
	m, err := json.Marshal(map[string]any{
		"name": name, "url": home, "redirect_url": redirect, "public": false, "default_permissions": perms,
		"description": "Lets Hagane read repositories to import them. It can't change anything.",
	})
	if err != nil {
		return Registration{}, err
	}
	return Registration{Manifest: string(m),
		Action: h.web + "/organizations/" + org + "/settings/apps/new?" + url.Values{"state": {state}}.Encode()}, nil
}

// App is a registered App. PEM is its private key, a secret.
type App struct {
	ID       int64
	Slug     string
	Name     string
	ClientID string
	Owner    string
	URL      string
	PEM      string
}

type appJSON struct {
	ID       int64  `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	ClientID string `json:"client_id"`
	HTMLURL  string `json:"html_url"`
	PEM      string `json:"pem"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
}

func (a appJSON) app() App {
	return App{ID: a.ID, Slug: a.Slug, Name: a.Name, ClientID: a.ClientID, Owner: a.Owner.Login, URL: a.HTMLURL, PEM: a.PEM}
}

// Convert exchanges the code GitHub sent the browser back with for the App
// and its key. A code works once. The webhook and client secrets that come
// too aren't read: nothing here uses them.
func (c *Client) Convert(ctx context.Context, code string) (App, error) {
	var a appJSON
	if _, err := c.do(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", nil, &a); err != nil {
		return App{}, err
	}
	if _, err := parseKey(a.PEM); err != nil || a.ID == 0 {
		return App{}, errors.New("GitHub's answer has no App in it")
	}
	return a.app(), nil
}

func parseKey(s string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		return nil, errors.New("the App's private key isn't in PEM form")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(b.Bytes); err == nil {
		if r, ok := k.(*rsa.PrivateKey); ok {
			return r, nil
		}
	}
	// Not the parser's error, which could quote the key.
	return nil, errors.New("the App's private key isn't an RSA key")
}

// AsApp returns a client that signs in as the App itself, which may only
// ask about the App and make its installations' tokens.
func (c *Client) AsApp(id int64, key string) (*Client, error) {
	k, err := parseKey(key)
	if err != nil {
		return nil, err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: k}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, err
	}
	out := *c
	out.Auth = func(context.Context) (string, error) {
		// GitHub takes ten minutes at most, and advises starting a minute
		// ago in case the clocks differ.
		now := c.now()
		return jwt.Signed(signer).Claims(jwt.Claims{Issuer: strconv.FormatInt(id, 10),
			IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)), Expiry: jwt.NewNumericDate(now.Add(8 * time.Minute))}).Serialize()
	}
	return &out, nil
}

// GetApp reads the App a client is signed in as: a pasted id and key are
// checked with it.
func (c *Client) GetApp(ctx context.Context) (App, error) {
	var a appJSON
	_, err := c.do(ctx, http.MethodGet, "/app", nil, &a)
	return a.app(), err
}

// Installation is an account the App is installed on.
type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	// Selection is all, or selected for chosen repos.
	Selection   string            `json:"repository_selection"`
	Permissions map[string]string `json:"permissions"`
	SuspendedAt *time.Time        `json:"suspended_at"`
	HTMLURL     string            `json:"html_url"`
}

// Installations lists the App's installations. The id that GitHub adds to
// the setup URL is never used, since anybody can write one there.
func (c *Client) Installations(ctx context.Context) ([]Installation, error) {
	var out []Installation
	err := pages(ctx, c, "/app/installations?per_page="+strconv.Itoa(perPage), func(p []Installation) error {
		out = append(out, p...)
		return nil
	})
	return out, err
}

// maxTokenRepos is how many repos GitHub lets one token name.
const maxTokenRepos = 500

// InstallationToken makes a token that lasts an hour, for the repos and
// permissions given and no others. No repos means all the installation
// has, for listing them.
func (c *Client) InstallationToken(ctx context.Context, installation int64, repos []int64, perms map[string]string) (token string, expires time.Time, err error) {
	if len(repos) > maxTokenRepos {
		return "", time.Time{}, errors.New("a token is for 500 repositories at most")
	}
	if len(perms) == 0 {
		return "", time.Time{}, errors.New("a token needs its permissions named, or it would get all the App has")
	}
	in := map[string]any{"permissions": perms}
	if len(repos) > 0 {
		in["repository_ids"] = repos
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if _, err := c.do(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(installation, 10)+"/access_tokens", in, &out); err != nil {
		return "", time.Time{}, err
	}
	if out.Token == "" {
		return "", time.Time{}, errors.New("GitHub's answer has no token in it")
	}
	return out.Token, out.ExpiresAt, nil
}

// RepoInstallation is the installation that gives a client signed in as
// the App a repo; a 404 when none does.
func (c *Client) RepoInstallation(ctx context.Context, owner, name string) (int64, error) {
	var in Installation
	_, err := c.do(ctx, http.MethodGet, repoPath(owner, name)+"/installation", nil, &in)
	return in.ID, err
}
