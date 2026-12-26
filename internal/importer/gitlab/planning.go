package gitlab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

// Planning on GitLab, as Hagane's records have it (docs/design/planning.md
// §9, PL7). GitLab's work items say most of it, through GraphQL widgets:
// the hierarchy (tasks and child items under a parent), linked items,
// weight, iteration, status and custom fields. Epics, iterations and boards
// come over REST. What has no home here is counted, by kind:
//
//   - a task or child item becomes a sub-issue of its parent;
//   - a linked item blocks, is blocked by, or relates to;
//   - an epic becomes an issue of type Epic in a repo chosen for it, with
//     its issues as sub-issues, and its child epics too;
//   - weight becomes the issue field Effort, a number; custom fields
//     become issue fields of their kind, and a multi-select has none;
//   - statuses become a project's Status, with Status sets closed on for
//     those of the done and canceled categories;
//   - iterations become the project's iteration field, a cadence each;
//   - an issue board becomes a project with a board view, its label lists
//     the Status options, with Open first and Closed last.

// The kinds of what has no home, as an import's report counts them.
const (
	LeftEpic        = "epic"
	LeftBoard       = "board"
	LeftIteration   = "iteration"
	LeftCustomField = "custom_field"
	LeftStatus      = "status"
)

// Effort is the issue field weight becomes.
const Effort = "Effort"

// Ref is a work item, as GraphQL names it: its iid, its project's path,
// and its type.
type Ref struct {
	IID  string `json:"iid"`
	Path string `json:"path"`
	Type string `json:"type"`
}

// Status is a work item's status (GitLab 18). Category is triage, to_do,
// in_progress, done or canceled.
type Status struct {
	ID, Name, Color, Category string
}

// Cadence is an iteration cadence: its iterations come in Weeks.
type Cadence struct {
	ID, Title string
	Weeks     int
}

// Sprint is one iteration of a cadence.
type Sprint struct {
	ID, Title  string
	Start, Due string // YYYY-MM-DD
	Cadence    Cadence
}

// CustomValue is a work item's value of a custom field. Kind is GitLab's:
// TEXT, NUMBER, SINGLE_SELECT or MULTI_SELECT.
type CustomValue struct {
	Field, Name, Kind string
	Text              string
	Number            *float64
	Options           []string // the names of those chosen
}

// WorkItem is what GraphQL says of an issue's planning.
type WorkItem struct {
	IID      int64
	Type     string // Issue, Task, Incident, Epic and the rest
	Parent   *Ref
	Children []Ref
	// Linked are its linked items, by link type: blocks, is_blocked_by
	// and relates_to.
	Linked    map[string][]Ref
	Weight    *int
	Iteration *Sprint
	Status    *Status
	Custom    []CustomValue
}

// ref says a work item as Hagane's records do: "" is the repo's own.
func (r Ref) ref(self string) (importer.IssueRef, bool) {
	n, err := strconv.ParseInt(r.IID, 10, 64)
	if err != nil || n <= 0 {
		return importer.IssueRef{}, false
	}
	if strings.EqualFold(r.Path, self) {
		return importer.IssueRef{Number: n}, true
	}
	return importer.IssueRef{Repo: r.Path, Number: n}, true
}

func refsOf(rs []Ref, self string) []importer.IssueRef {
	out := []importer.IssueRef{}
	for _, r := range rs {
		if x, ok := r.ref(self); ok && r.Type != "Epic" {
			out = append(out, x)
		}
	}
	return out
}

// Relations says a work item's: its children (its tasks and child items,
// an epic's issues excepted, which Epics says), its parent, and its links.
// self is its project's path.
func (w WorkItem) Relations(self string) importer.Relations {
	out := importer.Relations{Number: w.IID, Children: refsOf(w.Children, self), BlockedBy: refsOf(w.Linked["is_blocked_by"], self),
		Blocking: refsOf(w.Linked["blocks"], self), Related: refsOf(w.Linked["relates_to"], self)}
	if w.Parent != nil && w.Parent.Type != "Epic" {
		if p, ok := w.Parent.ref(self); ok {
			out.Parent = &p
		}
	}
	return out
}

