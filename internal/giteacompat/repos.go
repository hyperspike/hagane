package giteacompat

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/webhook"
)

// rpath is a path of the call's repo in Hagane's API.
func (c *call) rpath(more ...string) string {
	p := "/repos/" + url.PathEscape(c.r.PathValue("owner")) + "/" + url.PathEscape(c.r.PathValue("repo"))
	for _, m := range more {
		p += "/" + url.PathEscape(m)
	}
	return p
}

// target is the call's repo.
func (c *call) target() (api.Repository, error) {
	if c.repo == nil {
		var r api.Repository
		if err := c.get(c.rpath(), nil, &r); err != nil {
			return r, err
		}
		c.repo = &r
	}
	return *c.repo, nil
}

// as is Gitea's view of the call's repo.
func (c *call) as() (webhook.Gitea, error) {
	r, err := c.target()
	return webhook.NewGitea(c.h.base, r), err
}

// --- repos ---

// repoObj is r with what the caller may do in it, which r says when it was
// read by itself.
func (c *call) repoObj(r api.Repository) obj {
	o := webhook.NewGitea(c.h.base, r).Repo()
	can := func(p string) bool { return slices.Contains(r.ViewerPermissions, p) }
	o["permissions"] = obj{"admin": can("repo.settings.write"), "push": can("repo.branches.write"), "pull": can("repo.contents.read")}
	o["topics"], o["object_format_name"] = append([]string{}, r.Topics...), string(r.ObjectFormat)
	o["ssh_url"] = r.SshUrl
	if r.CloneUrl != "" {
		o["clone_url"] = r.CloneUrl
	}
	o["has_wiki"], o["has_projects"], o["has_releases"], o["has_packages"] = false, false, true, false
	c.styles(o, nil)
	return o
}

// styles says how pull requests may merge, given the rules of the branch
// they merge into.
func (c *call) styles(o obj, rules []api.AppliedRule) {
	allow := map[api.MergeMethod]bool{api.MergeMethodMerge: true, api.MergeMethodSquash: true, api.MergeMethodRebase: true, api.MergeMethodFastForward: true}
	for _, r := range rules {
		if string(r.Enforcement) != "active" {
			continue
		}
		switch api.RulesetRuleType(r.Type) {
		case api.RequiredLinearHistory:
			allow[api.MergeMethodMerge] = false
		case api.RuleMergeQueue:
			m := api.MergeMethodMerge
			if r.Parameters != nil && r.Parameters.MergeMethod != nil {
				m = *r.Parameters.MergeMethod
			}
			for k := range allow {
				allow[k] = allow[k] && k == m
			}
		}
	}
	o["allow_merge_commits"], o["allow_squash_merge"] = allow[api.MergeMethodMerge], allow[api.MergeMethodSquash]
	o["allow_rebase"], o["allow_fast_forward_only_merge"] = allow[api.MergeMethodRebase], allow[api.MergeMethodFastForward]
	o["allow_rebase_explicit"], o["allow_rebase_update"], o["allow_manual_merge"] = false, true, false
	for _, m := range []api.MergeMethod{api.MergeMethodMerge, api.MergeMethodSquash, api.MergeMethodRebase} {
		if allow[m] {
			o["default_merge_style"] = string(m)
			break
		}
	}
}

func (c *call) getRepo() error {
	r, err := c.target()
	if err != nil {
		return err
	}
	o := c.repoObj(r)
	err = c.get(c.rpath("branches", r.DefaultBranch), nil, nil)
	if err != nil && !isStatus(err, http.StatusNotFound) && !isStatus(err, http.StatusForbidden) {
		return err
	}
	o["empty"] = isStatus(err, http.StatusNotFound)
	if err == nil {
		var rules api.RefRules
		if err := c.get(c.rpath("rules"), url.Values{"ref": {"refs/heads/" + r.DefaultBranch}}, &rules); err != nil {
			return err
		}
		c.styles(o, rules.Rules)
	}
	return c.reply(200, o)
}

