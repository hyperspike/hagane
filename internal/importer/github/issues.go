package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Account is who did something. A zero one is an account since deleted.
type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	URL   string `json:"html_url"`
}

// Label is one of a repo's.
type Label struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"` // six hex digits, without a #
	Description string `json:"description"`
}

// Milestone is one of a repo's.
type Milestone struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	DueOn       *time.Time `json:"due_on"`
	ClosedAt    *time.Time `json:"closed_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type reactionCount struct {
	Total int `json:"total_count"`
}

// Issue is an issue, or a pull request where IsPull says so: GitHub lists
// them together.
type Issue struct {
	ID          int64         `json:"id"`
	NodeID      string        `json:"node_id"`
	Number      int64         `json:"number"`
	Title       string        `json:"title"`
	Body        string        `json:"body"`
	State       string        `json:"state"`
	StateReason string        `json:"state_reason"`
	User        Account       `json:"user"`
	ClosedBy    Account       `json:"closed_by"`
	Labels      []Label       `json:"labels"`
	Milestone   *Milestone    `json:"milestone"`
	Assignees   []Account     `json:"assignees"`
	Locked      bool          `json:"locked"`
	LockReason  string        `json:"active_lock_reason"`
	Comments    int           `json:"comments"`
	Reactions   reactionCount `json:"reactions"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	ClosedAt    *time.Time    `json:"closed_at"`
	Pull        *struct{}     `json:"pull_request"`
}

// IsPull says whether it is a pull request.
func (i Issue) IsPull() bool { return i.Pull != nil }

