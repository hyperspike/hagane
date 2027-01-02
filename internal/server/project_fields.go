package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A project's fields, views and workflows.

const (
	maxProjectFields = 50
	maxProjectViews  = 50
	maxProjectItems  = 50000
)

func projectOptions(f db.ProjectField) []fieldOption {
	var out []fieldOption
	_ = json.Unmarshal(f.Options, &out)
	return out
}

// iteration is one of an iteration field's, as project_fields.iteration
// keeps it.
type iteration struct {
	ID        uuid.UUID `json:"id"`
	Title     string    `json:"title"`
	StartDate string    `json:"start_date"`
	Duration  int       `json:"duration"`
}

type iterationConfig struct {
	Duration   int         `json:"duration"`
	StartDate  string      `json:"start_date"`
	Iterations []iteration `json:"iterations"`
}

func (it iteration) start() time.Time {
	t, _ := time.Parse(time.DateOnly, it.StartDate)
	return t
}

func (it iteration) end() time.Time { return it.start().AddDate(0, 0, it.Duration) }

func iterationConfigOf(f db.ProjectField) iterationConfig {
	var c iterationConfig
	_ = json.Unmarshal(f.Iteration, &c)
	return c
}

func iterationsOf(f db.ProjectField) []iteration { return iterationConfigOf(f).Iterations }

// pickIteration is the iteration v names: its id or title, or @current
// (the one today is in), @next (the first after) or @previous (the last
// before).
func pickIteration(its []iteration, v string, today time.Time) (iteration, bool) {
	var found *iteration
	switch strings.ToLower(v) {
	case "@current":
		for i := range its {
			if !today.Before(its[i].start()) && today.Before(its[i].end()) {
				return its[i], true
			}
		}
	case "@next":
		for i := range its {
			if its[i].start().After(today) && (found == nil || its[i].start().Before(found.start())) {
				found = &its[i]
			}
		}
	case "@previous":
		for i := range its {
			if !its[i].end().After(today) && (found == nil || its[i].end().After(found.end())) {
				found = &its[i]
			}
		}
	default:
		id, idErr := uuid.Parse(v)
		for i := range its {
			if (idErr == nil && its[i].ID == id) || strings.EqualFold(its[i].Title, v) {
				return its[i], true
			}
		}
	}
	if found != nil {
		return *found, true
	}
	return iteration{}, false
}

func iterationAPI(it iteration) api.ProjectIteration {
	return api.ProjectIteration{Id: it.ID, Title: it.Title, StartDate: openapi_types.Date{Time: it.start()}, Duration: it.Duration}
}

func projectFieldAPI(f db.ProjectField, today time.Time) api.ProjectField {
	out := api.ProjectField{Id: f.ID, Name: f.Name, DataType: api.ProjectFieldKind(f.Kind), Options: []api.IssueFieldOption{},
		Position: int(f.Position), Version: f.Version, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt}
	for _, o := range projectOptions(f) {
		out.Options = append(out.Options, optionAPI(o))
	}
	if f.CadenceID != nil {
		out.CadenceId = *f.CadenceID
	}
	if f.Kind == string(api.ProjectFieldIteration) {
		c := iterationConfigOf(f)
		start, _ := time.Parse(time.DateOnly, c.StartDate)
		out.Configuration = api.ProjectIterationConfig{Duration: c.Duration, StartDate: openapi_types.Date{Time: start},
			Iterations: []api.ProjectIteration{}, CompletedIterations: []api.ProjectIteration{}}
		for _, it := range c.Iterations {
			if it.end().After(today) {
				out.Configuration.Iterations = append(out.Configuration.Iterations, iterationAPI(it))
			} else {
				out.Configuration.CompletedIterations = append(out.Configuration.CompletedIterations, iterationAPI(it))
			}
		}
	}
	return out
}

