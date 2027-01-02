package server

// Issue types and issue fields (00141; docs/design/planning.md §2, §3).
// They belong to an owner: an org, under /orgs/{org}, or a user's personal
// org, under /user. RLS lets org.issues.types.write and
// org.issues.fields.write define them; reading them is anyone's of the
// enterprise, and anyone's once the owner has a public repo.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// maxPlanning is how many types, and how many fields, an owner may have.
const maxPlanning = 25

// fieldOption is one of a select field's options, as issue_fields.options
// keeps it.
type fieldOption struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Color       string    `json:"color"`
	Description string    `json:"description"`
}

func optionsOf(f db.IssueField) []fieldOption {
	var out []fieldOption
	_ = json.Unmarshal(f.Options, &out)
	return out
}

func optionAPI(o fieldOption) api.IssueFieldOption {
	return api.IssueFieldOption{Id: o.ID, Name: o.Name, Color: api.IssueTypeColor(o.Color), Description: o.Description}
}

func issueTypeAPI(t db.IssueType) api.IssueType {
	return api.IssueType{Id: t.ID, Name: t.Name, Description: t.Description, Color: api.IssueTypeColor(t.Color),
		IsEnabled: t.ArchivedAt == nil, Position: int(t.Position), CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
}

func issueFieldAPI(f db.IssueField) api.IssueField {
	out := api.IssueField{Id: f.ID, Name: f.Name, Description: f.Description, DataType: api.IssueFieldKind(f.Kind),
		Options: []api.IssueFieldOption{}, TypeIds: []uuid.UUID{}, IsEnabled: f.ArchivedAt == nil, Position: int(f.Position),
		CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt}
	for _, o := range optionsOf(f) {
		out.Options = append(out.Options, optionAPI(o))
	}
	out.TypeIds = append(out.TypeIds, f.TypeIds...)
	return out
}

// --- owners ---

// myPlanningOrg is the caller's personal org, for reading: ok is false
// when they have none yet.
func myPlanningOrg(ctx context.Context) (uuid.UUID, bool, error) {
	id, err := q(ctx).MyPersonalOrgID(ctx)
	if store.NotFound(err) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, internalError(err)
	}
	return id, true, nil
}

// planningOrg is the org at login for its types and fields. A user's
// personal org answers 404 here: theirs are under /user, where the
// credential's user.profile.write is what RLS checks too.
func planningOrg(ctx context.Context, login string) (uuid.UUID, error) {
	oid, err := orgID(ctx, login)
	if err != nil {
		return oid, err
	}
	personal, err := q(ctx).OrgIsPersonal(ctx, oid)
	if store.NotFound(err) || personal {
		return uuid.Nil, notFound()
	}
	if err != nil {
		return uuid.Nil, internalError(err)
	}
	return oid, nil
}

// planningAudited names what the request changed, for its audit record.
func planningAudited(ctx context.Context, oid uuid.UUID, resource, name string) {
	st := stateFrom(ctx)
	st.orgID, st.resource, st.detail = oid, resource, map[string]any{"name": name}
}

// planningError says what a write of a type or field ran into.
func planningError(err error, what, name string) error {
	switch {
	case store.IsUniqueViolation(err, "issue_types_name"), store.IsUniqueViolation(err, "issue_fields_name"):
		return problem(http.StatusConflict, "name_taken", "The owner has "+what+" named "+name+".")
	case store.IsConstraint(err, "issue_types_limit"), store.IsConstraint(err, "issue_fields_limit"):
		return problem(http.StatusConflict, "too_many", "An owner has at most "+strconv.Itoa(maxPlanning)+" "+strings.TrimPrefix(what, "an ")+"s.")
	case store.IsCode(err, "23505"):
		return problem(http.StatusBadRequest, "invalid_options", "A field's options need different names.")
	case store.IsCode(err, "23503"):
		return problem(http.StatusBadRequest, "unknown_type", "A field is only for its owner's types.")
	case store.IsCode(err, "23514"):
		return problem(http.StatusBadRequest, "invalid_request", "That isn't a "+what+" Hagane can keep.")
	case store.NotFound(err), store.IsCode(err, "42501"):
		// Seen but not changed: row security let the read and not the write.
		return problem(http.StatusForbidden, "forbidden", "You may not change the owner's "+strings.TrimPrefix(what, "an ")+"s.")
	}
	return internalError(err)
}

