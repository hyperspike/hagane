// Package gitea reads a repository on Gitea or Forgejo, whose APIs are one
// for what an import reads (docs/design/importers.md §8, M6). As on GitHub,
// issues and pull requests share one sequence of numbers, which is kept.
// Neither has confidential issues: who may read a repo reads all of it.
package gitea

import (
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
	// maxBody caps a response.
	maxBody  = 128 << 20
	maxPages = 10000
	// Limit is a page's length: Gitea gives at most 50 unless its admin
	// says otherwise.
	Limit = 50
)

// Host is a Gitea or Forgejo server.
type Host struct{ web string }

// ParseHost makes a Host of the address people use in a browser. Only
// https, unless insecure (tests). One served under a path isn't taken.
func ParseHost(address string, insecure bool) (Host, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return Host{}, errors.New("the address is https:// and a host name, and nothing more")
	}
	if u.Scheme != "https" && !(insecure && u.Scheme == "http") {
		return Host{}, errors.New("the address must be https")
	}
	return Host{web: u.Scheme + "://" + strings.ToLower(u.Host)}, nil
}

// Web is the server's address in a browser.
func (h Host) Web() string { return h.web }

// Client calls a Host with a token. It follows no redirect, never retries
// and never sleeps: a rate limit comes back as *importer.RateLimited. HTTP
// should be internal/egress's.
type Client struct {
	Host  Host
	HTTP  *http.Client
	Token string
	// Forge is "Gitea" or "Forgejo", for a person.
	Forge string
	Now   func() time.Time
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) forge() string {
	if c.Forge == "" {
		return "Gitea"
	}
	return c.Forge
}

// get reads path, which follows /api/v1, and gives the path of the next
// page, "" after the last, and the whole listing's length where it says.
func (c *Client) get(ctx context.Context, path string, out any) (next string, total int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Host.web+"/api/v1"+path, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hagane-importer")
	if c.Token != "" {
		req.Header.Set("Authorization", "token "+c.Token)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return "", 0, err
	}
	if len(b) > maxBody {
		return "", 0, errors.New(c.forge() + "'s answer is too large")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", 0, c.refusal(res, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return "", 0, fmt.Errorf("reading %s's answer: %w", c.forge(), err)
		}
	}
	total, err = strconv.Atoi(res.Header.Get("X-Total-Count"))
	if err != nil {
		total = -1
	}
	return c.nextPage(res.Header.Get("Link")), total, nil
}

func (c *Client) refusal(res *http.Response, body []byte) error {
	if res.StatusCode == http.StatusTooManyRequests {
		return &importer.RateLimited{Forge: c.forge(), Until: c.until(res.Header)}
	}
	var m struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &m)
	if len(m.Message) > 500 {
		m.Message = m.Message[:500]
	}
	return &importer.Error{Forge: c.forge(), Status: res.StatusCode, Message: strings.ToValidUTF8(m.Message, ""), Location: res.Header.Get("Location")}
}

// until is when a limit ends: Retry-After, else in a minute. Never more
// than a day.
func (c *Client) until(h http.Header) time.Time {
	now := c.now()
	at := now.Add(time.Minute)
	if n, err := strconv.Atoi(h.Get("Retry-After")); err == nil && n >= 0 {
		at = now.Add(time.Duration(min(n, 86400)) * time.Second)
	}
	if least := now.Add(time.Second); at.Before(least) {
		return least
	}
	return at
}

var linkNext = regexp.MustCompile(`<([^>]*)>;\s*rel="next"`)

// nextPage is the path of a Link header's next page. The links have the
// address the server believes it has, which behind a proxy may be another,
// so only what follows /api/v1 is used, on the address we know.
func (c *Client) nextPage(link string) string {
	m := linkNext.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	u, err := url.Parse(m[1])
	if err != nil {
		return ""
	}
	path, ok := strings.CutPrefix(u.EscapedPath(), "/api/v1/")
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
	next, _, err := c.get(ctx, next, &out)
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
			return nil, fmt.Errorf("%s lists more than %d", c.forge(), most)
		}
		if next == "" {
			return out, nil
		}
	}
	return nil, errors.New(c.forge() + "'s listing doesn't end")
}

