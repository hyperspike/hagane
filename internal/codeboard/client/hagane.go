package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	hagane "github.com/hyperspike/hagane/client"
)

// The client talks to Hagane (docs/design/s5-graph.md, G4): its MCP
// gateway for the graph's tools, and its REST API for the commands that
// read a branch's report, compare branches or upload findings. Hagane
// builds graphs from what is pushed; the client uploads none, and answers
// from its own index only for commits Hagane hasn't built.

// Settings is where a session connects, as whom, and for which repository.
type Settings struct {
	// URL is Hagane's (HAGANE_URL); Token a personal access token or an
	// agent's credential (HAGANE_TOKEN).
	URL, Token string
	// Owner and Repo name the repository on Hagane: HAGANE_REPO, else the
	// git remote on URL's host.
	Owner, Repo string
	CAFile      string
}

// FullName is owner/repo.
func (s Settings) FullName() string { return s.Owner + "/" + s.Repo }

var namePart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ParseFullName splits owner/repo.
func ParseFullName(v string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(v), "/")
	repo = strings.TrimSuffix(repo, ".git")
	if !ok || !namePart.MatchString(owner) || !namePart.MatchString(repo) {
		return "", "", fmt.Errorf("%q isn't owner/repo", v)
	}
	return owner, repo, nil
}

// RemoteRepo is owner/repo from the first remote (origin first) whose
// URL's host is base's: https://host/owner/repo(.git), ssh://git@host/...,
// or git@host:owner/repo.
func (r *Repo) RemoteRepo(base string) (owner, repo string, err error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("HAGANE_URL %q has no host", base)
	}
	remotes, err := r.git().Remotes()
	if err != nil {
		return "", "", err
	}
	names := make([]string, 0, len(remotes))
	urls := map[string][]string{}
	for _, rem := range remotes {
		c := rem.Config()
		names = append(names, c.Name)
		urls[c.Name] = c.URLs
	}
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == "origin":
			return -1
		case b == "origin":
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, n := range names {
		for _, raw := range urls[n] {
			host, p, ok := splitRemote(raw)
			if !ok || !strings.EqualFold(host, u.Hostname()) {
				continue
			}
			if o, rp, err := ParseFullName(strings.Trim(p, "/")); err == nil {
				return o, rp, nil
			}
		}
	}
	return "", "", fmt.Errorf("no git remote is on %s; set HAGANE_REPO=owner/repo", u.Hostname())
}

// splitRemote is a remote URL's host and path.
func splitRemote(raw string) (host, p string, ok bool) {
	if !strings.Contains(raw, "://") {
		// scp-like: [user@]host:path
		at := raw
		if i := strings.Index(at, "@"); i >= 0 {
			at = at[i+1:]
		}
		h, rest, found := strings.Cut(at, ":")
		if !found || strings.Contains(h, "/") {
			return "", "", false
		}
		return h, path.Clean("/" + rest), true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", false
	}
	return u.Hostname(), path.Clean(u.Path), true
}

// REST is Hagane's REST API as s's token.
func (s Settings) REST(rt http.RoundTripper, userAgent string) (*hagane.ClientWithResponses, error) {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return hagane.NewClientWithResponses(strings.TrimRight(s.URL, "/")+"/api/v1",
		hagane.WithHTTPClient(&http.Client{Timeout: 2 * time.Minute, Transport: rt}),
		hagane.WithRequestEditorFn(func(ctx context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+Bearer(ctx, s.Token))
			if userAgent != "" {
				r.Header.Set("User-Agent", userAgent)
			}
			return nil
		}))
}

// APIError is a Hagane problem response.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("hagane: %d: %s", e.Status, strings.TrimSpace(e.Body))
}

// apiErr is a response's error, or nil for want.
func apiErr(status int, body []byte, want int) error {
	if status == want {
		return nil
	}
	return &APIError{Status: status, Body: string(body)}
}

// Built tells which commit Hagane's graph of a branch reflects, which
// decides whether the local index answers (it does for any other commit).
// Answers are kept for TTL; an unreachable Hagane is "none built".
type Built struct {
	REST *hagane.ClientWithResponses
	Settings
	TTL time.Duration

	mu   sync.Mutex
	at   time.Time
	refs map[string]string
}

// Commit is the commit Hagane's graph of ref reflects, "" if none.
func (b *Built) Commit(ctx context.Context, ref string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	ttl := b.TTL
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	if b.refs != nil && time.Since(b.at) < ttl {
		return b.refs[ref]
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	refs := map[string]string{}
	res, err := b.REST.ListGraphBranchesWithResponse(ctx, b.Owner, b.Repo, nil)
	if err == nil && res.JSON200 != nil {
		for _, g := range res.JSON200.Branches {
			refs[g.Ref] = g.CommitId
		}
	} else if err == nil {
		err = errors.New(res.Status())
	}
	b.refs, b.at = refs, time.Now()
	if err != nil {
		// Retry sooner than ttl, but not on every call.
		b.at = time.Now().Add(-ttl + time.Second)
	}
	return refs[ref]
}