// withPerms are repos of a list, each read again: lists don't say what the
// caller may do.
func (c *call) withPerms(rs []api.Repository) ([]obj, error) {
	out := []obj{}
	for _, r := range rs {
		var full api.Repository
		err := c.get("/repos/"+url.PathEscape(r.Owner.Login)+"/"+url.PathEscape(r.Name), nil, &full)
		if isStatus(err, http.StatusNotFound) {
			continue // gone since
		}
		if err != nil {
			return nil, err
		}
		out = append(out, c.repoObj(full))
	}
	return out, nil
}

func (c *call) orgRepos() error {
	rs, err := all[api.Repository](c, "/orgs/"+url.PathEscape(c.r.PathValue("org"))+"/repos", nil)
	if err != nil {
		return err
	}
	out, err := c.withPerms(slice(c, rs))
	if err != nil {
		return err
	}
	return c.reply(200, out)
}

// words is a tool's search text without Hagane's qualifiers in it.
func words(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ':' || r == '"' }), " ")
}

func (c *call) searchRepos() error {
	q := []string{}
	if w := words(c.query("q")); w != "" {
		if c.query("topic") == "true" {
			w = "topic:" + w
		}
		q = append(q, w)
	}
	if a := c.query("archived"); a == "true" || a == "false" {
		q = append(q, "archived:"+a)
	}
	dir := "-asc"
	if c.query("order") == "desc" {
		dir = "-desc"
	}
	switch c.query("sort") {
	case "", "alpha":
		q = append(q, "sort:name"+dir)
	case "updated":
		q = append(q, "sort:updated"+dir)
	}
	rs, err := counted[api.Repository](c, "/search/repositories", url.Values{"q": {strings.Join(q, " ")}})
	if err != nil {
		return err
	}
	out, err := c.withPerms(rs)
	if err != nil {
		return err
	}
	return c.reply(200, obj{"ok": true, "data": out})
}

// --- code ---

func (c *call) branchObj(b api.Branch) obj {
	return obj{"name": b.Name, "protected": b.Protected, "commit": obj{"id": b.Commit, "message": "", "url": c.h.base + "/" + c.r.PathValue("owner") + "/" + c.r.PathValue("repo") + "/commit/" + b.Commit},
		"required_approvals": 0, "enable_status_check": false, "status_check_contexts": []string{}, "user_can_push": false, "user_can_merge": false, "effective_branch_protection_name": ""}
}

func (c *call) branches() error {
	bs, err := all[api.Branch](c, c.rpath("branches"), nil)
	if err != nil {
		return err
	}
	bs = slices.DeleteFunc(bs, func(b api.Branch) bool { return !b.DeletedAt.IsZero() })
	return c.reply(200, each(slice(c, bs), c.branchObj))
}

func (c *call) branch() error {
	var b api.Branch
	if err := c.get(c.rpath("branches", c.r.PathValue("branch")), nil, &b); err != nil {
		return err
	}
	return c.reply(200, c.branchObj(b))
}

