// Package gitlabtest is a small GitLab for tests: one token, and projects
// with their issues and merge requests, served under /api/v4 as GitLab's
// REST API serves them, as far as internal/importer/gitlab reads them.
package gitlabtest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// Token is the one token that works, a personal one of Login's.
	Token = "glpat-t0ken"
	// Login is who Token acts as.
	Login = "olga"
)

// Access levels, as GitLab numbers them.
const (
	Guest     = 10
	Planner   = 15
	Reporter  = 20
	Developer = 30
)

// Project is a project there. The token's account is a member of each.
type Project struct {
	ID            int64
	FullPath      string // group/subgroup/name
	Visibility    string // public, internal or private; private when ""
	Archived      bool
	DefaultBranch string // main when "" and there are branches
	Branches      []string
	Tags          []string
	Files         map[string]string // at every ref
	LFS           bool
	ForkOf        int64 // the id of the project it was forked from
	Size, LFSSize int64 // statistics, in bytes
	NoIssues      bool  // issues are turned off
	NoMerges      bool  // merge requests are
	Labels        []*Label
	Milestones    []*Milestone
	Issues        []*Item // the oldest first
	Merges        []*Item
}

// Label is a project's, or one of its groups' when Group.
type Label struct {
	ID          int64
	Name, Color string // Color as #rrggbb
	Description string
	Group       bool
}

// Milestone is a project's.
type Milestone struct {
	ID     int64
	Title  string
	Closed bool
	Due    string // a date, or ""
}

// Item is an issue or a merge request. Accounts are logins; "" is one
// since deleted.
type Item struct {
	ID               int64 // 0 is made of the project's and IID
	IID              int64
	Title, Body      string
	State            string // opened, closed or (a merge request's) merged; opened when ""
	Confidential     bool   // issues only
	Locked           bool
	Author, ClosedBy string
	Assignees        []string
	Created, Updated time.Time // closed or merged at Updated
	Labels           []string  // names
	Milestone        string    // its title
	Notes            []Note
	Awards           []Award
	Events           []Event
	// A merge request's.
	Source, Target string // branches
	From           int64  // the project of Source when another's: a fork
	SHA, Base      string // its head and its diff's base
	MergeSHA       string
	MergedBy       string
	Draft          bool
	Approvers      []string
	Reviewers      []string
}

// Note is one on an item. One with a Path is a line note of a merge
// request, on the new side unless Left.
type Note struct {
	ID       int64 // 0 is made of the item's
	Body     string
	Author   string
	Internal bool
	System   bool
	At       time.Time
	Path     string
	Line     int
	Left     bool
	// Reply puts it in the discussion of the note before it.
	Reply bool
}

// Award is an emoji on an item, by its GitLab name (thumbsup).
type Award struct{ Name, By string }

// Event is one of an item's resource events. Kind is state (State closed
// or reopened, Commit and Merge, a merge request's id, for what closed
// it), label or milestone (Action add or remove, of Label or Milestone).
type Event struct {
	Kind, State, Action string
	Label, Milestone    string
	By                  string
	At                  time.Time
	Commit              string
	Merge               int64
}

// Server is the GitLab.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	Projects []*Project
	// Groups are those with epics.
	Groups []*Group
	// Role is the token's access level in every project.
	Role int
	// Scopes and Expires are the token's; a zero Expires is never.
	Scopes  []string
	Expires time.Time
	// Limited, when in the future, is until when the rate limit is used up.
	Limited time.Time
	// PageSize, when set, caps every page, whatever per_page asks.
	PageSize int
	// Asked counts the requests, by method and escaped path without the
	// query.
	Asked map[string]int
	// Git serves the repos themselves, when set.
	Git   http.Handler
	ids   map[string]int64
	now   func() time.Time
	oauth *oauthState
}

// New starts one, on now's clock, closed when t is done.
func New(t testing.TB, now func() time.Time, ps ...*Project) *Server {
	t.Helper()
	s := &Server{Projects: ps, Role: Developer, Scopes: []string{"read_api", "read_repository"}, Expires: now().AddDate(0, 0, 30).UTC().Truncate(24 * time.Hour),
		Asked: map[string]int{}, ids: map[string]int64{Login: 1}, now: now}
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
	if login == "" {
		return 0
	}
	if n, ok := s.ids[login]; ok {
		return n
	}
	n := int64(len(s.ids) + 1)
	s.ids[login] = n
	return n
}

func (s *Server) account(login string) any {
	if login == "" {
		return nil
	}
	return map[string]any{"id": s.id(login), "username": login, "name": login, "state": "active", "web_url": s.URL + "/" + login}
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
	reply(w, code, map[string]string{"message": msg})
}

func (s *Server) project(key string) *Project {
	for _, p := range s.Projects {
		if strconv.FormatInt(p.ID, 10) == key || strings.EqualFold(p.FullPath, key) {
			return p
		}
	}
	return nil
}