// Plan says a work item's type and values. A plain issue has no type
// here; the rest keep GitLab's name for theirs. Weight is Effort. A
// multi-select has no home, and is counted in left.
func (w WorkItem) Plan(left map[string]int) *importer.IssuePlan {
	p := &importer.IssuePlan{SubIssues: len(w.Children), Values: []importer.IssueValue{}}
	for _, rs := range w.Linked {
		p.BlockedBy += len(rs)
	}
	if w.Type != "" && w.Type != "Issue" {
		p.Type = &importer.IssueType{Name: w.Type, Color: typeColor(w.Type)}
	}
	if w.Weight != nil {
		n := float64(*w.Weight)
		p.Values = append(p.Values, importer.IssueValue{Field: "weight", Name: Effort, Kind: "number", Number: &n})
	}
	for _, c := range w.Custom {
		v := importer.IssueValue{Field: c.Field, Name: c.Name}
		switch c.Kind {
		case "TEXT":
			v.Kind, v.Text = "text", c.Text
		case "NUMBER":
			v.Kind, v.Number = "number", c.Number
		case "SINGLE_SELECT":
			if len(c.Options) == 0 {
				continue
			}
			v.Kind, v.Option = "single_select", &importer.Option{Name: c.Options[0], Color: "gray"}
		default:
			left[LeftCustomField]++
			continue
		}
		p.Values = append(p.Values, v)
	}
	return p
}

func typeColor(name string) string {
	switch name {
	case "Epic":
		return "purple"
	case "Task":
		return "blue"
	case "Incident":
		return "red"
	case "Objective", "Key Result":
		return "green"
	}
	return "gray"
}

// Fields says custom fields as an owner's issue fields, with Effort for
// weight. A multi-select has no home, and is counted in left.
func Fields(custom []CustomField, left map[string]int) []importer.IssueField {
	out := []importer.IssueField{{ID: "weight", Name: Effort, Kind: "number", Description: "GitLab's weight"}}
	for _, c := range custom {
		f := importer.IssueField{ID: c.ID, Name: c.Name}
		switch c.Kind {
		case "TEXT":
			f.Kind = "text"
		case "NUMBER":
			f.Kind = "number"
		case "SINGLE_SELECT":
			f.Kind = "single_select"
			for _, o := range c.Options {
				f.Options = append(f.Options, importer.Option{ID: o.ID, Name: o.Value, Color: "gray"})
			}
		default:
			left[LeftCustomField]++
			continue
		}
		out = append(out, f)
	}
	return out
}

// CustomField is a group's.
type CustomField struct {
	ID, Name, Kind string
	Options        []struct{ ID, Value string }
}

// --- epics ---

// Epic is a group's epic, over REST.
type Epic struct {
	ID           int64      `json:"id"`
	IID          int64      `json:"iid"`
	GroupID      int64      `json:"group_id"`
	ParentID     *int64     `json:"parent_id"`
	Title        string     `json:"title"`
	Description  string     `json:"description"`
	State        string     `json:"state"`
	Author       *Account   `json:"author"`
	Confidential bool       `json:"confidential"`
	Created      time.Time  `json:"created_at"`
	Updated      time.Time  `json:"updated_at"`
	ClosedAt     *time.Time `json:"closed_at"`
}

// Issue is the epic as an issue of type Epic, numbered number here.
func (e Epic) Issue(number int64) importer.Issue {
	i := importer.Issue{ID: "epic" + strconv.FormatInt(e.ID, 10), Number: number, Title: e.Title, Body: e.Description,
		Closed: e.State == "closed", Confidential: e.Confidential, Author: e.Author.neutral(), Created: e.Created, Updated: e.Updated,
		Plan: &importer.IssuePlan{Type: &importer.IssueType{Name: "Epic", Color: "purple"}, Values: []importer.IssueValue{}}}
	if i.Closed {
		i.ClosedAt = e.ClosedAt
	}
	return i
}

