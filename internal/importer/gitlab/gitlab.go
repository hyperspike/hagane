package gitlab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

const (
	forge = "GitLab"
	// maxBody caps a response. A description can be a million characters.
	maxBody  = 128 << 20
	maxPages = 10000
)

// Host is a GitLab server.
type Host struct{ web string }

// ParseHost makes a Host of the address people use in a browser. Only
// https, unless insecure (tests). One served under a path isn't taken.
func ParseHost(address string, insecure bool) (Host, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return Host{}, errors.New("a GitLab address is https:// and a host name, and nothing more")
	}
	if u.Scheme != "https" && !(insecure && u.Scheme == "http") {
		return Host{}, errors.New("a GitLab address must be https")
	}
	return Host{web: u.Scheme + "://" + strings.ToLower(u.Host)}, nil
}

// Web is the server's address in a browser.
func (h Host) Web() string { return h.web }

// Client calls a Host. As GitHub's, it follows no redirect, never retries
// and never sleeps: a rate limit comes back as *importer.RateLimited. HTTP
// should be internal/egress's.
type Client struct {
	Host Host
	HTTP *http.Client
	// Auth gives the token to send: a group's, a person's or OAuth's, all
	// of which GitLab takes as a bearer.
	Auth func(context.Context) (string, error)
	Now  func() time.Time
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// get reads path, which follows /api/v4, and gives the path of the next
// page, "" after the last.
func (c *Client) get(ctx context.Context, path string, out any) (string, error) {
	h, err := c.send(ctx, http.MethodGet, c.Host.web+"/api/v4"+path, nil, out)
	if err != nil {
		return "", err
	}
	return c.nextPage(h.Get("Link")), nil
}

func (c *Client) send(ctx context.Context, method, address string, form url.Values, out any) (http.Header, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hagane-importer")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if c.Auth != nil {
		tok, err := c.Auth(ctx)
		if err != nil {
			return nil, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBody {
		return nil, errors.New("GitLab's answer is too large")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, c.refusal(res, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return nil, fmt.Errorf("reading GitLab's answer: %w", err)
		}
	}
	return res.Header, nil
}

func (c *Client) refusal(res *http.Response, body []byte) error {
	if res.StatusCode == http.StatusTooManyRequests {
		return &importer.RateLimited{Forge: forge, Until: c.until(res.Header)}
	}
	// A message is a string, or an object of a field's faults; OAuth's is
	// error_description.
	var m struct {
		Message     json.RawMessage `json:"message"`
		Error       string          `json:"error"`
		Description string          `json:"error_description"`
	}
	_ = json.Unmarshal(body, &m)
	msg := string(bytes.TrimSpace(m.Message))
	var s string
	if json.Unmarshal(m.Message, &s) == nil {
		msg = s
	}
	for _, x := range []string{m.Description, m.Error} {
		if msg == "" || msg == "null" {
			msg = x
		}
	}
	if len(msg) > 500 {
		msg = msg[:500]
	}
	return &importer.Error{Forge: forge, Status: res.StatusCode, Message: strings.ToValidUTF8(msg, ""), Location: res.Header.Get("Location")}
}

// until is when a limit ends: Retry-After, else RateLimit-Reset, else in a
// minute, since some of GitLab's say neither. Never more than a day.
func (c *Client) until(h http.Header) time.Time {
	now := c.now()
	at := now.Add(time.Minute)
	if n, err := strconv.Atoi(h.Get("Retry-After")); err == nil && n >= 0 {
		at = now.Add(time.Duration(min(n, 86400)) * time.Second)
	} else if n, err := strconv.ParseInt(h.Get("RateLimit-Reset"), 10, 64); err == nil {
		at = time.Unix(n+1, 0)
	}
	if least := now.Add(time.Second); at.Before(least) {
		return least
	}
	if most := now.Add(24 * time.Hour); at.After(most) {
		return most
	}
	return at
}

var linkNext = regexp.MustCompile(`<([^>]*)>;\s*rel="next"`)

// nextPage is the path of a Link header's next page. The links have the
// address the server believes it has, which behind a proxy may be another,
// so only what follows /api/v4 is used, on the address we know.
func (c *Client) nextPage(link string) string {
	m := linkNext.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	u, err := url.Parse(m[1])
	if err != nil {
		return ""
	}
	path, ok := strings.CutPrefix(u.EscapedPath(), "/api/v4/")
	if !ok {
		return ""
	}
	return "/" + path + "?" + u.RawQuery
}

// page reads one page of a listing. next, "" at first, is what the page
// before gave.
func page[T any](ctx context.Context, c *Client, first, next string) ([]T, string, error) {
	if next == "" {
		next = first
	}
	var out []T
	next, err := c.get(ctx, next, &out)
	return out, next, err
}

func all[T any](ctx context.Context, c *Client, path string, most int) (out []T, err error) {
	next := ""
	for range maxPages {
		var p []T
		if p, next, err = page[T](ctx, c, path, next); err != nil {
			return nil, err
		}
		if out = append(out, p...); len(out) > most {
			return nil, fmt.Errorf("GitLab lists more than %d", most)
		}
		if next == "" {
			return out, nil
		}
	}
	return nil, errors.New("GitLab's listing doesn't end")
}

// Access levels, as GitLab numbers them.
const (
	Planner  = 15
	Reporter = 20
)

type access struct {
	Level int `json:"access_level"`
}

// Project is one, as GitLab describes it.
type Project struct {
	ID            int64    `json:"id"`
	Path          string   `json:"path"`
	FullPath      string   `json:"path_with_namespace"`
	Description   string   `json:"description"`
	DefaultBranch string   `json:"default_branch"`
	Topics        []string `json:"topics"`
	Visibility    string   `json:"visibility"` // public, internal or private
	Archived      bool     `json:"archived"`
	Empty         bool     `json:"empty_repo"`
	LFS           bool     `json:"lfs_enabled"`
	Issues        string   `json:"issues_access_level"` // disabled, private or enabled
	Merges        string   `json:"merge_requests_access_level"`
	Wiki          string   `json:"wiki_access_level"`
	Fork          *struct {
		ID int64 `json:"id"`
	} `json:"forked_from_project"`
	// Statistics are given to a Reporter or above.
	Statistics *struct {
		Repository int64 `json:"repository_size"` // in bytes
		LFS        int64 `json:"lfs_objects_size"`
	} `json:"statistics"`
	Permissions struct {
		Project *access `json:"project_access"`
		Group   *access `json:"group_access"`
	} `json:"permissions"`
}

// Access is the level the credential has in it, 0 when GitLab doesn't say.
// Below Planner, confidential issues are missing from every listing, and
// nothing says so.
func (p Project) Access() int {
	n := 0
	for _, a := range []*access{p.Permissions.Project, p.Permissions.Group} {
		if a != nil {
			n = max(n, a.Level)
		}
	}
	return n
}

// Project reads one by its full path. A renamed one is an *importer.Error
// with a Location.
func (c *Client) Project(ctx context.Context, path string) (Project, error) {
	var p Project
	_, err := c.get(ctx, "/projects/"+url.PathEscape(path)+"?statistics=true", &p)
	return p, err
}

// ProjectsPage lists the projects the credential is a member of, by group
// or alone, those of subgroups too.
func (c *Client) ProjectsPage(ctx context.Context, next string) ([]Project, string, error) {
	return page[Project](ctx, c, "/projects?membership=true&order_by=id&sort=asc&pagination=keyset&per_page=100", next)
}

// Account is who did something. A zero one is an account since deleted.
type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"username"`
	URL   string `json:"web_url"`
}

// User is who the credential acts as.
func (c *Client) User(ctx context.Context) (Account, error) {
	var a Account
	_, err := c.get(ctx, "/user", &a)
	return a, err
}

// Token is what GitLab says of the token in use.
type Token struct {
	Scopes  []string
	Expires *time.Time
}

// Token reads it. A group's token is a personal one of its bot. An OAuth
// token isn't one, and gives an error of status 401 or more.
func (c *Client) Token(ctx context.Context) (Token, error) {
	var t struct {
		Scopes  []string `json:"scopes"`
		Expires string   `json:"expires_at"` // a date
	}
	if _, err := c.get(ctx, "/personal_access_tokens/self", &t); err != nil {
		return Token{}, err
	}
	out := Token{Scopes: t.Scopes}
	if at, err := time.Parse(time.DateOnly, t.Expires); err == nil {
		out.Expires = &at
	}
	return out, nil
}

func project(id int64) string { return "/projects/" + strconv.FormatInt(id, 10) }

// RefNames lists a project's branches ("branches") or tags ("tags"), up to
// most, and says whether that is all.
func (c *Client) RefNames(ctx context.Context, id int64, kind string, most int) (names []string, whole bool, err error) {
	type ref struct {
		Name string `json:"name"`
	}
	for next, first := "", project(id)+"/repository/"+kind+"?per_page=100"; ; {
		var p []ref
		if p, next, err = page[ref](ctx, c, first, next); err != nil {
			return nil, false, err
		}
		for _, r := range p {
			names = append(names, r.Name)
		}
		if len(names) > most {
			return names[:most], false, nil
		}
		if next == "" {
			return names, true, nil
		}
	}
}

// File reads a small file at a ref, "" when there is none.
func (c *Client) File(ctx context.Context, id int64, path, ref string) (string, error) {
	var f struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	_, err := c.get(ctx, project(id)+"/repository/files/"+url.PathEscape(path)+"?ref="+url.QueryEscape(ref), &f)
	if importer.Status(err) == http.StatusNotFound {
		return "", nil
	}
	if err != nil || f.Encoding != "base64" {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(f.Content)
	return string(b), err
}

// --- OAuth ---

// Grant is a pair of OAuth tokens. Using Refresh ends both.
type Grant struct {
	Access, Refresh string
	Expires         time.Time
}

func (c *Client) grant(ctx context.Context, form url.Values) (Grant, error) {
	var g struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Lasts   int64  `json:"expires_in"`
	}
	now := c.now() // before asking, so that it never seems to last longer
	if _, err := c.send(ctx, http.MethodPost, c.Host.web+"/oauth/token", form, &g); err != nil {
		return Grant{}, err
	}
	if g.Access == "" || g.Refresh == "" || g.Lasts <= 0 {
		return Grant{}, errors.New("GitLab gave no token that can be renewed")
	}
	return Grant{Access: g.Access, Refresh: g.Refresh, Expires: now.Add(time.Duration(min(g.Lasts, 86400)) * time.Second)}, nil
}

// App is an OAuth application an admin made on GitLab.
type App struct{ ID, Secret, Redirect string }

// Scopes are what an import reads with.
var Scopes = []string{"read_api", "read_repository"}

// AuthorizeURL is where a person says yes. challenge is the S256 of the
// verifier that Exchange takes.
func (h Host) AuthorizeURL(a App, state, challenge string) string {
	return h.web + "/oauth/authorize?" + url.Values{"client_id": {a.ID}, "redirect_uri": {a.Redirect}, "response_type": {"code"}, "state": {state},
		"scope": {strings.Join(Scopes, " ")}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}}.Encode()
}

// Exchange turns the code GitLab sent a person back with into tokens.
func (c *Client) Exchange(ctx context.Context, a App, code, verifier string) (Grant, error) {
	return c.grant(ctx, url.Values{"client_id": {a.ID}, "client_secret": {a.Secret}, "redirect_uri": {a.Redirect}, "grant_type": {"authorization_code"},
		"code": {code}, "code_verifier": {verifier}})
}

// Renew gives a new pair. The old one is dead once GitLab has answered, so
// the new one must be stored before it is used.
func (c *Client) Renew(ctx context.Context, a App, refresh string) (Grant, error) {
	return c.grant(ctx, url.Values{"client_id": {a.ID}, "client_secret": {a.Secret}, "redirect_uri": {a.Redirect}, "grant_type": {"refresh_token"},
		"refresh_token": {refresh}})
}
