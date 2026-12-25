package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Planning (docs/design/planning.md §9, PL7): an issue's type and values,
// its sub-issues and what blocks it, and the projects it is in. It is a
// phase of its own, after refs, when all the repo's issues are here, and
// 00157's functions write it. The cursor says how far it is: "" for the
// owner's types and fields, "values:N", "relations:N", then "projects",
// which starts again from the first project when it is taken over.

const (
	importValuesAtOnce    = 200
	importRelatedAtOnce   = 50
	importNoProjectAccess = "left.project.no_permission"
	importProjectPages    = 600
)

// The forms 00157 takes.
type (
	importRef struct {
		Repo   string `json:"repo"`
		Number int64  `json:"number"`
		IID    int64  `json:"iid,omitempty"`
		Pull   bool   `json:"pull,omitempty"`
	}
	importOption struct {
		ID          string `json:"id,omitempty"`
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	importValue struct {
		Field  string        `json:"field"`
		Name   string        `json:"name"`
		Kind   string        `json:"kind"`
		Text   string        `json:"text,omitempty"`
		Number *float64      `json:"number,omitempty"`
		Date   string        `json:"date,omitempty"`
		Option *importOption `json:"option,omitempty"`
	}
	importPlan struct {
		Type      *importOption `json:"type"`
		Values    []importValue `json:"values"`
		SubIssues int           `json:"sub_issues"`
		BlockedBy int           `json:"blocked_by"`
	}
	importStaged struct {
		Number int64      `json:"number"`
		Plan   importPlan `json:"plan"`
	}
	importField struct {
		ID          string         `json:"id"`
		Name        string         `json:"name"`
		Kind        string         `json:"kind"`
		Description string         `json:"description"`
		Options     []importOption `json:"options"`
	}
	importProjectField struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Kind      string          `json:"kind"`
		Options   []importOption  `json:"options"`
		Iteration *importInterval `json:"iteration,omitempty"`
	}
	importInterval struct {
		Duration int          `json:"duration"`
		Start    string       `json:"start"`
		Spans    []importSpan `json:"spans"`
	}
	importSpan struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Start    string `json:"start"`
		Duration int    `json:"duration"`
	}
	importView struct {
		Number   int      `json:"number"`
		Name     string   `json:"name"`
		Layout   string   `json:"layout"`
		Filter   string   `json:"filter"`
		GroupBy  string   `json:"group_by"`
		Column   string   `json:"column"`
		SortBy   string   `json:"sort_by"`
		SortDesc bool     `json:"sort_desc"`
		Fields   []string `json:"fields"`
	}
	importWorkflow struct {
		Kind    string   `json:"kind"`
		Enabled bool     `json:"enabled"`
		Field   string   `json:"field"`
		Option  string   `json:"option"`
		Options []string `json:"options"`
	}
	importProject struct {
		ID          string               `json:"id"`
		Title       string               `json:"title"`
		Description string               `json:"description"`
		Closed      bool                 `json:"closed"`
		CreatedAt   string               `json:"created_at"`
		UpdatedAt   string               `json:"updated_at"`
		Fields      []importProjectField `json:"fields"`
		Views       []importView         `json:"views"`
		Workflows   []importWorkflow     `json:"workflows"`
	}
	importItemValue struct {
		Field  string   `json:"field"`
		Text   string   `json:"text,omitempty"`
		Number *float64 `json:"number,omitempty"`
		Date   string   `json:"date,omitempty"`
		Option string   `json:"option,omitempty"`
		Span   string   `json:"span,omitempty"`
	}
	importItem struct {
		ID        string            `json:"id"`
		Kind      string            `json:"kind"`
		Repo      string            `json:"repo"`
		Number    int64             `json:"number"`
		IID       int64             `json:"iid,omitempty"`
		Title     string            `json:"title,omitempty"`
		Body      string            `json:"body,omitempty"`
		Archived  bool              `json:"archived"`
		CreatedAt string            `json:"created_at"`
		UpdatedAt string            `json:"updated_at"`
		Values    []importItemValue `json:"values"`
		// Unknown says the source didn't say its values: those here stay.
		Unknown bool `json:"values_unknown,omitempty"`
	}
)

const importTime = "2006-01-02T15:04:05.999999Z07:00"

func importOptionOf(o importer.Option) importOption {
	return importOption{ID: o.ID, Name: o.Name, Color: o.Color, Description: o.Description}
}

