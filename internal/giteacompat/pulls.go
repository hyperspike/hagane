package giteacompat

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/webhook"
)

func (c *call) pullObj(g webhook.Gitea, p api.Pull, forks map[string]*api.Repository) obj {
	var head *api.Repository
	if p.Head.CrossRepo && p.Head.Repo != "" {
		r, ok := forks[p.Head.Repo]
		if !ok {
			owner, name, _ := strings.Cut(p.Head.Repo, "/")
			var f api.Repository
			if err := c.get("/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, &f); err == nil {
				r = &f
			}
			forks[p.Head.Repo] = r
		}
		head = r
	}
	o := g.Pull(p, head)
	// Lists don't compare branches. An open one is taken to merge until
	// it's tried: false would have Renovate give up on it.
	if p.Mergeable == nil {
		o["mergeable"] = p.Issue.State == api.Open
	}
	if p.Draft {
		o["title"] = wip + p.Issue.Title
	}
	return o
}

func (c *call) replyPull(status int, p api.Pull) error {
	g, err := c.as()
	if err != nil {
		return err
	}
	return c.reply(status, c.pullObj(g, p, map[string]*api.Repository{}))
}

func (c *call) aPull(n int64) (p api.Pull, err error) {
	return p, c.get(c.pullAt(n), nil, &p)
}

func (c *call) pulls() error {
	if c.query("labels") != "" || c.query("milestone") != "" {
		return fail(http.StatusUnprocessableEntity, "Pull requests can't be filtered by labels or milestone here.")
	}
	g, err := c.as()
	if err != nil {
		return err
	}
	q := url.Values{"state": {state(c.query("state"))}, "count": {"true"}}
	if a := c.query("poster"); a != "" {
		q.Set("author", a)
	}
	if b := c.query("base_branch"); b != "" {
		q.Set("base", b)
	}
	if c.query("sort") == "recentupdate" {
		q.Set("sort", "updated")
	}
	ps, err := counted[api.Pull](c, c.rpath("pulls"), q)
	if err != nil {
		return err
	}
	forks := map[string]*api.Repository{}
	return c.reply(200, each(ps, func(p api.Pull) obj { return c.pullObj(g, p, forks) }))
}

func (c *call) pull() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	p, err := c.aPull(n)
	if err != nil {
		return err
	}
	return c.replyPull(200, p)
}

// pullByBranches is the open pull request of a base and a head, or the
// last there was. Either branch may have slashes in its name.
func (c *call) pullByBranches() error {
	parts := strings.Split(c.r.PathValue("base")+"/"+c.r.PathValue("head"), "/")
	for i := 1; i < len(parts); i++ {
		base, head := strings.Join(parts[:i], "/"), strings.Join(parts[i:], "/")
		for _, st := range []string{"open", "all"} {
			var page api.PullPage
			if err := c.get(c.rpath("pulls"), url.Values{"base": {base}, "head": {head}, "state": {st}, "limit": {"1"}}, &page); err != nil {
				return err
			}
			if len(page.Items) > 0 {
				p, err := c.aPull(page.Items[0].Number)
				if err != nil {
					return err
				}
				return c.replyPull(200, p)
			}
		}
	}
	return fail(http.StatusNotFound, "There is no such pull request.")
}

type pullEdit struct {
	issueEdit
	Head, Base string
}

func (c *call) createPull() error {
	var in pullEdit
	if err := c.body(&in); err != nil {
		return err
	}
	// Labels first: a wrong one shouldn't leave a pull request behind.
	if _, err := c.labelNames(in.Labels); err != nil {
		return err
	}
	body := in.fields()
	delete(body, "state")
	body["head"], body["base"] = in.Head, in.Base
	if in.Title != nil {
		title, draft := draftTitle(*in.Title)
		body["title"], body["draft"] = cut(title, 256), draft
	}
	if owner, branch, ok := strings.Cut(in.Head, ":"); ok {
		body["head"] = branch
		if from, _, named := strings.Cut(owner, "/"); named {
			owner, body["head_repo"] = from, owner
		} else if !strings.EqualFold(owner, c.r.PathValue("owner")) {
			body["head_repo"] = owner + "/" + c.r.PathValue("repo")
		}
	}
	var p api.Pull
	if err := c.do(http.MethodPost, c.rpath("pulls"), nil, body, &p); err != nil {
		return err
	}
	if len(in.Labels) == 0 {
		in.Labels = nil
	}
	if len(in.people()) == 0 {
		in.Assignees = nil
	}
	if err := c.edit(p.Number, &in.issueEdit); err != nil {
		return err
	}
	p, err := c.aPull(p.Number)
	if err != nil {
		return err
	}
	return c.replyPull(201, p)
}

