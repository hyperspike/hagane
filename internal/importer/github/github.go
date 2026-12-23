// Package github reads a GitHub server for the importer
// (docs/design/importers.md §8): github.com, a GHE.com subdomain or GitHub
// Enterprise Server, as a GitHub App's installation or with a token.
//
// It never follows a redirect (a renamed repo answers with one, and the
// credential goes nowhere else), never retries, and never sleeps: a rate
// limit comes back as *RateLimited, so the worker can put the repo down
// until then and take up another's.
package github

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
)

const (
	perPage = 100
	// maxBody caps a response: a page is a hundred items, whose bodies
	// GitHub keeps to 65,536 characters.
	maxBody = 64 << 20
	// maxPages caps a listing, against a server that never ends one.
	maxPages = 10000
)

// Host is a GitHub server.
type Host struct {
	web, api string // without a trailing slash
}

// ParseHost makes a Host of the address people use in a browser, such as
// https://github.com. Only https, unless insecure (tests).
func ParseHost(address string, insecure bool) (Host, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return Host{}, errors.New("a GitHub address is https:// and a host name, and nothing more")
	}
	if u.Scheme != "https" && !(insecure && u.Scheme == "http") {
		return Host{}, errors.New("a GitHub address must be https")
	}
	host := strings.ToLower(u.Host)
	web := u.Scheme + "://" + host
	switch {
	case host == "github.com" || host == "www.github.com":
		return Host{web: "https://github.com", api: "https://api.github.com"}, nil
	case strings.HasSuffix(host, ".ghe.com"):
		return Host{web: web, api: u.Scheme + "://api." + host}, nil
	}
	return Host{web: web, api: web + "/api/v3"}, nil
}

// Web is the server's address in a browser.
func (h Host) Web() string { return h.web }

// Client calls a Host. HTTP should be internal/egress's: it must not
// follow redirects.
type Client struct {
	Host Host
	HTTP *http.Client
	// Auth gives the token to send, "" for none.
	Auth func(context.Context) (string, error)
	Now  func() time.Time
}

// Token is an Auth that always sends t.
func Token(t string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return t, nil }
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// RateLimited says GitHub wants no more requests before Until.
type RateLimited struct{ Until time.Time }

func (e *RateLimited) Error() string {
	return "GitHub's rate limit is reached until " + e.Until.UTC().Format(time.RFC3339)
}

// Error is a refusal by GitHub.
type Error struct {
	Status  int
	Message string
	// Needs is what permission GitHub says would have done
	// (X-Accepted-GitHub-Permissions), such as "contents=read".
	Needs string
	// Location is where a redirect leads: the repo was renamed or moved.
	Location string
}

func (e *Error) Error() string {
	s := fmt.Sprintf("GitHub answered %d", e.Status)
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Needs != "" {
		s += " (it needs the permission " + e.Needs + ")"
	}
	return s
}

// Status is the HTTP status of a refusal, or 0.
func Status(err error) int {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// do sends one request, and decodes its answer into out. It returns the
// path of the next page, if there is one.
func (c *Client) do(ctx context.Context, method, path string, in, out any) (next string, err error) {
	h, err := c.send(ctx, method, path, in, out)
	if err != nil {
		return "", err
	}
	return c.nextPage(h.Get("Link")), nil
}

func (c *Client) send(ctx context.Context, method, path string, in, out any) (http.Header, error) {
	return c.sendTo(ctx, method, c.Host.api+path, in, out)
}

func (c *Client) sendTo(ctx context.Context, method, url string, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "hagane-importer")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Auth != nil {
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
		return nil, errors.New("GitHub's answer is too large")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, c.refusal(res, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return nil, fmt.Errorf("reading GitHub's answer: %w", err)
		}
	}
	return res.Header, nil
}

func (c *Client) refusal(res *http.Response, body []byte) error {
	var m struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &m)
	if until, ok := c.limited(res, m.Message); ok {
		return &RateLimited{Until: until}
	}
	if len(m.Message) > 500 {
		m.Message = m.Message[:500]
	}
	return &Error{Status: res.StatusCode, Message: strings.ToValidUTF8(m.Message, ""), Needs: res.Header.Get("X-Accepted-GitHub-Permissions"),
		Location: res.Header.Get("Location")}
}

// limited says whether a refusal is a rate limit, and until when, in the
// order GitHub gives: retry-after, then the reset once nothing remains,
// then at least a minute.
func (c *Client) limited(res *http.Response, message string) (time.Time, bool) {
	if res.StatusCode != http.StatusForbidden && res.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	now := c.now()
	least := now.Add(time.Second)
	if n, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && n >= 0 {
		return latest(now.Add(time.Duration(min(n, 86400))*time.Second), least), true
	}
	if res.Header.Get("X-RateLimit-Remaining") == "0" {
		if at, err := strconv.ParseInt(res.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			// A second late, as the header is in whole seconds. Never
			// more than a day: the clocks may differ.
			until := time.Unix(at+1, 0)
			if most := now.Add(24 * time.Hour); until.After(most) {
				until = most
			}
			return latest(until, least), true
		}
	}
	if res.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(message), "rate limit") {
		return now.Add(time.Minute), true
	}
	return time.Time{}, false
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

