// Package giteacompat serves the part of Gitea's API that Renovate, Argo
// CD, Flux and Forgejo's release action call, at /compat/gitea/api/v1
// (docs/design/tool-compat.md).
//
// It is a client of Hagane's own API in the same process: each call becomes
// one or more of those, with the caller's token, so permissions, rulesets,
// IP allowlists, audit and events are Hagane's and nothing here decides who
// may do what. The one thing it reads itself is which comment or release a
// number means (00123), under the caller's row policies.
package giteacompat

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/webhook"
)

// Version is the Gitea that tools are told this is. They turn features on
// by it: Renovate's automerge from 1.24. Woodpecker asks for deploy tokens,
// which aren't here, from 28.
const Version = "1.25.0"

const (
	apiPath    = webhook.GiteaPath + "/api/v1"
	defaultLim = 30
	maxLim     = 50
	// maxWalk bounds how many of a list without totals are read to count it.
	maxWalk = 10_000
	maxBody = 4 << 20
	// maxText is the longest body Hagane keeps; Gitea has no limit.
	maxText = 65536
)

type obj = map[string]any

// Lookup finds a comment or a release by its number, for whoever sent r.
type Lookup interface {
	// CommentByNum is the comment's id and its issue's number.
	CommentByNum(r *http.Request, repo string, num int64) (id string, issue int64, err error)
	// ReleaseByNum is the release's id.
	ReleaseByNum(r *http.Request, repo string, num int64) (id string, err error)
}

// handler serves the API; native is Hagane's own (/api/v1/...).
type handler struct {
	native http.Handler
	find   Lookup
	base   string
}

