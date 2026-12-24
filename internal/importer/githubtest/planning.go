package githubtest

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Planning there: issue types and fields, sub-issues, what blocks what,
// and Projects, which only GraphQL serves.

// IssueType is an org's kind of issue.
type IssueType struct {
	ID          int64
	Name, Color string
}

// Field is an org's issue field. Kind is text, number, date or
// single_select.
type Field struct {
	ID         int64
	Name, Kind string
	Options    []FieldOption
}

// FieldOption is one of a select's.
type FieldOption struct {
	ID          int64
	Name, Color string
}

// Value is an issue's value of a field: Option for a select's, else Value.
// Nameless leaves the field's name out, as GitHub may.
type Value struct {
	Field    *Field
	Value    any
	Option   int64
	Nameless bool
}

// Ref names an issue, of another repo when Repo is set.
type Ref struct {
	Repo   string
	Number int64
}

// Project is one of an owner's (a Projects v2 project).
type Project struct {
	ID        int64
	Owner     string
	Number    int64
	Title     string
	Public    bool
	Closed    bool
	User      bool     // a user's, not an org's
	Linked    []string // the repos it is linked to
	Fields    []*ProjectField
	Views     []*ProjectView
	Workflows []*Workflow
	Items     []*Item
}

// Node is its id in GraphQL.
func (p *Project) Node() string { return fmt.Sprintf("PVT_%d", p.ID) }

// ProjectField is one, with GraphQL's dataType: TEXT, NUMBER, DATE,
// SINGLE_SELECT, ITERATION, or one of the issue's own (TITLE and the rest).
type ProjectField struct {
	ID, Name, Type string
	Options        []ProjectOption
	Duration       int
	Spans          []Span
	Completed      []Span
}

// ProjectOption is one of a select's.
type ProjectOption struct{ ID, Name, Color string }

// Span is an iteration.
type Span struct {
	ID, Title, Start string
	Duration         int
}

// ProjectView is a view. Its fields are by their IDs.
type ProjectView struct {
	Number                  int
	Name, Layout, Filter    string
	Fields                  []string
	GroupBy, Column, SortBy string
}

// Workflow is a built-in one, by GitHub's name for it.
type Workflow struct {
	Number  int
	Name    string
	Enabled bool
}

// Item is a project's: an issue or pull request (Repo and Number), or a
// draft (Draft is its title).
type Item struct {
	ID          string
	Repo        string
	Number      int64
	Draft, Body string
	Archived    bool
	Values      []ItemValue
}

// ItemValue is an item's of a field: Text, Number, Date, Option or Span.
type ItemValue struct {
	Field              string
	Text               string
	Number             *float64
	Date, Option, Span string
}

func (s *Server) planIssue(x *Repo, i *Issue, out map[string]any) {
	out["repository_url"] = s.URL + "/api/v3/repos/" + x.FullName
	if i.Pull != nil {
		return
	}
	if i.Type != nil {
		out["type"] = map[string]any{"id": i.Type.ID, "name": i.Type.Name, "color": i.Type.Color, "description": "About " + i.Type.Name}
	} else {
		out["type"] = nil
	}
	values := []any{}
	for _, v := range i.Values {
		y := map[string]any{"issue_field_id": v.Field.ID, "data_type": v.Field.Kind, "value": v.Value}
		if !v.Nameless {
			y["name"] = v.Field.Name
		}
		for _, o := range v.Field.Options {
			if o.ID == v.Option {
				y["single_select_option"] = map[string]any{"id": o.ID, "name": o.Name, "color": o.Color}
				y["value"] = o.Name
			}
		}
		values = append(values, y)
	}
	out["issue_field_values"] = values
	out["sub_issues_summary"] = map[string]any{"total": len(i.SubIssues), "completed": 0, "percent_completed": 0}
	out["issue_dependencies_summary"] = map[string]any{"blocked_by": len(i.BlockedBy), "total_blocked_by": len(i.BlockedBy), "blocking": 0, "total_blocking": 0}
}

// related serves an issue's sub-issues or blockers: those of repos the
// token can read.
func (s *Server) related(w http.ResponseWriter, r *http.Request, x *Repo, refs []Ref) {
	out := []any{}
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	for _, ref := range refs {
		in := x
		if ref.Repo != "" {
			in = s.repo(ref.Repo)
		}
		if in == nil || !s.may(bearer, "issues", in) {
			continue
		}
		for _, i := range in.Issues {
			if i.Number == ref.Number && !i.Deleted {
				out = append(out, s.issue(in, i))
			}
		}
	}
	s.page(w, r, out)
}