// iterations makes an iteration field's configuration from in: the whole
// list when in has one (those with an id it had keep it), three from the
// start for a new field without.
func iterations(have iterationConfig, in api.ProjectIterationConfigInput, today time.Time, fresh bool) ([]byte, error) {
	c := have
	if in.Duration != 0 {
		c.Duration = in.Duration
	}
	if c.Duration == 0 {
		c.Duration = 14
	}
	if !in.StartDate.IsZero() {
		c.StartDate = in.StartDate.Format(time.DateOnly)
	}
	if c.StartDate == "" {
		c.StartDate = today.Format(time.DateOnly)
	}
	bad := func(msg string) error { return problem(http.StatusBadRequest, "invalid_iterations", msg) }
	switch {
	case in.Iterations != nil:
		next, _ := time.Parse(time.DateOnly, c.StartDate)
		c.Iterations = []iteration{}
		for n, x := range *in.Iterations {
			it := iteration{ID: x.Id, Title: strings.TrimSpace(x.Title), Duration: x.Duration}
			if it.ID == uuid.Nil {
				it.ID = uuid.New()
			} else {
				known := false
				for _, h := range have.Iterations {
					known = known || h.ID == it.ID
				}
				if !known {
					return nil, bad("The field has no iteration " + it.ID.String() + ".")
				}
			}
			if it.Title == "" {
				it.Title = "Iteration " + strconv.Itoa(n+1)
			}
			if it.Duration == 0 {
				it.Duration = c.Duration
			}
			start := next
			if !x.StartDate.IsZero() {
				start = x.StartDate.Time
			}
			it.StartDate = start.Format(time.DateOnly)
			next = it.end()
			c.Iterations = append(c.Iterations, it)
		}
	case fresh:
		start, _ := time.Parse(time.DateOnly, c.StartDate)
		for n := range 3 {
			c.Iterations = append(c.Iterations, iteration{ID: uuid.New(), Title: "Iteration " + strconv.Itoa(n+1),
				StartDate: start.AddDate(0, 0, n*c.Duration).Format(time.DateOnly), Duration: c.Duration})
		}
	}
	return json.Marshal(c)
}

func projectFieldError(err error, name string) error {
	switch {
	case store.IsUniqueViolation(err, "project_fields_name"), store.IsConstraint(err, "project_fields_reserved"):
		return problem(http.StatusConflict, "name_taken", "The project has a field named "+name+", or an issue has a column of the name.")
	case store.IsConstraint(err, "project_fields_limit"):
		return problem(http.StatusConflict, "too_many", "A project has at most "+strconv.Itoa(maxProjectFields)+" fields.")
	case store.IsConstraint(err, "project_fields_options"):
		return problem(http.StatusBadRequest, "invalid_options", "A field's options need different names.")
	case store.IsCode(err, "23514"):
		return problem(http.StatusBadRequest, "invalid_request", "That isn't a field Hagane can keep.")
	case store.IsCode(err, "42501"):
		return problem(http.StatusForbidden, "forbidden", "Changing the project's fields needs project.write.")
	}
	return internalError(err)
}

func fieldAudited(ctx context.Context, j project, f db.ProjectField) {
	projectAudited(ctx, j, map[string]any{"field": f.ID, "name": f.Name})
}

func (s *Server) ListProjectFields(ctx context.Context, _ api.ListProjectFieldsRequestObject) (api.ListProjectFieldsResponseObject, error) {
	pr := projectFrom(ctx)
	fs, err := q(ctx).ListProjectFields(ctx, pr.ID)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ProjectFieldList{Items: []api.ProjectField{}}
	for _, f := range fs {
		out.Items = append(out.Items, projectFieldAPI(f, s.today()))
	}
	return api.ListProjectFields200JSONResponse(out), nil
}

