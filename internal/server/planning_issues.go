package server

// An issue's type and issue field values (00136): what an issue shows of
// them, setting them, and filtering lists and searches on them. Setting
// either takes repo.issues.triage, except that whoever opens an issue may
// give it a type; RLS on issue_field_values asks for triage too.

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// issuePlanning is what a page of issues needs to show their types and
// values, read in a few queries for the lot.
type issuePlanning struct {
	types  map[uuid.UUID]db.IssueType
	fields map[uuid.UUID]db.IssueField
	values map[uuid.UUID][]db.IssueFieldValue
}

func planningOf(ctx context.Context, issues []db.Issue) (issuePlanning, error) {
	p := issuePlanning{types: map[uuid.UUID]db.IssueType{}, fields: map[uuid.UUID]db.IssueField{}, values: map[uuid.UUID][]db.IssueFieldValue{}}
	ids, tids := make([]uuid.UUID, len(issues)), idSet{}
	for i, is := range issues {
		ids[i] = is.ID
		tids.add(is.TypeID)
	}
	if len(tids) > 0 {
		rows, err := q(ctx).IssueTypesByID(ctx, tids.list())
		if err != nil {
			return p, internalError(err)
		}
		for _, t := range rows {
			p.types[t.ID] = t
		}
	}
	vals, err := q(ctx).IssueFieldValues(ctx, ids)
	if err != nil {
		return p, internalError(err)
	}
	fids := idSet{}
	for _, v := range vals {
		p.values[v.IssueID] = append(p.values[v.IssueID], v)
		fids.add(&v.FieldID)
	}
	if len(fids) > 0 {
		rows, err := q(ctx).IssueFieldsByID(ctx, fids.list())
		if err != nil {
			return p, internalError(err)
		}
		for _, f := range rows {
			p.fields[f.ID] = f
		}
	}
	return p, nil
}

// render puts is's type and values on a.
func (p issuePlanning) render(a *api.Issue, is db.Issue) {
	a.IssueFieldValues = []api.IssueFieldValue{}
	if is.TypeID != nil {
		if t, ok := p.types[*is.TypeID]; ok {
			a.Type = issueTypeAPI(t)
		}
	}
	for _, v := range p.values[is.ID] {
		if f, ok := p.fields[v.FieldID]; ok {
			a.IssueFieldValues = append(a.IssueFieldValues, fieldValueAPI(f, v))
		}
	}
}

// fieldValue is a value as the API shows it: a string, or a number for a
// number field, and a select's option.
func fieldValue(f db.IssueField, v db.IssueFieldValue) (any, *fieldOption) {
	switch {
	case v.TextValue != nil:
		return *v.TextValue, nil
	case v.NumberValue != nil:
		return *v.NumberValue, nil
	case v.DateValue.Valid:
		return v.DateValue.Time.Format(time.DateOnly), nil
	case v.OptionID != nil:
		for _, o := range optionsOf(f) {
			if o.ID == *v.OptionID {
				return o.Name, &o
			}
		}
	}
	return nil, nil
}

func fieldValueAPI(f db.IssueField, v db.IssueFieldValue) api.IssueFieldValue {
	val, o := fieldValue(f, v)
	out := api.IssueFieldValue{IssueFieldId: f.ID, Name: f.Name, DataType: api.IssueFieldKind(f.Kind), Value: val}
	if o != nil {
		out.SingleSelectOption = optionAPI(*o)
	}
	return out
}

// --- setting ---

// issueTypeNamed is the owner's type of that name, for an issue: 400 when
// it has none, or it is archived.
func issueTypeNamed(ctx context.Context, sc scope, name string) (db.IssueType, error) {
	t, err := q(ctx).IssueTypeByName(ctx, db.IssueTypeByNameParams{OrgID: uuid.MustParse(sc.repo.OrgID), Name: strings.TrimSpace(name)})
	if store.NotFound(err) || (err == nil && t.ArchivedAt != nil) {
		return t, problem(http.StatusBadRequest, "unknown_type", "The repository's owner has no issue type "+name+" to give an issue.")
	}
	if err != nil {
		return t, internalError(err)
	}
	return t, nil
}

