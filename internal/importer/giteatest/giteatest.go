// Package giteatest is a small Gitea, or Forgejo, for tests: one token, and
// repos with their issues and pull requests, served under /api/v1 as
// Gitea's REST API serves them, as far as internal/importer/gitea reads
// them.
package giteatest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// Token is the one token that works.
	Token = "gitea-t0ken"
	// Login is who Token acts as.
	Login = "ghislaine"
)

// Repo is one there. The token may read each.
type Repo struct {
	ID            int64
	FullName      string // owner/name
	Private       bool
	Archived      bool
	DefaultBranch string // main when "" and there are branches
	Branches      []string
	Tags          []string
	Files         map[string]string // at every ref
	NoIssues      bool
	NoPulls       bool
	Labels        []*Label
	Milestones    []*Milestone
	Issues        []*Issue // issues and pull requests, the oldest first
}

// Label is a repo's.
type Label struct {
	ID          int64
	Name, Color string // Color as rrggbb
	Exclusive   bool
}

// Milestone is a repo's.
type Milestone struct {
	ID     int64
	Title  string
	Closed bool
}

// Issue is an issue or a pull request. Accounts are logins; "" is one
// since deleted, Gitea's ghost.
type Issue struct {
	ID, Number       int64 // ID 0 is made of the repo's and Number
	Title, Body      string
	Closed, Locked   bool
	Author           string
	Assignees        []string
	Created, Updated time.Time // closed at Updated
	Labels           []string  // names
	Milestone        string    // its title
	Comments         []Comment
	Reactions        []Reaction
	Events           []Event
	BlockedBy        []int64 // numbers, of this repo
	// A pull request's.
	Pull          bool
	Head, Base    string // branches
	SHA, BaseSHA  string
	Fork          string // the head's repo when another's
	Merged        bool
	MergeSHA      string
	MergedBy      string
	Draft         bool
	Reviews       []Review
	RequestedFrom []string
}

// Comment is one on an issue.
type Comment struct {
	ID        int64 // 0 is made of the issue's
	Body      string
	Author    string
	At        time.Time
	Reactions []Reaction
}

// Reaction is one, by Gitea's name for it.
type Reaction struct{ Content, By string }

// Event is one in a timeline, as Gitea types it: close, reopen, label
// (Body "1" when added), milestone, assignees, change_title, …
type Event struct {
	Type, Body      string
	By              string
	At              time.Time
	Label           string
	Milestone, Old  string
	Assignee        string
	Removed         bool
	OldTitle, Title string
}

// Review is one on a pull request; State APPROVED, REQUEST_CHANGES,
// COMMENT or PENDING.
type Review struct {
	ID       int64
	State    string
	Body, By string
	Commit   string
	At       time.Time
	Lines    []Line
}

// Line is a comment of a review on a line, the new side's unless Left.
type Line struct {
	ID       int64
	Body, By string
	Path     string
	Line     int
	Left     bool
	Resolved string // by whom, if it is
	At       time.Time
}

// Server is the Gitea.
type Server struct {
	*httptest.Server

	mu    sync.Mutex
	Repos []*Repo
	// Version is what /version says: Forgejo's says "+gitea-".
	Version string
	// PageSize, when set, caps every page, whatever limit asks.
	PageSize int
	// Asked counts the requests, by method and path without the query.
	Asked map[string]int
	// Git serves the repos themselves, when set.
	Git http.Handler
	ids map[string]int64
}

