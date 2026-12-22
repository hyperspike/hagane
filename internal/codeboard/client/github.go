package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// GitHub reads pull requests through GitHub's GraphQL and REST APIs
// (prs.go). It needs a token: GH_TOKEN or GITHUB_TOKEN, as gh and GitHub
// Actions set them ("export GH_TOKEN=$(gh auth token)" reuses a gh
// login).
type GitHub struct {
	// API is the REST base, e.g. https://api.github.com; GraphQL is
	// API + "/graphql" (GitHub Enterprise: https://HOST/api/v3 and
	// https://HOST/api/graphql, set through GITHUB_API_URL).
	API, GraphQL string
	Token        string
	// Owner and Name are the checkout's repository on GitHub.
	Owner, Name string
	HTTP        *http.Client
}

var githubRemote = regexp.MustCompile(`^(?:https?://(?:[^@/]+@)?|ssh://(?:[^@/]+@)?|[^@/]+@)([^/:]+)[/:]([^/]+)/([^/]+?)(?:\.git)?/?$`)

// GitHubFromEnv returns a client for the repository's origin remote, or nil
// when no token is set or origin is not on the GitHub host.
func GitHubFromEnv(r *Repo) *GitHub { return GitHubFrom(r, os.Getenv) }

// GitHubFrom is GitHubFromEnv reading settings through getenv.
func GitHubFrom(r *Repo, getenv Getenv) *GitHub {
	token := firstNonEmpty(getenv("GH_TOKEN"), getenv("GITHUB_TOKEN"))
	if token == "" || r == nil {
		return nil
	}
	api := strings.TrimRight(firstNonEmpty(getenv("GITHUB_API_URL"), "https://api.github.com"), "/")
	host := "github.com"
	graphql := api + "/graphql"
	if u, err := url.Parse(api); err == nil && u.Host != "api.github.com" {
		host = u.Host
		graphql = strings.TrimSuffix(api, "/v3") + "/graphql"
	}
	origin, err := r.RemoteURL("origin")
	if err != nil {
		return nil
	}
	m := githubRemote.FindStringSubmatch(origin)
	if m == nil || !strings.EqualFold(m[1], host) {
		return nil
	}
	return &GitHub{API: api, GraphQL: graphql, Token: token, Owner: m[2], Name: m[3],
		HTTP: &http.Client{Timeout: 30 * time.Second}}
}

func (g *GitHub) repo(repo string) (owner, name string, err error) {
	if repo == "" {
		return g.Owner, g.Name, nil
	}
	o, n, ok := strings.Cut(repo, "/")
	if !ok || o == "" || n == "" || strings.Contains(n, "/") {
		return "", "", fmt.Errorf("github_repo must be owner/name, not %q", repo)
	}
	return o, n, nil
}

func (g *GitHub) do(ctx context.Context, method, url string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "codeboard-client")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("github: %s: %s (check GH_TOKEN or GITHUB_TOKEN)", resp.Status, msg)
	}
	return json.Unmarshal(b, out)
}

const prGraphQLFields = `number title headRefName baseRefName isDraft reviewDecision updatedAt additions deletions
author { login }
commits(last: 1) { nodes { commit { statusCheckRollup { contexts(first: 100) { nodes {
  __typename ... on CheckRun { status conclusion } ... on StatusContext { state } } } } } } }`

type gqlPR struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	HeadRefName    string    `json:"headRefName"`
	BaseRefName    string    `json:"baseRefName"`
	IsDraft        bool      `json:"isDraft"`
	ReviewDecision string    `json:"reviewDecision"`
	UpdatedAt      time.Time `json:"updatedAt"`
	Additions      int       `json:"additions"`
	Deletions      int       `json:"deletions"`
	Author         *struct {
		Login string `json:"login"`
	} `json:"author"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					Contexts struct {
						Nodes []struct {
							Status     string `json:"status"`
							Conclusion string `json:"conclusion"`
							State      string `json:"state"`
						} `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

