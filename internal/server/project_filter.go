package server

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A project's filter is GitHub's language: status:Todo,"In progress"
// -label:bug assignee:@me is:open,pr iteration:@current
// updated:>@today-2w no:assignee, and plain words for the title. Each term
// must hold; a term's values are alternatives; - negates one. The server
// reads it into terms for hagane_project_item_matches, which runs in SQL,
// under the policies: a filter never lists what its reader can't read,
// and a login, repo or issue it can't see matches nothing, as one that
// doesn't exist does. A field or option that isn't the project's is 400:
// the reader sees the project's.

// term is one of hagane_project_item_matches's.
type term struct {
	K   string `json:"k"`
	Neg bool   `json:"neg,omitempty"`
	F   string `json:"f,omitempty"`
	V   []any  `json:"v"`
}

// filterMode says what a filter may use: a view's, anything; a workflow's,
// which runs without anyone's @me or the iterations of today, neither
// those nor, for auto_add (of issues not in the project yet), the
// project's own fields.
type filterMode int

const (
	viewFilter filterMode = iota
	archiveFilter
	addFilter
)

// filterContext is what a filter is read against.
type filterContext struct {
	ctx     context.Context
	j       project
	fields  []db.ProjectField
	ifields []db.IssueField // the owner's, read when first named
	iread   bool
	mode    filterMode
	today   time.Time
}

func badFilter(msg string) error {
	return problem(http.StatusBadRequest, "invalid_filter", msg)
}

// Inside quotes a comma or colon is part of a value: tokens keeps them
// as these until the term is split into its key and values.
const (
	quotedComma = '\x00'
	quotedColon = '\x01'
)

// unquoted is v with its quoted commas and colons back.
func unquoted(v string) string {
	return strings.NewReplacer(string(quotedComma), ",", string(quotedColon), ":").Replace(v)
}

