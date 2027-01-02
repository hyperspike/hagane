// Package jira is the little of Jira Cloud that Hagane's development
// panel needs (docs/design/everyday.md, D12): a site's cloud id, a token
// for an OAuth client-credentials pair, and the development information
// API (devinfo 0.1), to which commits, branches and pull requests that
// name Jira issues are sent.
package jira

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
	"slices"
	"strings"
	"time"
)

// Client reaches Atlassian's API, https://api.atlassian.com by default.
type Client struct {
	API  string
	HTTP *http.Client
	Now  func() time.Time
}

func (c Client) api() string {
	if c.API == "" {
		return "https://api.atlassian.com"
	}
	return strings.TrimSuffix(c.API, "/")
}

func (c Client) client() *http.Client {
	if c.HTTP == nil {
		return &http.Client{Timeout: 20 * time.Second}
	}
	return c.HTTP
}

func (c Client) do(req *http.Request, out any) error {
	resp, err := c.client().Do(req) // #nosec G704 -- Atlassian's API or an org owner's https Jira site, through the server's egress client, which refuses private addresses
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("jira: %s %s: %s %s", req.Method, req.URL.Path, resp.Status, msg)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// CloudID is a site's, from its tenant_info.
func (c Client) CloudID(ctx context.Context, site string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(site, "/")+"/_edge/tenant_info", nil)
	if err != nil {
		return "", err
	}
	var r struct {
		CloudID string `json:"cloudId"`
	}
	if err := c.do(req, &r); err != nil {
		return "", err
	}
	if r.CloudID == "" {
		return "", errors.New("jira: the site has no cloud id")
	}
	return r.CloudID, nil
}

// Token is an access token for a client-credentials pair, and when it ends.
func (c Client) Token(ctx context.Context, id, secret string) (string, time.Time, error) {
	b, _ := json.Marshal(map[string]string{"audience": "api.atlassian.com", "grant_type": "client_credentials", "client_id": id, "client_secret": secret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api()+"/oauth/token", bytes.NewReader(b))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	var r struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := c.do(req, &r); err != nil {
		return "", time.Time{}, err
	}
	if r.AccessToken == "" {
		return "", time.Time{}, errors.New("jira: no token")
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	return r.AccessToken, now().Add(time.Duration(r.ExpiresIn) * time.Second), nil
}

// Submit sends development information about repositories.
func (c Client) Submit(ctx context.Context, token, cloud string, repos []Repository) error {
	b, err := json.Marshal(map[string]any{"repositories": repos, "preventTransitions": false})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api()+"/jira/devinfo/0.1/cloud/"+url.PathEscape(cloud)+"/bulk", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return c.do(req, nil)
}

// The development information shapes, as devinfo 0.1 has them.
type (
	Repository struct {
		ID               string        `json:"id"`
		Name             string        `json:"name"`
		URL              string        `json:"url"`
		UpdateSequenceID int64         `json:"updateSequenceId"`
		Commits          []Commit      `json:"commits,omitempty"`
		Branches         []Branch      `json:"branches,omitempty"`
		PullRequests     []PullRequest `json:"pullRequests,omitempty"`
	}
	Author struct {
		Name  string `json:"name"`
		Email string `json:"email,omitempty"`
	}
	Commit struct {
		ID               string   `json:"id"`
		IssueKeys        []string `json:"issueKeys"`
		UpdateSequenceID int64    `json:"updateSequenceId"`
		Hash             string   `json:"hash"`
		DisplayID        string   `json:"displayId"`
		Message          string   `json:"message"`
		Author           Author   `json:"author"`
		FileCount        int      `json:"fileCount"`
		URL              string   `json:"url"`
		AuthorTimestamp  string   `json:"authorTimestamp"`
	}
	Branch struct {
		ID                   string   `json:"id"`
		IssueKeys            []string `json:"issueKeys"`
		UpdateSequenceID     int64    `json:"updateSequenceId"`
		Name                 string   `json:"name"`
		LastCommit           Commit   `json:"lastCommit"`
		CreatePullRequestURL string   `json:"createPullRequestUrl"`
		URL                  string   `json:"url"`
	}
	PullRequest struct {
		ID                string   `json:"id"`
		IssueKeys         []string `json:"issueKeys"`
		UpdateSequenceID  int64    `json:"updateSequenceId"`
		Status            string   `json:"status"` // OPEN, MERGED, DECLINED, DRAFT
		Title             string   `json:"title"`
		Author            Author   `json:"author"`
		CommentCount      int      `json:"commentCount"`
		SourceBranch      string   `json:"sourceBranch"`
		DestinationBranch string   `json:"destinationBranch"`
		LastUpdate        string   `json:"lastUpdate"`
		URL               string   `json:"url"`
		DisplayID         string   `json:"displayId"`
	}
)

var keyRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])([A-Z][A-Z0-9_]{1,9}-[1-9][0-9]{0,8})(?:$|[^A-Za-z0-9_])`)

// Keys are the Jira issue keys texts name, each once, at most 100.
func Keys(texts ...string) []string {
	var out []string
	for _, t := range texts {
		for at := 0; at < len(t); {
			m := keyRE.FindStringSubmatchIndex(t[at:])
			if m == nil {
				break
			}
			if k := t[at+m[2] : at+m[3]]; !slices.Contains(out, k) && len(out) < 100 {
				out = append(out, k)
			}
			at += m[3]
		}
	}
	return out
}
