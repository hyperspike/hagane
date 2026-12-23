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
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Host.api+path, body)
	if err != nil {
		return "", err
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
			return "", err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxBody {
		return "", errors.New("GitHub's answer is too large")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", c.refusal(res, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return "", fmt.Errorf("reading GitHub's answer: %w", err)
		}
	}
	return c.nextPage(res.Header.Get("Link")), nil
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
	// SizeKiB is about what the repo takes on GitHub's disks, and lags.
	SizeKiB  int64  `json:"size"`
	CloneURL string `json:"clone_url"`
}

// Repo reads one repo. A renamed one is an *Error with its Location.
func (c *Client) Repo(ctx context.Context, owner, name string) (Repo, error) {
	var r Repo
	_, err := c.do(ctx, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, &r)
	return r, err
}

// InstallationRepos lists what an installation's token can read.
func (c *Client) InstallationRepos(ctx context.Context) ([]Repo, error) {
	var out []Repo
	err := pages(ctx, c, "/installation/repositories?per_page="+strconv.Itoa(perPage), func(p struct {
		Repositories []Repo `json:"repositories"`
	}) error {
		out = append(out, p.Repositories...)
		return nil
	})
	return out, err
}