// tokens splits a filter at spaces outside quotes, and takes the quotes
// away: status:"Blocked, waiting" is one value.
func tokens(f string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	for _, r := range f {
		switch {
		case r == '"':
			quoted = !quoted
		case r == quotedComma || r == quotedColon:
		case quoted && r == ',':
			b.WriteRune(quotedComma)
		case quoted && r == ':':
			b.WriteRune(quotedColon)
		case !quoted && (r == ' ' || r == '\t' || r == '\n'):
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

// nothing matches no row: an id nobody has.
var nothing = uuid.Nil.String()

func (fc *filterContext) parse(filter string) ([]term, error) {
	out := []term{}
	toks := tokens(filter)
	if len(toks) > 50 {
		return nil, badFilter("A filter has at most 50 terms.")
	}
	for _, tok := range toks {
		neg := false
		if len(tok) > 1 && tok[0] == '-' {
			neg, tok = true, tok[1:]
		}
		key, val, ok := strings.Cut(tok, ":")
		if !ok || key == "" || val == "" {
			out = append(out, term{K: "text", Neg: neg, V: []any{strings.ToLower(unquoted(tok))}})
			continue
		}
		key = unquoted(key)
		vals := []string{}
		for _, v := range strings.Split(val, ",") {
			if v = strings.TrimSpace(unquoted(v)); v != "" {
				vals = append(vals, v)
			}
		}
		if len(vals) == 0 {
			return nil, badFilter("The filter " + key + ": has no value.")
		}
		t, err := fc.term(strings.ToLower(key), key, vals)
		if err != nil {
			return nil, err
		}
		t.Neg = t.Neg != neg
		out = append(out, t)
	}
	return out, nil
}

func (fc *filterContext) term(key, raw string, vals []string) (term, error) {
	t := term{K: key, V: []any{}}
	switch key {
	case "is":
		for _, v := range vals {
			v = strings.ToLower(v)
			switch v {
			case "pull_request", "pull-request", "pullrequest":
				v = "pr"
			}
			switch v {
			case "open", "closed", "merged", "draft", "issue", "pr":
			default:
				return t, badFilter("is: takes open, closed, merged, draft, issue or pr.")
			}
			t.V = append(t.V, v)
		}
	case "has", "no":
		if len(vals) != 1 {
			return t, badFilter(key + ": takes one field.")
		}
		f, err := fc.hasField(vals[0])
		if err != nil {
			return t, err
		}
		t.K, t.F, t.Neg = "has", f, key == "no"
	case "repo", "repository":
		t.K = "repo"
		for _, v := range vals {
			t.V = append(t.V, fc.repoID(v))
		}
	case "author", "assignee", "assignees":
		t.K = strings.TrimSuffix(key, "s")
		for _, v := range vals {
			id, err := fc.login(v)
			if err != nil {
				return t, err
			}
			t.V = append(t.V, id)
		}
	case "label", "labels", "milestone", "type":
		t.K = strings.TrimSuffix(key, "s")
		for _, v := range vals {
			t.V = append(t.V, strings.ToLower(v))
		}
	case "parent-issue", "parent":
		t.K = "parent"
		for _, v := range vals {
			t.V = append(t.V, fc.issueID(v))
		}
	case "title":
		t.K = "text"
		for _, v := range vals {
			t.V = append(t.V, strings.ToLower(v))
		}
	case "updated", "created":
		for _, v := range vals {
			d, err := fc.dateSpan(v)
			if err != nil {
				return t, err
			}
			t.V = append(t.V, d)
		}
	default:
		return fc.fieldTerm(raw, vals)
	}
	return t, nil
}

// hasField is what has: and no: name: an issue's own, or a field.
func (fc *filterContext) hasField(v string) (string, error) {
	switch strings.ToLower(v) {
	case "assignee", "assignees":
		return "assignee", nil
	case "label", "labels":
		return "label", nil
	case "milestone", "type":
		return strings.ToLower(v), nil
	case "parent-issue", "parent":
		return "parent-issue", nil
	}
	if f, ok := fc.field(v); ok {
		if fc.mode == addFilter {
			return "", badFilter("auto_add's filter is of the issue alone: not of the project's fields.")
		}
		return "pfield:" + f.ID.String(), nil
	}
	f, ok, err := fc.issueField(v)
	if err != nil || !ok {
		return "", orUnknown(err, v)
	}
	return "ifield:" + f.ID.String(), nil
}

func orUnknown(err error, name string) error {
	if err != nil {
		return err
	}
	return badFilter("The project has no field " + name + ".")
}

func (fc *filterContext) field(name string) (db.ProjectField, bool) {
	id, idErr := uuid.Parse(name)
	for _, f := range fc.fields {
		if (idErr == nil && f.ID == id) || strings.EqualFold(f.Name, name) || strings.EqualFold(strings.ReplaceAll(f.Name, " ", "-"), name) {
			return f, true
		}
	}
	return db.ProjectField{}, false
}

// issueField is one of the owner's issue fields, which the project's items
// may have values of.
func (fc *filterContext) issueField(name string) (db.IssueField, bool, error) {
	if !fc.iread {
		fs, err := q(fc.ctx).ListIssueFields(fc.ctx, fc.j.OrgID)
		if err != nil {
			return db.IssueField{}, false, internalError(err)
		}
		fc.ifields, fc.iread = fs, true
	}
	id, idErr := uuid.Parse(strings.TrimPrefix(name, "issue_field:"))
	for _, f := range fc.ifields {
		if (idErr == nil && f.ID == id) || strings.EqualFold(f.Name, name) || strings.EqualFold(strings.ReplaceAll(f.Name, " ", "-"), name) {
			return f, true, nil
		}
	}
	return db.IssueField{}, false, nil
}

func (fc *filterContext) login(v string) (string, error) {
	if strings.EqualFold(v, "@me") {
		if fc.mode != viewFilter {
			return "", badFilter("A workflow's filter has no @me: it runs as no one.")
		}
		if p := principalFrom(fc.ctx); p != nil {
			return p.ID, nil
		}
		return nothing, nil
	}
	id, err := q(fc.ctx).PrincipalByLogin(fc.ctx, v)
	if err != nil {
		return nothing, nil
	}
	return id.String(), nil
}

func (fc *filterContext) repoID(v string) string {
	owner, name, ok := strings.Cut(v, "/")
	if !ok {
		return nothing
	}
	r, err := q(fc.ctx).RepoByName(fc.ctx, db.RepoByNameParams{Owner: owner, Name: name})
	if err != nil {
		return nothing
	}
	return r.ID.String()
}

// issueID is owner/repo#n's, read as the request reads it.
func (fc *filterContext) issueID(v string) string {
	repo, num, ok := strings.Cut(v, "#")
	owner, name, ok2 := strings.Cut(repo, "/")
	n, err := strconv.ParseInt(num, 10, 64)
	if !ok || !ok2 || err != nil {
		return nothing
	}
	i, err := q(fc.ctx).IssueByRepoNumber(fc.ctx, db.IssueByRepoNumberParams{Owner: owner, Name: name, Number: n})
	if err != nil {
		return nothing
	}
	return i.ID.String()
}

// fieldTerm is name:value of one of the project's fields, or the owner's
// issue fields.
func (fc *filterContext) fieldTerm(name string, vals []string) (term, error) {
	if f, ok := fc.field(name); ok {
		if fc.mode == addFilter {
			return term{}, badFilter("auto_add's filter is of the issue alone: not of the project's fields.")
		}
		t := term{K: "pfield", F: f.ID.String(), V: []any{}}
		for _, v := range vals {
			x, err := fc.value(f.Name, f.Kind, projectOptions(f), iterationsOf(f), v)
			if err != nil {
				return t, err
			}
			t.V = append(t.V, x)
		}
		return t, nil
	}
	f, ok, err := fc.issueField(name)
	if err != nil || !ok {
		return term{}, orUnknown(err, name)
	}
	t := term{K: "ifield", F: f.ID.String(), V: []any{}}
	for _, v := range vals {
		x, err := fc.value(f.Name, f.Kind, optionsOf(f), nil, v)
		if err != nil {
			return t, err
		}
		t.V = append(t.V, x)
	}
	return t, nil
}

func (fc *filterContext) value(name, kind string, opts []fieldOption, its []iteration, v string) (map[string]any, error) {
	switch kind {
	case string(api.ProjectFieldSingleSelect):
		id, idErr := uuid.Parse(v)
		for _, o := range opts {
			if (idErr == nil && o.ID == id) || strings.EqualFold(o.Name, v) {
				return map[string]any{"op": "option", "id": o.ID}, nil
			}
		}
		return nil, badFilter("The field " + name + " has no option " + v + ".")
	case string(api.ProjectFieldIteration):
		if strings.HasPrefix(v, "@") && fc.mode != viewFilter {
			return nil, badFilter("A workflow's filter has no " + v + ": it runs every day.")
		}
		it, ok := pickIteration(its, v, fc.today)
		if !ok {
			if strings.HasPrefix(v, "@") {
				return map[string]any{"op": "iteration", "id": nothing}, nil
			}
			return nil, badFilter("The field " + name + " has no iteration " + v + ".")
		}
		return map[string]any{"op": "iteration", "id": it.ID}, nil
	case string(api.ProjectFieldText):
		return map[string]any{"op": "text", "s": strings.ToLower(v)}, nil
	case string(api.ProjectFieldNumber):
		lo, hi, ok := numberSpan(v)
		if !ok {
			return nil, badFilter("The field " + name + " takes a number, or a range: >3, <=5, 1..4.")
		}
		out := map[string]any{"op": "num"}
		if lo > -math.MaxFloat64 {
			out["lo"] = lo
		}
		if hi < math.MaxFloat64 {
			out["hi"] = hi
		}
		return out, nil
	default:
		return fc.dateSpan(v)
	}
}

// dateSpan is a date filter's ends: dates, or days from today for
// @today, @today-2w and the like (d, w, m of 30 days, y of 365).
func (fc *filterContext) dateSpan(v string) (map[string]any, error) {
	sp := spanOf(v)
	out := map[string]any{"op": "date"}
	end := func(e string, strict bool, lo bool) error {
		e = strings.TrimSpace(e)
		if e == "" {
			return nil
		}
		k := "hi"
		step := -1
		if lo {
			k, step = "lo", 1
		}
		if strings.HasPrefix(strings.ToLower(e), "@today") {
			days, err := todayOffset(e[len("@today"):])
			if err != nil {
				return err
			}
			if strict {
				days += step
			}
			out[k+"_days"] = days
			return nil
		}
		d, err := time.Parse(time.DateOnly, e)
		if err != nil {
			return badFilter("A date is YYYY-MM-DD, or @today, @today-1w and the like.")
		}
		if strict {
			d = d.AddDate(0, 0, step)
		}
		out[k] = d.Format(time.DateOnly)
		return nil
	}
	if err := end(sp.lo, sp.loStrict, true); err != nil {
		return nil, err
	}
	if err := end(sp.hi, sp.hiStrict, false); err != nil {
		return nil, err
	}
	return out, nil
}

func todayOffset(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	bad := badFilter("@today takes an offset as @today-2w: days (d), weeks (w), months (m) or years (y).")
	sign := 1
	switch s[0] {
	case '-':
		sign = -1
	case '+':
	default:
		return 0, bad
	}
	s = s[1:]
	if len(s) < 2 {
		return 0, bad
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n < 0 || n > 3650 {
		return 0, bad
	}
	unit := map[byte]int{'d': 1, 'w': 7, 'm': 30, 'y': 365}[s[len(s)-1]]
	if unit == 0 {
		return 0, bad
	}
	return sign * n * unit, nil
}

func termsJSON(ts []term) []byte {
	b, _ := json.Marshal(ts)
	return b
}

// sortKey checks a view's sort_by, group_by and the like: a column of the
// issue's, a project field's id, or issue_field:<id>.
func sortKey(fields []db.ProjectField, k string, sortable bool) (string, error) {
	switch k {
	case "", "title", "assignees", "labels", "milestone", "repository", "type":
		return k, nil
	case "linked_pull_requests", "parent_issue", "sub_issues_progress", "reviewers":
		if !sortable {
			return k, nil
		}
	case "number", "created", "updated":
		if sortable {
			return k, nil
		}
	}
	if rest, ok := strings.CutPrefix(k, "issue_field:"); ok {
		if _, err := uuid.Parse(rest); err == nil {
			return k, nil
		}
	}
	if id, err := uuid.Parse(k); err == nil {
		for _, f := range fields {
			if f.ID == id {
				return id.String(), nil
			}
		}
	}
	return "", problem(http.StatusBadRequest, "unknown_field", "The project has no column "+k+".")
}

// viewTerms is a view's filter and q's, read for the request.
func (s *Server) viewTerms(ctx context.Context, j project, fields []db.ProjectField, filters ...string) ([]term, error) {
	fc := &filterContext{ctx: ctx, j: j, fields: fields, mode: viewFilter, today: s.today()}
	out := []term{}
	for _, f := range filters {
		ts, err := fc.parse(f)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
	}
	return out, nil
}

// viewOf is the project's view numbered n.
func viewOf(ctx context.Context, j project, n int) (db.ProjectView, error) {
	// A number past int32 is no view's.
	if n < math.MinInt32 || n > math.MaxInt32 {
		return db.ProjectView{}, problem(http.StatusNotFound, "not_found", "The project has no view "+strconv.Itoa(n)+".")
	}
	v, err := q(ctx).GetProjectView(ctx, db.GetProjectViewParams{ProjectID: j.ID, Number: int32(n)})
	if store.NotFound(err) {
		return v, problem(http.StatusNotFound, "not_found", "The project has no view "+strconv.Itoa(n)+".")
	}
	if err != nil {
		return v, internalError(err)
	}
	return v, nil
}