// Comment is one on an issue or a pull request.
type Comment struct {
	ID        int64         `json:"id"`
	NodeID    string        `json:"node_id"`
	IssueURL  string        `json:"issue_url"`
	Body      string        `json:"body"`
	User      Account       `json:"user"`
	Reactions reactionCount `json:"reactions"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// Number is that of the issue it is on, 0 if GitHub doesn't say.
func (c Comment) Number() int64 {
	n, _ := strconv.ParseInt(c.IssueURL[strings.LastIndexByte(c.IssueURL, '/')+1:], 10, 64)
	return n
}

func all[T any](ctx context.Context, c *Client, path string, most int) (out []T, err error) {
	err = pages(ctx, c, path, func(p []T) error {
		if out = append(out, p...); len(out) > most {
			return fmt.Errorf("GitHub lists more than %d", most)
		}
		return nil
	})
	return out, err
}

// Labels lists a repo's labels.
func (c *Client) Labels(ctx context.Context, owner, name string) ([]Label, error) {
	return all[Label](ctx, c, repoPath(owner, name)+"/labels?per_page=100", 20000)
}

// Milestones lists a repo's milestones, closed ones too.
func (c *Client) Milestones(ctx context.Context, owner, name string) ([]Milestone, error) {
	return all[Milestone](ctx, c, repoPath(owner, name)+"/milestones?state=all&per_page=100", 20000)
}

// listing is one page of a long listing. next, "" at first, is what the
// page before gave; it gives "" after the last.
func listing[T any](ctx context.Context, c *Client, first, next string) ([]T, string, error) {
	if next == "" {
		next = first
	}
	var out []T
	next, err := c.do(ctx, http.MethodGet, next, nil, &out)
	return out, next, err
}

// IssuesPage reads a page of a repo's issues and pull requests, the oldest
// first, so that what is made meanwhile comes last.
func (c *Client) IssuesPage(ctx context.Context, owner, name, next string) ([]Issue, string, error) {
	return listing[Issue](ctx, c, repoPath(owner, name)+"/issues?state=all&sort=created&direction=asc&per_page=100", next)
}

// Issue reads one. One that was deleted or moved elsewhere is an *Error of
// status 301, 404 or 410.
func (c *Client) Issue(ctx context.Context, owner, name string, number int64) (Issue, error) {
	var i Issue
	_, err := c.do(ctx, http.MethodGet, repoPath(owner, name)+"/issues/"+strconv.FormatInt(number, 10), nil, &i)
	return i, err
}

// CommentsPage reads a page of the comments on all a repo's issues and pull
// requests, the oldest first.
func (c *Client) CommentsPage(ctx context.Context, owner, name, next string) ([]Comment, string, error) {
	return listing[Comment](ctx, c, repoPath(owner, name)+"/issues/comments?sort=created&direction=asc&per_page=100", next)
}

// IssueComments lists the comments on one.
func (c *Client) IssueComments(ctx context.Context, owner, name string, number int64) ([]Comment, error) {
	return all[Comment](ctx, c, repoPath(owner, name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments?per_page=100", 100000)
}

// --- GraphQL, for what REST gives an item at a time, or not at all ---

func (h Host) graphql() string {
	if web, ok := strings.CutSuffix(h.api, "/api/v3"); ok {
		return web + "/api/graphql"
	}
	return h.api + "/graphql"
}

// query asks GraphQL. An answer with only some of what was asked is given,
// with the rest null: a node may be gone.
func (c *Client) query(ctx context.Context, q string, vars map[string]any, out any) error {
	var a struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	h, err := c.sendTo(ctx, http.MethodPost, c.Host.graphql(), map[string]any{"query": q, "variables": vars}, &a)
	if err != nil {
		return err
	}
	for _, e := range a.Errors {
		switch e.Type {
		case "NOT_FOUND":
			continue
		case "RATE_LIMITED", "RATE_LIMIT":
			until := c.now().Add(time.Minute)
			if at, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
				until = latest(until, time.Unix(at+1, 0))
			}
			if most := c.now().Add(24 * time.Hour); until.After(most) {
				until = most
			}
			return &RateLimited{Forge: "GitHub", Until: until}
		}
		m := e.Message
		if len(m) > 500 {
			m = m[:500]
		}
		return errors.New("GitHub's GraphQL answered: " + strings.ToValidUTF8(m, ""))
	}
	if len(a.Data) == 0 || string(a.Data) == "null" {
		return errors.New("GitHub's GraphQL answered nothing")
	}
	return json.Unmarshal(a.Data, out)
}

// Counts is how many a repo has, and its highest number of either.
type Counts struct {
	Issues, Pulls int
	Last          int64
}

// Counts reads them.
func (c *Client) Counts(ctx context.Context, owner, name string) (Counts, error) {
	type list struct {
		Total int `json:"totalCount"`
		Nodes []struct {
			Number int64 `json:"number"`
		} `json:"nodes"`
	}
	var a struct {
		Repository *struct {
			Issues list `json:"issues"`
			Pulls  list `json:"pullRequests"`
		} `json:"repository"`
	}
	const last = `(first: 1, orderBy: {field: CREATED_AT, direction: DESC}) { totalCount nodes { number } }`
	err := c.query(ctx, `query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { issues`+last+` pullRequests`+last+` } }`,
		map[string]any{"owner": owner, "name": name}, &a)
	if err != nil {
		return Counts{}, err
	}
	if a.Repository == nil {
		return Counts{}, &Error{Forge: "GitHub", Status: http.StatusNotFound, Message: "GraphQL can't read the repository"}
	}
	n := Counts{Issues: a.Repository.Issues.Total, Pulls: a.Repository.Pulls.Total}
	for _, x := range append(a.Repository.Issues.Nodes, a.Repository.Pulls.Nodes...) {
		n.Last = max(n.Last, x.Number)
	}
	return n, nil
}

// Reaction is one, in REST's words for its content.
type Reaction struct {
	Content string
	By      Account
	At      time.Time
}

var reactionNames = map[string]string{"THUMBS_UP": "+1", "THUMBS_DOWN": "-1", "LAUGH": "laugh", "HOORAY": "hooray",
	"CONFUSED": "confused", "HEART": "heart", "ROCKET": "rocket", "EYES": "eyes"}

const reactionFields = `pageInfo { hasNextPage endCursor } nodes { content createdAt user { databaseId login url } }`

type reactionPage struct {
	Info struct {
		More bool   `json:"hasNextPage"`
		End  string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []struct {
		Content string    `json:"content"`
		At      time.Time `json:"createdAt"`
		User    *struct {
			ID    int64  `json:"databaseId"`
			Login string `json:"login"`
			URL   string `json:"url"`
		} `json:"user"`
	} `json:"nodes"`
}

func (p reactionPage) add(to []Reaction) []Reaction {
	for _, n := range p.Nodes {
		r := Reaction{Content: reactionNames[n.Content], At: n.At}
		if n.User != nil {
			r.By = Account{ID: n.User.ID, Login: n.User.Login, URL: n.User.URL}
		}
		if r.Content != "" {
			to = append(to, r)
		}
	}
	return to
}

// MaxNodes is the most Reactions takes at once.
const MaxNodes = 50

// Reactions reads those on issues and comments, by their node ids. One
// that is gone has none.
func (c *Client) Reactions(ctx context.Context, nodes []string) (map[string][]Reaction, error) {
	type node struct {
		ID        string       `json:"id"`
		Reactions reactionPage `json:"reactions"`
	}
	var a struct {
		Nodes []*node `json:"nodes"`
	}
	err := c.query(ctx, `query($ids: [ID!]!) { nodes(ids: $ids) { id ... on Reactable { reactions(first: 100) { `+reactionFields+` } } } }`,
		map[string]any{"ids": nodes}, &a)
	if err != nil {
		return nil, err
	}
	out := map[string][]Reaction{}
	for i, n := range a.Nodes {
		if n == nil || i >= len(nodes) {
			continue
		}
		// By place, as GitHub may answer with a newer form of the id.
		p, rs := n.Reactions, n.Reactions.add(nil)
		for range maxPages {
			if !p.Info.More {
				break
			}
			var b struct {
				Node *node `json:"node"`
			}
			err := c.query(ctx, `query($id: ID!, $after: String!) { node(id: $id) { id ... on Reactable { reactions(first: 100, after: $after) { `+reactionFields+` } } } }`,
				map[string]any{"id": nodes[i], "after": p.Info.End}, &b)
			if err != nil {
				return nil, err
			}
			if b.Node == nil {
				break
			}
			p = b.Node.Reactions
			rs = p.add(rs)
		}
		out[nodes[i]] = rs
	}
	return out, nil
}
