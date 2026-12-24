package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

// Planning (docs/design/planning.md §9): sub-issues, dependencies, issue
// types and issue fields over REST, and Projects over GraphQL, which is
// the only API GitHub has for them.

// The records planning comes as.
type (
	IssueRef     = importer.IssueRef
	Relations    = importer.Relations
	IssuePlan    = importer.IssuePlan
	IssueType    = importer.IssueType
	IssueField   = importer.IssueField
	IssueValue   = importer.IssueValue
	Option       = importer.Option
	Project      = importer.Project
	ProjectField = importer.ProjectField
	ProjectView  = importer.ProjectView
	ProjectItem  = importer.ProjectItem
	ItemValue    = importer.ItemValue
	Workflow     = importer.Workflow
)

// colors are GitHub's names for the colors types, fields and options have,
// which are Hagane's.
var colors = map[string]bool{"gray": true, "blue": true, "green": true, "yellow": true, "orange": true, "red": true, "pink": true, "purple": true}

func color(c string) string {
	if c = strings.ToLower(c); colors[c] {
		return c
	}
	return "gray"
}

// --- what an issue's listing says ---

type issueType struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

type fieldOption struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

func (o fieldOption) neutral() Option {
	return Option{ID: id(o.ID), Name: o.Name, Color: color(o.Color), Description: o.Description}
}

// fieldValue is one of an issue's issue_field_values.
type fieldValue struct {
	Field  int64        `json:"issue_field_id"`
	Name   string       `json:"name"` // not always given: IssueFields has it
	Kind   string       `json:"data_type"`
	Value  any          `json:"value"`
	Option *fieldOption `json:"single_select_option"`
}

func (v fieldValue) neutral() (IssueValue, bool) {
	out := IssueValue{Field: id(v.Field), Name: v.Name, Kind: v.Kind}
	switch v.Kind {
	case "text":
		s, ok := v.Value.(string)
		out.Text = s
		return out, ok && s != ""
	case "number":
		var f float64
		switch x := v.Value.(type) {
		case float64:
			f = x
		case string:
			var err error
			if f, err = strconv.ParseFloat(x, 64); err != nil {
				return out, false
			}
		default:
			return out, false
		}
		out.Number = &f
		return out, true
	case "date":
		s, _ := v.Value.(string)
		if t, err := time.Parse(time.DateOnly, s); err == nil {
			out.Date = t.Format(time.DateOnly)
			return out, true
		} else if t, err := time.Parse(time.RFC3339, s); err == nil {
			out.Date = t.UTC().Format(time.DateOnly)
			return out, true
		}
		return out, false
	case "single_select":
		if v.Option == nil {
			return out, false
		}
		o := v.Option.neutral()
		out.Option = &o
		return out, o.Name != ""
	}
	return out, false
}

// plan is what an issue of the listing has of planning.
func (i issue) plan() *IssuePlan {
	p := &IssuePlan{}
	if i.Type != nil && i.Type.Name != "" {
		p.Type = &IssueType{ID: id(i.Type.ID), Name: i.Type.Name, Description: i.Type.Description, Color: color(i.Type.Color)}
	}
	for _, v := range i.Values {
		if x, ok := v.neutral(); ok {
			p.Values = append(p.Values, x)
		}
	}
	if i.SubIssues != nil {
		p.SubIssues = i.SubIssues.Total
	}
	if d := i.Dependencies; d != nil {
		p.BlockedBy = max(d.TotalBlockedBy, d.BlockedBy)
	}
	return p
}

// Named gives values their fields' names, where the listing didn't.
func Named(is []importer.Issue, fields []IssueField) {
	byID := map[string]IssueField{}
	for _, f := range fields {
		byID[f.ID] = f
	}
	for _, i := range is {
		if i.Plan == nil {
			continue
		}
		for k, v := range i.Plan.Values {
			if f, ok := byID[v.Field]; ok && v.Name == "" {
				i.Plan.Values[k].Name = f.Name
			}
		}
	}
}