// New starts one, closed when t is done.
func New(t testing.TB, rs ...*Repo) *Server {
	t.Helper()
	s := &Server{Repos: rs, Version: "1.22.3", Asked: map[string]int{}, ids: map[string]int64{Login: 1}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// With changes the server under its lock.
func (s *Server) With(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// AccountID is a login's id there, given on first sight.
func (s *Server) AccountID(login string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id(login)
}

func (s *Server) id(login string) int64 {
	if n, ok := s.ids[login]; ok {
		return n
	}
	n := int64(len(s.ids) + 1)
	s.ids[login] = n
	return n
}

func (s *Server) account(login string) any {
	if login == "" {
		return map[string]any{"id": -1, "login": "Ghost", "html_url": s.URL + "/Ghost"}
	}
	return map[string]any{"id": s.id(login), "login": login, "full_name": login, "html_url": s.URL + "/" + login}
}

func (s *Server) accounts(logins []string) []any {
	out := []any{}
	for _, l := range logins {
		out = append(out, s.account(l))
	}
	return out
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func no(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"message": msg, "url": "https://gitea.example/api/swagger"})
}

func (s *Server) repo(full string) *Repo {
	for _, r := range s.Repos {
		if strings.EqualFold(r.FullName, full) {
			return r
		}
	}
	return nil
}

func (r *Repo) branch() string {
	if len(r.Branches) == 0 {
		return ""
	}
	if r.DefaultBranch == "" {
		return "main"
	}
	return r.DefaultBranch
}

func (s *Server) json(r *Repo) map[string]any {
	owner, name, _ := strings.Cut(r.FullName, "/")
	return map[string]any{"id": r.ID, "owner": s.account(owner), "name": name, "full_name": r.FullName, "description": "About " + name,
		"empty": len(r.Branches) == 0, "private": r.Private, "internal": false, "fork": false, "mirror": false, "size": 12,
		"html_url": s.URL + "/" + r.FullName, "clone_url": s.URL + "/" + r.FullName + ".git", "default_branch": r.branch(),
		"archived": r.Archived, "has_issues": !r.NoIssues, "has_pull_requests": !r.NoPulls, "has_wiki": true, "topics": []string{"old", "Not A Topic"},
		"permissions": map[string]any{"admin": false, "push": false, "pull": true}}
}

// page gives one page of a listing, of limit (50 at most) or PageSize,
// with a Link to the next and the whole length.
func (s *Server) page(w http.ResponseWriter, r *http.Request, all []any) {
	q := r.URL.Query()
	size := 50
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		size = min(n, 50)
	}
	if s.PageSize > 0 {
		size = min(size, s.PageSize)
	}
	n, _ := strconv.Atoi(q.Get("page"))
	n = max(n, 1)
	from := min((n-1)*size, len(all))
	to := min(from+size, len(all))
	w.Header().Set("X-Total-Count", strconv.Itoa(len(all)))
	if to < len(all) {
		q.Set("page", strconv.Itoa(n+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, s.URL, r.URL.EscapedPath(), q.Encode()))
	}
	reply(w, http.StatusOK, append([]any{}, all[from:to]...))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, api := strings.CutPrefix(r.URL.Path, "/api/v1/")
	if !api {
		if s.Git != nil {
			s.Git.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Asked[r.Method+" "+r.URL.Path]++
	if r.Header.Get("Authorization") != "token "+Token {
		no(w, http.StatusUnauthorized, "user does not exist [uid: 0, name: ]")
		return
	}
	if r.Method != http.MethodGet {
		no(w, http.StatusMethodNotAllowed, "read only")
		return
	}
	parts := strings.Split(path, "/")
	switch {
	case path == "user":
		reply(w, http.StatusOK, s.account(Login))
		return
	case path == "version":
		reply(w, http.StatusOK, map[string]string{"version": s.Version})
		return
	case path == "repos/search":
		var all []any
		for _, x := range s.Repos {
			all = append(all, s.json(x))
		}
		s.searchPage(w, r, all)
		return
	case len(parts) < 3 || parts[0] != "repos":
		no(w, http.StatusNotFound, "not found")
		return
	}
	x := s.repo(parts[1] + "/" + parts[2])
	if x == nil {
		no(w, http.StatusNotFound, "The target couldn't be found.")
		return
	}
	s.serveRepo(w, r, x, parts[3:])
}

// searchPage is page, in the wrapper /repos/search answers with.
func (s *Server) searchPage(w http.ResponseWriter, r *http.Request, all []any) {
	rec := httptest.NewRecorder()
	s.page(rec, r, all)
	var data []any
	_ = json.Unmarshal(rec.Body.Bytes(), &data)
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	reply(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

func (s *Server) serveRepo(w http.ResponseWriter, r *http.Request, x *Repo, rest []string) {
	switch {
	case len(rest) == 0:
		reply(w, http.StatusOK, s.json(x))
	case len(rest) == 1 && (rest[0] == "branches" || rest[0] == "tags"):
		names := x.Branches
		if rest[0] == "tags" {
			names = x.Tags
		}
		var all []any
		for _, n := range names {
			all = append(all, map[string]any{"name": n})
		}
		s.page(w, r, all)
	case rest[0] == "contents":
		name := strings.Join(rest[1:], "/")
		if f, ok := x.Files[name]; ok {
			reply(w, http.StatusOK, map[string]any{"type": "file", "name": name, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(f))})
			return
		}
		var dir []any
		for n := range x.Files {
			if strings.HasPrefix(n, name+"/") && !strings.Contains(n[len(name)+1:], "/") {
				dir = append(dir, map[string]any{"type": "file", "name": n[len(name)+1:]})
			}
		}
		if dir == nil {
			no(w, http.StatusNotFound, "GetContentsOrList")
			return
		}
		reply(w, http.StatusOK, dir)
	case len(rest) == 1 && rest[0] == "labels":
		var all []any
		for _, l := range x.Labels {
			all = append(all, s.label(l))
		}
		s.page(w, r, all)
	case len(rest) == 1 && rest[0] == "milestones":
		var all []any
		for _, m := range x.Milestones {
			all = append(all, s.milestone(m))
		}
		s.page(w, r, all)
	case len(rest) == 1 && rest[0] == "issues":
		s.issues(w, r, x)
	case len(rest) == 2 && rest[0] == "issues" && rest[1] == "comments":
		var all []any
		for _, i := range x.Issues {
			for k := range i.Comments {
				all = append(all, s.comment(x, i, k))
			}
		}
		s.page(w, r, all)
	case len(rest) == 4 && rest[0] == "issues" && rest[1] == "comments" && rest[3] == "reactions":
		for _, i := range x.Issues {
			for k, c := range i.Comments {
				if strconv.FormatInt(commentID(i, k), 10) == rest[2] {
					reply(w, http.StatusOK, s.reactions(c.Reactions, c.At))
					return
				}
			}
		}
		no(w, http.StatusNotFound, "comment does not exist")
	case rest[0] == "issues" || rest[0] == "pulls":
		n, _ := strconv.ParseInt(rest[1], 10, 64)
		var it *Issue
		for _, i := range x.Issues {
			if i.Number == n {
				it = i
			}
		}
		if it == nil || rest[0] == "pulls" && !it.Pull {
			no(w, http.StatusNotFound, "issue does not exist [id: 0, repo_id: 0, index: "+rest[1]+"]")
			return
		}
		s.serveIssue(w, r, x, it, rest[0], rest[2:])
	default:
		no(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) label(l *Label) map[string]any {
	return map[string]any{"id": l.ID, "name": l.Name, "color": l.Color, "description": "", "exclusive": l.Exclusive}
}

func (s *Server) milestone(m *Milestone) map[string]any {
	state := "open"
	if m.Closed {
		state = "closed"
	}
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	return map[string]any{"id": m.ID, "title": m.Title, "description": "", "state": state, "created_at": at, "updated_at": at, "due_on": nil, "closed_at": nil}
}

func issueID(x *Repo, i *Issue) int64 {
	if i.ID != 0 {
		return i.ID
	}
	return x.ID*1000 + i.Number
}

func commentID(i *Issue, k int) int64 {
	if c := i.Comments[k]; c.ID != 0 {
		return c.ID
	}
	return i.Number*100 + int64(k) + 1
}

func (s *Server) issue(x *Repo, i *Issue) map[string]any {
	state := "open"
	var closed any
	if i.Closed || i.Merged {
		state, closed = "closed", i.Updated
	}
	var labels []any
	for _, name := range i.Labels {
		for _, l := range x.Labels {
			if l.Name == name {
				labels = append(labels, s.label(l))
			}
		}
	}
	var ms any
	for _, m := range x.Milestones {
		if m.Title == i.Milestone && i.Milestone != "" {
			ms = s.milestone(m)
		}
	}
	kind := "issues"
	var pull any
	if i.Pull {
		kind = "pulls"
		pull = map[string]any{"merged": i.Merged, "merged_at": nil, "draft": i.Draft}
	}
	return map[string]any{"id": issueID(x, i), "number": i.Number, "title": i.Title, "body": i.Body, "user": s.account(i.Author),
		"labels": orEmpty(labels), "milestone": ms, "assignees": s.accounts(i.Assignees), "state": state, "is_locked": i.Locked,
		"comments": len(i.Comments), "created_at": i.Created, "updated_at": i.Updated, "closed_at": closed, "pull_request": pull,
		"html_url":   fmt.Sprintf("%s/%s/%s/%d", s.URL, x.FullName, kind, i.Number),
		"repository": map[string]any{"id": x.ID, "full_name": x.FullName}}
}

func orEmpty(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func (s *Server) issues(w http.ResponseWriter, r *http.Request, x *Repo) {
	kind := r.URL.Query().Get("type")
	var all []any
	for k := len(x.Issues) - 1; k >= 0; k-- { // the newest first, as Gitea lists them
		i := x.Issues[k]
		if kind == "issues" && i.Pull || kind == "pulls" && !i.Pull {
			continue
		}
		all = append(all, s.issue(x, i))
	}
	s.page(w, r, all)
}

func (s *Server) comment(x *Repo, i *Issue, k int) map[string]any {
	c := i.Comments[k]
	u := fmt.Sprintf("%s/%s/issues/%d", s.URL, x.FullName, i.Number)
	issue, pull := u, ""
	if i.Pull {
		issue, pull = "", fmt.Sprintf("%s/%s/pulls/%d", s.URL, x.FullName, i.Number)
	}
	return map[string]any{"id": commentID(i, k), "body": c.Body, "user": s.account(c.Author), "issue_url": issue, "pull_request_url": pull,
		"created_at": c.At, "updated_at": c.At, "html_url": u + "#issuecomment-" + strconv.FormatInt(commentID(i, k), 10)}
}

func (s *Server) reactions(rs []Reaction, at time.Time) []any {
	out := []any{}
	for _, r := range rs {
		out = append(out, map[string]any{"user": s.account(r.By), "content": r.Content, "created_at": at})
	}
	return out
}

func (s *Server) serveIssue(w http.ResponseWriter, r *http.Request, x *Repo, i *Issue, kind string, rest []string) {
	switch {
	case len(rest) == 0 && kind == "issues":
		reply(w, http.StatusOK, s.issue(x, i))
	case len(rest) == 0:
		reply(w, http.StatusOK, s.pull(x, i))
	case len(rest) == 1 && rest[0] == "comments":
		var all []any
		for k := range i.Comments {
			all = append(all, s.comment(x, i, k))
		}
		reply(w, http.StatusOK, orEmpty(all))
	case len(rest) == 1 && rest[0] == "reactions":
		reply(w, http.StatusOK, s.reactions(i.Reactions, i.Created))
	case len(rest) == 1 && rest[0] == "timeline":
		var all []any
		for _, e := range i.Events {
			all = append(all, s.event(x, e))
		}
		s.page(w, r, all)
	case len(rest) == 1 && rest[0] == "dependencies":
		var all []any
		for _, n := range i.BlockedBy {
			for _, b := range x.Issues {
				if b.Number == n {
					all = append(all, s.issue(x, b))
				}
			}
		}
		s.page(w, r, all)
	case len(rest) == 1 && rest[0] == "reviews":
		var all []any
		for _, v := range i.Reviews {
			all = append(all, map[string]any{"id": v.ID, "user": s.account(v.By), "state": v.State, "body": v.Body, "commit_id": v.Commit,
				"stale": false, "official": true, "dismissed": false, "submitted_at": v.At, "updated_at": v.At, "comments_count": len(v.Lines)})
		}
		s.page(w, r, all)
	case len(rest) == 3 && rest[0] == "reviews" && rest[2] == "comments":
		for _, v := range i.Reviews {
			if strconv.FormatInt(v.ID, 10) != rest[1] {
				continue
			}
			out := []any{}
			for _, l := range v.Lines {
				var resolver any
				if l.Resolved != "" {
					resolver = s.account(l.Resolved)
				}
				pos, old := l.Line, 0
				if l.Left {
					pos, old = 0, l.Line
				}
				out = append(out, map[string]any{"id": l.ID, "body": l.Body, "user": s.account(l.By), "resolver": resolver, "pull_request_review_id": v.ID,
					"path": l.Path, "commit_id": i.SHA, "original_commit_id": v.Commit, "diff_hunk": "@@ -1 +1 @@", "position": pos, "original_position": old,
					"created_at": l.At, "updated_at": l.At})
			}
			reply(w, http.StatusOK, out)
			return
		}
		no(w, http.StatusNotFound, "review does not exist")
	default:
		no(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) pull(x *Repo, i *Issue) map[string]any {
	head := map[string]any{"ref": i.Head, "sha": i.SHA, "repo_id": x.ID, "repo": map[string]any{"full_name": x.FullName}}
	if i.Fork != "" {
		head["repo"], head["repo_id"] = map[string]any{"full_name": i.Fork}, x.ID+1
	}
	var merged, by, sha any
	if i.Merged {
		merged, by, sha = i.Updated, s.account(i.MergedBy), i.MergeSHA
	}
	return map[string]any{"number": i.Number, "title": i.Title, "draft": i.Draft, "merged": i.Merged, "merged_at": merged, "merged_by": by,
		"merge_commit_sha": sha, "head": head, "base": map[string]any{"ref": i.Base, "sha": i.BaseSHA, "repo_id": x.ID, "repo": map[string]any{"full_name": x.FullName}},
		"requested_reviewers": s.accounts(i.RequestedFrom)}
}

func (s *Server) event(x *Repo, e Event) map[string]any {
	out := map[string]any{"type": e.Type, "user": s.account(e.By), "created_at": e.At, "body": e.Body, "removed_assignee": e.Removed,
		"old_title": e.OldTitle, "new_title": e.Title}
	if e.Label != "" {
		for _, l := range x.Labels {
			if l.Name == e.Label {
				out["label"] = s.label(l)
			}
		}
	}
	if e.Milestone != "" {
		out["milestone"] = map[string]any{"title": e.Milestone}
	}
	if e.Old != "" {
		out["old_milestone"] = map[string]any{"title": e.Old}
	}
	if e.Assignee != "" {
		out["assignee"] = s.account(e.Assignee)
	}
	return out
}
