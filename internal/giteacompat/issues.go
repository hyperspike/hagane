package giteacompat

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/webhook"
)

// wip marks a draft in Gitea, where it is part of the title.
const wip = "WIP: "

// draftTitle takes a draft's mark off a title.
func draftTitle(s string) (title string, draft bool) {
	for _, p := range []string{"WIP:", "[WIP]"} {
		if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
			return strings.TrimSpace(s[len(p):]), true
		}
	}
	return s, false
}

func (c *call) at(number int64, more ...string) string {
	return c.rpath(append([]string{"issues", strconv.FormatInt(number, 10)}, more...)...)
}

func (c *call) pullAt(number int64, more ...string) string {
	return c.rpath(append([]string{"pulls", strconv.FormatInt(number, 10)}, more...)...)
}

// --- labels ---

// labelNames are the names of labels given by number or by name.
func (c *call) labelNames(refs []any) ([]string, error) {
	out := []string{}
	if len(refs) == 0 {
		return out, nil
	}
	ls, err := all[api.Label](c, c.rpath("labels"), nil)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		i := slices.IndexFunc(ls, func(l api.Label) bool {
			switch v := ref.(type) {
			case float64:
				return webhook.NumID(l.Id.String()) == int64(v)
			case string:
				return strings.EqualFold(l.Name, v)
			}
			return false
		})
		if i < 0 {
			return nil, fail(http.StatusUnprocessableEntity, "There is no label %v.", ref)
		}
		out = append(out, ls[i].Name)
	}
	return out, nil
}

func (c *call) labels() error {
	ls, err := all[api.Label](c, c.rpath("labels"), nil)
	if err != nil {
		return err
	}
	g := webhook.NewGitea(c.h.base, api.Repository{})
	label := func(l api.Label) obj { return g.Label(l) }
	// All of them unless a page is asked for: Renovate reads just the
	// first answer.
	if c.query("page") == "" && c.query("limit") == "" {
		c.w.Header().Set("X-Total-Count", strconv.Itoa(len(ls)))
		return c.reply(200, each(ls, label))
	}
	return c.reply(200, each(slice(c, ls), label))
}

func (c *call) labelsOf(i api.Issue) []obj {
	g := webhook.NewGitea(c.h.base, api.Repository{})
	return each(i.Labels, func(l api.Label) obj { return g.Label(l) })
}

func (c *call) issueLabels() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	return c.reply(200, c.labelsOf(i))
}

// setIssueLabels replaces them (PUT) or adds to them (POST).
func (c *call) setIssueLabels() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	var in struct{ Labels []any }
	if err := c.body(&in); err != nil {
		return err
	}
	names, err := c.labelNames(in.Labels)
	if err != nil {
		return err
	}
	var i api.Issue
	if err := c.do(c.r.Method, c.at(n, "labels"), nil, obj{"labels": names}, &i); err != nil {
		return err
	}
	return c.reply(200, c.labelsOf(i))
}

func (c *call) removeIssueLabel() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	want := c.r.PathValue("label")
	for _, l := range i.Labels {
		if strconv.FormatInt(webhook.NumID(l.Id.String()), 10) == want {
			if err := c.do(http.MethodDelete, c.at(i.Number, "labels", l.Id.String()), nil, nil, nil); err != nil {
				return err
			}
		}
	}
	return c.reply(204, nil)
}

// --- issues ---

func (c *call) anIssue() (api.Issue, error) {
	var i api.Issue
	n, err := c.num("number")
	if err != nil {
		return i, err
	}
	return i, c.get(c.at(n), nil, &i)
}

// issueObj is i, or the pull request it is.
func (c *call) issueObj(i api.Issue) (obj, error) {
	g, err := c.as()
	if err != nil {
		return nil, err
	}
	if !i.PullRequest {
		return g.Issue(i), nil
	}
	var p api.Pull
	if err := c.get(c.pullAt(i.Number), nil, &p); err != nil {
		return nil, err
	}
	return g.PullIssue(p), nil
}

