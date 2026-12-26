// Package githubtest is a small GitHub for tests: an App with its key and
// installations, the manifest exchange, and repos, served as GitHub's API
// serves them. It checks who is asking: the App by its signature, and
// tokens by what they were made for.
package githubtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// AppID is the App's.
	AppID = 42
	// Code is the manifest code that is exchanged for the App, once.
	Code = "c0de"
	// PersonalToken is a person's, who reads every repo.
	PersonalToken = "personal-t0ken"
)

// Repo is a repo there.
type Repo struct {
	ID            int64
	FullName      string // owner/name
	Private       bool
	Archived      bool
	SizeKiB       int64
	Branches      []string
	Tags          []string
	Files         map[string]string // on the default branch
	DefaultBranch string
	NoIssues      bool // they are turned off
	Labels        []*Label
	Milestones    []*Milestone
	Issues        []*Issue // pull requests too, the oldest first
	// LFS are the Git LFS files kept there, by hash; nil when it's off.
	LFS map[string]string
	// Advisories are its security advisories.
	Advisories []*Advisory
}

// Server is the GitHub.
type Server struct {
	*httptest.Server
	Key string // the App's private key, in PEM form

	mu    sync.Mutex
	key   *rsa.PrivateKey
	Repos []*Repo
	// Missing are permissions the installation wasn't given.
	Missing []string
	// Limited, when set, is until when the rate limit is used up.
	Limited time.Time
	tokens  map[string]token
	used    bool
	// Tokens are the grants asked for, as JSON.
	Tokens []string
	// Page, when set, is told of each page of issues asked for.
	Page func(path string)
	// Queries counts what GraphQL was asked. Heavy, when set, is how many
	// nodes it can answer for before it runs out of time.
	Queries, Heavy int
	// Downloads counts the Git LFS files sent, by hash. Download, when set,
	// may answer for one instead, on its nth time.
	Downloads map[string]int
	Download  func(w http.ResponseWriter, oid string, nth int) bool
	storage   *httptest.Server
	// Git serves the repos themselves, when set.
	Git http.Handler
	// Fields are orgs' issue fields, by the org's login in lower case.
	// Projects are owners' projects.
	Fields   map[string][]*Field
	Projects []*Project
	now      func() time.Time
}

type token struct {
	perms map[string]string
	repos []int64
}