// New serves everything under /compat/gitea; base is Hagane's URL.
func New(native http.Handler, find Lookup, base string) http.Handler {
	h := &handler{native: native, find: find, base: strings.TrimSuffix(base, "/")}
	mux := http.NewServeMux()
	for pattern, f := range map[string]func(*call) error{
		"GET /version":              (*call).version,
		"GET /settings/api":         (*call).settings,
		"GET /signing-key.gpg":      (*call).signingKeyGPG,
		"GET /signing-key.ssh":      (*call).signingKeySSH,
		"GET /user":                 (*call).user,
		"GET /orgs/{org}":           (*call).org,
		"GET /orgs/{org}/repos":     (*call).orgRepos,
		"GET /orgs/{org}/labels":    (*call).orgLabels,
		"GET /repos/search":         (*call).searchRepos,
		"GET /repos/{owner}/{repo}": (*call).getRepo,

		"GET /repos/{owner}/{repo}/branches":             (*call).branches,
		"GET /repos/{owner}/{repo}/branches/{branch...}": (*call).branch,
		"GET /repos/{owner}/{repo}/commits":              (*call).commits,
		"GET /repos/{owner}/{repo}/commits/{rest...}":    (*call).commitStatuses,
		"GET /repos/{owner}/{repo}/statuses/{sha}":       (*call).statuses,
		"POST /repos/{owner}/{repo}/statuses/{sha}":      (*call).createStatus,
		"GET /repos/{owner}/{repo}/contents":             (*call).contents,
		"GET /repos/{owner}/{repo}/contents/{path...}":   (*call).contents,
		"GET /repos/{owner}/{repo}/raw/{path...}":        (*call).raw,

		"GET /repos/{owner}/{repo}/pulls":                               (*call).pulls,
		"POST /repos/{owner}/{repo}/pulls":                              (*call).createPull,
		"GET /repos/{owner}/{repo}/pulls/{number}":                      (*call).pull,
		"PATCH /repos/{owner}/{repo}/pulls/{number}":                    (*call).editPull,
		"POST /repos/{owner}/{repo}/pulls/{number}/merge":               (*call).mergePull,
		"DELETE /repos/{owner}/{repo}/pulls/{number}/merge":             (*call).cancelMerge,
		"POST /repos/{owner}/{repo}/pulls/{number}/requested_reviewers": (*call).requestReviewers,
		"GET /repos/{owner}/{repo}/pulls/{base}/{head...}":              (*call).pullByBranches,

		"GET /repos/{owner}/{repo}/labels":                            (*call).labels,
		"GET /repos/{owner}/{repo}/issues":                            (*call).issues,
		"POST /repos/{owner}/{repo}/issues":                           (*call).createIssue,
		"GET /repos/{owner}/{repo}/issues/{number}":                   (*call).issue,
		"PATCH /repos/{owner}/{repo}/issues/{number}":                 (*call).editIssue,
		"GET /repos/{owner}/{repo}/issues/{number}/labels":            (*call).issueLabels,
		"PUT /repos/{owner}/{repo}/issues/{number}/labels":            (*call).setIssueLabels,
		"POST /repos/{owner}/{repo}/issues/{number}/labels":           (*call).setIssueLabels,
		"DELETE /repos/{owner}/{repo}/issues/{number}/labels/{label}": (*call).removeIssueLabel,
		"GET /repos/{owner}/{repo}/issues/{number}/comments":          (*call).comments,
		"POST /repos/{owner}/{repo}/issues/{number}/comments":         (*call).createComment,
		"PATCH /repos/{owner}/{repo}/issues/comments/{id}":            (*call).editComment,
		// A comment's, or a dependency's, which Go's patterns can't tell apart.
		"DELETE /repos/{owner}/{repo}/issues/{number}/{what}":     (*call).deleteUnder,
		"GET /repos/{owner}/{repo}/issues/{number}/dependencies":  (*call).dependencies,
		"POST /repos/{owner}/{repo}/issues/{number}/dependencies": (*call).addDependency,
		"GET /repos/{owner}/{repo}/issues/{number}/blocks":        (*call).blocks,
		"POST /repos/{owner}/{repo}/issues/{number}/blocks":       (*call).addBlock,

		"GET /repos/{owner}/{repo}/tags":                   (*call).tags,
		"GET /repos/{owner}/{repo}/tags/{tag}":             (*call).tag,
		"GET /repos/{owner}/{repo}/releases":               (*call).releases,
		"POST /repos/{owner}/{repo}/releases":              (*call).createRelease,
		"GET /repos/{owner}/{repo}/releases/latest":        (*call).latestRelease,
		"GET /repos/{owner}/{repo}/releases/tags/{tag}":    (*call).releaseByTag,
		"DELETE /repos/{owner}/{repo}/releases/tags/{tag}": (*call).deleteReleaseByTag,
		"GET /repos/{owner}/{repo}/releases/{id}":          (*call).release,
		"PATCH /repos/{owner}/{repo}/releases/{id}":        (*call).editRelease,
		"DELETE /repos/{owner}/{repo}/releases/{id}":       (*call).deleteRelease,
		"GET /repos/{owner}/{repo}/releases/{id}/{sub}":    (*call).assets,
		"POST /repos/{owner}/{repo}/releases/{id}/assets":  (*call).uploadAsset,
	} {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+apiPath+path, func(w http.ResponseWriter, r *http.Request) { h.serve(w, r, f) })
	}
	mux.HandleFunc(apiPath+"/", func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "gitea compat: not served", "method", r.Method, "path", r.URL.Path, "user_agent", r.UserAgent())
		writeError(w, http.StatusNotFound, "Hagane doesn't serve this part of Gitea's API: "+r.Method+" "+strings.TrimPrefix(r.URL.Path, apiPath))
	})
	// Beside the API, whose patterns these would overlap.
	pages := http.NewServeMux()
	pages.Handle(apiPath+"/", mux)
	files := http.NewServeMux()
	files.HandleFunc("GET "+webhook.GiteaPath+"/{owner}/{repo}/releases/download/{tag}/{name}", func(w http.ResponseWriter, r *http.Request) {
		h.serve(w, r, (*call).download)
	})
	// Pages and git, for a tool that adds their paths to the address it
	// was given.
	files.HandleFunc("GET "+webhook.GiteaPath+"/", func(w http.ResponseWriter, r *http.Request) {
		to := h.base + strings.TrimPrefix(r.URL.EscapedPath(), webhook.GiteaPath)
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusTemporaryRedirect) // #nosec G710 -- h.base is Hagane's absolute URL and the rest starts with /, so the redirect stays on Hagane
	})
	pages.Handle("/", files)
	return pages
}