func blankName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", problem(http.StatusBadRequest, "invalid_request", "The name is blank.")
	}
	return n, nil
}

func archivedAt(enabled *bool, was *time.Time, now time.Time) *time.Time {
	switch {
	case enabled == nil:
		return was
	case *enabled:
		return nil
	case was != nil:
		return was
	}
	return &now
}

// --- types ---

func (s *Server) listIssueTypes(ctx context.Context, oid uuid.UUID) (api.IssueTypeList, error) {
	out := api.IssueTypeList{Items: []api.IssueType{}}
	rows, err := q(ctx).ListIssueTypes(ctx, oid)
	if err != nil {
		return out, internalError(err)
	}
	for _, t := range rows {
		out.Items = append(out.Items, issueTypeAPI(t))
	}
	return out, nil
}

func (s *Server) createIssueType(ctx context.Context, oid uuid.UUID, b api.CreateIssueType) (api.IssueType, error) {
	name, err := blankName(b.Name)
	if err != nil {
		return api.IssueType{}, err
	}
	arg := db.CreateIssueTypeParams{OrgID: oid, Name: name, Description: b.Description, Color: string(b.Color),
		ArchivedAt: archivedAt(b.IsEnabled, nil, s.now()), At: s.now()}
	if arg.Color == "" {
		arg.Color = string(api.ColorGray)
	}
	if b.Position != nil {
		if arg.Position, err = int32Field("position", *b.Position); err != nil {
			return api.IssueType{}, err
		}
	} else if arg.Position, err = q(ctx).NextIssueTypePosition(ctx, oid); err != nil {
		return api.IssueType{}, internalError(err)
	}
	t, err := q(ctx).CreateIssueType(ctx, arg)
	if err != nil {
		return api.IssueType{}, planningError(err, "an issue type", name)
	}
	planningAudited(ctx, oid, "issue_type:"+t.ID.String(), t.Name)
	return issueTypeAPI(t), nil
}

func (s *Server) updateIssueType(ctx context.Context, oid, id uuid.UUID, b api.UpdateIssueType) (api.IssueType, error) {
	t, err := q(ctx).GetIssueType(ctx, db.GetIssueTypeParams{OrgID: oid, ID: id})
	if store.NotFound(err) {
		return api.IssueType{}, problem(http.StatusNotFound, "not_found", "The owner has no such issue type.")
	}
	if err != nil {
		return api.IssueType{}, internalError(err)
	}
	arg := db.UpdateIssueTypeParams{OrgID: oid, ID: id, Name: t.Name, Description: t.Description, Color: t.Color,
		Position: t.Position, ArchivedAt: archivedAt(b.IsEnabled, t.ArchivedAt, s.now()), At: s.now()}
	if b.Name != nil {
		if arg.Name, err = blankName(*b.Name); err != nil {
			return api.IssueType{}, err
		}
	}
	if b.Description != nil {
		arg.Description = *b.Description
	}
	if b.Color != nil {
		arg.Color = string(*b.Color)
	}
	if b.Position != nil {
		if arg.Position, err = int32Field("position", *b.Position); err != nil {
			return api.IssueType{}, err
		}
	}
	if t, err = q(ctx).UpdateIssueType(ctx, arg); err != nil {
		return api.IssueType{}, planningError(err, "an issue type", arg.Name)
	}
	planningAudited(ctx, oid, "issue_type:"+t.ID.String(), t.Name)
	return issueTypeAPI(t), nil
}

func (s *Server) deleteIssueType(ctx context.Context, oid, id uuid.UUID) error {
	t, err := q(ctx).GetIssueType(ctx, db.GetIssueTypeParams{OrgID: oid, ID: id})
	if store.NotFound(err) {
		return problem(http.StatusNotFound, "not_found", "The owner has no such issue type.")
	}
	if err != nil {
		return internalError(err)
	}
	n, err := q(ctx).DeleteIssueType(ctx, db.DeleteIssueTypeParams{OrgID: oid, ID: id})
	if err == nil && n == 0 {
		err = pgx.ErrNoRows // seen, and row security kept it
	}
	if err != nil {
		return planningError(err, "an issue type", t.Name)
	}
	planningAudited(ctx, oid, "issue_type:"+t.ID.String(), t.Name)
	return nil
}