// New starts one, on now's clock.
func New(t testing.TB, now func() time.Time, repos ...*Repo) *Server {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{key: k, Repos: repos, tokens: map[string]token{}, Downloads: map[string]int{}, now: now,
		Key: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	s.storage = httptest.NewServer(http.HandlerFunc(s.download))
	t.Cleanup(s.storage.Close)
	return s
}

// With changes the server under its lock.
func (s *Server) With(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// TokenFor says whether a token may read a repo's contents: for Git.
func (s *Server) TokenFor(tok, fullName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repo(fullName)
	return r != nil && s.may(tok, "contents", r)
}

func (s *Server) repo(fullName string) *Repo {
	for _, r := range s.Repos {
		if strings.EqualFold(r.FullName, fullName) {
			return r
		}
	}
	return nil
}

func (s *Server) may(tok, perm string, r *Repo) bool {
	if tok == PersonalToken {
		return true
	}
	t, ok := s.tokens[tok]
	return ok && t.perms[perm] != "" && (t.repos == nil || slices.Contains(t.repos, r.ID))
}

func (s *Server) asApp(bearer string) bool {
	tok, err := jwt.ParseSigned(bearer, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return false
	}
	var c jwt.Claims
	return tok.Claims(&s.key.PublicKey, &c) == nil && c.Issuer == fmt.Sprint(AppID) && c.Expiry.Time().Sub(s.now()) <= 10*time.Minute
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) app() map[string]any {
	return map[string]any{"id": AppID, "slug": "hagane", "name": "Hagane", "html_url": s.URL + "/apps/hagane", "owner": map[string]any{"login": "old-acme"}}
}

func (s *Server) json(r *Repo) map[string]any {
	_, name, _ := strings.Cut(r.FullName, "/")
	branch := r.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	return map[string]any{"id": r.ID, "name": name, "full_name": r.FullName, "private": r.Private, "archived": r.Archived, "size": r.SizeKiB,
		"default_branch": branch, "has_issues": !r.NoIssues, "description": "About " + name, "topics": []string{"old", "Not A Topic"}, "clone_url": "https://elsewhere.test/x.git"}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, api := strings.CutPrefix(r.URL.Path, "/api/v3")
	if repo, ok := strings.CutSuffix(r.URL.Path, ".git/info/lfs/objects/batch"); ok {
		s.lfs(w, r, strings.TrimPrefix(repo, "/"))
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
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	no := func(code int, msg string) { reply(w, code, map[string]string{"message": msg}) }
	if s.now().Before(s.Limited) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(s.Limited.Unix()))
		no(http.StatusForbidden, "API rate limit exceeded")
		return
	}
	if !api {
		s.graphql(w, r, bearer)
		return
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	install := map[string]any{"id": 9, "account": map[string]any{"id": 1, "login": "old-acme", "type": "Organization"}, "repository_selection": "all",
		"html_url": "javascript:alert(1)"}
	perms := map[string]string{}
	for _, p := range []string{"contents", "issues", "metadata", "organization_projects", "pull_requests", "repository_advisories"} {
		if !slices.Contains(s.Missing, p) {
			perms[p] = "read"
		}
	}
	install["permissions"] = perms
	switch {
	case r.Method == http.MethodPost && path == "/app-manifests/"+Code+"/conversions" && !s.used:
		s.used = true
		a := s.app()
		a["pem"], a["client_secret"], a["webhook_secret"] = s.Key, "never-kept", "never-kept"
		reply(w, http.StatusCreated, a)
	case parts[0] == "app" || (len(parts) == 4 && parts[3] == "installation"):
		if !s.asApp(bearer) {
			no(http.StatusUnauthorized, "A JSON web token could not be decoded")
			return
		}
		switch {
		case path == "/app":
			reply(w, http.StatusOK, s.app())
		case path == "/app/installations":
			reply(w, http.StatusOK, []any{install})
		case path == "/app/installations/9/access_tokens":
			var in struct {
				Permissions map[string]string `json:"permissions"`
				Repos       []int64           `json:"repository_ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			for p := range in.Permissions {
				if perms[p] == "" {
					no(http.StatusUnprocessableEntity, "The permissions requested are not granted to this installation.")
					return
				}
			}
			b, _ := json.Marshal(in)
			s.Tokens = append(s.Tokens, string(b))
			tok := fmt.Sprintf("installation-t0ken-%d", len(s.Tokens))
			s.tokens[tok] = token{perms: in.Permissions, repos: in.Repos}
			reply(w, http.StatusCreated, map[string]any{"token": tok, "expires_at": s.now().Add(time.Hour)})
		case parts[0] == "repos" && s.repo(parts[1]+"/"+parts[2]) != nil:
			reply(w, http.StatusOK, install)
		default:
			no(http.StatusNotFound, "Not Found")
		}
	case len(parts) == 3 && parts[0] == "orgs" && parts[2] == "issue-fields" && (bearer == PersonalToken || s.tokens[bearer].perms != nil):
		s.fields(w, r, parts[1])
	case path == "/user" && bearer == PersonalToken:
		w.Header().Set("GitHub-Authentication-Token-Expiration", s.now().Add(30*24*time.Hour).UTC().Format("2006-01-02 15:04:05 MST"))
		reply(w, http.StatusOK, map[string]any{"login": "olga"})
	case path == "/user/repos" && bearer == PersonalToken, path == "/installation/repositories" && s.tokens[bearer].perms != nil:
		out := []any{}
		for _, x := range s.Repos {
			out = append(out, s.json(x))
		}
		if path == "/user/repos" {
			reply(w, http.StatusOK, out)
		} else {
			reply(w, http.StatusOK, map[string]any{"total_count": len(out), "repositories": out})
		}
	case parts[0] == "repos" && len(parts) >= 3:
		x := s.repo(parts[1] + "/" + parts[2])
		perm := "contents"
		if len(parts) == 3 {
			perm = "metadata"
		} else if slices.Contains([]string{"issues", "labels", "milestones"}, parts[3]) {
			perm = "issues"
		} else if parts[3] == "security-advisories" {
			perm = "repository_advisories"
		}
		if x == nil || (!s.may(bearer, perm, x) && !(perm == "metadata" && (s.may(bearer, "contents", x) || s.may(bearer, "issues", x)))) {
			no(http.StatusNotFound, "Not Found")
			return
		}
		names := func(ns []string) {
			out := []any{}
			for _, n := range ns {
				out = append(out, map[string]string{"name": n})
			}
			reply(w, http.StatusOK, out)
		}
		rest := strings.Join(parts[3:], "/")
		if perm == "issues" && s.issues(w, r, x, rest) {
			return
		}
		switch {
		case rest == "security-advisories":
			reply(w, http.StatusOK, s.advisories(x))
		case rest == "":
			reply(w, http.StatusOK, s.json(x))
		case rest == "branches":
			names(x.Branches)
		case rest == "tags":
			names(x.Tags)
		case strings.HasPrefix(rest, "contents/"):
			file := strings.TrimPrefix(rest, "contents/")
			if c, ok := x.Files[file]; ok {
				reply(w, http.StatusOK, map[string]string{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(c))})
				return
			}
			dir := []any{}
			for f := range x.Files {
				if n, ok := strings.CutPrefix(f, file+"/"); ok && !strings.Contains(n, "/") {
					dir = append(dir, map[string]string{"name": n, "type": "file"})
				}
			}
			if len(dir) == 0 {
				no(http.StatusNotFound, "Not Found")
				return
			}
			reply(w, http.StatusOK, dir)
		default:
			no(http.StatusNotFound, "Not Found")
		}
	case bearer == "":
		no(http.StatusNotFound, "Not Found")
	default:
		no(http.StatusUnauthorized, "Bad credentials")
	}
}