// stage keeps what the issues' listing said of planning, for the phase.
func (m *issueJob) stage(ctx context.Context, is []importer.Issue) error {
	rows := []importStaged{}
	for _, i := range is {
		if i.Plan == nil || i.Pull {
			continue
		}
		p := importPlan{Values: []importValue{}, SubIssues: i.Plan.SubIssues, BlockedBy: i.Plan.BlockedBy}
		if t := i.Plan.Type; t != nil {
			p.Type = &importOption{Name: t.Name, Color: t.Color, Description: t.Description}
		}
		for _, v := range i.Plan.Values {
			x := importValue{Field: v.Field, Name: v.Name, Kind: v.Kind, Text: v.Text, Number: v.Number, Date: v.Date}
			if v.Option != nil {
				o := importOptionOf(*v.Option)
				o.ID = ""
				x.Option = &o
			}
			p.Values = append(p.Values, x)
		}
		rows = append(rows, importStaged{Number: i.Number, Plan: p})
	}
	if len(rows) == 0 {
		return nil
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return held(m.q.ImportStage(ctx, db.ImportStageParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b}))
}

// planner is the source as planning reads it, and whether it may read
// projects. A GitHub App's token for it may read every repo the App may,
// so that an issue of another can be named, and projects too where the
// App was given that.
func (m *issueJob) planner(ctx context.Context) (importForge, bool, error) {
	g, ok := m.src.(*githubRepo)
	if !ok {
		return m.src, true, nil
	}
	base := map[string]string{"issues": "read", "metadata": "read", "pull_requests": "read"}
	with := map[string]string{"organization_projects": "read"}
	for k, v := range base {
		with[k] = v
	}
	for _, perms := range []map[string]string{with, base} {
		c, _, _, err := m.sourceFor(ctx, perms, true)
		if importer.Status(err) == http.StatusUnprocessableEntity {
			continue // the App wasn't given that
		}
		if err != nil {
			return nil, false, err
		}
		w := *g
		w.c = c
		return &w, perms["organization_projects"] != "" || m.c.Auth != "app", nil
	}
	return m.src, false, nil
}