// OnHost serves the compatible API at the root of host, for tools that take
// only a host name (Flux), and rest everywhere else. There git's requests
// (as isGit says) go to rest too, and anything else to Hagane's pages. An
// empty host is none.
func OnHost(host string, isGit func(*http.Request) bool, rest http.Handler) http.Handler {
	if host == "" {
		return rest
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, host) || isGit(r) || strings.HasPrefix(r.URL.Path, webhook.GiteaPath+"/") {
			rest.ServeHTTP(w, r)
			return
		}
		in := r.Clone(r.Context())
		in.URL.Path = webhook.GiteaPath + r.URL.Path
		if r.URL.RawPath != "" {
			in.URL.RawPath = webhook.GiteaPath + r.URL.RawPath
		}
		rest.ServeHTTP(w, in)
	})
}

// call is one request being answered.
type call struct {
	h    *handler
	w    http.ResponseWriter
	r    *http.Request
	auth string // for Hagane's API
	repo *api.Repository
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request, f func(*call) error) {
	c := &call{h: h, w: w, r: r, auth: Bearer(r)}
	err := f(c)
	if err == nil {
		return
	}
	var ae *apiError
	if !errors.As(err, &ae) {
		slog.ErrorContext(r.Context(), "gitea compat", "path", r.URL.Path, "err", err)
		ae = fail(http.StatusInternalServerError, "Something went wrong.")
	}
	writeError(w, ae.status, ae.msg)
}

// Bearer is r's credential as Hagane's API takes it: Gitea's clients send
// "token ...", or the token as a password.
func Bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" {
		return ""
	}
	if kind, tok, ok := strings.Cut(h, " "); ok && (strings.EqualFold(kind, "token") || strings.EqualFold(kind, "bearer")) {
		return "Bearer " + strings.TrimSpace(tok)
	}
	if user, pw, ok := r.BasicAuth(); ok {
		if pw == "" || pw == "x-oauth-basic" { // #nosec G101 -- x-oauth-basic is the placeholder password of GitHub-style basic auth, not a secret
			pw = user
		}
		return "Bearer " + pw
	}
	return h // refused there
}

// apiError is a failure to tell the caller.
type apiError struct {
	status int
	code   string // Hagane's
	msg    string
}

func (e *apiError) Error() string { return strconv.Itoa(e.status) + " " + e.msg }

func fail(status int, format string, args ...any) *apiError {
	return &apiError{status: status, msg: fmt.Sprintf(format, args...)}
}

func isStatus(err error, status int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.status == status
}