// --- fields ---

func (s *Server) listIssueFields(ctx context.Context, oid uuid.UUID) (api.IssueFieldList, error) {
	out := api.IssueFieldList{Items: []api.IssueField{}}
	rows, err := q(ctx).ListIssueFields(ctx, oid)
	if err != nil {
		return out, internalError(err)
	}
	for _, f := range rows {
		out.Items = append(out.Items, issueFieldAPI(f))
	}
	return out, nil
}

// fieldOptions makes a field's options from what was sent: an option sent
// with an id keeps it, and so its values, and must be one the field has.
func fieldOptions(kind string, have []fieldOption, in []api.IssueFieldOptionInput) ([]byte, error) {
	if kind != string(api.FieldSingleSelect) {
		if len(in) > 0 {
			return nil, problem(http.StatusBadRequest, "invalid_options", "Only a single_select field has options.")
		}
		return []byte("[]"), nil
	}
	if len(in) == 0 {
		return nil, problem(http.StatusBadRequest, "invalid_options", "A single_select field needs an option at least.")
	}
	out := make([]fieldOption, 0, len(in))
	for _, o := range in {
		n := strings.TrimSpace(o.Name)
		if n == "" {
			return nil, problem(http.StatusBadRequest, "invalid_options", "An option's name is blank.")
		}
		x := fieldOption{ID: o.Id, Name: n, Color: string(o.Color), Description: o.Description}
		if x.Color == "" {
			x.Color = string(api.ColorGray)
		}
		if x.ID == uuid.Nil {
			x.ID = uuid.New()
		} else {
			known := false
			for _, h := range have {
				known = known || h.ID == x.ID
			}
			if !known {
				return nil, problem(http.StatusBadRequest, "invalid_options", "The field has no option "+x.ID.String()+".")
			}
		}
		out = append(out, x)
	}
	return json.Marshal(out)
}

func (s *Server) createIssueField(ctx context.Context, oid uuid.UUID, b api.CreateIssueField) (api.IssueField, error) {
	name, err := blankName(b.Name)
	if err != nil {
		return api.IssueField{}, err
	}
	opts, err := fieldOptions(string(b.DataType), nil, b.Options)
	if err != nil {
		return api.IssueField{}, err
	}
	arg := db.CreateIssueFieldParams{OrgID: oid, Name: name, Description: b.Description, Kind: string(b.DataType), Options: opts,
		TypeIds: append([]uuid.UUID{}, b.TypeIds...), ArchivedAt: archivedAt(b.IsEnabled, nil, s.now()), At: s.now()}
	if b.Position != nil {
		if arg.Position, err = int32Field("position", *b.Position); err != nil {
			return api.IssueField{}, err
		}
	} else if arg.Position, err = q(ctx).NextIssueFieldPosition(ctx, oid); err != nil {
		return api.IssueField{}, internalError(err)
	}
	f, err := q(ctx).CreateIssueField(ctx, arg)
	if err != nil {
		return api.IssueField{}, planningError(err, "an issue field", name)
	}
	planningAudited(ctx, oid, "issue_field:"+f.ID.String(), f.Name)
	return issueFieldAPI(f), nil
}

func (s *Server) updateIssueField(ctx context.Context, oid, id uuid.UUID, b api.UpdateIssueField) (api.IssueField, error) {
	f, err := q(ctx).GetIssueField(ctx, db.GetIssueFieldParams{OrgID: oid, ID: id})
	if store.NotFound(err) {
		return api.IssueField{}, problem(http.StatusNotFound, "not_found", "The owner has no such issue field.")
	}
	if err != nil {
		return api.IssueField{}, internalError(err)
	}
	arg := db.UpdateIssueFieldParams{OrgID: oid, ID: id, Name: f.Name, Description: f.Description, Options: f.Options,
		TypeIds: f.TypeIds, Position: f.Position, ArchivedAt: archivedAt(b.IsEnabled, f.ArchivedAt, s.now()), At: s.now()}
	if b.Name != nil {
		if arg.Name, err = blankName(*b.Name); err != nil {
			return api.IssueField{}, err
		}
	}
	if b.Description != nil {
		arg.Description = *b.Description
	}
	if b.Options != nil {
		if arg.Options, err = fieldOptions(f.Kind, optionsOf(f), *b.Options); err != nil {
			return api.IssueField{}, err
		}
	}
	if b.TypeIds != nil {
		arg.TypeIds = append([]uuid.UUID{}, *b.TypeIds...)
	}
	if b.Position != nil {
		if arg.Position, err = int32Field("position", *b.Position); err != nil {
			return api.IssueField{}, err
		}
	}
	if f, err = q(ctx).UpdateIssueField(ctx, arg); err != nil {
		return api.IssueField{}, planningError(err, "an issue field", arg.Name)
	}
	planningAudited(ctx, oid, "issue_field:"+f.ID.String(), f.Name)
	return issueFieldAPI(f), nil
}