func (c *call) replyIssue(status int, i api.Issue) error {
	o, err := c.issueObj(i)
	if err != nil {
		return err
	}
	return c.reply(status, o)
}

func (c *call) issue() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	return c.replyIssue(200, i)
}

func state(s string) string {
	if s == "closed" || s == "all" {
		return s
	}
	return "open"
}

// issues lists the repo's issues, or with type=pulls its pull requests:
// Gitea's list has both without a type, and this only issues.
func (c *call) issues() error {
	g, err := c.as()
	if err != nil {
		return err
	}
	q := url.Values{"state": {state(c.query("state"))}, "count": {"true"}}
	if a := c.query("created_by"); a != "" {
		q.Set("author", a)
	}
	if c.query("type") == "pulls" {
		if c.query("labels") != "" || c.query("q") != "" || c.query("assigned_by") != "" {
			return fail(http.StatusUnprocessableEntity, "Pull requests can't be filtered by labels, words or assignee here.")
		}
		ps, err := counted[api.Pull](c, c.rpath("pulls"), q)
		if err != nil {
			return err
		}
		return c.reply(200, each(ps, func(p api.Pull) obj { return g.PullIssue(p) }))
	}
	for from, to := range map[string]string{"labels": "labels", "q": "q", "assigned_by": "assignee"} {
		if v := c.query(from); v != "" {
			q.Set(to, v)
		}
	}
	is, err := counted[api.Issue](c, c.rpath("issues"), q)
	if err != nil {
		return err
	}
	return c.reply(200, each(is, func(i api.Issue) obj { return g.Issue(i) }))
}

// issueEdit is the fields an issue and a pull request have in common, as
// Gitea's clients send them; absent ones are nil.
type issueEdit struct {
	Title     *string
	Body      *string
	State     *string
	Labels    []any
	Assignee  string
	Assignees []string
}

func (e *issueEdit) people() []string {
	if e.Assignee != "" && !slices.Contains(e.Assignees, e.Assignee) {
		return append(e.Assignees, e.Assignee)
	}
	return e.Assignees
}

// fields are those of e that Hagane's update takes.
func (e *issueEdit) fields() obj {
	o := obj{}
	if e.Title != nil && *e.Title != "" {
		o["title"] = cut(*e.Title, 256)
	}
	if e.Body != nil {
		o["body"] = text(*e.Body)
	}
	if e.State != nil && (*e.State == "open" || *e.State == "closed") {
		o["state"] = *e.State
	}
	return o
}

// assign makes people the issue's assignees.
func (c *call) assign(i api.Issue, people []string) error {
	has := func(l string) bool {
		return slices.ContainsFunc(i.Assignees, func(p api.PrincipalRef) bool { return strings.EqualFold(p.Login, l) })
	}
	var add []string
	for _, l := range people {
		if !has(l) {
			add = append(add, l)
		}
	}
	for _, p := range i.Assignees {
		if !slices.ContainsFunc(people, func(l string) bool { return strings.EqualFold(p.Login, l) }) {
			if err := c.do(http.MethodDelete, c.at(i.Number, "assignees", p.Login), nil, nil, nil); err != nil {
				return err
			}
		}
	}
	if len(add) == 0 {
		return nil
	}
	return c.do(http.MethodPost, c.at(i.Number, "assignees"), nil, obj{"assignees": add}, nil)
}

func (c *call) createIssue() error {
	var in issueEdit
	if err := c.body(&in); err != nil {
		return err
	}
	names, err := c.labelNames(in.Labels)
	if err != nil {
		return err
	}
	body := in.fields()
	if len(names) > 0 {
		body["labels"] = names
	}
	if p := in.people(); len(p) > 0 {
		body["assignees"] = p
	}
	var i api.Issue
	if err := c.do(http.MethodPost, c.rpath("issues"), nil, body, &i); err != nil {
		return err
	}
	return c.replyIssue(201, i)
}