func (s *Server) CreateProjectField(ctx context.Context, req api.CreateProjectFieldRequestObject) (api.CreateProjectFieldResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	b := *req.Body
	name, err := blankName(b.Name)
	if err != nil {
		return nil, err
	}
	kind := string(b.DataType)
	optKind := "" // fieldOptions takes options only for a select
	if kind == string(api.ProjectFieldSingleSelect) {
		optKind = string(api.FieldSingleSelect)
	}
	opts, err := fieldOptions(optKind, nil, b.Options)
	if err != nil {
		return nil, err
	}
	var iter []byte
	if kind == string(api.ProjectFieldIteration) {
		if iter, err = iterations(iterationConfig{}, b.Configuration, s.today(), true); err != nil {
			return nil, err
		}
	}
	var pos int32
	if b.Position != nil {
		if pos, err = int32Field("position", *b.Position); err != nil {
			return nil, err
		}
	} else if pos, err = q(ctx).NextProjectFieldPosition(ctx, j.ID); err != nil {
		return nil, internalError(err)
	}
	if b.CadenceId != nil && kind != string(api.ProjectFieldIteration) {
		return nil, invalid("cadence_id", "only an iteration field follows a cadence")
	}
	f, err := q(ctx).CreateProjectField(ctx, db.CreateProjectFieldParams{ProjectID: j.ID, Name: name, Kind: kind, Options: opts,
		Iteration: iter, Position: pos, CadenceID: b.CadenceId, At: s.now()})
	if store.IsConstraint(err, "project_fields_cadence") || store.IsCode(err, "23503") {
		return nil, invalid("cadence_id", "a cadence of the project's owner")
	}
	if err != nil {
		return nil, projectFieldError(err, name)
	}
	if f.CadenceID != nil {
		if f, err = s.followCadence(ctx, j, f); err != nil {
			return nil, err
		}
	}
	fieldAudited(ctx, j, f)
	return api.CreateProjectField201JSONResponse(projectFieldAPI(f, s.today())), nil
}

func fieldOf(ctx context.Context, j project, id uuid.UUID) (db.ProjectField, error) {
	f, err := q(ctx).GetProjectField(ctx, db.GetProjectFieldParams{ProjectID: j.ID, ID: id})
	if store.NotFound(err) {
		return f, problem(http.StatusNotFound, "not_found", "The project has no field "+id.String()+".")
	}
	if err != nil {
		return f, internalError(err)
	}
	return f, nil
}

func (s *Server) UpdateProjectField(ctx context.Context, req api.UpdateProjectFieldRequestObject) (api.UpdateProjectFieldResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	// Held until the change is written, so two changes of the whole list
	// take turns; and one made from a list read before another's change
	// is refused rather than undoing it.
	f, err := q(ctx).GetProjectFieldForUpdate(ctx, db.GetProjectFieldForUpdateParams{ProjectID: j.ID, ID: req.FieldId})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The project has no field "+req.FieldId.String()+".")
	}
	if err != nil {
		return nil, internalError(err)
	}
	b := *req.Body
	if b.ExpectedVersion != nil && *b.ExpectedVersion != f.Version {
		return nil, problem(http.StatusConflict, "field_changed", "The field "+f.Name+" has changed since you read it: read it again.")
	}
	arg := db.UpdateProjectFieldParams{ProjectID: j.ID, ID: f.ID, Name: f.Name, Options: f.Options, Iteration: f.Iteration,
		Position: f.Position, CadenceID: f.CadenceID, At: s.now()}
	switch {
	case b.UnfollowCadence != nil && *b.UnfollowCadence:
		arg.CadenceID = nil
	case b.CadenceId != nil:
		if f.Kind != string(api.ProjectFieldIteration) {
			return nil, invalid("cadence_id", "only an iteration field follows a cadence")
		}
		arg.CadenceID = b.CadenceId
	}
	if b.Name != nil {
		if arg.Name, err = blankName(*b.Name); err != nil {
			return nil, err
		}
	}
	if b.Options != nil {
		if f.Kind != string(api.ProjectFieldSingleSelect) {
			return nil, problem(http.StatusBadRequest, "invalid_options", "Only a single_select field has options.")
		}
		if arg.Options, err = fieldOptions(string(api.FieldSingleSelect), projectOptions(f), *b.Options); err != nil {
			return nil, err
		}
	}
	if b.Configuration != nil {
		if f.Kind != string(api.ProjectFieldIteration) {
			return nil, problem(http.StatusBadRequest, "invalid_iterations", "Only an iteration field has iterations.")
		}
		if arg.CadenceID != nil {
			return nil, problem(http.StatusConflict, "follows_cadence", "The field follows its org's cadence, whose iterations it has: change the cadence, or stop following it.")
		}
		if arg.Iteration, err = iterations(iterationConfigOf(f), *b.Configuration, s.today(), false); err != nil {
			return nil, err
		}
	}
	if b.Position != nil {
		if arg.Position, err = int32Field("position", *b.Position); err != nil {
			return nil, err
		}
	}
	f, err = q(ctx).UpdateProjectField(ctx, arg)
	if store.IsConstraint(err, "project_fields_cadence") || store.IsCode(err, "23503") {
		return nil, invalid("cadence_id", "a cadence of the project's owner")
	}
	if err != nil {
		return nil, projectFieldError(err, arg.Name)
	}
	if f.CadenceID != nil && b.CadenceId != nil {
		if f, err = s.followCadence(ctx, j, f); err != nil {
			return nil, err
		}
	}
	fieldAudited(ctx, j, f)
	return api.UpdateProjectField200JSONResponse(projectFieldAPI(f, s.today())), nil
}