var linkNext = regexp.MustCompile(`<([^>]*)>;\s*rel="next"`)

// nextPage is the path of a Link header's next page. A link that leaves
// the API is no page: the token would go with it.
func (c *Client) nextPage(link string) string {
	m := linkNext.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	path, ok := strings.CutPrefix(m[1], c.Host.api+"/")
	if !ok {
		return ""
	}
	return "/" + path
}

// pages calls each with every page of a listing.
func pages[T any](ctx context.Context, c *Client, path string, each func(T) error) error {
	for range maxPages {
		var page T
		next, err := c.do(ctx, http.MethodGet, path, nil, &page)
		if err != nil {
			return err
		}
		if err := each(page); err != nil || next == "" {
			return err
		}
		path = next
	}
	return errors.New("GitHub's listing doesn't end")
}

// Repo is a repository as GitHub describes it.
type Repo struct {
	ID            int64    `json:"id"`
	Name          string   `json:"name"`
	FullName      string   `json:"full_name"`
	Description   string   `json:"description"`
	DefaultBranch string   `json:"default_branch"`
	Topics        []string `json:"topics"`
	Private       bool     `json:"private"`
	Visibility    string   `json:"visibility"`
	Archived      bool     `json:"archived"`
	Disabled      bool     `json:"disabled"`
	Fork          bool     `json:"fork"`
	HasWiki       bool     `json:"has_wiki"`
	HasIssues     bool     `json:"has_issues"`
	// SizeKiB is about what the repo takes on GitHub's disks, and lags.
	SizeKiB  int64  `json:"size"`
	CloneURL string `json:"clone_url"`
}

// Repo reads one repo. A renamed one is an *Error with its Location.
func (c *Client) Repo(ctx context.Context, owner, name string) (Repo, error) {
	var r Repo
	_, err := c.do(ctx, http.MethodGet, repoPath(owner, name), nil, &r)
	return r, err
}

// ReposPage lists the repos a client can read, a hundred to a page, and
// says whether there are more: an installation's, or a person's with
// their own token.
func (c *Client) ReposPage(ctx context.Context, installation bool, page int) (repos []Repo, more bool, err error) {
	q := "?per_page=" + strconv.Itoa(perPage) + "&page=" + strconv.Itoa(page)
	if installation {
		var p struct {
			Repositories []Repo `json:"repositories"`
		}
		next, err := c.do(ctx, http.MethodGet, "/installation/repositories"+q, nil, &p)
		return p.Repositories, next != "", err
	}
	next, err := c.do(ctx, http.MethodGet, "/user/repos"+q+"&sort=full_name", nil, &repos)
	return repos, next != "", err
}

// User is who a token is.
func (c *Client) User(ctx context.Context) (login string, expires *time.Time, err error) {
	var u struct {
		Login string `json:"login"`
	}
	h, err := c.send(ctx, http.MethodGet, "/user", nil, &u)
	if err != nil {
		return "", nil, err
	}
	// "2026-12-31 08:00:00 UTC", or with an offset.
	v := h.Get("GitHub-Authentication-Token-Expiration")
	for _, layout := range []string{"2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, v); err == nil {
			return u.Login, &t, nil
		}
	}
	return u.Login, nil, nil
}

// RefNames lists a repo's branches ("branches") or tags ("tags") by name,
// up to most of them, and says whether that is all.
func (c *Client) RefNames(ctx context.Context, owner, name, kind string, most int) (names []string, all bool, err error) {
	path := repoPath(owner, name) + "/" + kind + "?per_page=" + strconv.Itoa(perPage)
	err = pages(ctx, c, path, func(p []struct {
		Name string `json:"name"`
	}) error {
		for _, r := range p {
			names = append(names, r.Name)
		}
		if len(names) > most {
			return errEnough
		}
		return nil
	})
	if errors.Is(err, errEnough) {
		return names[:most], false, nil
	}
	return names, err == nil, err
}

var errEnough = errors.New("enough")

// File reads a small file on the default branch, "" when there is none.
func (c *Client) File(ctx context.Context, owner, name, path string) (string, error) {
	var f struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	_, err := c.do(ctx, http.MethodGet, repoPath(owner, name)+"/contents/"+path, nil, &f)
	if Status(err) == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if f.Encoding != "base64" {
		return "", nil // too large to be given this way
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	return string(b), err
}

// Files lists a directory's files on the default branch, none when there
// is no such directory.
func (c *Client) Files(ctx context.Context, owner, name, dir string) ([]string, error) {
	var fs []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	_, err := c.do(ctx, http.MethodGet, repoPath(owner, name)+"/contents/"+dir, nil, &fs)
	if Status(err) == http.StatusNotFound {
		return nil, nil
	}
	var out []string
	for _, f := range fs {
		if f.Type == "file" {
			out = append(out, f.Name)
		}
	}
	return out, err
}

func repoPath(owner, name string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}