// edit applies what in has for issue (or pull request) n beyond its own
// update.
func (c *call) edit(n int64, in *issueEdit) error {
	if in.Labels != nil {
		names, err := c.labelNames(in.Labels)
		if err != nil {
			return err
		}
		if err := c.do(http.MethodPut, c.at(n, "labels"), nil, obj{"labels": names}, nil); err != nil {
			return err
		}
	}
	if people := in.people(); people != nil {
		var i api.Issue
		if err := c.get(c.at(n), nil, &i); err != nil {
			return err
		}
		return c.assign(i, people)
	}
	return nil
}

func (c *call) editIssue() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	var in issueEdit
	if err := c.body(&in); err != nil {
		return err
	}
	if f := in.fields(); len(f) > 0 {
		p := c.at(i.Number)
		if i.PullRequest {
			p = c.pullAt(i.Number)
		}
		if err := c.do(http.MethodPatch, p, nil, f, nil); err != nil {
			return err
		}
	}
	in.Labels = nil // Gitea's has none
	if err := c.edit(i.Number, &in); err != nil {
		return err
	}
	if i, err = c.anIssue(); err != nil {
		return err
	}
	return c.replyIssue(201, i)
}

// --- comments ---

func (c *call) comments() error {
	i, err := c.anIssue()
	if err != nil {
		return err
	}
	g, err := c.as()
	if err != nil {
		return err
	}
	cs, err := all[api.IssueComment](c, c.at(i.Number, "comments"), nil)
	if err != nil {
		return err
	}
	out := each(cs, func(m api.IssueComment) obj { return g.Comment(m, i) })
	// Gitea's isn't paged, though its SDK asks for pages.
	if page, _ := c.page(); page > 1 {
		out = []obj{}
	}
	return c.reply(200, out)
}

func (c *call) replyComment(status int, m api.IssueComment, n int64) error {
	g, err := c.as()
	if err != nil {
		return err
	}
	var i api.Issue
	if err := c.get(c.at(n), nil, &i); err != nil {
		return err
	}
	return c.reply(status, g.Comment(m, i))
}

func (c *call) createComment() error {
	n, err := c.num("number")
	if err != nil {
		return err
	}
	var in struct{ Body string }
	if err := c.body(&in); err != nil {
		return err
	}
	var m api.IssueComment
	if err := c.do(http.MethodPost, c.at(n, "comments"), nil, obj{"body": text(in.Body)}, &m); err != nil {
		return err
	}
	return c.replyComment(201, m, n)
}

// aComment is the path of the comment with the number the call names, and
// its issue's.
func (c *call) aComment() (string, int64, error) {
	num, err := c.num("id")
	if err != nil {
		return "", 0, err
	}
	r, err := c.target()
	if err != nil {
		return "", 0, err
	}
	id, n, err := c.h.find.CommentByNum(c.native(), r.Id.String(), num)
	if err != nil {
		return "", 0, err
	}
	if id == "" {
		return "", 0, fail(http.StatusNotFound, "There is no such comment.")
	}
	return c.at(n, "comments", id), n, nil
}

// native is the caller's request with its credential as Hagane takes it.
func (c *call) native() *http.Request {
	r := c.r.Clone(c.r.Context())
	r.Header.Del("Authorization")
	if c.auth != "" {
		r.Header.Set("Authorization", c.auth)
	}
	return r
}

func (c *call) editComment() error {
	p, n, err := c.aComment()
	if err != nil {
		return err
	}
	var in struct{ Body string }
	if err := c.body(&in); err != nil {
		return err
	}
	var m api.IssueComment
	if err := c.do(http.MethodPatch, p, nil, obj{"body": text(in.Body)}, &m); err != nil {
		return err
	}
	return c.replyComment(200, m, n)
}

func (c *call) deleteComment() error {
	p, _, err := c.aComment()
	if err != nil {
		return err
	}
	if err := c.do(http.MethodDelete, p, nil, nil, nil); err != nil {
		return err
	}
	return c.reply(204, nil)
}