// IssueFields lists an org's issue fields. None, without an error, when
// GitHub won't say: a user has none, and the token may not read them.
func (c *Client) IssueFields(ctx context.Context, owner string) ([]IssueField, error) {
	type field struct {
		ID          int64         `json:"id"`
		Name        string        `json:"name"`
		Description string        `json:"description"`
		Kind        string        `json:"data_type"`
		Options     []fieldOption `json:"options"`
	}
	fs, err := all[field](ctx, c, "/orgs/"+url.PathEscape(owner)+"/issue-fields?per_page=100", 1000)
	if s := Status(err); s == http.StatusNotFound || s == http.StatusForbidden {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]IssueField, len(fs))
	for i, f := range fs {
		out[i] = IssueField{ID: id(f.ID), Name: f.Name, Description: f.Description, Kind: f.Kind}
		for _, o := range f.Options {
			out[i].Options = append(out[i].Options, o.neutral())
		}
	}
	return out, nil
}

// refOf is the issue an item of a listing is, by its repository_url.
func refOf(api string, i issue) IssueRef {
	repo, _ := url.PathUnescape(strings.TrimPrefix(i.RepoURL, api+"/repos/"))
	return IssueRef{Repo: repo, Number: i.Number, Pull: i.Pull != nil}
}

// Relations reads an issue's sub-issues, in its order, and the issues it
// is blocked by. A repo is "" for the issue's own.
func (c *Client) Relations(ctx context.Context, owner, name string, number int64, children, blockers bool) (Relations, error) {
	out := Relations{Number: number}
	own := strings.ToLower(owner + "/" + name)
	read := func(path string) ([]IssueRef, error) {
		is, err := all[issue](ctx, c, repoPath(owner, name)+"/issues/"+strconv.FormatInt(number, 10)+path, 1000)
		if err != nil {
			return nil, err
		}
		refs := []IssueRef{}
		for _, i := range is {
			r := refOf(c.Host.api, i)
			if strings.ToLower(r.Repo) == own {
				r.Repo = ""
			}
			refs = append(refs, r)
		}
		return refs, nil
	}
	var err error
	if children {
		if out.Children, err = read("/sub_issues?per_page=100"); err != nil {
			return out, err
		}
	}
	if blockers {
		out.BlockedBy, err = read("/dependencies/blocked_by?per_page=100")
	}
	return out, err
}

// --- Projects, over GraphQL ---

// MaxProjectNodes is the most ProjectsOf takes at once.
const MaxProjectNodes = 50

// ProjectsOf says which projects hold any of these issues and pull
// requests, by their node ids, and which are linked to the repo, each once.
// Projects come by their node ids. Of those that hold the issues, only the
// repo's owner's are kept: anyone may put a public issue in a project of
// their own, and that is no part of the repo. Others are those left.
func (c *Client) ProjectsOf(ctx context.Context, owner, name string, nodes []string) (ids, others []string, err error) {
	found, other := map[string]bool{}, map[string]bool{}
	type items struct {
		Items list[struct {
			Project *struct {
				ID    string `json:"id"`
				Owner struct {
					Login string `json:"login"`
				} `json:"owner"`
			} `json:"project"`
		}] `json:"projectItems"`
	}
	if len(nodes) > 0 {
		var a struct {
			Nodes []*items `json:"nodes"`
		}
		const project = `nodes { project { id owner { ... on Organization { login } ... on User { login } } } }`
		err := c.query(ctx, `query($ids: [ID!]!) { nodes(ids: $ids) { ... on Issue { projectItems(first: 50, includeArchived: true) { `+pageFields+` `+project+` } }
			... on PullRequest { projectItems(first: 50, includeArchived: true) { `+pageFields+` `+project+` } } } }`, map[string]any{"ids": nodes}, &a)
		if err != nil {
			return nil, nil, err
		}
		for _, n := range a.Nodes {
			if n == nil {
				continue
			}
			for _, x := range n.Items.Nodes {
				switch {
				case x.Project == nil || x.Project.ID == "":
				case strings.EqualFold(x.Project.Owner.Login, owner):
					found[x.Project.ID] = true
				default:
					other[x.Project.ID] = true
				}
			}
		}
	} else {
		var a struct {
			Repository *struct {
				Projects list[struct {
					ID string `json:"id"`
				}] `json:"projectsV2"`
			} `json:"repository"`
		}
		err := c.query(ctx, `query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { projectsV2(first: 100) { `+pageFields+` nodes { id } } } }`,
			map[string]any{"owner": owner, "name": name}, &a)
		if err != nil {
			return nil, nil, err
		}
		if a.Repository != nil {
			// Linked to the repo, which takes its admin: whoever owns it.
			for _, p := range a.Repository.Projects.Nodes {
				found[p.ID] = true
			}
		}
	}
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for id := range other {
		if !found[id] {
			others = append(others, id)
		}
	}
	sort.Strings(others)
	return ids, others, nil
}