// Epic reads one of a group's epics, by its iid.
func (c *Client) Epic(ctx context.Context, group string, iid int64) (Epic, error) {
	var e Epic
	_, err := c.get(ctx, "/groups/"+escape(group)+"/epics/"+strconv.FormatInt(iid, 10), &e)
	return e, err
}

// Epics says a group's epics as issues of type Epic, numbered from first
// on in the repo chosen for them, oldest first. Each has its child epics
// and its issues (issues, by the epic's id) as sub-issues, those of the
// chosen repo with "" for their repo.
func Epics(es []Epic, issues map[int64][]importer.IssueRef, first int64) ([]importer.Issue, []importer.Relations) {
	es = slices.Clone(es)
	slices.SortStableFunc(es, func(a, b Epic) int { return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.IID, b.IID)) })
	number := map[int64]int64{}
	for k, e := range es {
		number[e.ID] = first + int64(k)
	}
	var out []importer.Issue
	var rels []importer.Relations
	for _, e := range es {
		i := e.Issue(number[e.ID])
		r := importer.Relations{Number: i.Number, Children: []importer.IssueRef{}}
		for _, c := range es {
			if c.ParentID != nil && *c.ParentID == e.ID {
				r.Children = append(r.Children, importer.IssueRef{Number: number[c.ID]})
			}
		}
		r.Children = append(r.Children, issues[e.ID]...)
		i.Plan.SubIssues = len(r.Children)
		out, rels = append(out, i), append(rels, r)
	}
	return out, rels
}

// --- projects: statuses, iterations and boards ---

// Board is an issue board, over REST. A list is of a label, an assignee,
// a milestone or an iteration; only label lists have a home.
type Board struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Lists []List `json:"lists"`
}

// List is one of a board's.
type List struct {
	ID       int64  `json:"id"`
	Type     string `json:"list_type"`
	Position int    `json:"position"`
	Label    *struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	} `json:"label"`
}

// Card is an issue as a project's item comes from it.
type Card struct {
	IID    int64
	Path   string
	Labels []string
	Closed bool
	Work   *WorkItem
}

var colors = map[string]string{"#ff0000": "red", "#dc143c": "red", "#cc338b": "pink", "#ed9121": "orange", "#ffd700": "yellow", "#009966": "green",
	"#8fbc8f": "green", "#6699cc": "blue", "#36454f": "gray", "#808080": "gray", "#6a5acd": "purple", "#9400d3": "purple"}

// color is the nearest of Hagane's eight, by GitLab's suggested colors and
// the hue of the rest.
func color(hex string) string {
	hex = strings.ToLower(hex)
	if c, ok := colors[hex]; ok {
		return c
	}
	var r, g, b int
	if _, err := fmt.Sscanf(strings.TrimPrefix(hex, "#"), "%02x%02x%02x", &r, &g, &b); err != nil {
		return "gray"
	}
	hi, lo := max(r, g, b), min(r, g, b)
	if hi-lo < 40 {
		return "gray"
	}
	var h int
	switch hi {
	case r:
		h = (60*(g-b)/(hi-lo) + 360) % 360
	case g:
		h = 60*(b-r)/(hi-lo) + 120
	default:
		h = 60*(r-g)/(hi-lo) + 240
	}
	switch {
	case h < 20 || h >= 340:
		return "red"
	case h < 45:
		return "orange"
	case h < 70:
		return "yellow"
	case h < 170:
		return "green"
	case h < 250:
		return "blue"
	case h < 300:
		return "purple"
	}
	return "pink"
}

// The ids of a project's fields, as Project and its items have them.
const (
	statusField = "status"
	sprintField = "iteration"
)