func (s *Server) deleteIssueField(ctx context.Context, oid, id uuid.UUID) error {
	f, err := q(ctx).GetIssueField(ctx, db.GetIssueFieldParams{OrgID: oid, ID: id})
	if store.NotFound(err) {
		return problem(http.StatusNotFound, "not_found", "The owner has no such issue field.")
	}
	if err != nil {
		return internalError(err)
	}
	n, err := q(ctx).DeleteIssueField(ctx, db.DeleteIssueFieldParams{OrgID: oid, ID: id})
	if err == nil && n == 0 {
		err = pgx.ErrNoRows // seen, and row security kept it
	}
	if err != nil {
		return planningError(err, "an issue field", f.Name)
	}
	planningAudited(ctx, oid, "issue_field:"+f.ID.String(), f.Name)
	return nil
}

// --- the operations ---

func (s *Server) ListOrgIssueTypes(ctx context.Context, req api.ListOrgIssueTypesRequestObject) (api.ListOrgIssueTypesResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.listIssueTypes(ctx, oid)
	if err != nil {
		return nil, err
	}
	return api.ListOrgIssueTypes200JSONResponse(out), nil
}

func (s *Server) CreateOrgIssueType(ctx context.Context, req api.CreateOrgIssueTypeRequestObject) (api.CreateOrgIssueTypeResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.createIssueType(ctx, oid, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgIssueType201JSONResponse(out), nil
}

func (s *Server) UpdateOrgIssueType(ctx context.Context, req api.UpdateOrgIssueTypeRequestObject) (api.UpdateOrgIssueTypeResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.updateIssueType(ctx, oid, req.TypeId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateOrgIssueType200JSONResponse(out), nil
}

func (s *Server) DeleteOrgIssueType(ctx context.Context, req api.DeleteOrgIssueTypeRequestObject) (api.DeleteOrgIssueTypeResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteIssueType(ctx, oid, req.TypeId); err != nil {
		return nil, err
	}
	return api.DeleteOrgIssueType204Response{}, nil
}

func (s *Server) ListOrgIssueFields(ctx context.Context, req api.ListOrgIssueFieldsRequestObject) (api.ListOrgIssueFieldsResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.listIssueFields(ctx, oid)
	if err != nil {
		return nil, err
	}
	return api.ListOrgIssueFields200JSONResponse(out), nil
}

func (s *Server) CreateOrgIssueField(ctx context.Context, req api.CreateOrgIssueFieldRequestObject) (api.CreateOrgIssueFieldResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.createIssueField(ctx, oid, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgIssueField201JSONResponse(out), nil
}

func (s *Server) UpdateOrgIssueField(ctx context.Context, req api.UpdateOrgIssueFieldRequestObject) (api.UpdateOrgIssueFieldResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.updateIssueField(ctx, oid, req.FieldId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateOrgIssueField200JSONResponse(out), nil
}

func (s *Server) DeleteOrgIssueField(ctx context.Context, req api.DeleteOrgIssueFieldRequestObject) (api.DeleteOrgIssueFieldResponseObject, error) {
	oid, err := planningOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteIssueField(ctx, oid, req.FieldId); err != nil {
		return nil, err
	}
	return api.DeleteOrgIssueField204Response{}, nil
}

func (s *Server) ListUserIssueTypes(ctx context.Context, _ api.ListUserIssueTypesRequestObject) (api.ListUserIssueTypesResponseObject, error) {
	oid, ok, err := myPlanningOrg(ctx)
	if err != nil {
		return nil, err
	}
	out := api.IssueTypeList{Items: []api.IssueType{}}
	if ok {
		if out, err = s.listIssueTypes(ctx, oid); err != nil {
			return nil, err
		}
	}
	return api.ListUserIssueTypes200JSONResponse(out), nil
}

func (s *Server) CreateUserIssueType(ctx context.Context, req api.CreateUserIssueTypeRequestObject) (api.CreateUserIssueTypeResponseObject, error) {
	oid, err := s.personalOrg(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.createIssueType(ctx, oid, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateUserIssueType201JSONResponse(out), nil
}

// myOrgOr404 is the caller's personal org for a change to one of its
// types or fields: with none, there is nothing to change.
func myOrgOr404(ctx context.Context, what string) (uuid.UUID, error) {
	oid, ok, err := myPlanningOrg(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, problem(http.StatusNotFound, "not_found", "You have no such "+what+".")
	}
	return oid, nil
}

func (s *Server) UpdateUserIssueType(ctx context.Context, req api.UpdateUserIssueTypeRequestObject) (api.UpdateUserIssueTypeResponseObject, error) {
	oid, err := myOrgOr404(ctx, "issue type")
	if err != nil {
		return nil, err
	}
	out, err := s.updateIssueType(ctx, oid, req.TypeId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateUserIssueType200JSONResponse(out), nil
}

func (s *Server) DeleteUserIssueType(ctx context.Context, req api.DeleteUserIssueTypeRequestObject) (api.DeleteUserIssueTypeResponseObject, error) {
	oid, err := myOrgOr404(ctx, "issue type")
	if err != nil {
		return nil, err
	}
	if err := s.deleteIssueType(ctx, oid, req.TypeId); err != nil {
		return nil, err
	}
	return api.DeleteUserIssueType204Response{}, nil
}

func (s *Server) ListUserIssueFields(ctx context.Context, _ api.ListUserIssueFieldsRequestObject) (api.ListUserIssueFieldsResponseObject, error) {
	oid, ok, err := myPlanningOrg(ctx)
	if err != nil {
		return nil, err
	}
	out := api.IssueFieldList{Items: []api.IssueField{}}
	if ok {
		if out, err = s.listIssueFields(ctx, oid); err != nil {
			return nil, err
		}
	}
	return api.ListUserIssueFields200JSONResponse(out), nil
}

func (s *Server) CreateUserIssueField(ctx context.Context, req api.CreateUserIssueFieldRequestObject) (api.CreateUserIssueFieldResponseObject, error) {
	oid, err := s.personalOrg(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.createIssueField(ctx, oid, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateUserIssueField201JSONResponse(out), nil
}

func (s *Server) UpdateUserIssueField(ctx context.Context, req api.UpdateUserIssueFieldRequestObject) (api.UpdateUserIssueFieldResponseObject, error) {
	oid, err := myOrgOr404(ctx, "issue field")
	if err != nil {
		return nil, err
	}
	out, err := s.updateIssueField(ctx, oid, req.FieldId, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateUserIssueField200JSONResponse(out), nil
}

func (s *Server) DeleteUserIssueField(ctx context.Context, req api.DeleteUserIssueFieldRequestObject) (api.DeleteUserIssueFieldResponseObject, error) {
	oid, err := myOrgOr404(ctx, "issue field")
	if err != nil {
		return nil, err
	}
	if err := s.deleteIssueField(ctx, oid, req.FieldId); err != nil {
		return nil, err
	}
	return api.DeleteUserIssueField204Response{}, nil
}

func (s *Server) ListRepoIssueTypes(ctx context.Context, _ api.ListRepoIssueTypesRequestObject) (api.ListRepoIssueTypesResponseObject, error) {
	out, err := s.listIssueTypes(ctx, uuid.MustParse(s.repoFrom(ctx).OrgID))
	if err != nil {
		return nil, err
	}
	return api.ListRepoIssueTypes200JSONResponse(out), nil
}

func (s *Server) ListRepoIssueFields(ctx context.Context, _ api.ListRepoIssueFieldsRequestObject) (api.ListRepoIssueFieldsResponseObject, error) {
	out, err := s.listIssueFields(ctx, uuid.MustParse(s.repoFrom(ctx).OrgID))
	if err != nil {
		return nil, err
	}
	return api.ListRepoIssueFields200JSONResponse(out), nil
}
