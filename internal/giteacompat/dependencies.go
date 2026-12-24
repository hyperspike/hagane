package giteacompat

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/webhook"
)

// Gitea's issue dependencies are Hagane's blocks (00135): an issue's
// dependencies are the issues that block it, and its blocks those it
// blocks. Gitea has no sub-issues or related issues.

// issueMeta is how Gitea names the other issue.
type issueMeta struct {
	Owner string
	Repo  string
	Index int64
}

// other is the body's issue as Hagane has it; this repo's when the body
// names none.
func (c *call) other() (api.Issue, string, error) {
	var in issueMeta
	var i api.Issue
	if err := c.body(&in); err != nil {
		return i, "", err
	}
	if in.Index < 1 {
		return i, "", fail(http.StatusUnprocessableEntity, "Name the issue: owner, repo and index.")
	}
	repo := c.r.PathValue("owner") + "/" + c.r.PathValue("repo")
	if in.Owner != "" && in.Repo != "" {
		repo = in.Owner + "/" + in.Repo
	}
	return i, repo, c.get(issuePath(repo, in.Index), nil, &i)
}

// related lists the issues a native list names, each in Gitea's terms
// with its own repo.
func (c *call) related(path string) error {
	var l api.RelatedIssueList
	if err := c.get(path, nil, &l); err != nil {
		return err
	}
	repos := map[string]api.Repository{}
	out := []obj{}
	for _, r := range l.Items {
		owner, name, _ := strings.Cut(r.Repository, "/")
		base := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
		repo, ok := repos[r.Repository]
		if !ok {
			if err := c.get(base, nil, &repo); err != nil {
				return err
			}
			repos[r.Repository] = repo
		}
		var i api.Issue
		if err := c.get(base+"/issues/"+itoa(r.Number), nil, &i); err != nil {
			return err
		}
		out = append(out, webhook.NewGitea(c.h.base, repo).Issue(i))
	}
	return c.reply(200, out)
}

func (c *call) dependencies() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	return c.related(c.at(n, "dependencies", "blocked_by"))
}

func (c *call) blocks() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	return c.related(c.at(n, "dependencies", "blocking"))
}

// addDependency: the body's issue blocks this one.
func (c *call) addDependency() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	o, repo, err := c.other()
	if err != nil {
		return err
	}
	var i api.Issue
	if err := c.do(http.MethodPost, c.at(n, "dependencies", "blocked_by"), nil, obj{"repository": repo, "number": o.Number}, &i); err != nil {
		return err
	}
	return c.replyIssue(201, i)
}

func (c *call) removeDependency() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	o, _, err := c.other()
	if err != nil {
		return err
	}
	var i api.Issue
	if err := c.do(http.MethodDelete, c.at(n, "dependencies", "blocked_by", o.Id.String()), nil, nil, &i); err != nil {
		return err
	}
	return c.replyIssue(201, i)
}

// issuePath is issue n of repo (owner/name) in Hagane's API.
func issuePath(repo string, n int64, more ...string) string {
	owner, name, _ := strings.Cut(repo, "/")
	p := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/issues/" + itoa(n)
	for _, m := range more {
		p += "/" + url.PathEscape(m)
	}
	return p
}

// addBlock: this issue blocks the body's, which is where Hagane records
// it.
func (c *call) addBlock() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	o, repo, err := c.other()
	if err != nil {
		return err
	}
	here := c.r.PathValue("owner") + "/" + c.r.PathValue("repo")
	if err := c.do(http.MethodPost, issuePath(repo, o.Number, "dependencies", "blocked_by"), nil, obj{"repository": here, "number": i.Number}, nil); err != nil {
		return err
	}
	return c.replyIssue(201, i)
}

func (c *call) removeBlock() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	o, repo, err := c.other()
	if err != nil {
		return err
	}
	if err := c.do(http.MethodDelete, issuePath(repo, o.Number, "dependencies", "blocked_by", i.Id.String()), nil, nil, nil); err != nil {
		return err
	}
	return c.replyIssue(201, i)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// deleteUnder is DELETE .../issues/comments/{id}, .../issues/{n}/dependencies
// or .../issues/{n}/blocks.
func (c *call) deleteUnder() error {
	what := c.r.PathValue("what")
	switch {
	case c.r.PathValue("number") == "comments":
		c.r.SetPathValue("id", what)
		return c.deleteComment()
	case what == "dependencies":
		return c.removeDependency()
	case what == "blocks":
		return c.removeBlock()
	}
	return fail(http.StatusNotFound, "Hagane doesn't serve this part of Gitea's API: DELETE %s", c.r.URL.Path)
}