func (p gqlPR) flat() GitHubPR {
	out := GitHubPR{Number: p.Number, Title: p.Title, HeadRefName: p.HeadRefName, BaseRefName: p.BaseRefName,
		IsDraft: p.IsDraft, ReviewDecision: p.ReviewDecision, UpdatedAt: p.UpdatedAt, Additions: p.Additions,
		Deletions: p.Deletions}
	if p.Author != nil {
		out.Author.Login = p.Author.Login
	}
	for _, c := range p.Commits.Nodes {
		if r := c.Commit.StatusCheckRollup; r != nil {
			for _, n := range r.Contexts.Nodes {
				out.StatusCheckRollup = append(out.StatusCheckRollup, CheckState{n.Status, n.Conclusion, n.State})
			}
		}
	}
	return out
}

func (g *GitHub) graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := g.do(ctx, http.MethodPost, g.GraphQL, map[string]any{"query": query, "variables": vars}, &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return fmt.Errorf("github: %s", resp.Errors[0].Message)
	}
	return json.Unmarshal(resp.Data, out)
}

// DefaultBranch implements PRSource.
func (g *GitHub) DefaultBranch(ctx context.Context, repo string) (string, error) {
	owner, name, err := g.repo(repo)
	if err != nil {
		return "", err
	}
	var v struct {
		Repository struct {
			DefaultBranchRef struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
		} `json:"repository"`
	}
	err = g.graphql(ctx, `query($o: String!, $n: String!) { repository(owner: $o, name: $n) { defaultBranchRef { name } } }`,
		map[string]any{"o": owner, "n": name}, &v)
	return v.Repository.DefaultBranchRef.Name, err
}

// OpenPRs implements PRSource: the most recently updated open pull
// requests, at most limit (at most 100).
func (g *GitHub) OpenPRs(ctx context.Context, repo string, limit int) ([]GitHubPR, error) {
	owner, name, err := g.repo(repo)
	if err != nil {
		return nil, err
	}
	var v struct {
		Repository *struct {
			PullRequests struct {
				Nodes []gqlPR `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	q := `query($o: String!, $n: String!, $k: Int!) { repository(owner: $o, name: $n) {
  pullRequests(states: OPEN, first: $k, orderBy: {field: UPDATED_AT, direction: DESC}) { nodes { ` + prGraphQLFields + ` } } } }`
	if err := g.graphql(ctx, q, map[string]any{"o": owner, "n": name, "k": min(limit, 100)}, &v); err != nil {
		return nil, err
	}
	if v.Repository == nil {
		return nil, fmt.Errorf("github: repository %s/%s not found", owner, name)
	}
	out := make([]GitHubPR, len(v.Repository.PullRequests.Nodes))
	for i, p := range v.Repository.PullRequests.Nodes {
		out[i] = p.flat()
	}
	return out, nil
}

// PR implements PRSource.
func (g *GitHub) PR(ctx context.Context, repo string, number int) (GitHubPR, error) {
	owner, name, err := g.repo(repo)
	if err != nil {
		return GitHubPR{}, err
	}
	var v struct {
		Repository *struct {
			PullRequest *gqlPR `json:"pullRequest"`
		} `json:"repository"`
	}
	q := `query($o: String!, $n: String!, $k: Int!) { repository(owner: $o, name: $n) { pullRequest(number: $k) { ` +
		prGraphQLFields + ` } } }`
	if err := g.graphql(ctx, q, map[string]any{"o": owner, "n": name, "k": number}, &v); err != nil {
		return GitHubPR{}, err
	}
	if v.Repository == nil || v.Repository.PullRequest == nil {
		return GitHubPR{}, fmt.Errorf("github: pull request %s/%s#%d not found", owner, name, number)
	}
	return v.Repository.PullRequest.flat(), nil
}

// maxPRFiles is GitHub's own cap on a pull request's file list.
const maxPRFiles = 3000

// PRFiles implements PRSource: the changed paths (and, for renames, the
// old paths too), up to GitHub's 3,000.
func (g *GitHub) PRFiles(ctx context.Context, repo string, number int) ([]string, error) {
	owner, name, err := g.repo(repo)
	if err != nil {
		return nil, err
	}
	var files []string
	for page := 1; len(files) < maxPRFiles; page++ {
		var batch []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/files?per_page=100&page=%d", g.API, url.PathEscape(owner), url.PathEscape(name),
			number, page)
		if err := g.do(ctx, http.MethodGet, u, nil, &batch); err != nil {
			return nil, err
		}
		for _, f := range batch {
			files = append(files, f.Filename)
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return files, nil
}