// BoardProject says a board as a project, path being the project's path
// there: a Status of its label lists, between Open and Closed, a board
// view of it, and Status sets closed on for Closed. Lists of anything but
// a label are counted in left.
func BoardProject(path string, b Board, left map[string]int) importer.Project {
	lists := slices.Clone(b.Lists)
	slices.SortStableFunc(lists, func(x, y List) int { return cmp.Compare(x.Position, y.Position) })
	opts := []importer.Option{{ID: "open", Name: "Open", Color: "green"}}
	for _, l := range lists {
		if l.Type != "label" || l.Label == nil {
			left[LeftBoard]++
			continue
		}
		if slices.ContainsFunc(opts, func(o importer.Option) bool { return strings.EqualFold(o.Name, l.Label.Name) }) {
			continue
		}
		opts = append(opts, importer.Option{ID: "label:" + l.Label.Name, Name: l.Label.Name, Color: color(l.Label.Color)})
	}
	opts = append(opts, importer.Option{ID: "closed", Name: "Closed", Color: "purple"})
	title := cmp.Or(strings.TrimSpace(b.Name), "Board")
	return importer.Project{ID: "board:" + path + ":" + strconv.FormatInt(b.ID, 10), Title: path + " " + title, LeftOut: map[string]int{},
		Fields: []importer.ProjectField{{ID: statusField, Name: "Status", Kind: "single_select", Options: opts}},
		Views: []importer.ProjectView{{Number: 1, Name: title, Layout: "board", Column: "field:" + statusField,
			Fields: []string{"title", "assignees", "labels", "field:" + statusField}}},
		Workflows: []importer.Workflow{{Kind: "item_added", Enabled: true, Field: statusField, Option: "open"},
			{Kind: "item_closed", Enabled: true, Field: statusField, Option: "closed"},
			{Kind: "item_reopened", Enabled: true, Field: statusField, Option: "open"},
			{Kind: "status_closes", Enabled: true, Field: statusField, Options: []string{"closed"}}}}
}

// BoardItems says which list each issue is in: the first of its labels'
// lists, Closed when it is closed, else Open.
func BoardItems(p importer.Project, is []Card) []importer.ProjectItem {
	opts := p.Fields[0].Options
	out := make([]importer.ProjectItem, 0, len(is))
	for _, i := range is {
		opt := "open"
		if i.Closed {
			opt = "closed"
		} else {
			for _, o := range opts {
				if strings.HasPrefix(o.ID, "label:") && slices.ContainsFunc(i.Labels, func(l string) bool { return strings.EqualFold(l, o.Name) }) {
					opt = o.ID
					break
				}
			}
		}
		out = append(out, importer.ProjectItem{ID: i.Path + "#" + strconv.FormatInt(i.IID, 10), Issue: &importer.IssueRef{Repo: i.Path, Number: i.IID},
			Values: []importer.ItemValue{{Field: statusField, Option: opt}}})
	}
	return out
}