func (m *issueJob) planning(ctx context.Context) error {
	src, projects, err := m.planner(ctx)
	if err != nil {
		return err
	}
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	cursor := p.Cursor
	if cursor == "" {
		fs, err := src.IssueFields(ctx)
		if err != nil {
			return err
		}
		out := []importField{}
		for _, f := range fs {
			x := importField{ID: f.ID, Name: f.Name, Kind: f.Kind, Description: f.Description, Options: []importOption{}}
			for _, o := range f.Options {
				x.Options = append(x.Options, importOptionOf(o))
			}
			out = append(out, x)
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := held(m.q.ImportKinds(ctx, db.ImportKindsParams{ID: m.c.ID, Lease: m.c.Lease, Fields: b, Now: m.s.now()})); err != nil {
			return err
		}
		cursor = "values"
	}
	if rest, ok := strings.CutPrefix(cursor, "values"); ok {
		after, _ := strconv.ParseInt(strings.TrimPrefix(rest, ":"), 10, 64)
		for {
			last, err := m.q.ImportValues(ctx, db.ImportValuesParams{ID: m.c.ID, Lease: m.c.Lease, After: after, Lim: importValuesAtOnce, Now: m.s.now()})
			if err := held(last >= 0, err); err != nil {
				return err
			}
			if last == 0 {
				break
			}
			after = last
		}
		cursor = "relations:0"
	}
	if rest, ok := strings.CutPrefix(cursor, "relations:"); ok {
		after, _ := strconv.ParseInt(rest, 10, 64)
		if err := m.relations(ctx, src, after); err != nil {
			return err
		}
		n, err := m.q.ImportResolve(ctx, db.ImportResolveParams{ID: m.c.ID, Lease: m.c.Lease, Now: m.s.now()})
		for try := 0; deadlocked(err) && try < 2; try++ {
			n, err = m.q.ImportResolve(ctx, db.ImportResolveParams{ID: m.c.ID, Lease: m.c.Lease, Now: m.s.now()})
		}
		if err := held(n >= 0, err); err != nil {
			return err
		}
	}
	if err := m.projects(ctx, src, projects); err != nil {
		return err
	}
	b, err := m.q.ImportTallied(ctx, db.ImportTalliedParams{ID: m.c.ID, Lease: m.c.Lease})
	if err := held(b != nil, err); err != nil {
		return err
	}
	report, err := planningReport(b)
	if err != nil {
		return err
	}
	return m.phase(ctx, "lfs", 0, "", report)
}

// relations reads, for each issue that has some there or had some here,
// its sub-issues and what blocks it, and writes them.
func (m *issueJob) relations(ctx context.Context, src importForge, after int64) error {
	for {
		rows, err := m.q.ImportRelated(ctx, db.ImportRelatedParams{ID: m.c.ID, Lease: m.c.Lease, After: after, Lim: importRelatedAtOnce})
		if err != nil || len(rows) == 0 {
			return err
		}
		out := []map[string]any{}
		for _, r := range rows {
			after = r.Number
			rel, err := src.Relations(ctx, r.Number, r.Children, r.Blockers)
			if importGone(err) {
				continue // it went meanwhile: what it had stays until the next run
			}
			if err != nil {
				return err
			}
			x := map[string]any{"number": r.Number}
			refs := func(key string, l []importer.IssueRef) {
				if l == nil {
					return
				}
				y := make([]importRef, len(l))
				for i, ref := range l {
					y[i] = importRef{Repo: ref.Repo, Number: ref.Number, IID: ref.IID, Pull: ref.Pull}
				}
				x[key] = y
			}
			refs("children", rel.Children)
			refs("blocked_by", rel.BlockedBy)
			refs("blocking", rel.Blocking)
			refs("related", rel.Related)
			if rel.Parent != nil {
				x["parent"] = importRef{Repo: rel.Parent.Repo, Number: rel.Parent.Number, IID: rel.Parent.IID}
			}
			out = append(out, x)
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		// The batch takes the owner's relations lock first, then each
		// pair's repos, as the API does; a deadlock with someone changing
		// a repo meanwhile is tried again, a few times.
		for try := 0; ; try++ {
			err = held(m.q.ImportRelations(ctx, db.ImportRelationsParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b,
				Cursor: "relations:" + strconv.FormatInt(after, 10), Now: m.s.now()}))
			if !deadlocked(err) || try == 2 {
				break
			}
		}
		if err != nil {
			return err
		}
	}
}

// deadlocked says whether Postgres broke a deadlock by ending this.
func deadlocked(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "40P01"
}

// forbidden says whether the source refused to show projects.
func forbidden(err error) bool {
	s := importer.Status(err)
	return s == http.StatusForbidden || s == http.StatusUnauthorized
}

// projects brings every project that holds an issue or pull request of
// the repo, or is linked to it, whole: one made by another repo of the
// import is brought up to date, and adds this repo's items.
func (m *issueJob) projects(ctx context.Context, src importForge, may bool) error {
	none := func() error { return m.tally(ctx, "access", map[string]int{importNoProjectAccess: 0}) }
	if !may {
		return none()
	}
	found, others, isLinked := map[string]bool{}, map[string]bool{}, map[string]bool{}
	linked, _, err := src.ProjectsOf(ctx, nil)
	if forbidden(err) {
		return none()
	}
	if err != nil {
		return err
	}
	for _, id := range linked {
		found[id], isLinked[id] = true, true
	}
	for after := int64(0); ; {
		rows, err := m.q.ImportNodes(ctx, db.ImportNodesParams{ID: m.c.ID, Lease: m.c.Lease, After: after, Lim: int32(github.MaxProjectNodes)})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		nodes := make([]string, len(rows))
		for i, r := range rows {
			nodes[i] = r.Node
		}
		after = rows[len(rows)-1].Number
		ids, other, err := projectsOf(ctx, src, nodes)
		if forbidden(err) {
			return none()
		}
		if err != nil {
			return err
		}
		for _, id := range ids {
			found[id] = true
		}
		for _, id := range other {
			others[id] = true
		}
	}
	for id := range found {
		delete(others, id)
	}
	if err := m.tally(ctx, "outside", map[string]int{"left.project.outside": len(others)}); err != nil {
		return err
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := m.project(ctx, src, id, isLinked[id]); err != nil {
			return err
		}
	}
	return nil
}

// tally keeps counts as key's in the repo's tally, replacing what an
// earlier try counted.
func (m *issueJob) tally(ctx context.Context, key string, counts map[string]int) error {
	b, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	return held(m.q.ImportTally(ctx, db.ImportTallyParams{ID: m.c.ID, Lease: m.c.Lease, Key: key, Counts: b, Now: m.s.now()}))
}

// projectsOf asks for the projects of nodes, in halves while GitHub runs
// out of time on them.
func projectsOf(ctx context.Context, src importForge, nodes []string) (ids, others []string, err error) {
	ids, others, err = src.ProjectsOf(ctx, nodes)
	if s := importer.Status(err); (s == http.StatusBadGateway || s == http.StatusGatewayTimeout) && len(nodes) > 1 {
		a, ao, err := projectsOf(ctx, src, nodes[:len(nodes)/2])
		if err != nil {
			return nil, nil, err
		}
		b, bo, err := projectsOf(ctx, src, nodes[len(nodes)/2:])
		return append(a, b...), append(ao, bo...), err
	}
	return ids, others, err
}

// project brings one project, its items a page at a time. One the source
// links to the repo is linked here too (00173), when it is of the repo's
// own owner, as an imported project always is.
func (m *issueJob) project(ctx context.Context, src importForge, id string, linked bool) error {
	since := m.s.now()
	p, err := src.Project(ctx, id)
	if importGone(err) || forbidden(err) {
		// Gone meanwhile, or not to be read: counted, and nothing else.
		return m.tally(ctx, id, map[string]int{"left.project.unreadable": 1})
	}
	if err != nil {
		return err
	}
	x := importProject{ID: p.ID, Title: p.Title, Description: p.Description, Closed: p.Closed, CreatedAt: p.Created.UTC().Format(importTime),
		UpdatedAt: p.Updated.UTC().Format(importTime), Fields: []importProjectField{}, Views: []importView{}, Workflows: []importWorkflow{}}
	for _, f := range p.Fields {
		y := importProjectField{ID: f.ID, Name: f.Name, Kind: f.Kind, Options: []importOption{}}
		for _, o := range f.Options {
			y.Options = append(y.Options, importOptionOf(o))
		}
		if it := f.Iteration; it != nil {
			y.Iteration = &importInterval{Duration: it.Duration, Start: it.Start, Spans: []importSpan{}}
			for _, s := range it.Spans {
				y.Iteration.Spans = append(y.Iteration.Spans, importSpan{ID: s.ID, Title: s.Title, Start: s.Start, Duration: s.Duration})
			}
		}
		x.Fields = append(x.Fields, y)
	}
	for _, v := range p.Views {
		x.Views = append(x.Views, importView{Number: v.Number, Name: v.Name, Layout: v.Layout, Filter: v.Filter, GroupBy: v.GroupBy, Column: v.Column,
			SortBy: v.SortBy, SortDesc: v.SortDesc, Fields: append([]string{}, v.Fields...)})
	}
	for _, w := range p.Workflows {
		x.Workflows = append(x.Workflows, importWorkflow{Kind: w.Kind, Enabled: w.Enabled, Field: w.Field, Option: w.Option, Options: append([]string{}, w.Options...)})
	}
	b, err := json.Marshal(x)
	if err != nil {
		return err
	}
	raw, err := m.q.ImportProject(ctx, db.ImportProjectParams{ID: m.c.ID, Lease: m.c.Lease, Project: b, Now: m.s.now()})
	if err := held(raw != nil, err); err != nil {
		return err
	}
	var made struct {
		ID      *string        `json:"id"`
		Why     string         `json:"why"`
		Made    bool           `json:"made"`
		LeftOut map[string]int `json:"left_out"`
	}
	if err := json.Unmarshal(raw, &made); err != nil {
		return err
	}
	if made.ID == nil {
		// Deleted here, which stands, or past the import's 100.
		return m.tally(ctx, id, map[string]int{"left.project." + made.Why: 1})
	}
	pid, err := uuid.Parse(*made.ID)
	if err != nil {
		return err
	}
	linkRefused := false
	if linked {
		got, err := m.q.ImportProjectLink(ctx, db.ImportProjectLinkParams{ID: m.c.ID, Lease: m.c.Lease, ProjectID: pid, Now: m.s.now()})
		if err := held(got != "lost", err); err != nil {
			return err
		}
		linkRefused = got == "no_permission"
	}
	counts := map[string]int{"projects.source": 1, "projects.arrived": 1}
	if linkRefused {
		counts["left.project.no_link_permission"] = 1
	}
	if made.Made && p.Personal {
		counts["projects.personal"] = 1
	}
	if made.Made {
		for k, n := range made.LeftOut {
			counts["left."+k] += n
		}
		for k, n := range p.LeftOut {
			counts["left."+k] += n
		}
	}
	seen := map[string]bool{}
	for page, next := 0, ""; ; page++ {
		// 50,000 items, 100 a page, is a project's most: one that goes on,
		// or comes back to a cursor, is wrong.
		if page > importProjectPages || seen[next] {
			return fmt.Errorf("the source's listing of project %s doesn't end", id)
		}
		seen[next] = true
		items, after, err := src.ProjectItems(ctx, id, next)
		if importGone(err) {
			return nil
		}
		if err != nil {
			return err
		}
		rows := make([]importItem, len(items))
		for i, it := range items {
			y := importItem{ID: it.ID, Archived: it.Archived, Unknown: it.ValuesUnknown, CreatedAt: it.Created.UTC().Format(importTime), UpdatedAt: it.Updated.UTC().Format(importTime),
				Values: []importItemValue{}}
			switch {
			case it.Hidden:
				y.Kind = "hidden"
			case it.Draft:
				y.Kind, y.Title, y.Body = "draft", it.Title, it.Body
			default:
				y.Kind, y.Repo, y.Number, y.IID = "issue", it.Issue.Repo, it.Issue.Number, it.Issue.IID
				if it.Issue.Pull {
					y.Kind = "pull"
				}
			}
			for _, v := range it.Values {
				y.Values = append(y.Values, importItemValue{Field: v.Field, Text: v.Text, Number: v.Number, Date: v.Date, Option: v.Option, Span: v.Span})
			}
			rows[i] = y
		}
		b, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		raw, err := m.q.ImportProjectItems(ctx, db.ImportProjectItemsParams{ID: m.c.ID, Lease: m.c.Lease, ProjectID: pid, Made: made.Made, Rows: b, Now: m.s.now()})
		if err := held(raw != nil, err); err != nil {
			return err
		}
		var n map[string]int
		if err := json.Unmarshal(raw, &n); err != nil {
			return err
		}
		for k, v := range n {
			counts[k] += v
		}
		if next = after; next == "" {
			break
		}
	}
	cb, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	return held(m.q.ImportProjectDone(ctx, db.ImportProjectDoneParams{ID: m.c.ID, Lease: m.c.Lease, ProjectID: pid, Since: since, Key: id, Counts: cb, Now: m.s.now()}))
}

// leftOut says, a sentence each, why some of a kind have no home here.
var leftOut = map[string]string{
	"sub_issue.other_owner":          "The other issue is another owner's here, and sub-issues stay within one owner.",
	"sub_issue.limit":                "It would break a limit: 100 sub-issues to a parent, 8 levels, and no cycle.",
	"sub_issue.not_here":             "The other issue isn't here, or whoever started the import can't read it, or can't triage its repo.",
	"issue_link.other_owner":         "The other issue is another owner's here, and links stay within one owner.",
	"issue_link.limit":               "It would break a limit: 50 links of a kind, and no cycle.",
	"issue_link.not_here":            "The other issue isn't here, or whoever started the import can't read it, or can't triage its repo.",
	"sub_issue.has_parent":           "The sub-issue has another parent here, set by someone or another import, which stands.",
	"issue_type.no_permission":       "Whoever started the import may not make the owner's issue types.",
	"issue_type.changed_here":        "Someone changed the issue's type here, which stands.",
	"issue_field.no_permission":      "Whoever started the import may not make the owner's issue fields.",
	"issue_field.options_permission": "Whoever started the import may not add options to the owner's issue fields.",
	"field_value.changed_here":       "Someone changed the value here, which stands.",
	"project.outside":                "Someone else's project there holds the repo's issues. Only the owner's and those linked to the repo come.",
	"project.many":                   "An import brings at most 100 projects.",
	"project.deleted_here":           "It was deleted here, and isn't made again.",
	"project.no_create":              "Whoever started the import may not make projects in the org.",
	"project.no_link_permission":     "Whoever started the import may not link the project to the repo, as the source has it: that takes the project's admin and the repo's settings.",
	"project_item.deleted_here":      "It was deleted here, and isn't made again.",
	"sub_issue.removed_here":         "Someone took it away here, and it isn't made again.",
	"issue_link.removed_here":        "Someone took it away here, and it isn't made again.",
	"project.unreadable":             "The connection can't read it there, or it is gone.",
	"project_field.options":          "A select field has 50 options at most.",
	"issue_type.untyped":             "An issue's type didn't come, so it has none here.",
	"issue_type.room":                "The owner has 25 types already.",
	"issue_field.room":               "The owner has 25 fields already.",
	"issue_field.kind":               "The owner has a field of that name of another kind, or the source says two kinds.",
	"issue_field.options":            "A select field has 50 options at most.",
	"field_value.unnamed":            "The source didn't say which field it is of.",
	"field_value.no_field":           "Its field didn't come.",
	"field_value.kind":               "It isn't a value its field here takes.",
	"field_value.option":             "Its option didn't come.",
	"project.no_permission":          "The connection may not read projects. A GitHub App needs the organization projects permission (read).",
	"project_item.hidden":            "The source wouldn't say what it is. Nothing of it is kept.",
	"project_item.not_here":          "Its issue isn't here, or whoever started the import can't read it. Nothing of it is kept.",
	"project_item.room":              "A project has at most 50,000 items.",
	"project_field.no_kind":          "Hagane has no field of that kind (tracks, tracked by), or it has no iterations.",
	"project_field.many":             "Only a project's first 50 fields are read.",
	"project_field.room":             "A project has at most 50 fields.",
	"project_field.taken":            "Another of its fields has the name, or the issue has a column of that name.",
	"project_view.layout":            "Hagane has no view of that layout.",
	"project_view.many":              "Only a project's first 50 views are read.",
	"project_view.room":              "A project has at most 50 views.",
	"project_workflow.none":          "Hagane has no such workflow, or the source doesn't give its filter (auto-add, auto-archive).",
}

// planningReport is the report of the planning phase, from its tally.
func planningReport(b []byte) (api.ImportReport, error) {
	var t map[string]json.RawMessage
	if err := json.Unmarshal(b, &t); err != nil {
		return api.ImportReport{}, err
	}
	sum, zero := map[string]int{}, map[string]bool{}
	add := func(k string, raw json.RawMessage) {
		var n int
		if json.Unmarshal(raw, &n) == nil {
			sum[k] += n
			if n == 0 {
				zero[k] = true
			}
		}
	}
	for k, raw := range t {
		if !strings.HasPrefix(k, "project:") {
			add(k, raw)
			continue
		}
		var each map[string]json.RawMessage
		if err := json.Unmarshal(raw, &each); err != nil {
			return api.ImportReport{}, err
		}
		for k, raw := range each {
			add(k, raw)
		}
	}
	count := func(what string) *api.ImportCount {
		c := &api.ImportCount{Source: sum[what+".source"], Arrived: sum[what+".arrived"]}
		if w := sum[what+".waiting"]; w > 0 {
			c.Waiting = &w
		}
		return c
	}
	r := api.ImportReport{SubIssues: count("sub_issues"), IssueLinks: count("issue_links"), IssueTypes: count("issue_types"),
		IssueFields: count("issue_fields"), FieldValues: count("field_values"), Projects: count("projects"), ProjectItems: count("project_items"),
		LeftOut: []api.ImportLeftOut{}}
	if n := sum["projects.personal"]; n > 0 {
		r.PersonalProjects = &n
	}
	for k, n := range sum {
		what, ok := strings.CutPrefix(k, "left.")
		if !ok || (n <= 0 && !(k == importNoProjectAccess && zero[k])) {
			continue
		}
		kind, why, _ := strings.Cut(what, ".")
		s, ok := leftOut[what]
		if !ok {
			s = why
		}
		r.LeftOut = append(r.LeftOut, api.ImportLeftOut{Kind: api.ImportLeftOutKind(kind), Count: n, Why: s})
	}
	slices.SortFunc(r.LeftOut, func(a, b api.ImportLeftOut) int {
		return strings.Compare(string(a.Kind)+a.Why, string(b.Kind)+b.Why)
	})
	return r, nil
}

// --- what GitHub has of planning ---

func (g *githubRepo) IssueFields(ctx context.Context) ([]importer.IssueField, error) {
	if g.fields == nil {
		fs, err := g.c.IssueFields(ctx, g.owner)
		if err != nil {
			return nil, err
		}
		g.fields = append([]importer.IssueField{}, fs...)
	}
	return g.fields, nil
}

func (g *githubRepo) Relations(ctx context.Context, number int64, children, blockers bool) (importer.Relations, error) {
	return g.c.Relations(ctx, g.owner, g.name, number, children, blockers)
}

func (g *githubRepo) ProjectsOf(ctx context.Context, nodes []string) ([]string, []string, error) {
	return g.c.ProjectsOf(ctx, g.owner, g.name, nodes)
}

func (g *githubRepo) Project(ctx context.Context, id string) (importer.Project, error) {
	return g.c.Project(ctx, id)
}

func (g *githubRepo) ProjectItems(ctx context.Context, id, next string) ([]importer.ProjectItem, string, error) {
	return g.c.ProjectItems(ctx, id, next)
}