func (c *call) editPull() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	var in pullEdit
	if err := c.body(&in); err != nil {
		return err
	}
	f := in.fields()
	if in.Title != nil && *in.Title != "" {
		title, draft := draftTitle(*in.Title)
		f["title"], f["draft"] = cut(title, 256), draft
	}
	p, err := c.aPull(n)
	if err != nil {
		return err
	}
	// The same as it is isn't a change: a closed one refuses some.
	if in.Base != "" && in.Base != p.Base.Ref {
		f["base"] = in.Base
	}
	if f["draft"] == p.Draft {
		delete(f, "draft")
	}
	if f["title"] == p.Issue.Title {
		delete(f, "title")
	}
	if f["body"] == p.Issue.Body {
		delete(f, "body")
	}
	if f["state"] == string(p.Issue.State) {
		delete(f, "state")
	}
	if len(f) > 0 {
		if err := c.do(http.MethodPatch, c.pullAt(n), nil, f, nil); err != nil {
			return err
		}
	}
	if err := c.edit(n, &in.issueEdit); err != nil {
		return err
	}
	if p, err = c.aPull(n); err != nil {
		return err
	}
	return c.replyPull(201, p)
}

// mergePull merges it, or with merge_when_checks_succeed has Hagane merge
// it once it can. Where the base has a merge queue it joins that.
func (c *call) mergePull() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	var in struct {
		Do           string
		Title        string `json:"MergeTitleField"`
		Message      string `json:"MergeMessageField"`
		Head         string `json:"head_commit_id"`
		WhenChecks   bool   `json:"merge_when_checks_succeed"`
		DeleteBranch bool   `json:"delete_branch_after_merge"`
	}
	if err := c.body(&in); err != nil {
		return err
	}
	method := map[string]api.MergeMethod{"": api.MergeMethodMerge, "merge": api.MergeMethodMerge, "squash": api.MergeMethodSquash,
		"rebase": api.MergeMethodRebase, "fast-forward-only": api.MergeMethodFastForward}[in.Do]
	if method == "" {
		return fail(http.StatusUnprocessableEntity, "Hagane doesn't merge by %q.", in.Do)
	}
	body := obj{"method": string(method)}
	if in.Title != "" {
		body["commit_title"] = cut(in.Title, 256)
	}
	if in.Message != "" {
		body["commit_message"] = text(in.Message)
	}
	if in.WhenChecks {
		if err := c.do(http.MethodPut, c.pullAt(n, "auto-merge"), nil, body, nil); err != nil {
			return err
		}
		return c.reply(201, nil)
	}
	if in.Head != "" {
		body["sha"] = in.Head
	}
	body["delete_branch"] = in.DeleteBranch
	err = c.do(http.MethodPut, c.pullAt(n, "merge"), nil, body, nil)
	if isCode(err, "merge_queue") {
		if err = c.do(http.MethodPut, c.pullAt(n, "queue"), nil, nil, nil); isCode(err, "queued") {
			err = nil
		}
	}
	if isCode(err, "merge_blocked") || isCode(err, "draft") || isCode(err, "not_open") {
		return fail(http.StatusMethodNotAllowed, "%s", strings.TrimPrefix(err.Error(), "409 "))
	}
	if err != nil {
		return err
	}
	return c.reply(200, nil)
}

func (c *call) cancelMerge() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	if err := c.do(http.MethodDelete, c.pullAt(n, "auto-merge"), nil, nil, nil); err != nil {
		return err
	}
	return c.reply(204, nil)
}

func (c *call) requestReviewers() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	var in struct {
		Reviewers []string
		Teams     []string `json:"team_reviewers"`
	}
	if err := c.body(&in); err != nil {
		return err
	}
	body := obj{}
	if len(in.Reviewers) > 0 {
		body["reviewers"] = in.Reviewers
	}
	if len(in.Teams) > 0 {
		for i, t := range in.Teams {
			in.Teams[i] = strings.ToLower(t)
		}
		body["team_reviewers"] = in.Teams
	}
	if err := c.do(http.MethodPost, c.pullAt(n, "requested-reviewers"), nil, body, nil); err != nil {
		return err
	}
	return c.reply(201, []obj{})
}