func (p *Project) branch() any {
	if len(p.Branches) == 0 {
		return nil
	}
	if p.DefaultBranch == "" {
		return "main"
	}
	return p.DefaultBranch
}

func level(off bool) string {
	if off {
		return "disabled"
	}
	return "enabled"
}

func (s *Server) json(p *Project, stats bool) map[string]any {
	name := p.FullPath[strings.LastIndex(p.FullPath, "/")+1:]
	ns := p.FullPath[:max(strings.LastIndex(p.FullPath, "/"), 0)]
	vis := p.Visibility
	if vis == "" {
		vis = "private"
	}
	out := map[string]any{"id": p.ID, "path": name, "name": name, "path_with_namespace": p.FullPath, "description": "About " + name,
		"default_branch": p.branch(), "topics": []string{"old", "Not A Topic"}, "visibility": vis, "archived": p.Archived, "empty_repo": len(p.Branches) == 0,
		"lfs_enabled": p.LFS, "issues_access_level": level(p.NoIssues), "merge_requests_access_level": level(p.NoMerges), "wiki_access_level": "disabled",
		"forked_from_project": nil, "web_url": s.URL + "/" + p.FullPath, "http_url_to_repo": s.URL + "/" + p.FullPath + ".git",
		"namespace":   map[string]any{"full_path": ns, "kind": "group"},
		"permissions": map[string]any{"project_access": map[string]any{"access_level": s.Role, "notification_level": 3}, "group_access": nil}}
	if p.ForkOf != 0 {
		out["forked_from_project"] = map[string]any{"id": p.ForkOf}
	}
	if stats && s.Role >= Reporter {
		out["statistics"] = map[string]any{"repository_size": p.Size, "lfs_objects_size": p.LFSSize, "commit_count": 1}
	}
	return out
}

// page gives one page of a listing, of per_page (20 by default, 100 at
// most) or PageSize, with a Link to the next. Pages are by number, keyset
// or not; only offset pages have X-Total.
func (s *Server) page(w http.ResponseWriter, r *http.Request, all []any) {
	q := r.URL.Query()
	size := 20
	if n, err := strconv.Atoi(q.Get("per_page")); err == nil && n > 0 {
		size = min(n, 100)
	}
	if s.PageSize > 0 {
		size = min(size, s.PageSize)
	}
	n, _ := strconv.Atoi(q.Get("page"))
	n = max(n, 1)
	from := min((n-1)*size, len(all))
	to := min(from+size, len(all))
	if q.Get("pagination") != "keyset" {
		w.Header().Set("X-Total", strconv.Itoa(len(all)))
		w.Header().Set("X-Total-Pages", strconv.Itoa(max((len(all)+size-1)/size, 1)))
		w.Header().Set("X-Page", strconv.Itoa(n))
		w.Header().Set("X-Per-Page", strconv.Itoa(size))
	}
	if to < len(all) {
		q.Set("page", strconv.Itoa(n+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next"`, s.URL, r.URL.EscapedPath(), q.Encode()))
	}
	reply(w, http.StatusOK, append([]any{}, all[from:to]...))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, api := strings.CutPrefix(r.URL.EscapedPath(), "/api/v4/")
	if r.URL.Path == "/oauth/token" {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.Asked[r.Method+" "+r.URL.EscapedPath()]++
		s.serveToken(w, r)
		return
	}
	if !api && r.URL.Path != "/api/graphql" {
		if s.Git != nil {
			s.Git.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Asked[r.Method+" "+r.URL.EscapedPath()]++
	if now := s.now(); now.Before(s.Limited) {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(s.Limited.Sub(now).Seconds()))))
		w.Header().Set("RateLimit-Remaining", "0")
		w.Header().Set("RateLimit-Reset", strconv.FormatInt(s.Limited.Unix(), 10))
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("Retry later\n"))
		return
	}
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	oauth := s.oauthToken(bearer)
	if bearer != Token && !oauth {
		no(w, http.StatusUnauthorized, "401 Unauthorized")
		return
	}
	if !api {
		if r.Method != http.MethodPost {
			no(w, http.StatusNotFound, "404 Not Found")
			return
		}
		s.graphql(w, r)
		return
	}
	if r.Method != http.MethodGet {
		no(w, http.StatusMethodNotAllowed, "405 Method Not Allowed")
		return
	}
	parts := strings.Split(path, "/")
	for k, x := range parts {
		if u, err := url.PathUnescape(x); err == nil {
			parts[k] = u
		}
	}
	switch {
	case path == "user":
		reply(w, http.StatusOK, s.account(Login))
	case path == "personal_access_tokens/self" && oauth:
		no(w, http.StatusNotFound, "404 Not Found")
	case path == "personal_access_tokens/self":
		var exp any
		if !s.Expires.IsZero() {
			exp = s.Expires.Format(time.DateOnly)
		}
		reply(w, http.StatusOK, map[string]any{"id": 1, "name": "hagane", "revoked": false, "active": true, "user_id": s.id(Login), "scopes": s.Scopes, "expires_at": exp})
	case path == "projects":
		out := []any{}
		for _, p := range s.Projects {
			out = append(out, s.json(p, r.URL.Query().Get("statistics") == "true"))
		}
		s.page(w, r, out)
	case parts[0] == "projects" && len(parts) >= 2:
		p := s.project(parts[1])
		if p == nil {
			no(w, http.StatusNotFound, "404 Project Not Found")
			return
		}
		s.serveProject(w, r, p, parts[2:])
	case parts[0] == "groups" && len(parts) >= 3 && parts[2] == "epics":
		s.serveEpics(w, r, parts)
	default:
		no(w, http.StatusNotFound, "404 Not Found")
	}
}