const (
	commonField  = `... on ProjectV2FieldCommon { id name dataType }`
	fieldRef     = `{ ` + commonField + ` }`
	spanFields   = `id title startDate duration`
	projectQuery = `query($id: ID!) { node(id: $id) { ... on ProjectV2 { id number title shortDescription public closed createdAt updatedAt owner { __typename }
		fields(first: 50) { totalCount nodes { __typename ` + commonField + `
			... on ProjectV2SingleSelectField { options { id name color description } }
			... on ProjectV2IterationField { configuration { duration startDay iterations { ` + spanFields + ` } completedIterations { ` + spanFields + ` } } } } }
		views(first: 50) { totalCount nodes { number name layout filter
			fields(first: 50) { nodes ` + fieldRef + ` }
			groupByFields(first: 5) { nodes ` + fieldRef + ` }
			verticalGroupByFields(first: 5) { nodes ` + fieldRef + ` }
			sortByFields(first: 5) { nodes { direction field ` + fieldRef + ` } } } }
		workflows(first: 50) { totalCount nodes { number name enabled } } } } }`
	itemsQuery = `query($id: ID!, $after: String) { node(id: $id) { ... on ProjectV2 { items(first: 100, after: $after) { ` + pageFields + ` nodes {
		id type isArchived createdAt updatedAt
		content { __typename ... on DraftIssue { title body } ... on Issue { number repository { nameWithOwner } } ... on PullRequest { number repository { nameWithOwner } } }
		fieldValues(first: 50) { nodes { __typename
			... on ProjectV2ItemFieldTextValue { text field ` + fieldRef + ` }
			... on ProjectV2ItemFieldNumberValue { number field ` + fieldRef + ` }
			... on ProjectV2ItemFieldDateValue { date field ` + fieldRef + ` }
			... on ProjectV2ItemFieldSingleSelectValue { optionId field ` + fieldRef + ` }
			... on ProjectV2ItemFieldIterationValue { iterationId field ` + fieldRef + ` } } } } } } } }`
)

type gqlFieldRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"dataType"`
}

type gqlSpan struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Start    string `json:"startDate"`
	Duration int    `json:"duration"`
}

type gqlProject struct {
	ID          string `json:"id"`
	Number      int64  `json:"number"`
	Title       string `json:"title"`
	Description string `json:"shortDescription"`
	Public      bool   `json:"public"`
	Closed      bool   `json:"closed"`
	Owner       struct {
		Type string `json:"__typename"`
	} `json:"owner"`
	Created time.Time `json:"createdAt"`
	Updated time.Time `json:"updatedAt"`
	Fields  list[struct {
		gqlFieldRef
		Options []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Color       string `json:"color"`
			Description string `json:"description"`
		} `json:"options"`
		Config *struct {
			Duration  int       `json:"duration"`
			Spans     []gqlSpan `json:"iterations"`
			Completed []gqlSpan `json:"completedIterations"`
		} `json:"configuration"`
	}] `json:"fields"`
	Views list[struct {
		Number  int                `json:"number"`
		Name    string             `json:"name"`
		Layout  string             `json:"layout"`
		Filter  string             `json:"filter"`
		Fields  list[*gqlFieldRef] `json:"fields"`
		GroupBy list[*gqlFieldRef] `json:"groupByFields"`
		Columns list[*gqlFieldRef] `json:"verticalGroupByFields"`
		SortBy  list[struct {
			Direction string       `json:"direction"`
			Field     *gqlFieldRef `json:"field"`
		}] `json:"sortByFields"`
	}] `json:"views"`
	Workflows list[struct {
		Number  int    `json:"number"`
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}] `json:"workflows"`
}

// builtins are the issue's own columns, by GitHub's dataType, as Hagane
// names them. Those of other types have no home.
var builtins = map[string]string{"TITLE": "title", "ASSIGNEES": "assignees", "LABELS": "labels", "MILESTONE": "milestone", "REPOSITORY": "repository",
	"ISSUE_TYPE": "type", "LINKED_PULL_REQUESTS": "linked_pull_requests", "PARENT_ISSUE": "parent_issue", "SUB_ISSUES_PROGRESS": "sub_issues_progress",
	"REVIEWERS": "reviewers"}

// ownKinds are the dataTypes of a project's own fields.
var ownKinds = map[string]string{"TEXT": "text", "NUMBER": "number", "DATE": "date", "SINGLE_SELECT": "single_select", "ITERATION": "iteration"}

// workflows are GitHub's built-in workflows that Hagane has, by name, and
// the Status option each sets on a new project. The others, and the auto
// ones (GraphQL doesn't give their filters), have no home.
var workflows = map[string][2]string{"Item added to project": {"item_added", "Todo"}, "Item closed": {"item_closed", "Done"},
	"Pull request merged": {"pull_merged", "Done"}, "Item reopened": {"item_reopened", "In progress"}}

var layouts = map[string]string{"TABLE_LAYOUT": "table", "BOARD_LAYOUT": "board", "ROADMAP_LAYOUT": "roadmap"}

// Project reads one, with its fields, views and workflows. One that is
// gone, or that the token can't read, is an *Error of status 404.
func (c *Client) Project(ctx context.Context, node string) (Project, error) {
	var a struct {
		Node *gqlProject `json:"node"`
	}
	if err := c.query(ctx, projectQuery, map[string]any{"id": node}, &a); err != nil {
		return Project{}, err
	}
	g := a.Node
	if g == nil || g.ID == "" {
		return Project{}, &Error{Forge: "GitHub", Status: http.StatusNotFound, Message: "the project can't be read"}
	}
	p := Project{ID: g.ID, Number: g.Number, Title: g.Title, Description: g.Description, Public: g.Public, Closed: g.Closed, Created: g.Created, Updated: g.Updated,
		Personal: g.Owner.Type == "User", LeftOut: map[string]int{}}
	// What a view may name: an own field by its ID, or an issue's column.
	names := map[string]string{}
	status := ProjectField{}
	for _, f := range g.Fields.Nodes {
		if b, ok := builtins[f.Type]; ok {
			names[f.ID] = b
			continue
		}
		kind, ok := ownKinds[f.Type]
		if !ok {
			p.LeftOut["project_field.no_kind"]++
			continue
		}
		x := ProjectField{ID: f.ID, Name: f.Name, Kind: kind}
		for _, o := range f.Options {
			x.Options = append(x.Options, Option{ID: o.ID, Name: o.Name, Color: color(o.Color), Description: o.Description})
		}
		if kind == "iteration" && f.Config != nil {
			x.Iteration = iteration(f.Config.Duration, append(append([]gqlSpan{}, f.Config.Completed...), f.Config.Spans...))
		}
		if kind == "iteration" && x.Iteration == nil {
			p.LeftOut["project_field.no_kind"]++
			continue
		}
		names[f.ID] = "field:" + f.ID
		p.Fields = append(p.Fields, x)
		if kind == "single_select" && strings.EqualFold(f.Name, "Status") {
			status = x
		}
	}
	p.LeftOut["project_field.many"] += max(0, g.Fields.Total-len(g.Fields.Nodes))
	name := func(f *gqlFieldRef) string {
		if f == nil {
			return ""
		}
		return names[f.ID]
	}
	for _, v := range g.Views.Nodes {
		layout, ok := layouts[v.Layout]
		if !ok {
			p.LeftOut["project_view.layout"]++
			continue
		}
		x := ProjectView{Number: v.Number, Name: v.Name, Layout: layout, Filter: v.Filter, Fields: []string{}}
		for _, f := range v.Fields.Nodes {
			if n := name(f); n != "" {
				x.Fields = append(x.Fields, n)
			}
		}
		if len(v.GroupBy.Nodes) > 0 {
			x.GroupBy = name(v.GroupBy.Nodes[0])
		}
		if len(v.Columns.Nodes) > 0 {
			x.Column = name(v.Columns.Nodes[0])
		}
		if len(v.SortBy.Nodes) > 0 {
			x.SortBy, x.SortDesc = name(v.SortBy.Nodes[0].Field), v.SortBy.Nodes[0].Direction == "DESC"
		}
		p.Views = append(p.Views, x)
	}
	p.LeftOut["project_view.many"] += max(0, g.Views.Total-len(g.Views.Nodes))
	for _, w := range g.Workflows.Nodes {
		k, ok := workflows[w.Name]
		if !ok {
			p.LeftOut["project_workflow.none"]++
			continue
		}
		x := Workflow{Kind: k[0], Enabled: w.Enabled, Field: status.ID}
		for _, o := range status.Options {
			if strings.EqualFold(o.Name, k[1]) {
				x.Option = o.ID
			}
		}
		p.Workflows = append(p.Workflows, x)
	}
	for k, n := range p.LeftOut {
		if n == 0 {
			delete(p.LeftOut, k)
		}
	}
	return p, nil
}

// iteration is a field's iterations, the earliest first, as Hagane keeps
// them: at most 100, the latest of them.
func iteration(duration int, spans []gqlSpan) *importer.Iteration {
	slices.SortStableFunc(spans, func(a, b gqlSpan) int { return strings.Compare(a.Start, b.Start) })
	out := &importer.Iteration{Duration: duration}
	for _, s := range spans {
		if _, err := time.Parse(time.DateOnly, s.Start); err != nil || s.ID == "" || s.Duration < 1 {
			continue
		}
		out.Spans = append(out.Spans, importer.Span{ID: s.ID, Title: s.Title, Start: s.Start, Duration: s.Duration})
	}
	if len(out.Spans) > 100 {
		out.Spans = out.Spans[len(out.Spans)-100:]
	}
	if len(out.Spans) > 0 {
		out.Start = out.Spans[0].Start
	}
	if out.Duration < 1 || out.Duration > 365 || out.Start == "" {
		if len(out.Spans) == 0 {
			return nil
		}
		out.Duration = min(max(out.Spans[0].Duration, 1), 365)
	}
	return out
}

type gqlItem struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"` // ISSUE, PULL_REQUEST, DRAFT_ISSUE or REDACTED
	Archived bool      `json:"isArchived"`
	Created  time.Time `json:"createdAt"`
	Updated  time.Time `json:"updatedAt"`
	Content  *struct {
		Type   string `json:"__typename"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Number int64  `json:"number"`
		Repo   *struct {
			Name string `json:"nameWithOwner"`
		} `json:"repository"`
	} `json:"content"`
	// Values is nil when GitHub gave none: unknown, not empty.
	Values *list[struct {
		Type      string       `json:"__typename"`
		Text      string       `json:"text"`
		Number    *float64     `json:"number"`
		Date      string       `json:"date"`
		Option    string       `json:"optionId"`
		Iteration string       `json:"iterationId"`
		Field     *gqlFieldRef `json:"field"`
	}] `json:"fieldValues"`
}

// ProjectItems reads a page of a project's items. next, "" at first, is
// what the page before gave; it gives "" after the last. Values are of
// the project's own fields only.
func (c *Client) ProjectItems(ctx context.Context, node, next string) ([]ProjectItem, string, error) {
	var a struct {
		Node *struct {
			Items *list[gqlItem] `json:"items"`
		} `json:"node"`
	}
	vars := map[string]any{"id": node, "after": nil}
	if next != "" {
		vars["after"] = next
	}
	if err := c.query(ctx, itemsQuery, vars, &a); err != nil {
		return nil, "", err
	}
	if a.Node == nil {
		return nil, "", &Error{Forge: "GitHub", Status: http.StatusNotFound, Message: "the project went while it was being read"}
	}
	if a.Node.Items == nil {
		// Unknown, not empty: nothing here is taken away for it.
		return nil, "", errors.New("GitHub gave no listing of a project's items")
	}
	out := []ProjectItem{}
	for _, g := range a.Node.Items.Nodes {
		x := ProjectItem{ID: g.ID, Archived: g.Archived, Created: g.Created, Updated: g.Updated}
		switch {
		case g.Content == nil || g.Type == "REDACTED":
			x.Hidden = true
		case g.Content.Type == "DraftIssue":
			x.Draft, x.Title, x.Body = true, g.Content.Title, g.Content.Body
		case g.Content.Repo != nil && g.Content.Number > 0:
			x.Issue = &IssueRef{Repo: g.Content.Repo.Name, Number: g.Content.Number, Pull: g.Content.Type == "PullRequest"}
		default:
			x.Hidden = true
		}
		if g.Values == nil {
			x.ValuesUnknown = true
			g.Values = &list[struct {
				Type      string       `json:"__typename"`
				Text      string       `json:"text"`
				Number    *float64     `json:"number"`
				Date      string       `json:"date"`
				Option    string       `json:"optionId"`
				Iteration string       `json:"iterationId"`
				Field     *gqlFieldRef `json:"field"`
			}]{}
		}
		for _, v := range g.Values.Nodes {
			if v.Field == nil || v.Field.ID == "" {
				continue
			}
			if _, own := ownKinds[v.Field.Type]; !own && v.Field.Type != "" {
				continue
			}
			y := ItemValue{Field: v.Field.ID}
			switch v.Type {
			case "ProjectV2ItemFieldTextValue":
				if v.Text == "" {
					continue
				}
				y.Text = v.Text
			case "ProjectV2ItemFieldNumberValue":
				if v.Number == nil {
					continue
				}
				y.Number = v.Number
			case "ProjectV2ItemFieldDateValue":
				t, err := time.Parse(time.DateOnly, v.Date)
				if err != nil {
					continue
				}
				y.Date = t.Format(time.DateOnly)
			case "ProjectV2ItemFieldSingleSelectValue":
				if y.Option = v.Option; y.Option == "" {
					continue
				}
			case "ProjectV2ItemFieldIterationValue":
				if y.Span = v.Iteration; y.Span == "" {
					continue
				}
			default:
				continue
			}
			x.Values = append(x.Values, y)
		}
		out = append(out, x)
	}
	after := ""
	if a.Node.Items.Info.More {
		if after = a.Node.Items.Info.End; after == "" {
			return nil, "", errors.New("GitHub's listing of a project's items has no end")
		}
	}
	return out, after, nil
}