// templateType is the type a template names, if the owner has it: a
// template's that doesn't fit is left out, as its labels are.
func templateType(ctx context.Context, sc scope, name string) (*db.IssueType, error) {
	if name == "" {
		return nil, nil
	}
	t, err := issueTypeNamed(ctx, sc, name)
	if err != nil {
		if p, ok := err.(*Problem); ok && p.Status == http.StatusBadRequest {
			return nil, nil
		}
		return nil, err
	}
	return &t, nil
}

func typeData(t db.IssueType) map[string]any {
	return map[string]any{"name": t.Name, "color": t.Color}
}

// planEvent is an outbox event a change of type or values makes, sent
// with the issue as it is after.
type planEvent struct {
	typ     string
	changes map[string]any
}

func planEvents(ctx context.Context, perm string, is api.Issue, evs []planEvent) {
	for _, e := range evs {
		issueEventFor(ctx, e.typ, perm, is, e.changes)
	}
}

func planTypes(evs []planEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.typ
	}
	return out
}

// setIssueType gives i the type t, or with t nil takes its type away,
// with its timeline entry.
func (s *Server) setIssueType(ctx context.Context, sc scope, i *db.Issue, t *db.IssueType) ([]planEvent, error) {
	if i.Kind != "issue" {
		return nil, problem(http.StatusBadRequest, "pull_request", "A pull request has no type.")
	}
	var was *db.IssueType
	if i.TypeID != nil {
		if t != nil && *i.TypeID == t.ID {
			return nil, nil
		}
		rows, err := q(ctx).IssueTypesByID(ctx, []uuid.UUID{*i.TypeID})
		if err != nil {
			return nil, internalError(err)
		}
		if len(rows) > 0 {
			was = &rows[0]
		}
	} else if t == nil {
		return nil, nil
	}
	var tid *uuid.UUID
	if t != nil {
		tid = &t.ID
	}
	next, err := q(ctx).SetIssueType(ctx, db.SetIssueTypeParams{ID: i.ID, TypeID: tid, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	*i = next
	if t == nil {
		data := map[string]any{}
		changes := map[string]any{}
		if was != nil {
			data["type"], changes["type"] = typeData(*was), map[string]any{"from": issueTypeAPI(*was)}
		}
		if err := s.timeline(ctx, sc, i.ID, "untyped", data); err != nil {
			return nil, internalError(err)
		}
		return []planEvent{{"issue.untyped", changes}}, nil
	}
	data, changes := map[string]any{"type": typeData(*t)}, map[string]any{}
	if was != nil {
		data["from"], changes["type"] = typeData(*was), map[string]any{"from": issueTypeAPI(*was)}
	}
	if err := s.timeline(ctx, sc, i.ID, "typed", data); err != nil {
		return nil, internalError(err)
	}
	return []planEvent{{"issue.typed", changes}}, nil
}

// setFieldValues sets, changes and clears i's values as asked, with a
// timeline entry for each that changed.
func (s *Server) setFieldValues(ctx context.Context, sc scope, i *db.Issue, set []api.SetIssueFieldValue) ([]planEvent, error) {
	if len(set) == 0 {
		return nil, nil
	}
	if i.Kind != "issue" {
		return nil, problem(http.StatusBadRequest, "pull_request", "A pull request has no issue fields.")
	}
	fields, err := q(ctx).ListIssueFields(ctx, uuid.MustParse(sc.repo.OrgID))
	if err != nil {
		return nil, internalError(err)
	}
	have, err := q(ctx).IssueFieldValues(ctx, []uuid.UUID{i.ID})
	if err != nil {
		return nil, internalError(err)
	}
	var out []planEvent
	seen := map[uuid.UUID]bool{}
	for _, sv := range set {
		f, err := fieldNamed(fields, sv.Field)
		if err != nil {
			return nil, err
		}
		if seen[f.ID] {
			return nil, problem(http.StatusBadRequest, "invalid_request", "The field "+f.Name+" is given twice.")
		}
		seen[f.ID] = true
		var old *db.IssueFieldValue
		for k := range have {
			if have[k].FieldID == f.ID {
				old = &have[k]
			}
		}
		var from, to any
		if old != nil {
			from, _ = fieldValue(f, *old)
		}
		arg, clear, err := valueFor(f, sv.Value)
		if err != nil {
			return nil, err
		}
		if !clear {
			if f.ArchivedAt != nil {
				return nil, problem(http.StatusBadRequest, "archived_field", "The field "+f.Name+" is archived: it takes no values.")
			}
			if len(f.TypeIds) > 0 && (i.TypeID == nil || !slices.Contains(f.TypeIds, *i.TypeID)) {
				return nil, problem(http.StatusBadRequest, "field_not_for_type", "The field "+f.Name+" isn't for this issue's type.")
			}
			arg.IssueID, arg.FieldID, arg.RepoID, arg.At = i.ID, f.ID, sc.rid, s.now()
			to, _ = fieldValue(f, db.IssueFieldValue{TextValue: arg.TextValue, NumberValue: arg.NumberValue, DateValue: arg.DateValue, OptionID: arg.OptionID})
			if old != nil && from == to {
				continue
			}
			if err := q(ctx).SetIssueFieldValue(ctx, arg); err != nil {
				return nil, internalError(err)
			}
		} else {
			if old == nil {
				continue
			}
			if _, err := q(ctx).ClearIssueFieldValue(ctx, db.ClearIssueFieldValueParams{IssueID: i.ID, FieldID: f.ID}); err != nil {
				return nil, internalError(err)
			}
		}
		data := map[string]any{"field": f.Name, "data_type": f.Kind}
		changes := map[string]any{"field": map[string]any{"id": f.ID, "name": f.Name, "data_type": f.Kind}}
		if from != nil {
			data["from"], changes["from"] = from, from
		}
		if to != nil {
			data["to"], changes["to"] = to, to
		}
		if err := s.timeline(ctx, sc, i.ID, "field_changed", data); err != nil {
			return nil, internalError(err)
		}
		out = append(out, planEvent{"issue.field_changed", changes})
	}
	if len(out) > 0 {
		if err := q(ctx).TouchIssue(ctx, db.TouchIssueParams{ID: i.ID, At: s.now()}); err != nil {
			return nil, internalError(err)
		}
		i.UpdatedAt = s.now()
	}
	return out, nil
}

// fieldNamed is the field of fields with that id or name.
func fieldNamed(fields []db.IssueField, name string) (db.IssueField, error) {
	name = strings.TrimSpace(name)
	id, idErr := uuid.Parse(name)
	for _, f := range fields {
		if (idErr == nil && f.ID == id) || strings.EqualFold(f.Name, name) {
			return f, nil
		}
	}
	return db.IssueField{}, problem(http.StatusBadRequest, "unknown_field", "The repository's owner has no issue field "+name+".")
}

// valueFor is what a field keeps for v; clear when v is null or blank.
func valueFor(f db.IssueField, v any) (db.SetIssueFieldValueParams, bool, error) {
	var arg db.SetIssueFieldValueParams
	bad := func(want string) error {
		return problem(http.StatusBadRequest, "invalid_value", "The field "+f.Name+" takes "+want+".")
	}
	if v == nil {
		return arg, true, nil
	}
	str, isStr := v.(string)
	if isStr && strings.TrimSpace(str) == "" {
		return arg, true, nil
	}
	switch f.Kind {
	case string(api.FieldText):
		if !isStr || len([]rune(str)) > 1024 {
			return arg, false, bad("text of up to 1024 characters")
		}
		arg.TextValue = &str
	case string(api.FieldNumber):
		n, ok := v.(float64)
		if isStr {
			var err error
			n, err = strconv.ParseFloat(strings.TrimSpace(str), 64)
			ok = err == nil
		}
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return arg, false, bad("a number")
		}
		arg.NumberValue = &n
	case string(api.FieldDate):
		d, err := time.Parse(time.DateOnly, strings.TrimSpace(str))
		if !isStr || err != nil {
			return arg, false, bad("a date, as YYYY-MM-DD")
		}
		arg.DateValue = pgtype.Date{Time: d, Valid: true}
	default:
		if !isStr {
			return arg, false, bad("one of its options' names")
		}
		id, idErr := uuid.Parse(strings.TrimSpace(str))
		for _, o := range optionsOf(f) {
			if (idErr == nil && o.ID == id) || strings.EqualFold(o.Name, strings.TrimSpace(str)) {
				arg.OptionID = &o.ID
			}
		}
		if arg.OptionID == nil {
			return arg, false, bad("one of its options' names")
		}
	}
	return arg, false, nil
}

// --- filtering ---

// fieldTerm splits a list's name:value filter.
func fieldTerm(t string) (string, string, error) {
	name, value, ok := strings.Cut(t, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if !ok || name == "" || value == "" {
		return "", "", problem(http.StatusBadRequest, "invalid_request", "A field filter is name:value, as Effort:>3.")
	}
	return name, value, nil
}

// span is a filter's [lo, hi], as written: >x, >=x, <x, <=x, a..b (either
// end * for none) or x. Strict ends are marked.
type span struct {
	lo, hi             string
	loStrict, hiStrict bool
}

func spanOf(v string) span {
	switch {
	case strings.HasPrefix(v, ">="):
		return span{lo: v[2:]}
	case strings.HasPrefix(v, ">"):
		return span{lo: v[1:], loStrict: true}
	case strings.HasPrefix(v, "<="):
		return span{hi: v[2:]}
	case strings.HasPrefix(v, "<"):
		return span{hi: v[1:], hiStrict: true}
	}
	if a, b, ok := strings.Cut(v, ".."); ok {
		return span{lo: strings.TrimPrefix(a, "*"), hi: strings.TrimPrefix(b, "*")}
	}
	return span{lo: v, hi: v}
}

func numberSpan(v string) (float64, float64, bool) {
	sp := spanOf(v)
	lo, hi := -math.MaxFloat64, math.MaxFloat64
	var err error
	if sp.lo != "" {
		if lo, err = strconv.ParseFloat(strings.TrimSpace(sp.lo), 64); err != nil {
			return 0, 0, false
		}
		if sp.loStrict {
			lo = math.Nextafter(lo, math.Inf(1))
		}
	}
	if sp.hi != "" {
		if hi, err = strconv.ParseFloat(strings.TrimSpace(sp.hi), 64); err != nil {
			return 0, 0, false
		}
		if sp.hiStrict {
			hi = math.Nextafter(hi, math.Inf(-1))
		}
	}
	return lo, hi, !math.IsNaN(lo) && !math.IsNaN(hi)
}

// dateSpan is a date filter's [lo, hi], as YYYY-MM-DD.
func dateSpan(v string) (string, string, bool) {
	sp := spanOf(v)
	lo, hi := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	var err error
	if sp.lo != "" {
		if lo, err = time.Parse(time.DateOnly, strings.TrimSpace(sp.lo)); err != nil {
			return "", "", false
		}
		if sp.loStrict {
			lo = lo.AddDate(0, 0, 1)
		}
	}
	if sp.hi != "" {
		if hi, err = time.Parse(time.DateOnly, strings.TrimSpace(sp.hi)); err != nil {
			return "", "", false
		}
		if sp.hiStrict {
			hi = hi.AddDate(0, 0, -1)
		}
	}
	return lo.Format(time.DateOnly), hi.Format(time.DateOnly), true
}

// fieldFilter is one term of hagane_issue_fields_match: a field by name
// (and id, in a list), and what each kind of it would match. A kind the
// value isn't one of is left out, and matches nothing.
type fieldFilter struct {
	Name    string     `json:"name"`
	FieldID *uuid.UUID `json:"field_id,omitempty"`
	Text    *string    `json:"text,omitempty"`
	Opts    []string   `json:"opts,omitempty"`
	NLo     *float64   `json:"nlo,omitempty"`
	NHi     *float64   `json:"nhi,omitempty"`
	DLo     *string    `json:"dlo,omitempty"`
	DHi     *string    `json:"dhi,omitempty"`
}

// filterFor is the term for field.<name>:v, given the kinds of the fields
// of that name: 400 when none of them takes v. No kinds (no such field)
// matches nothing, as a label no issue has.
func filterFor(name, v string, kinds []string, id *uuid.UUID) (fieldFilter, error) {
	low := strings.ToLower(strings.TrimSpace(v))
	t := fieldFilter{Name: strings.ToLower(name), FieldID: id, Text: &low}
	for _, o := range strings.Split(v, ",") {
		if o = strings.ToLower(strings.TrimSpace(o)); o != "" {
			t.Opts = append(t.Opts, o)
		}
	}
	if lo, hi, ok := numberSpan(v); ok {
		t.NLo, t.NHi = &lo, &hi
	}
	if lo, hi, ok := dateSpan(v); ok {
		t.DLo, t.DHi = &lo, &hi
	}
	takes := false
	for _, k := range kinds {
		switch k {
		case string(api.FieldNumber):
			takes = takes || t.NLo != nil
		case string(api.FieldDate):
			takes = takes || t.DLo != nil
		default:
			takes = true
		}
	}
	if !takes && len(kinds) > 0 {
		return t, problem(http.StatusBadRequest, "invalid_value", "field."+name+": "+v+" isn't a value of it: a number or a date takes >, >=, <, <=, a..b or one value.")
	}
	return t, nil
}

func filtersJSON(ts []fieldFilter) ([]byte, error) {
	if len(ts) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(ts)
	if err != nil {
		return nil, internalError(err)
	}
	return b, nil
}

// listPlanning sets a list's type and field filters, and its sort by a
// field. The fields are the repo's owner's. The filters run in the list's
// query, per issue, so a page reads no more than it shows.
func listPlanning(ctx context.Context, sc scope, pr api.ListIssuesParams, arg *db.ListIssuesParams) error {
	oid := uuid.MustParse(sc.repo.OrgID)
	switch t := strings.TrimSpace(string(pr.Type)); strings.ToLower(t) {
	case "", "none", "any":
		arg.TypeMode = strings.ToLower(t)
	default:
		none := uuid.Nil // a name the owner has no type of matches nothing
		arg.TypeMode, arg.TypeID = "id", &none
		if ty, err := q(ctx).IssueTypeByName(ctx, db.IssueTypeByNameParams{OrgID: oid, Name: t}); err == nil {
			arg.TypeID = &ty.ID
		} else if !store.NotFound(err) {
			return internalError(err)
		}
	}
	if len(pr.Field) == 0 && arg.Sort != "field" {
		return nil
	}
	fields, err := q(ctx).ListIssueFields(ctx, oid)
	if err != nil {
		return internalError(err)
	}
	var terms []fieldFilter
	for _, t := range pr.Field {
		name, v, err := fieldTerm(t)
		if err != nil {
			return err
		}
		f, err := fieldNamed(fields, name)
		if err != nil {
			return err
		}
		ft, err := filterFor(f.Name, v, []string{f.Kind}, &f.ID)
		if err != nil {
			return err
		}
		terms = append(terms, ft)
	}
	if arg.Fields, err = filtersJSON(terms); err != nil {
		return err
	}
	if arg.Sort == "field" {
		if pr.SortField == "" {
			return problem(http.StatusBadRequest, "invalid_request", "sort=field needs sort_field, a field's name.")
		}
		f, err := fieldNamed(fields, string(pr.SortField))
		if err != nil {
			return err
		}
		arg.SortField = &f.ID
	}
	return nil
}

// searchPlanning is a search's type: and field.<name>: terms as
// hagane_search_issues takes them: type names lowercased (any of them),
// and field terms (each must hold), across every owner the request sees.
// They run in the search's query, scoped and paged with the rest.
func searchPlanning(ctx context.Context, sq search.Issues) ([]string, []byte, error) {
	types := lowerAll(sq.Types)
	var terms []fieldFilter
	for _, f := range sq.Fields {
		kinds, err := q(ctx).IssueFieldKindsByName(ctx, f.Name)
		if err != nil {
			return nil, nil, internalError(err)
		}
		ft, err := filterFor(f.Name, f.Value, kinds, nil)
		if p, ok := err.(*Problem); ok && p.Status == http.StatusBadRequest {
			return nil, nil, &search.Error{Msg: p.Detail}
		}
		if err != nil {
			return nil, nil, err
		}
		terms = append(terms, ft)
	}
	b, err := filtersJSON(terms)
	return types, b, err
}