// PlanProject says a project's statuses and iterations as one project of
// its own, path being the project's path there: Status of the statuses,
// with Status sets closed on for those done or canceled, and an iteration
// field of the cadence the most issues are in. Iterations of other
// cadences are counted in left, as are statuses past 50.
func PlanProject(path string, statuses []Status, is []Card, left map[string]int) (importer.Project, []importer.ProjectItem) {
	p := importer.Project{ID: "plan:" + path, Title: path, Description: "Statuses and iterations, from GitLab", LeftOut: map[string]int{}}
	status := importer.ProjectField{ID: statusField, Name: "Status", Kind: "single_select"}
	var closes []string
	for _, s := range statuses {
		if len(status.Options) == 50 {
			left[LeftStatus]++
			continue
		}
		status.Options = append(status.Options, importer.Option{ID: s.ID, Name: s.Name, Color: color(s.Color)})
		if s.Category == "done" || s.Category == "canceled" {
			closes = append(closes, s.ID)
		}
	}
	// The cadence most issues are in.
	in := map[string]int{}
	for _, i := range is {
		if i.Work != nil && i.Work.Iteration != nil {
			in[i.Work.Iteration.Cadence.ID]++
		}
	}
	cadence := ""
	for id, n := range in {
		if n > in[cadence] || (n == in[cadence] && id < cadence) {
			cadence = id
		}
	}
	var sprint *importer.ProjectField
	spans := map[string]bool{}
	if cadence != "" {
		sprint = &importer.ProjectField{ID: sprintField, Name: "Iteration", Kind: "iteration", Iteration: &importer.Iteration{}}
		for _, i := range is {
			s := i.Work
			if s == nil || s.Iteration == nil || s.Iteration.Cadence.ID != cadence || spans[s.Iteration.ID] {
				continue
			}
			spans[s.Iteration.ID] = true
			d := days(s.Iteration.Start, s.Iteration.Due)
			sprint.Iteration.Spans = append(sprint.Iteration.Spans, importer.Span{ID: s.Iteration.ID,
				Title: cmp.Or(s.Iteration.Title, s.Iteration.Start), Start: s.Iteration.Start, Duration: d})
			if w := s.Iteration.Cadence.Weeks; w > 0 {
				sprint.Iteration.Duration = 7 * w
			}
		}
		slices.SortFunc(sprint.Iteration.Spans, func(a, b importer.Span) int { return strings.Compare(a.Start, b.Start) })
		if len(sprint.Iteration.Spans) > 100 {
			left[LeftIteration] += len(sprint.Iteration.Spans) - 100
			sprint.Iteration.Spans = sprint.Iteration.Spans[len(sprint.Iteration.Spans)-100:]
		}
		sprint.Iteration.Start = sprint.Iteration.Spans[0].Start
		if sprint.Iteration.Duration == 0 {
			sprint.Iteration.Duration = sprint.Iteration.Spans[0].Duration
		}
	}
	if len(status.Options) > 0 {
		p.Fields = append(p.Fields, status)
		p.Workflows = append(p.Workflows, importer.Workflow{Kind: "status_closes", Enabled: len(closes) > 0, Field: statusField, Options: closes})
	}
	if sprint != nil {
		p.Fields = append(p.Fields, *sprint)
	}
	view := importer.ProjectView{Number: 1, Name: "Board", Layout: "board", Fields: []string{"title", "assignees", "labels"}}
	if len(status.Options) > 0 {
		view.Column = "field:" + statusField
		view.Fields = append(view.Fields, "field:"+statusField)
	}
	if sprint != nil {
		view.Fields = append(view.Fields, "field:"+sprintField)
	}
	p.Views = []importer.ProjectView{view}
	var items []importer.ProjectItem
	for _, i := range is {
		w := i.Work
		if w == nil {
			continue
		}
		it := importer.ProjectItem{ID: i.Path + "#" + strconv.FormatInt(i.IID, 10), Issue: &importer.IssueRef{Repo: i.Path, Number: i.IID}}
		if w.Status != nil && slices.ContainsFunc(status.Options, func(o importer.Option) bool { return o.ID == w.Status.ID }) {
			it.Values = append(it.Values, importer.ItemValue{Field: statusField, Option: w.Status.ID})
		}
		if w.Iteration != nil {
			if spans[w.Iteration.ID] {
				it.Values = append(it.Values, importer.ItemValue{Field: sprintField, Span: w.Iteration.ID})
			} else {
				left[LeftIteration]++
			}
		}
		if len(it.Values) > 0 {
			items = append(items, it)
		}
	}
	return p, items
}

// days is how long an iteration is, at least one day and at most 365.
func days(start, due string) int {
	a, err1 := time.Parse(time.DateOnly, start)
	b, err2 := time.Parse(time.DateOnly, due)
	if err1 != nil || err2 != nil {
		return 14
	}
	return min(max(int(b.Sub(a).Hours()/24)+1, 1), 365)
}

// --- reading them ---