func (s *Server) DeleteProjectField(ctx context.Context, req api.DeleteProjectFieldRequestObject) (api.DeleteProjectFieldResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	f, err := fieldOf(ctx, j, req.FieldId)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteProjectField(ctx, db.DeleteProjectFieldParams{ProjectID: j.ID, ID: f.ID})
	if err != nil {
		return nil, projectFieldError(err, f.Name)
	}
	if n == 0 {
		return nil, notFound()
	}
	if err := q(ctx).ForgetProjectField(ctx, db.ForgetProjectFieldParams{ProjectID: j.ID, Key: f.ID.String(), Gone: columnIDs(f)}); err != nil {
		return nil, internalError(err)
	}
	fieldAudited(ctx, j, f)
	return api.DeleteProjectField204Response{}, nil
}

// --- views ---

func projectViewAPI(v db.ProjectView, fields []db.ProjectField) api.ProjectView {
	out := api.ProjectView{Number: int(v.Number), Name: v.Name, Layout: api.ProjectViewLayout(v.Layout), Filter: v.Filter,
		Fields: append([]string{}, v.Fields...), SortDirection: api.ViewSortAsc, Position: int(v.Position),
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	if v.SortDesc {
		out.SortDirection = api.ViewSortDesc
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	out.GroupBy, out.ColumnField, out.SortBy, out.SliceBy = str(v.GroupBy), str(v.ColumnField), str(v.SortBy), str(v.SliceBy)
	lims, hidden := liveColumns(fields, v)
	out.ColumnLimits, out.HiddenColumns = []api.ProjectColumnLimit{}, hidden
	for _, k := range slices.Sorted(maps.Keys(lims)) {
		out.ColumnLimits = append(out.ColumnLimits, api.ProjectColumnLimit{OptionId: k, Limit: lims[k].Limit, Hard: lims[k].Hard})
	}
	return out
}

// noneColumn names a board's column of the items without a value, in a
// view's column limits and hidden columns.
const noneColumn = "none"

// columnLimit is a column's limit in a view: kept as a number when soft,
// as before hard limits were, and as {"limit": n, "hard": true} when hard.
type columnLimit struct {
	Limit int  `json:"limit"`
	Hard  bool `json:"hard,omitempty"`
}

func (l *columnLimit) UnmarshalJSON(b []byte) error {
	var n int
	if err := json.Unmarshal(b, &n); err == nil {
		*l = columnLimit{Limit: n}
		return nil
	}
	type plain columnLimit
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*l = columnLimit(p)
	return nil
}

func (l columnLimit) MarshalJSON() ([]byte, error) {
	if !l.Hard {
		return json.Marshal(l.Limit)
	}
	type plain columnLimit
	return json.Marshal(plain(l))
}

func columnLimitsOf(v db.ProjectView) map[string]columnLimit {
	out := map[string]columnLimit{}
	_ = json.Unmarshal(v.ColumnLimits, &out)
	return out
}

// columnKeys are the columns of a board of f: its options or iterations,
// and none.
func columnKeys(f *db.ProjectField) map[string]bool {
	if f == nil {
		return map[string]bool{}
	}
	keys := map[string]bool{noneColumn: true}
	for _, id := range columnIDs(*f) {
		keys[id] = true
	}
	return keys
}

// liveColumns are the view's limits and hidden columns that still hold:
// kept for the field its board is of now, and naming a column it has. A
// board that falls back to another field, or an option deleted as the
// view was saved, leaves nothing stale to show or apply.
func liveColumns(fields []db.ProjectField, v db.ProjectView) (map[string]columnLimit, []string) {
	f := boardField(fields, v.ColumnField)
	lims, hidden := map[string]columnLimit{}, []string{}
	if f == nil || v.ColumnsField == nil || *v.ColumnsField != f.ID {
		return lims, hidden
	}
	keys := columnKeys(f)
	for k, n := range columnLimitsOf(v) {
		if keys[k] {
			lims[k] = n
		}
	}
	for _, h := range v.HiddenColumns {
		if keys[h] && !slices.Contains(hidden, h) {
			hidden = append(hidden, h)
		}
	}
	return lims, hidden
}

// columnIDs are a select field's option ids, or an iteration field's
// iteration ids.
func columnIDs(f db.ProjectField) []string {
	out := []string{}
	for _, o := range projectOptions(f) {
		out = append(out, o.ID.String())
	}
	for _, it := range iterationsOf(f) {
		out = append(out, it.ID.String())
	}
	return out
}

// boardField is the field a board view's columns are of: its column_field,
// else Status, else the first single_select or iteration field, as the
// SPA has it. Nil when the project has none.
func boardField(fields []db.ProjectField, col *string) *db.ProjectField {
	var lanes []db.ProjectField
	for _, f := range fields {
		if f.Kind == string(api.ProjectFieldSingleSelect) || f.Kind == string(api.ProjectFieldIteration) {
			lanes = append(lanes, f)
		}
	}
	for _, pick := range []func(db.ProjectField) bool{
		func(f db.ProjectField) bool { return col != nil && f.ID.String() == *col },
		func(f db.ProjectField) bool { return strings.EqualFold(f.Name, "Status") },
		func(db.ProjectField) bool { return true },
	} {
		for i := range lanes {
			if pick(lanes[i]) {
				return &lanes[i]
			}
		}
	}
	return nil
}

// viewColumns applies a view's column limits and hidden columns: each must
// be a column of its board's field (an option or iteration id, or none),
// and those it keeps that no longer are go.
func viewColumns(fields []db.ProjectField, v *db.ProjectView, limits *[]api.ProjectColumnLimit, hidden *[]string) error {
	f := boardField(fields, v.ColumnField)
	keys := columnKeys(f)
	// What it keeps of before is only what still holds for this board.
	lims, hid := liveColumns(fields, *v)
	v.ColumnsField = nil
	if f != nil {
		v.ColumnsField = &f.ID
	}
	if limits != nil {
		lims = map[string]columnLimit{}
		for _, l := range *limits {
			if !keys[l.OptionId] {
				return problem(http.StatusBadRequest, "invalid_column", "The board has no column "+l.OptionId+".")
			}
			if _, dup := lims[l.OptionId]; dup {
				return problem(http.StatusBadRequest, "invalid_column", "Column "+l.OptionId+" has two limits.")
			}
			if l.Limit < 1 || l.Limit > 10000 {
				return problem(http.StatusBadRequest, "invalid_column", "A column's limit is 1 to 10000.")
			}
			lims[l.OptionId] = columnLimit{Limit: l.Limit, Hard: l.Hard}
		}
	}
	if hidden != nil {
		hid = []string{}
		for _, h := range *hidden {
			if !keys[h] {
				return problem(http.StatusBadRequest, "invalid_column", "The board has no column "+h+".")
			}
			if !slices.Contains(hid, h) {
				hid = append(hid, h)
			}
		}
	}
	v.HiddenColumns = hid
	b, err := json.Marshal(lims)
	if err != nil {
		return internalError(err)
	}
	v.ColumnLimits = b
	return nil
}

func (s *Server) ListProjectViews(ctx context.Context, _ api.ListProjectViewsRequestObject) (api.ListProjectViewsResponseObject, error) {
	vs, err := q(ctx).ListProjectViews(ctx, projectFrom(ctx).ID)
	if err != nil {
		return nil, internalError(err)
	}
	fields, err := q(ctx).ListProjectFields(ctx, projectFrom(ctx).ID)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.ProjectViewList{Items: []api.ProjectView{}}
	for _, v := range vs {
		out.Items = append(out.Items, projectViewAPI(v, fields))
	}
	return api.ListProjectViews200JSONResponse(out), nil
}

// viewInput applies in to v, checking each column it names: the fields it
// read, as the view is answered with.
func (s *Server) viewInput(ctx context.Context, j project, v *db.ProjectView, in api.ProjectViewInput) ([]db.ProjectField, error) {
	fields, err := q(ctx).ListProjectFields(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	return fields, s.viewApply(ctx, j, fields, v, in)
}

func (s *Server) viewApply(ctx context.Context, j project, fields []db.ProjectField, v *db.ProjectView, in api.ProjectViewInput) error {
	var err error
	if in.Name != nil {
		if v.Name, err = blankName(*in.Name); err != nil {
			return err
		}
	}
	if in.Layout != nil {
		v.Layout = string(*in.Layout)
	}
	if in.Filter != nil {
		if _, err := s.viewTerms(ctx, j, fields, *in.Filter); err != nil {
			return err
		}
		v.Filter = strings.TrimSpace(*in.Filter)
	}
	key := func(p *string, sortable bool) (*string, error) {
		k, err := sortKey(fields, strings.TrimSpace(*p), sortable)
		if err != nil || k == "" {
			return nil, err
		}
		return &k, nil
	}
	if in.GroupBy != nil {
		if v.GroupBy, err = key(in.GroupBy, false); err != nil {
			return err
		}
	}
	if in.SliceBy != nil {
		if v.SliceBy, err = key(in.SliceBy, false); err != nil {
			return err
		}
	}
	if in.SortBy != nil {
		if v.SortBy, err = key(in.SortBy, true); err != nil {
			return err
		}
	}
	if in.SortDirection != nil {
		v.SortDesc = *in.SortDirection == "desc"
	}
	if in.ColumnField != nil {
		if v.ColumnField, err = key(in.ColumnField, false); err != nil {
			return err
		}
		if v.ColumnField != nil {
			f, ok := (&filterContext{fields: fields}).field(*v.ColumnField)
			if !ok || (f.Kind != string(api.ProjectFieldSingleSelect) && f.Kind != string(api.ProjectFieldIteration)) {
				return problem(http.StatusBadRequest, "invalid_column_field", "A board's columns are a single_select or iteration field's.")
			}
		}
	}
	if in.Fields != nil {
		v.Fields = []string{}
		for _, k := range *in.Fields {
			k, err := sortKey(fields, strings.TrimSpace(k), false)
			if err != nil {
				return err
			}
			if k != "" {
				v.Fields = append(v.Fields, k)
			}
		}
	}
	if in.Position != nil {
		if v.Position, err = int32Field("position", *in.Position); err != nil {
			return err
		}
	}
	// The board's field, held as the columns are checked against it, so an
	// option deleted meanwhile waits, and then comes off this view too.
	if f := boardField(fields, v.ColumnField); f != nil {
		locked, err := q(ctx).LockProjectField(ctx, db.LockProjectFieldParams{ProjectID: j.ID, ID: f.ID})
		if err != nil && !store.NotFound(err) {
			return internalError(err)
		}
		if err == nil {
			for i := range fields {
				if fields[i].ID == locked.ID {
					fields[i] = locked
				}
			}
		}
	}
	return viewColumns(fields, v, in.ColumnLimits, in.HiddenColumns)
}

func viewAudited(ctx context.Context, j project, v db.ProjectView) {
	projectAudited(ctx, j, map[string]any{"view": v.Number})
}

func (s *Server) CreateProjectView(ctx context.Context, req api.CreateProjectViewRequestObject) (api.CreateProjectViewResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).CountProjectViews(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	v := db.ProjectView{Name: "View " + strconv.Itoa(int(n)+1), Layout: string(api.ViewTable), Fields: []string{"title", "assignees"},
		Position: n}
	fields, err := s.viewInput(ctx, j, &v, *req.Body)
	if err != nil {
		return nil, err
	}
	out, err := q(ctx).CreateProjectView(ctx, db.CreateProjectViewParams{ProjectID: j.ID, Name: v.Name, Layout: v.Layout, Filter: v.Filter,
		GroupBy: v.GroupBy, ColumnField: v.ColumnField, SortBy: v.SortBy, SortDesc: v.SortDesc, SliceBy: v.SliceBy, Fields: v.Fields,
		Position: v.Position, ColumnLimits: v.ColumnLimits, HiddenColumns: v.HiddenColumns, ColumnsField: v.ColumnsField, At: s.now()})
	switch {
	case store.IsConstraint(err, "project_views_limit"):
		return nil, problem(http.StatusConflict, "too_many", "A project has at most "+strconv.Itoa(maxProjectViews)+" views.")
	case store.IsCode(err, "23514"):
		return nil, problem(http.StatusBadRequest, "invalid_request", "That isn't a view Hagane can keep.")
	case err != nil:
		return nil, internalError(err)
	}
	viewAudited(ctx, j, out)
	return api.CreateProjectView201JSONResponse(projectViewAPI(out, fields)), nil
}

func (s *Server) UpdateProjectView(ctx context.Context, req api.UpdateProjectViewRequestObject) (api.UpdateProjectViewResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	v, err := viewOf(ctx, j, req.ViewNumber)
	if err != nil {
		return nil, err
	}
	fields, err := s.viewInput(ctx, j, &v, *req.Body)
	if err != nil {
		return nil, err
	}
	out, err := q(ctx).UpdateProjectView(ctx, db.UpdateProjectViewParams{ID: v.ID, Name: v.Name, Layout: v.Layout, Filter: v.Filter,
		GroupBy: v.GroupBy, ColumnField: v.ColumnField, SortBy: v.SortBy, SortDesc: v.SortDesc, SliceBy: v.SliceBy, Fields: v.Fields,
		Position: v.Position, ColumnLimits: v.ColumnLimits, HiddenColumns: v.HiddenColumns, ColumnsField: v.ColumnsField, At: s.now()})
	switch {
	case store.NotFound(err):
		return nil, notFound()
	case store.IsCode(err, "23514"):
		return nil, problem(http.StatusBadRequest, "invalid_request", "That isn't a view Hagane can keep.")
	case err != nil:
		return nil, internalError(err)
	}
	viewAudited(ctx, j, out)
	return api.UpdateProjectView200JSONResponse(projectViewAPI(out, fields)), nil
}

func (s *Server) DeleteProjectView(ctx context.Context, req api.DeleteProjectViewRequestObject) (api.DeleteProjectViewResponseObject, error) {
	j, err := theProject(ctx)
	if err != nil {
		return nil, err
	}
	v, err := viewOf(ctx, j, req.ViewNumber)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).CountProjectViews(ctx, j.ID)
	if err != nil {
		return nil, internalError(err)
	}
	if n <= 1 {
		return nil, problem(http.StatusConflict, "last_view", "A project keeps one view at least.")
	}
	if c, err := q(ctx).DeleteProjectView(ctx, v.ID); err != nil {
		return nil, internalError(err)
	} else if c == 0 {
		return nil, notFound()
	}
	viewAudited(ctx, j, v)
	return api.DeleteProjectView204Response{}, nil
}

// followCadence gives f, which has just taken a cadence, its iterations.
func (s *Server) followCadence(ctx context.Context, j project, f db.ProjectField) (db.ProjectField, error) {
	if err := s.syncCadence(ctx, *f.CadenceID); err != nil {
		return f, err
	}
	return fieldOf(ctx, j, f.ID)
}