func (s *Server) serveProject(w http.ResponseWriter, r *http.Request, p *Project, rest []string) {
	if len(rest) == 0 {
		reply(w, http.StatusOK, s.json(p, r.URL.Query().Get("statistics") == "true"))
		return
	}
	if rest[0] == "repository" && s.Role < Reporter && p.Visibility != "public" && p.Visibility != "internal" {
		no(w, http.StatusForbidden, "403 Forbidden")
		return
	}
	names := func(ns []string) {
		out := []any{}
		for _, n := range ns {
			out = append(out, map[string]any{"name": n, "commit": map[string]any{"id": strings.Repeat("0", 40)}})
		}
		s.page(w, r, out)
	}
	switch {
	case len(rest) == 2 && rest[0] == "repository" && rest[1] == "branches":
		names(p.Branches)
	case len(rest) == 2 && rest[0] == "repository" && rest[1] == "tags":
		names(p.Tags)
	case len(rest) == 3 && rest[0] == "repository" && rest[1] == "files":
		ref := r.URL.Query().Get("ref")
		c, ok := p.Files[rest[2]]
		if !ok || ref == "" || !(slices.Contains(p.Branches, ref) || slices.Contains(p.Tags, ref)) {
			no(w, http.StatusNotFound, "404 File Not Found")
			return
		}
		name := rest[2][strings.LastIndex(rest[2], "/")+1:]
		reply(w, http.StatusOK, map[string]any{"file_name": name, "file_path": rest[2], "size": len(c), "encoding": "base64", "ref": ref,
			"content": base64.StdEncoding.EncodeToString([]byte(c))})
	case len(rest) == 1 && rest[0] == "labels":
		out := []any{}
		for _, l := range p.Labels {
			out = append(out, map[string]any{"id": l.ID, "name": l.Name, "color": l.Color, "description": l.Description, "is_project_label": !l.Group})
		}
		s.page(w, r, out)
	case len(rest) == 1 && rest[0] == "milestones":
		out := []any{}
		for _, m := range p.Milestones {
			out = append(out, milestone(p, m))
		}
		s.page(w, r, out)
	case len(rest) == 1 && rest[0] == "boards":
		s.page(w, r, []any{})
	case rest[0] == "issues" || rest[0] == "merge_requests":
		s.items(w, r, p, rest[0] == "merge_requests", rest[1:])
	default:
		no(w, http.StatusNotFound, "404 Not Found")
	}
}

func milestone(p *Project, m *Milestone) map[string]any {
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	out := map[string]any{"id": m.ID, "iid": m.ID, "project_id": p.ID, "title": m.Title, "description": "", "state": "active", "created_at": at, "updated_at": at,
		"due_date": nil}
	if m.Due != "" {
		out["due_date"] = m.Due
	}
	if m.Closed {
		out["state"] = "closed"
	}
	return out
}

// graphql answers the work items query: each issue asked for, of type
// Issue, with no widgets.
func (s *Server) graphql(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query string `json:"query"`
		Vars  struct {
			Path string   `json:"path"`
			IIDs []string `json:"iids"`
		} `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !strings.Contains(in.Query, "workItems(") {
		reply(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": "this fake answers only workItems"}}})
		return
	}
	p := s.project(in.Vars.Path)
	if p == nil || strconv.FormatInt(p.ID, 10) == in.Vars.Path {
		reply(w, http.StatusOK, map[string]any{"data": map[string]any{"project": nil}})
		return
	}
	nodes := []any{}
	for _, i := range p.Issues {
		if slices.Contains(in.Vars.IIDs, strconv.FormatInt(i.IID, 10)) && s.sees(i) {
			nodes = append(nodes, map[string]any{"iid": strconv.FormatInt(i.IID, 10), "workItemType": map[string]any{"name": "Issue"}, "widgets": []any{}})
		}
	}
	reply(w, http.StatusOK, map[string]any{"data": map[string]any{"project": map[string]any{"workItems": map[string]any{
		"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": nodes}}}})
}