// graphql asks GitLab's GraphQL API. An error it answers with is an
// *importer.Error of status 422.
func (c *Client) graphql(ctx context.Context, q string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Host.web+"/api/graphql", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "hagane-importer")
	if c.Auth != nil {
		tok, err := c.Auth(ctx)
		if err != nil {
			return err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	var b bytes.Buffer
	if _, err := b.ReadFrom(http.MaxBytesReader(nil, res.Body, maxBody)); err != nil {
		return errors.New("GitLab's answer is too large")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return c.refusal(res, b.Bytes())
	}
	var a struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(b.Bytes(), &a); err != nil {
		return fmt.Errorf("reading GitLab's answer: %w", err)
	}
	if len(a.Errors) > 0 {
		return &importer.Error{Forge: forge, Status: http.StatusUnprocessableEntity, Message: strings.ToValidUTF8(a.Errors[0].Message[:min(len(a.Errors[0].Message), 500)], "")}
	}
	return json.Unmarshal(a.Data, out)
}

const workItemsQuery = `query($path: ID!, $iids: [String!], $after: String) {
  project(fullPath: $path) { workItems(iids: $iids, first: 50, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes { iid workItemType { name } widgets { type
      ... on WorkItemWidgetHierarchy {
        parent { iid workItemType { name } namespace { fullPath } }
        children(first: 100) { nodes { iid workItemType { name } namespace { fullPath } } } }
      ... on WorkItemWidgetLinkedItems { linkedItems(first: 100) { nodes { linkType workItem { iid workItemType { name } namespace { fullPath } } } } }
      ... on WorkItemWidgetWeight { weight }
      ... on WorkItemWidgetIteration { iteration { id title startDate dueDate iterationCadence { id title durationInWeeks } } }
      ... on WorkItemWidgetStatus { status { id name color category } }
      ... on WorkItemWidgetCustomFields { customFieldValues { customField { id name fieldType }
        ... on WorkItemTextFieldValue { value } ... on WorkItemNumberFieldValue { value }
        ... on WorkItemSelectFieldValue { selectedOptions { id value } } } }
    } } } } }`

type gqlRef struct {
	IID  string `json:"iid"`
	Type struct {
		Name string `json:"name"`
	} `json:"workItemType"`
	Namespace struct {
		FullPath string `json:"fullPath"`
	} `json:"namespace"`
}

func (g gqlRef) ref() Ref { return Ref{IID: g.IID, Path: g.Namespace.FullPath, Type: g.Type.Name} }

type gqlWorkItem struct {
	IID  string `json:"iid"`
	Type struct {
		Name string `json:"name"`
	} `json:"workItemType"`
	Widgets []struct {
		Type     string  `json:"type"`
		Parent   *gqlRef `json:"parent"`
		Children *struct {
			Nodes []gqlRef `json:"nodes"`
		} `json:"children"`
		Linked *struct {
			Nodes []struct {
				LinkType string `json:"linkType"`
				WorkItem gqlRef `json:"workItem"`
			} `json:"nodes"`
		} `json:"linkedItems"`
		Weight    *int `json:"weight"`
		Iteration *struct {
			ID, Title string
			Start     string `json:"startDate"`
			Due       string `json:"dueDate"`
			Cadence   struct {
				ID, Title string
				Weeks     int `json:"durationInWeeks"`
			} `json:"iterationCadence"`
		} `json:"iteration"`
		Status *struct {
			ID, Name, Color, Category string
		} `json:"status"`
		Custom []struct {
			Field struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Kind string `json:"fieldType"`
			} `json:"customField"`
			Value    json.RawMessage `json:"value"`
			Selected []struct {
				ID, Value string
			} `json:"selectedOptions"`
		} `json:"customFieldValues"`
	} `json:"widgets"`
}

func (g gqlWorkItem) neutral() WorkItem {
	n, _ := strconv.ParseInt(g.IID, 10, 64)
	w := WorkItem{IID: n, Type: g.Type.Name, Linked: map[string][]Ref{}}
	for _, x := range g.Widgets {
		switch x.Type {
		case "HIERARCHY":
			if x.Parent != nil {
				p := x.Parent.ref()
				w.Parent = &p
			}
			w.Children = []Ref{}
			if x.Children != nil {
				for _, c := range x.Children.Nodes {
					w.Children = append(w.Children, c.ref())
				}
			}
		case "LINKED_ITEMS":
			if x.Linked != nil {
				for _, l := range x.Linked.Nodes {
					k := strings.ToLower(l.LinkType)
					w.Linked[k] = append(w.Linked[k], l.WorkItem.ref())
				}
			}
		case "WEIGHT":
			w.Weight = x.Weight
		case "ITERATION":
			if i := x.Iteration; i != nil {
				w.Iteration = &Sprint{ID: i.ID, Title: i.Title, Start: i.Start, Due: i.Due, Cadence: Cadence{ID: i.Cadence.ID, Title: i.Cadence.Title, Weeks: i.Cadence.Weeks}}
			}
		case "STATUS":
			if s := x.Status; s != nil {
				w.Status = &Status{ID: s.ID, Name: s.Name, Color: s.Color, Category: strings.ToLower(s.Category)}
			}
		case "CUSTOM_FIELDS":
			for _, c := range x.Custom {
				v := CustomValue{Field: c.Field.ID, Name: c.Field.Name, Kind: c.Field.Kind}
				switch c.Field.Kind {
				case "TEXT":
					if json.Unmarshal(c.Value, &v.Text) != nil || v.Text == "" {
						continue
					}
				case "NUMBER":
					var f float64
					if json.Unmarshal(c.Value, &f) != nil {
						continue
					}
					v.Number = &f
				default:
					for _, o := range c.Selected {
						v.Options = append(v.Options, o.Value)
					}
					if len(v.Options) == 0 {
						continue
					}
				}
				w.Custom = append(w.Custom, v)
			}
		}
	}
	return w
}

