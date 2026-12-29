package hags

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	hagane "github.com/hyperspike/hagane/client"
)

// --- projects ------------------------------------------------------------

// projectOwner is --owner, else the owner of the repository (--repo,
// HAGANE_REPO or the remote).
func (c *cmd) projectOwner(owner string) (string, error) {
	if owner != "" {
		return owner, nil
	}
	if _, err := c.repoPath(); err != nil {
		return "", fmt.Errorf("whose projects? give --owner LOGIN: %w", err)
	}
	return c.owner, nil
}

func (c *cmd) projectPath(owner string, n int64) string {
	return fmt.Sprintf("/projects/%s/%d", url.PathEscape(owner), n)
}

func (c *cmd) projectPage(owner string, n int64) string {
	base, _ := c.base()
	return fmt.Sprintf("%s/%s/-/projects/%d", base, owner, n)
}

func (c *cmd) projectList(args []string) error {
	fs := c.flags("project list", true, true)
	owner := fs.String("owner", "", "an org's or user's login (default: the repository's owner)")
	state := fs.String("state", "open", "open, closed or all")
	limit := fs.Int("limit", 30, "at most this many (1-100)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	who, err := c.projectOwner(*owner)
	if err != nil {
		return err
	}
	q := url.Values{"state": {*state}, "limit": {strconv.Itoa(min(max(*limit, 1), 100))}}
	var page hagane.ProjectPage
	err = c.do(http.MethodGet, "/orgs/"+url.PathEscape(who)+"/projects", q, nil, &page)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound { // not an org: a user
		err = c.do(http.MethodGet, "/users/"+url.PathEscape(who)+"/projects", q, nil, &page)
	}
	if err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No projects.")
		return nil
	}
	tw := c.table()
	for _, p := range page.Items {
		st := "open"
		if p.Closed {
			st = "closed"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", p.Number, st, p.Title, day(p.UpdatedAt))
	}
	return tw.Flush()
}

// itemLine is how an item reads in a list.
func itemLine(it hagane.ProjectItem) string {
	switch {
	case it.Content != nil:
		k := "issue"
		if it.Content.PullRequest {
			k = "pr"
		}
		return fmt.Sprintf("%s/%s#%d\t%s\t%s\t%s", it.Content.Repository.Owner, it.Content.Repository.Name, it.Content.Number, k, it.Content.State, it.Content.Title)
	case it.Draft != nil:
		return fmt.Sprintf("draft\t\t\t%s", it.Draft.Title)
	}
	return string(it.ContentType)
}

func (c *cmd) projectView(args []string) error {
	fs := c.flags("project view", true, true)
	owner := fs.String("owner", "", "an org's or user's login (default: the repository's owner)")
	field := fs.String("field", "Status", "the single-select field whose options are the columns")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "project")
	if err != nil {
		return err
	}
	who, err := c.projectOwner(*owner)
	if err != nil {
		return err
	}
	pp := c.projectPath(who, n)
	var p hagane.Project
	if err := c.do(http.MethodGet, pp, nil, nil, &p); err != nil {
		return err
	}
	var fields hagane.ProjectFieldList
	if err := c.do(http.MethodGet, pp+"/fields", nil, nil, &fields); err != nil {
		return err
	}
	var items []hagane.ProjectItem
	q := url.Values{"limit": {"100"}}
	for {
		var page hagane.ProjectItemPage
		if err := c.do(http.MethodGet, pp+"/items", q, nil, &page); err != nil {
			return err
		}
		items = append(items, page.Items...)
		if page.NextCursor == nil || *page.NextCursor == "" || len(items) >= 1000 {
			break
		}
		q.Set("cursor", *page.NextCursor)
	}
	if c.json {
		return c.printJSON(map[string]any{"project": p, "fields": fields.Items, "items": items})
	}
	st := "open"
	if p.Closed {
		st = "closed"
	}
	vis := "private"
	if p.Public {
		vis = "public"
	}
	fmt.Fprintf(c.Stdout, "%s (%s #%d)\n%s · %s · %d items\n", p.Title, p.Owner.Login, p.Number, st, vis, len(items))
	if d := strings.TrimSpace(p.ShortDescription); d != "" {
		fmt.Fprintln(c.Stdout, d)
	}
	// The columns: the field's options in order, then the items with none.
	var columns []string
	for _, f := range fields.Items {
		if f.DataType == hagane.ProjectFieldSingleSelect && strings.EqualFold(f.Name, *field) {
			for _, o := range f.Options {
				columns = append(columns, o.Name)
			}
			*field = f.Name
		}
	}
	col := func(it hagane.ProjectItem) string {
		for _, v := range it.Fields {
			if v.Name == *field && v.SingleSelectOption != nil {
				return v.SingleSelectOption.Name
			}
		}
		return ""
	}
	if columns == nil { // no such field: one list
		*field = ""
	}
	for _, name := range append(columns, "") {
		var in []hagane.ProjectItem
		for _, it := range items {
			if col(it) == name {
				in = append(in, it)
			}
		}
		if len(in) == 0 {
			continue
		}
		head := name
		switch {
		case *field == "":
			head = "Items"
		case name == "":
			head = "No " + *field
		}
		fmt.Fprintf(c.Stdout, "\n%s (%d)\n", head, len(in))
		tw := c.table()
		for _, it := range in {
			fmt.Fprintf(tw, "  %s\n", itemLine(it))
		}
		_ = tw.Flush()
	}
	fmt.Fprintf(c.Stdout, "\n%s\n", c.projectPage(p.Owner.Login, p.Number))
	return nil
}

func (c *cmd) projectItemAdd(args []string) error {
	fs := c.flags("project item-add", true, false)
	owner := fs.String("owner", "", "the project's owner, an org's or user's login (default: the repository's owner)")
	issue := fs.Int64("issue", 0, "an issue's or pull request's number, in --repo")
	title := fs.String("title", "", "a draft's title, instead of an issue")
	body := fs.String("body", "", "a draft's body (- for stdin)")
	var set multi
	fs.Var(&set, "field", "Field=value, such as Status=Todo (again for more)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "project")
	if err != nil {
		return err
	}
	if (*issue == 0) == (*title == "") {
		return errors.New("give --issue N, or --title for a draft")
	}
	in := hagane.AddProjectItem{}
	if *issue != 0 {
		if _, err := c.repoPath(); err != nil {
			return err
		}
		full := c.owner + "/" + c.name
		in.Repository, in.Number = &full, issue
	} else {
		b, err := c.text(*body, "")
		if err != nil {
			return err
		}
		in.Title, in.Body = title, b
	}
	if len(set) > 0 {
		vs := make([]hagane.SetProjectItemValue, 0, len(set))
		for _, f := range set {
			k, v, ok := strings.Cut(f, "=")
			if !ok || k == "" {
				return fmt.Errorf("--field %q: give Field=value", f)
			}
			vs = append(vs, hagane.SetProjectItemValue{Field: k, Value: v})
		}
		in.Fields = &vs
	}
	who, err := c.projectOwner(*owner)
	if err != nil {
		return err
	}
	var it hagane.ProjectItem
	if err := c.do(http.MethodPost, c.projectPath(who, n)+"/items", nil, in, &it); err != nil {
		return err
	}
	what := "the draft"
	if it.Content != nil {
		what = fmt.Sprintf("%s/%s#%d", it.Content.Repository.Owner, it.Content.Repository.Name, it.Content.Number)
	}
	fmt.Fprintf(c.Stdout, "Added %s to %s.\n", what, c.projectPage(who, n))
	return nil
}