func isCode(err error, code string) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.code == code
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, obj{"message": msg, "url": "https://docs.gitea.com/api/"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json;charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (c *call) reply(status int, v any) error {
	if v == nil {
		c.w.WriteHeader(status)
		return nil
	}
	writeJSON(c.w, status, v)
	return nil
}

// request is one to Hagane's API, as the caller.
func (c *call) request(method, path string, q url.Values, body io.Reader) (*http.Request, error) {
	u := "/api/v1" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	// The context is the caller's own, for its deadline and trace.
	r, err := http.NewRequestWithContext(c.r.Context(), method, u, body)
	if err != nil {
		return nil, fail(http.StatusBadRequest, "That path isn't understood.")
	}
	r.RequestURI, r.Host, r.RemoteAddr, r.TLS = u, c.r.Host, c.r.RemoteAddr, c.r.TLS
	for _, k := range []string{"User-Agent", "X-Forwarded-For", "X-Forwarded-Proto", "X-Request-Id", "Traceparent"} {
		if v := c.r.Header.Values(k); v != nil {
			r.Header[k] = v
		}
	}
	if c.auth != "" {
		r.Header.Set("Authorization", c.auth)
	}
	return r, nil
}

// do asks Hagane's API, with in as the body and the answer in out.
func (c *call) do(method, path string, q url.Values, in, out any) error {
	var body io.Reader = http.NoBody
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := c.request(method, path, q, body)
	if err != nil {
		return err
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	return c.send(r, out)
}

func (c *call) send(r *http.Request, out any) error {
	rec := httptest.NewRecorder()
	c.h.native.ServeHTTP(rec, r)
	if err := problemOf(rec.Code, rec.Body.Bytes()); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(rec.Body.Bytes(), out)
}

// problemOf is what an answer refuses, if it does.
func problemOf(status int, body []byte) error {
	if status == http.StatusAccepted {
		return &apiError{status: http.StatusForbidden, code: "approval_required", msg: "This needs a person's approval, which these tools can't wait for. Use Hagane's own API or MCP."}
	}
	if status < 400 {
		return nil
	}
	var p struct{ Code, Title, Detail string }
	_ = json.Unmarshal(body, &p)
	e := &apiError{status: status, code: p.Code, msg: p.Detail}
	if e.msg == "" {
		e.msg = http.StatusText(status)
	}
	return e
}

func (c *call) get(path string, q url.Values, out any) error {
	return c.do(http.MethodGet, path, q, nil, out)
}

// pass answers with Hagane's own answer, as it comes: for files.
func (c *call) pass(path string, q url.Values) error {
	r, err := c.request(http.MethodGet, path, q, http.NoBody)
	if err != nil {
		return err
	}
	for _, k := range []string{"Range", "If-None-Match", "If-Range"} {
		if v := c.r.Header.Get(k); v != "" {
			r.Header.Set(k, v)
		}
	}
	c.h.native.ServeHTTP(c.w, r)
	return nil
}

// body reads the request's JSON.
func (c *call) body(out any) error {
	b, err := io.ReadAll(http.MaxBytesReader(c.w, c.r.Body, maxBody))
	if err != nil {
		return fail(http.StatusRequestEntityTooLarge, "The request is too large.")
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fail(http.StatusUnprocessableEntity, "The body isn't the JSON expected: %s", err)
	}
	return nil
}

// text is a body Hagane keeps, cut short if it's longer than that.
func text(s string) string {
	r := []rune(s)
	if len(r) <= maxText {
		return s
	}
	const note = "\n\n*Cut short: longer than Hagane keeps.*\n"
	return string(r[:maxText-len(note)]) + note
}

// --- lists ---

func (c *call) query(k string) string { return c.r.URL.Query().Get(k) }

// page is the page asked for, from 1, and its size.
func (c *call) page() (page, lim int) {
	page, _ = strconv.Atoi(c.query("page"))
	lim, err := strconv.Atoi(c.query("limit"))
	if err != nil || lim <= 0 {
		lim = defaultLim
	}
	return max(page, 1), min(lim, maxLim)
}

// paged says in the headers where in a list of total this page is.
func (c *call) paged(page, lim, total int) {
	at := func(n int) string {
		q := c.r.URL.Query()
		q.Set("page", strconv.Itoa(n))
		q.Set("limit", strconv.Itoa(lim))
		return "<" + c.h.base + c.r.URL.EscapedPath() + "?" + q.Encode() + ">"
	}
	last := max((total+lim-1)/lim, 1)
	var links []string
	if page < last {
		links = append(links, at(page+1)+`; rel="next"`, at(last)+`; rel="last"`)
	}
	if page > 1 {
		links = append(links, at(1)+`; rel="first"`, at(page-1)+`; rel="prev"`)
	}
	h := c.w.Header()
	if len(links) > 0 {
		h.Set("Link", strings.Join(links, ","))
	}
	h.Set("X-Total-Count", strconv.Itoa(total))
	h.Set("Access-Control-Expose-Headers", "Link, X-Total-Count")
}

// offset is the cursor of Hagane's lists that count.
func offset(n int) string {
	if n == 0 {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(n)))
}

// counted is the page asked for of a list that takes an offset and says
// how many there are.
func counted[T any](c *call, path string, q url.Values) ([]T, error) {
	page, lim := c.page()
	var out struct {
		Items []T `json:"items"`
		Total int `json:"total_count"`
	}
	if at := (page - 1) * lim; at > 0 {
		q.Set("cursor", offset(at))
	}
	q.Set("limit", strconv.Itoa(lim))
	if err := c.get(path, q, &out); err != nil {
		return nil, err
	}
	c.paged(page, lim, out.Total)
	return out.Items, nil
}

// all is a whole list, up to maxWalk.
func all[T any](c *call, path string, q url.Values) ([]T, error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("limit", "100")
	out := []T{}
	for len(out) < maxWalk {
		var p struct {
			Items []T    `json:"items"`
			Next  string `json:"next_cursor"`
		}
		if err := c.get(path, q, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Items...)
		if p.Next == "" {
			break
		}
		q.Set("cursor", p.Next)
	}
	return out, nil
}

// slice is the page asked for of a list there is all of.
func slice[T any](c *call, items []T) []T {
	page, lim := c.page()
	c.paged(page, lim, len(items))
	from := min((page-1)*lim, len(items))
	return items[from:min(from+lim, len(items))]
}

// each is f of every item, never null.
func each[T any](items []T, f func(T) obj) []obj {
	out := make([]obj, len(items))
	for i, x := range items {
		out[i] = f(x)
	}
	return out
}

// --- who and where ---

func (c *call) version() error { return c.reply(200, obj{"version": Version}) }

func (c *call) settings() error {
	return c.reply(200, obj{"max_response_items": maxLim, "default_paging_num": defaultLim, "default_git_trees_per_page": 1000, "default_max_blob_size": 10 << 20})
}

// signingKeyGPG is the armored OpenPGP keys that sign what Hagane's writes
// make, which Argo CD's users import to check commits. Like Gitea's, it is
// empty, not a 404, when there are none.
func (c *call) signingKeyGPG() error {
	b, err := c.text("/signing-key.gpg")
	if isStatus(err, http.StatusNotFound) {
		b, err = nil, nil
	}
	if err != nil {
		return err
	}
	return c.plain(b)
}

// signingKeySSH is the SSH public keys that sign them, a 404 when there are
// none, as Forgejo's.
func (c *call) signingKeySSH() error {
	b, err := c.text("/signing-key.pub")
	if err != nil {
		return err
	}
	return c.plain(b)
}

// text is the body of Hagane's answer to a GET of path, which isn't JSON.
func (c *call) text(path string) ([]byte, error) {
	r, err := c.request(http.MethodGet, path, nil, http.NoBody)
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	c.h.native.ServeHTTP(rec, r)
	if err := problemOf(rec.Code, rec.Body.Bytes()); err != nil {
		return nil, err
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "" {
		c.w.Header().Set("Cache-Control", cc)
	}
	return rec.Body.Bytes(), nil
}

// plain answers with b as Gitea's text answers come.
func (c *call) plain(b []byte) error {
	c.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.w.WriteHeader(http.StatusOK)
	_, _ = c.w.Write(b)
	return nil
}

func (c *call) user() error {
	var u api.AuthenticatedUser
	if err := c.get("/user", nil, &u); err != nil {
		return err
	}
	o := webhook.NewGitea(c.h.base, api.Repository{}).Person(u.Login, u.DisplayName)
	o["is_admin"] = false
	return c.reply(200, o)
}

func (c *call) org() error {
	var o api.Organization
	if err := c.get("/orgs/"+url.PathEscape(c.r.PathValue("org")), nil, &o); err != nil {
		return err
	}
	return c.reply(200, obj{"id": webhook.NumID("login:" + strings.ToLower(o.Login)), "name": o.Login, "username": o.Login, "full_name": o.Name,
		"avatar_url": "", "description": "", "website": "", "location": "", "email": "", "visibility": "limited", "repo_admin_change_team_access": false})
}

// orgLabels: Hagane's labels are repos' alone.
func (c *call) orgLabels() error {
	if err := c.get("/orgs/"+url.PathEscape(c.r.PathValue("org")), nil, nil); err != nil {
		return err
	}
	return c.reply(200, slice(c, []obj{}))
}