// Account is who did something. Gitea gives a deleted one's as its ghost,
// of id -1.
type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	URL   string `json:"html_url"`
}

func (a *Account) neutral() importer.Account {
	if a == nil || a.ID <= 0 {
		return importer.Account{}
	}
	return importer.Account{ID: a.ID, Login: a.Login, URL: a.URL}
}

// User is who the token acts as.
func (c *Client) User(ctx context.Context) (Account, error) {
	var a Account
	_, _, err := c.get(ctx, "/user", &a)
	return a, err
}

// Version is the server's, as it says it. Forgejo's says so, as
// "7.0.0+gitea-1.22.0".
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	_, _, err := c.get(ctx, "/version", &v)
	return v.Version, err
}

// Repo is one, as Gitea describes it.
type Repo struct {
	ID            int64    `json:"id"`
	FullName      string   `json:"full_name"`
	Description   string   `json:"description"`
	DefaultBranch string   `json:"default_branch"`
	Topics        []string `json:"topics"`
	Private       bool     `json:"private"`
	Internal      bool     `json:"internal"`
	Fork          bool     `json:"fork"`
	Mirror        bool     `json:"mirror"`
	Archived      bool     `json:"archived"`
	Empty         bool     `json:"empty"`
	SizeKiB       int64    `json:"size"`
	HasIssues     bool     `json:"has_issues"`
	HasPulls      bool     `json:"has_pull_requests"`
	HasWiki       bool     `json:"has_wiki"`
	// External is an issue tracker elsewhere, which Gitea links to in
	// place of its own.
	External *struct {
		URL string `json:"external_tracker_url"`
	} `json:"external_tracker"`
}

// Repo reads one, by "owner/name".
func (c *Client) Repo(ctx context.Context, full string) (Repo, error) {
	var r Repo
	_, _, err := c.get(ctx, "/repos/"+repoPath(full), &r)
	return r, err
}

func repoPath(full string) string {
	owner, name, _ := strings.Cut(full, "/")
	return url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// ReposPage lists those the token may read, oldest first.
func (c *Client) ReposPage(ctx context.Context, next string) ([]Repo, string, error) {
	if next == "" {
		next = "/repos/search?sort=created&order=asc&limit=" + strconv.Itoa(Limit) + "&page=1"
	}
	var out struct {
		Data []Repo `json:"data"`
	}
	next, _, err := c.get(ctx, next, &out)
	return out.Data, next, err
}

// RefNames lists a repo's branches ("branches") or tags ("tags"), up to
// most, and says whether that is all.
func (c *Client) RefNames(ctx context.Context, full, kind string, most int) (names []string, whole bool, err error) {
	type ref struct {
		Name string `json:"name"`
	}
	for next, first := "", "/repos/"+repoPath(full)+"/"+kind+"?limit="+strconv.Itoa(Limit)+"&page=1"; ; {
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
func (c *Client) File(ctx context.Context, full, path, ref string) (string, error) {
	var f struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	_, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/contents/"+strings.Join(parts, "/")+"?ref="+url.QueryEscape(ref), &f)
	if importer.Status(err) == http.StatusNotFound {
		return "", nil
	}
	if err != nil || f.Encoding != "base64" {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(f.Content)
	return string(b), err
}

// Files lists the names in a directory at a ref; none when there is none.
func (c *Client) Files(ctx context.Context, full, dir, ref string) ([]string, error) {
	var fs []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	_, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/contents/"+dir+"?ref="+url.QueryEscape(ref), &fs)
	if importer.Status(err) == http.StatusNotFound {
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

// LFSLinks asks for the links of up to a hundred files.
func (c *Client) LFSLinks(ctx context.Context, full string, files []importer.LFSObject) ([]importer.LFSLink, error) {
	return importer.LFSBatch(ctx, c.HTTP, c.forge(), c.Host.web+"/"+repoPath(full)+".git", "hagane", c.Token, files)
}

// LFSGet downloads a file.
func (c *Client) LFSGet(ctx context.Context, l importer.LFSLink) (io.ReadCloser, error) {
	return importer.LFSDownload(ctx, c.HTTP, c.forge(), strings.HasPrefix(c.Host.web, "http://"), l)
}
