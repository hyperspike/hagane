package githubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PageSize is how many things a listing gives at a time, whatever is asked.
var PageSize = 2

// Account is a person there. A zero one has been deleted.
type Account struct {
	ID    int64
	Login string
}

// Label is a repo's.
type Label struct {
	ID          int64
	Name, Color string
}

// Milestone is a repo's.
type Milestone struct {
	ID     int64
	Title  string
	Closed bool
}

// Reaction is one on an issue or a comment, in GraphQL's words.
type Reaction struct {
	Content string
	By      Account
}

// Comment is one on an issue.
type Comment struct {
	ID        int64
	Body      string
	By        Account
	At        time.Time
	Reactions []Reaction
}

// Issue is an issue, or a pull request.
type Issue struct {
	ID, Number  int64
	Title, Body string
	By          Account
	Closed      bool
	Pull        *Pull // for a pull request
	Labels      []int64
	Milestone   int64
	Assignees   []Account
	At, Updated time.Time
	Comments    []*Comment
	Reactions   []Reaction
	Events      []Event
	// Deleted answers as if it were gone, though it is listed.
	Deleted bool
	// Skipped leaves it out of listings, as when one slips past a page.
	Skipped bool
	// Planning: its type and values, its sub-issues in their order, and
	// the issues it is blocked by.
	Type      *IssueType
	Values    []Value
	SubIssues []Ref
	BlockedBy []Ref
}

// node is its id in GraphQL.
func (i *Issue) node() string {
	if i.Pull != nil {
		return fmt.Sprintf("PR_%d", i.ID)
	}
	return fmt.Sprintf("I_%d", i.ID)
}

func (s *Server) account(a Account) any {
	if a.ID == 0 {
		return nil
	}
	return map[string]any{"id": a.ID, "login": a.Login, "html_url": s.URL + "/" + a.Login}
}

func (s *Server) milestone(m *Milestone) map[string]any {
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	out := map[string]any{"id": m.ID, "title": m.Title, "state": "open", "created_at": at, "updated_at": at, "due_on": at}
	if m.Closed {
		out["state"], out["closed_at"] = "closed", at
	}
	return out
}

func (s *Server) issue(x *Repo, i *Issue) map[string]any {
	labels, who := []any{}, []any{}
	for _, l := range x.Labels {
		if slices.Contains(i.Labels, l.ID) {
			labels = append(labels, map[string]any{"id": l.ID, "name": l.Name, "color": l.Color})
		}
	}
	for _, a := range i.Assignees {
		who = append(who, s.account(a))
	}
	out := map[string]any{"id": i.ID, "node_id": i.node(), "number": i.Number, "title": i.Title, "body": i.Body, "state": "open",
		"user": s.account(i.By), "labels": labels, "assignees": who, "comments": len(i.Comments), "reactions": map[string]any{"total_count": len(i.Reactions)},
		"created_at": i.At, "updated_at": i.Updated, "milestone": nil, "locked": false}
	if i.Body == "" {
		out["body"] = nil
	}
	if i.Closed {
		out["state"], out["state_reason"], out["closed_at"] = "closed", "completed", i.Updated
	}
	if i.Pull != nil {
		out["pull_request"] = map[string]any{"url": "x"}
	}
	for _, m := range x.Milestones {
		if m.ID == i.Milestone {
			out["milestone"] = s.milestone(m)
		}
	}
	s.planIssue(x, i, out)
	return out
}

func (s *Server) comment(x *Repo, i *Issue, c *Comment) map[string]any {
	return map[string]any{"id": c.ID, "node_id": fmt.Sprintf("C_%d", c.ID), "issue_url": fmt.Sprintf("%s/api/v3/repos/%s/issues/%d", s.URL, x.FullName, i.Number),
		"body": c.Body, "user": s.account(c.By), "created_at": c.At, "updated_at": c.At, "reactions": map[string]any{"total_count": len(c.Reactions)}}
}

// page gives one page of a listing, and a Link to the next.
func (s *Server) page(w http.ResponseWriter, r *http.Request, all []any) {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	from := min(max(n-1, 0)*PageSize, len(all))
	to := min(from+PageSize, len(all))
	if to < len(all) {
		q := r.URL.Query()
		q.Set("page", fmt.Sprint(max(n, 1)+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, s.URL, r.URL.Path, q.Encode()))
	}
	reply(w, http.StatusOK, append([]any{}, all[from:to]...))
}