func (c *call) commits() error {
	q := url.Values{"path": {c.query("path")}}
	if ref := c.query("sha"); ref != "" {
		q.Set("ref", ref)
	}
	// History can be long: read only as far as the page asked for, and
	// count what was read.
	page, lim := c.page()
	q.Set("limit", "100")
	var cs []api.GitCommit
	for len(cs) <= page*lim && len(cs) < maxWalk {
		var p api.CommitPage
		if err := c.get(c.rpath("commits"), q, &p); err != nil {
			return err
		}
		cs = append(cs, p.Items...)
		if p.NextCursor == "" {
			break
		}
		q.Set("cursor", p.NextCursor)
	}
	return c.reply(200, each(slice(c, cs), func(g api.GitCommit) obj {
		sig := func(s api.Signature) obj {
			return obj{"name": s.Name, "email": s.Email, "date": s.Date.UTC().Format(time.RFC3339)}
		}
		return obj{"sha": g.Id, "created": g.Committer.Date.UTC().Format(time.RFC3339), "url": "", "html_url": "",
			"commit": obj{"message": g.Subject, "author": sig(g.Author), "committer": sig(g.Committer), "tree": obj{"sha": g.TreeId}, "url": ""},
			"author": nil, "committer": nil, "parents": each(g.ParentIds, func(p string) obj { return obj{"sha": p} })}
	}))
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// commitOf is the commit ref is at: a branch, a tag or itself.
func (c *call) commitOf(ref string) (string, error) {
	if fullSHA.MatchString(ref) {
		return ref, nil
	}
	short := strings.TrimPrefix(ref, "refs/heads/")
	if !strings.HasPrefix(ref, "refs/tags/") {
		var b api.Branch
		if err := c.get(c.rpath("branches", short), nil, &b); err == nil {
			return b.Commit, nil
		} else if !isStatus(err, http.StatusNotFound) {
			return "", err
		}
	}
	t, err := c.findTag(strings.TrimPrefix(ref, "refs/tags/"))
	if err != nil {
		return "", err
	}
	return tagCommit(t), nil
}

func (c *call) statusObj(s api.CommitStatus) obj {
	g := webhook.NewGitea(c.h.base, api.Repository{})
	at := s.CreatedAt.UTC().Format(time.RFC3339)
	return obj{"id": webhook.NumID(s.Id.String()), "status": string(s.State), "state": string(s.State), "context": s.Context, "description": s.Description,
		"target_url": s.TargetUrl, "url": c.h.base + apiPath + c.rpath("statuses", s.Sha), "creator": g.Person(s.Creator.Login, s.Creator.DisplayName),
		"created_at": at, "updated_at": at}
}

func (c *call) listStatuses(ref string, combined bool) error {
	sha, err := c.commitOf(ref)
	if err != nil {
		return err
	}
	var s api.CombinedStatus
	if err := c.get(c.rpath("commits", sha, "status"), nil, &s); err != nil {
		return err
	}
	if !combined {
		return c.reply(200, each(slice(c, s.Statuses), c.statusObj))
	}
	r, err := c.target()
	if err != nil {
		return err
	}
	return c.reply(200, obj{"sha": s.Sha, "state": string(s.State), "total_count": len(s.Statuses),
		// Paged: Flux reads on until a page is empty.
		"statuses":   each(slice(c, s.Statuses), c.statusObj),
		"repository": c.repoObj(r), "commit_url": "", "url": ""})
}

func (c *call) statuses() error { return c.listStatuses(c.r.PathValue("sha"), false) }

// commitStatuses is /commits/{ref}/statuses and /commits/{ref}/status: a
// branch's name may have slashes.
func (c *call) commitStatuses() error {
	rest := c.r.PathValue("rest")
	if ref, ok := strings.CutSuffix(rest, "/statuses"); ok {
		return c.listStatuses(ref, false)
	}
	if ref, ok := strings.CutSuffix(rest, "/status"); ok {
		return c.listStatuses(ref, true)
	}
	return fail(http.StatusNotFound, "Hagane doesn't serve this part of Gitea's API.")
}

func (c *call) createStatus() error {
	var in struct {
		State, Context, Description string
		TargetURL                   string `json:"target_url"`
	}
	if err := c.body(&in); err != nil {
		return err
	}
	switch in.State {
	case "warning", "skipped":
		in.Description = strings.TrimSpace(in.State + ": " + in.Description)
		in.State = "success"
	}
	sha, err := c.commitOf(c.r.PathValue("sha"))
	if err != nil {
		return err
	}
	var s api.CommitStatus
	body := obj{"state": in.State, "context": in.Context, "description": cut(in.Description, 1024), "target_url": in.TargetURL}
	if in.Context == "" {
		delete(body, "context")
	}
	if err := c.do(http.MethodPost, c.rpath("statuses", sha), nil, body, &s); err != nil {
		return err
	}
	return c.reply(201, c.statusObj(s))
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// refOf is the ref a call for files names, by default the default branch.
func (c *call) refOf() (string, error) {
	if ref := c.query("ref"); ref != "" {
		return ref, nil
	}
	r, err := c.target()
	return r.DefaultBranch, err
}

func (c *call) contents() error {
	ref, err := c.refOf()
	if err != nil {
		return err
	}
	at := strings.Trim(c.r.PathValue("path"), "/")
	entry := func(name, p, typ, sha string, size int64) obj {
		here := c.h.base + apiPath + c.rpath("contents") + "/" + escapePath(p) + "?ref=" + url.QueryEscape(ref)
		return obj{"name": name, "path": p, "sha": sha, "type": typ, "size": size, "encoding": nil, "content": nil, "target": nil,
			"submodule_git_url": nil, "url": here, "html_url": nil, "git_url": nil,
			"download_url": c.h.base + apiPath + c.rpath("raw") + "/" + escapePath(p) + "?ref=" + url.QueryEscape(ref), "last_commit_sha": ""}
	}
	if at != "" {
		var b api.BlobView
		err := c.get(c.rpath("blob"), url.Values{"ref": {ref}, "path": {at}}, &b)
		if err == nil {
			raw := []byte(b.File.Content)
			switch {
			case b.File.Truncated:
				if raw, err = c.rawBytes(ref, at); err != nil {
					return err
				}
			case string(b.File.Encoding) == "base64":
				if raw, err = base64.StdEncoding.DecodeString(b.File.Content); err != nil {
					return err
				}
			}
			o := entry(path.Base(at), at, "file", b.File.Id, b.File.Size)
			if string(b.Mode) == "120000" {
				o["type"], o["target"] = "symlink", string(raw)
			} else {
				o["encoding"], o["content"] = "base64", base64.StdEncoding.EncodeToString(raw)
			}
			return c.reply(200, o)
		}
		if !isStatus(err, http.StatusNotFound) && !isStatus(err, http.StatusBadRequest) {
			return err
		}
	}
	var entries []api.TreeEntry
	q := url.Values{"ref": {ref}, "limit": {"100"}}
	if at != "" {
		q.Set("path", at)
	}
	for len(entries) < maxWalk {
		var t api.TreeView
		if err := c.get(c.rpath("tree"), q, &t); err != nil {
			return err
		}
		entries = append(entries, t.Entries...)
		if t.NextCursor == "" {
			break
		}
		q.Set("cursor", t.NextCursor)
	}
	return c.reply(200, each(entries, func(e api.TreeEntry) obj {
		typ := map[string]string{"tree": "dir", "blob": "file"}[string(e.Type)]
		if typ == "" {
			typ = string(e.Type)
		}
		return entry(e.Name, e.Path, typ, e.Id, e.Size)
	}))
}

func escapePath(p string) string {
	return strings.ReplaceAll(url.PathEscape(p), "%2F", "/")
}

// maxFile is the largest file contents returns; raw has no limit.
const maxFile = 10 << 20

func (c *call) rawBytes(ref, at string) ([]byte, error) {
	r, err := c.request(http.MethodGet, c.rpath("raw"), url.Values{"ref": {ref}, "path": {at}}, http.NoBody)
	if err != nil {
		return nil, err
	}
	w := &capped{ResponseRecorder: httptest.NewRecorder()}
	c.h.native.ServeHTTP(w, r)
	if w.over {
		return nil, fail(http.StatusRequestEntityTooLarge, "The file is too large for this: get it from raw.")
	}
	return w.Body.Bytes(), problemOf(w.Code, w.Body.Bytes())
}

// capped keeps no more than maxFile.
type capped struct {
	*httptest.ResponseRecorder
	over bool
}

func (w *capped) Write(b []byte) (int, error) {
	if w.Body.Len()+len(b) > maxFile {
		w.over = true
		return 0, http.ErrContentLength
	}
	return w.ResponseRecorder.Write(b)
}

func (c *call) raw() error {
	ref, err := c.refOf()
	if err != nil {
		return err
	}
	return c.pass(c.rpath("raw"), url.Values{"ref": {ref}, "path": {strings.Trim(c.r.PathValue("path"), "/")}})
}

// --- numbers ---

func (c *call) num(k string) (int64, error) {
	n, err := strconv.ParseInt(c.r.PathValue(k), 10, 64)
	if err != nil || n <= 0 {
		return 0, fail(http.StatusNotFound, "Not found.")
	}
	return n, nil
}