// fields serves an org's issue fields.
func (s *Server) fields(w http.ResponseWriter, r *http.Request, org string) {
	fs, ok := s.Fields[strings.ToLower(org)]
	if !ok {
		reply(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	out := []any{}
	for _, f := range fs {
		opts := []any{}
		for _, o := range f.Options {
			opts = append(opts, map[string]any{"id": o.ID, "name": o.Name, "color": o.Color, "description": ""})
		}
		out = append(out, map[string]any{"id": f.ID, "name": f.Name, "description": "", "data_type": f.Kind, "options": opts})
	}
	s.page(w, r, out)
}

// projects answers GraphQL's questions about projects, and says whether
// the query was one of them.
func (s *Server) projects(bearer, query string, ids []string, id, after, owner, name string) (map[string]any, []any, bool) {
	switch {
	case strings.Contains(query, "projectItems("), strings.Contains(query, "projectsV2("),
		strings.Contains(query, "... on ProjectV2 {"):
	default:
		return nil, nil, false
	}
	t, ok := s.tokens[bearer]
	if bearer != PersonalToken && (!ok || t.perms["organization_projects"] == "") {
		return nil, []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}, true
	}
	reads := func(repo string, pull bool) bool {
		x := s.repo(repo)
		perm := "issues"
		if pull {
			perm = "pull_requests"
		}
		return x != nil && s.may(bearer, perm, x)
	}
	byNode := map[string]*Project{}
	for _, p := range s.Projects {
		byNode[p.Node()] = p
	}
	page := func(info bool, next string) map[string]any {
		return map[string]any{"hasNextPage": info, "endCursor": next}
	}
	switch {
	case strings.Contains(query, "projectItems("):
		nodes := []any{}
		for _, n := range ids {
			var held []any
			for _, x := range s.Repos {
				for _, i := range x.Issues {
					if i.node() != n || !reads(x.FullName, i.Pull != nil) {
						continue
					}
					held = []any{}
					for _, p := range s.Projects {
						for _, it := range p.Items {
							if strings.EqualFold(it.Repo, x.FullName) && it.Number == i.Number {
								held = append(held, map[string]any{"project": map[string]any{"id": p.Node(), "owner": map[string]any{"login": p.Owner}}})
							}
						}
					}
				}
			}
			if held == nil {
				nodes = append(nodes, nil)
				continue
			}
			nodes = append(nodes, map[string]any{"projectItems": map[string]any{"totalCount": len(held), "pageInfo": page(false, ""), "nodes": held}})
		}
		return map[string]any{"nodes": nodes}, nil, true
	case strings.Contains(query, "projectsV2("):
		full := owner + "/" + name
		if !reads(full, false) {
			return map[string]any{"repository": nil}, nil, true
		}
		linked := []any{}
		for _, p := range s.Projects {
			for _, l := range p.Linked {
				if strings.EqualFold(l, full) {
					linked = append(linked, map[string]any{"id": p.Node()})
				}
			}
		}
		return map[string]any{"repository": map[string]any{"projectsV2": map[string]any{"totalCount": len(linked), "pageInfo": page(false, ""), "nodes": linked}}}, nil, true
	}
	p := byNode[id]
	if p == nil {
		return map[string]any{"node": nil}, []any{map[string]any{"type": "NOT_FOUND", "message": "Could not resolve to a node"}}, true
	}
	ref := func(fid string) any {
		for _, f := range p.Fields {
			if f.ID == fid {
				return map[string]any{"id": f.ID, "name": f.Name, "dataType": f.Type}
			}
		}
		return nil
	}
	refs := func(fids ...string) map[string]any {
		out := []any{}
		for _, f := range fids {
			if f != "" {
				out = append(out, ref(f))
			}
		}
		return map[string]any{"nodes": out}
	}
	if !strings.Contains(query, "items(first") {
		at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		fields := []any{}
		for _, f := range p.Fields {
			y := map[string]any{"__typename": "ProjectV2Field", "id": f.ID, "name": f.Name, "dataType": f.Type}
			switch f.Type {
			case "SINGLE_SELECT":
				opts := []any{}
				for _, o := range f.Options {
					opts = append(opts, map[string]any{"id": o.ID, "name": o.Name, "color": o.Color, "description": ""})
				}
				y["__typename"], y["options"] = "ProjectV2SingleSelectField", opts
			case "ITERATION":
				spans := func(ss []Span) []any {
					out := []any{}
					for _, x := range ss {
						out = append(out, map[string]any{"id": x.ID, "title": x.Title, "startDate": x.Start, "duration": x.Duration})
					}
					return out
				}
				y["__typename"], y["configuration"] = "ProjectV2IterationField", map[string]any{"duration": f.Duration, "startDay": 1,
					"iterations": spans(f.Spans), "completedIterations": spans(f.Completed)}
			}
			fields = append(fields, y)
		}
		views := []any{}
		for _, v := range p.Views {
			sorts := []any{}
			if v.SortBy != "" {
				sorts = append(sorts, map[string]any{"direction": "DESC", "field": ref(v.SortBy)})
			}
			views = append(views, map[string]any{"number": v.Number, "name": v.Name, "layout": v.Layout, "filter": v.Filter,
				"fields": refs(v.Fields...), "groupByFields": refs(v.GroupBy), "verticalGroupByFields": refs(v.Column), "sortByFields": map[string]any{"nodes": sorts}})
		}
		flows := []any{}
		for _, f := range p.Workflows {
			flows = append(flows, map[string]any{"number": f.Number, "name": f.Name, "enabled": f.Enabled})
		}
		return map[string]any{"node": map[string]any{"id": p.Node(), "number": p.Number, "title": p.Title, "shortDescription": "About " + p.Title,
			"public": p.Public, "closed": p.Closed, "createdAt": at, "updatedAt": at, "owner": map[string]any{"__typename": ownerType(p.User)},
			"fields":    map[string]any{"totalCount": len(fields), "nodes": fields},
			"views":     map[string]any{"totalCount": len(views), "nodes": views},
			"workflows": map[string]any{"totalCount": len(flows), "nodes": flows}}}, nil, true
	}
	from, _ := strconv.Atoi(after)
	from = min(from, len(p.Items))
	to := min(from+PageSize, len(p.Items))
	items := []any{}
	for _, it := range p.Items[from:to] {
		at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		y := map[string]any{"id": it.ID, "isArchived": it.Archived, "createdAt": at, "updatedAt": at}
		switch {
		case it.Repo == "":
			y["type"], y["content"] = "DRAFT_ISSUE", map[string]any{"__typename": "DraftIssue", "title": it.Draft, "body": it.Body}
		default:
			pull := false
			if x := s.repo(it.Repo); x != nil {
				for _, i := range x.Issues {
					if i.Number == it.Number {
						pull = i.Pull != nil
					}
				}
			}
			if !reads(it.Repo, pull) {
				y["type"], y["content"] = "REDACTED", nil
				break
			}
			kind, typ := "ISSUE", "Issue"
			if pull {
				kind, typ = "PULL_REQUEST", "PullRequest"
			}
			y["type"], y["content"] = kind, map[string]any{"__typename": typ, "number": it.Number, "repository": map[string]any{"nameWithOwner": it.Repo}}
		}
		values := []any{}
		if t := ref(firstOf(p.Fields, "TITLE")); t != nil && it.Repo == "" {
			values = append(values, map[string]any{"__typename": "ProjectV2ItemFieldTextValue", "text": it.Draft, "field": t})
		}
		for _, v := range it.Values {
			z := map[string]any{"field": ref(v.Field)}
			switch {
			case v.Text != "":
				z["__typename"], z["text"] = "ProjectV2ItemFieldTextValue", v.Text
			case v.Number != nil:
				z["__typename"], z["number"] = "ProjectV2ItemFieldNumberValue", *v.Number
			case v.Date != "":
				z["__typename"], z["date"] = "ProjectV2ItemFieldDateValue", v.Date
			case v.Option != "":
				z["__typename"], z["optionId"] = "ProjectV2ItemFieldSingleSelectValue", v.Option
			case v.Span != "":
				z["__typename"], z["iterationId"] = "ProjectV2ItemFieldIterationValue", v.Span
			}
			values = append(values, z)
		}
		y["fieldValues"] = map[string]any{"nodes": values}
		items = append(items, y)
	}
	next := ""
	if to < len(p.Items) {
		next = strconv.Itoa(to)
	}
	return map[string]any{"node": map[string]any{"items": map[string]any{"totalCount": len(p.Items), "pageInfo": page(next != "", next), "nodes": items}}}, nil, true
}

func firstOf(fs []*ProjectField, typ string) string {
	i := slices.IndexFunc(fs, func(f *ProjectField) bool { return f.Type == typ })
	if i < 0 {
		return ""
	}
	return fs[i].ID
}

func ownerType(user bool) string {
	if user {
		return "User"
	}
	return "Organization"
}