// issues serves a repo's, and says whether path was one of theirs.
func (s *Server) issues(w http.ResponseWriter, r *http.Request, x *Repo, path string) bool {
	out := []any{}
	switch {
	case path == "labels":
		for _, l := range x.Labels {
			out = append(out, map[string]any{"id": l.ID, "name": l.Name, "color": l.Color, "description": nil})
		}
	case path == "milestones":
		for _, m := range x.Milestones {
			out = append(out, s.milestone(m))
		}
	case path == "issues":
		for _, i := range x.Issues {
			if !i.Skipped {
				out = append(out, s.issue(x, i))
			}
		}
	case path == "issues/comments":
		for _, i := range x.Issues {
			for _, c := range i.Comments {
				out = append(out, s.comment(x, i, c))
			}
		}
	case strings.HasPrefix(path, "issues/"):
		n, rest, _ := strings.Cut(strings.TrimPrefix(path, "issues/"), "/")
		for _, i := range x.Issues {
			if fmt.Sprint(i.Number) != n || i.Deleted {
				continue
			}
			switch rest {
			case "":
				reply(w, http.StatusOK, s.issue(x, i))
				return true
			case "sub_issues":
				s.related(w, r, x, i.SubIssues)
				return true
			case "dependencies/blocked_by":
				s.related(w, r, x, i.BlockedBy)
				return true
			}
			for _, c := range i.Comments {
				out = append(out, s.comment(x, i, c))
			}
			s.page(w, r, out)
			return true
		}
		return false
	default:
		return false
	}
	if s.Page != nil {
		s.Page(path)
	}
	s.page(w, r, out)
	return true
}

// graphql answers the questions the importer asks it.
func (s *Server) graphql(w http.ResponseWriter, r *http.Request, bearer string) {
	var in struct {
		Query string `json:"query"`
		Vars  struct {
			Owner, Name string
			IDs         []string `json:"ids"`
			ID, After   string
		} `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.Queries++
	if s.Heavy > 0 && len(in.Vars.IDs) > s.Heavy {
		reply(w, http.StatusBadGateway, map[string]any{"message": "This may be the result of a timeout"})
		return
	}
	if d, errs, ok := s.projects(bearer, in.Query, in.Vars.IDs, in.Vars.ID, in.Vars.After, in.Vars.Owner, in.Vars.Name); ok {
		out := map[string]any{"data": d}
		if errs != nil {
			out["errors"] = errs
		}
		reply(w, http.StatusOK, out)
		return
	}
	if d, ok := s.about(bearer, in.Query, in.Vars.IDs, in.Vars.ID, in.Vars.After); ok {
		reply(w, http.StatusOK, map[string]any{"data": d})
		return
	}
	if !strings.Contains(in.Query, "nodes(ids: $ids)") {
		x := s.repo(in.Vars.Owner + "/" + in.Vars.Name)
		if x == nil || !s.may(bearer, "issues", x) || !s.may(bearer, "pull_requests", x) {
			reply(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{"type": "NOT_FOUND", "message": "Could not resolve"}}})
			return
		}
		count := func(pull bool) map[string]any {
			n, last := 0, []any{}
			for _, i := range x.Issues {
				if (i.Pull != nil) == pull {
					n, last = n+1, []any{map[string]any{"number": i.Number}}
				}
			}
			return map[string]any{"totalCount": n, "nodes": last}
		}
		reply(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"issues": count(false), "pullRequests": count(true)}}})
		return
	}
	found := map[string][]Reaction{}
	for _, x := range s.Repos {
		if !s.may(bearer, "issues", x) {
			continue
		}
		for _, i := range x.Issues {
			found[i.node()] = i.Reactions
			for _, c := range i.Comments {
				found[fmt.Sprintf("C_%d", c.ID)] = c.Reactions
			}
		}
	}
	nodes := []any{}
	for _, id := range in.Vars.IDs {
		rs, ok := found[id]
		if !ok {
			nodes = append(nodes, nil)
			continue
		}
		each := []any{}
		for _, e := range rs {
			var by any
			if e.By.ID != 0 {
				by = map[string]any{"databaseId": e.By.ID, "login": e.By.Login, "url": s.URL + "/" + e.By.Login}
			}
			each = append(each, map[string]any{"content": e.Content, "createdAt": "2020-01-01T00:00:00Z", "user": by})
		}
		nodes = append(nodes, map[string]any{"id": id, "reactions": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": each}})
	}
	reply(w, http.StatusOK, map[string]any{"data": map[string]any{"nodes": nodes}})
}