// WorkItems reads the planning of a project's issues by their iids, 50 at
// a time.
func (c *Client) WorkItems(ctx context.Context, path string, iids []int64) ([]WorkItem, error) {
	var out []WorkItem
	for len(iids) > 0 {
		n := min(len(iids), 50)
		ids := make([]string, n)
		for k, i := range iids[:n] {
			ids[k] = strconv.FormatInt(i, 10)
		}
		iids = iids[n:]
		for after := ""; ; {
			var a struct {
				Project *struct {
					WorkItems struct {
						PageInfo struct {
							Next bool   `json:"hasNextPage"`
							End  string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []gqlWorkItem `json:"nodes"`
					} `json:"workItems"`
				} `json:"project"`
			}
			vars := map[string]any{"path": path, "iids": ids}
			if after != "" {
				vars["after"] = after
			}
			if err := c.graphql(ctx, workItemsQuery, vars, &a); err != nil {
				return nil, err
			}
			if a.Project == nil {
				return nil, &importer.Error{Forge: forge, Status: http.StatusNotFound, Message: "the project can't be read"}
			}
			for _, w := range a.Project.WorkItems.Nodes {
				out = append(out, w.neutral())
			}
			if !a.Project.WorkItems.PageInfo.Next {
				break
			}
			after = a.Project.WorkItems.PageInfo.End
		}
	}
	return out, nil
}

// GroupEpics lists a group's epics. A group without them (GitLab's free
// tier) has none: nil.
func (c *Client) GroupEpics(ctx context.Context, group string) ([]Epic, error) {
	es, err := all[Epic](ctx, c, "/groups/"+escape(group)+"/epics?include_descendant_groups=false&per_page=100", 20000)
	if s := importer.Status(err); s == http.StatusForbidden || s == http.StatusNotFound {
		return nil, nil
	}
	return es, err
}

// EpicIssues lists an epic's issues, as refs from the project at path.
func (c *Client) EpicIssues(ctx context.Context, group string, iid int64, path string) ([]importer.IssueRef, error) {
	type issue struct {
		IID  int64 `json:"iid"`
		Refs struct {
			Full string `json:"full"`
		} `json:"references"`
	}
	is, err := all[issue](ctx, c, "/groups/"+escape(group)+"/epics/"+strconv.FormatInt(iid, 10)+"/issues?per_page=100", 5000)
	if err != nil {
		return nil, err
	}
	out := []importer.IssueRef{}
	for _, i := range is {
		repo, _, _ := strings.Cut(i.Refs.Full, "#")
		if strings.EqualFold(repo, path) {
			repo = ""
		}
		out = append(out, importer.IssueRef{Repo: repo, Number: i.IID})
	}
	return out, nil
}

// Boards lists a project's issue boards.
func (r *Reader) Boards(ctx context.Context) ([]Board, error) {
	return all[Board](ctx, r.Client, project(r.Project)+"/boards?per_page=100", 1000)
}

func escape(path string) string { return strings.ReplaceAll(path, "/", "%2F") }
