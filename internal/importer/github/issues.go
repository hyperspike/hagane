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

	"github.com/hyperspike/hagane/internal/importer"
)

// Account is who did something. A zero one is an account since deleted.
type Account = importer.Account

// account, and the types after it, are as REST has them.
type account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	URL   string `json:"html_url"`
}

func (a account) neutral() Account { return Account{ID: a.ID, Login: a.Login, URL: a.URL} }

type label struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"` // six hex digits, without a #
	Description string `json:"description"`
}

type milestone struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	DueOn       *time.Time `json:"due_on"`
	ClosedAt    *time.Time `json:"closed_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (l label) neutral() importer.Label {
	return importer.Label{ID: id(l.ID), Name: l.Name, Color: l.Color, Description: l.Description}
}

func (m milestone) neutral() importer.Milestone {
	out := importer.Milestone{ID: id(m.ID), Title: m.Title, Description: m.Description, Closed: m.State == "closed", ClosedAt: m.ClosedAt, Created: m.CreatedAt, Updated: m.UpdatedAt}
	if m.DueOn != nil {
		out.Due = m.DueOn.UTC().Format(time.DateOnly)
	}
	return out
}

type reactionCount struct {
	Total int `json:"total_count"`
}

// issue is an issue or a pull request: GitHub lists them together.
type issue struct {
	ID          int64         `json:"id"`
	NodeID      string        `json:"node_id"`
	Number      int64         `json:"number"`
	Title       string        `json:"title"`
	Body        string        `json:"body"`
	State       string        `json:"state"`
	StateReason string        `json:"state_reason"`
	User        account       `json:"user"`
	ClosedBy    account       `json:"closed_by"`
	Labels      []label       `json:"labels"`
	Milestone   *milestone    `json:"milestone"`
	Assignees   []account     `json:"assignees"`
	Locked      bool          `json:"locked"`
	LockReason  string        `json:"active_lock_reason"`
	Comments    int           `json:"comments"`
	Reactions   reactionCount `json:"reactions"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	ClosedAt    *time.Time    `json:"closed_at"`
	Pull        *struct{}     `json:"pull_request"`
	// What planning has of it.
	RepoURL   string       `json:"repository_url"`
	Type      *issueType   `json:"type"`
	Values    []fieldValue `json:"issue_field_values"`
	SubIssues *struct {
		Total int `json:"total"`
	} `json:"sub_issues_summary"`
	Dependencies *struct {
		BlockedBy      int `json:"blocked_by"`
		TotalBlockedBy int `json:"total_blocked_by"`
	} `json:"issue_dependencies_summary"`
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func (i issue) neutral() importer.Issue {
	out := importer.Issue{ID: id(i.ID), Node: i.NodeID, Number: i.Number, Pull: i.Pull != nil, Title: i.Title, Body: i.Body, Closed: i.State == "closed",
		Reason: i.StateReason, Author: i.User.neutral(), Locked: i.Locked, LockReason: i.LockReason, Comments: i.Comments, Reactions: i.Reactions.Total,
		Created: i.CreatedAt, Updated: i.UpdatedAt}
	if out.Closed {
		out.ClosedAt, out.ClosedBy = i.ClosedAt, i.ClosedBy.neutral()
	}
	for _, l := range i.Labels {
		out.Labels = append(out.Labels, id(l.ID))
	}
	if i.Milestone != nil {
		out.Milestone = id(i.Milestone.ID)
	}
	for _, a := range i.Assignees {
		out.Assignees = append(out.Assignees, a.neutral())
	}
	if i.Pull == nil { // a pull request has no type, values or sub-issues
		out.Plan = i.plan()
	}
	return out
}

type comment struct {
	ID        int64         `json:"id"`
	NodeID    string        `json:"node_id"`
	IssueURL  string        `json:"issue_url"`
	Body      string        `json:"body"`
	User      account       `json:"user"`
	Reactions reactionCount `json:"reactions"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

func (c comment) neutral() importer.Comment {
	n, _ := strconv.ParseInt(c.IssueURL[strings.LastIndexByte(c.IssueURL, '/')+1:], 10, 64)
	return importer.Comment{ID: id(c.ID), Node: c.NodeID, Number: n, Body: c.Body, By: c.User.neutral(), Created: c.CreatedAt, Updated: c.UpdatedAt,
		Reactions: c.Reactions.Total}
}

func neutral[T interface{ neutral() N }, N any](in []T, err error) ([]N, error) {
	if err != nil {
		return nil, err
	}
	out := make([]N, len(in))
	for i, x := range in {
		out[i] = x.neutral()
	}
	return out, nil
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
func (c *Client) Labels(ctx context.Context, owner, name string) ([]importer.Label, error) {
	return neutral(all[label](ctx, c, repoPath(owner, name)+"/labels?per_page=100", 20000))
}

// Milestones lists a repo's milestones, closed ones too.
func (c *Client) Milestones(ctx context.Context, owner, name string) ([]importer.Milestone, error) {
	return neutral(all[milestone](ctx, c, repoPath(owner, name)+"/milestones?state=all&per_page=100", 20000))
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
func (c *Client) IssuesPage(ctx context.Context, owner, name, next string) ([]importer.Issue, string, error) {
	is, next, err := listing[issue](ctx, c, repoPath(owner, name)+"/issues?state=all&sort=created&direction=asc&per_page=100", next)
	out, err := neutral(is, err)
	return out, next, err
}

// Issue reads one. One that was deleted or moved elsewhere is an *Error of
// status 301, 404 or 410.
func (c *Client) Issue(ctx context.Context, owner, name string, number int64) (importer.Issue, error) {
	var i issue
	_, err := c.do(ctx, http.MethodGet, repoPath(owner, name)+"/issues/"+strconv.FormatInt(number, 10), nil, &i)
	return i.neutral(), err
}

// CommentsPage reads a page of the comments on all a repo's issues and pull
// requests, the oldest first.
func (c *Client) CommentsPage(ctx context.Context, owner, name, next string) ([]importer.Comment, string, error) {
	cs, next, err := listing[comment](ctx, c, repoPath(owner, name)+"/issues/comments?sort=created&direction=asc&per_page=100", next)
	out, err := neutral(cs, err)
	return out, next, err
}

// IssueComments lists the comments on one.
func (c *Client) IssueComments(ctx context.Context, owner, name string, number int64) ([]importer.Comment, error) {
	return neutral(all[comment](ctx, c, repoPath(owner, name)+"/issues/"+strconv.FormatInt(number, 10)+"/comments?per_page=100", 100000))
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
			Path    []any  `json:"path"`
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
		case "FORBIDDEN":
			// A project the token can't read, held by an issue: it is
			// null, as one gone is, and the rest stands. Anything else
			// refused stops the query.
			if n := len(e.Path); n > 1 && e.Path[n-1] == "project" && len(a.Data) > 0 && string(a.Data) != "null" {
				continue
			}
			return &Error{Forge: "GitHub", Status: http.StatusForbidden, Message: strings.ToValidUTF8(e.Message[:min(len(e.Message), 500)], "")}
		case "INSUFFICIENT_SCOPES":
			return &Error{Forge: "GitHub", Status: http.StatusForbidden, Message: strings.ToValidUTF8(e.Message[:min(len(e.Message), 500)], "")}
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

// Counts is how many a repo has.
type Counts = importer.Counts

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

// Reaction is one.
type Reaction = importer.Reaction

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
