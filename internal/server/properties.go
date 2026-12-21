package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Custom repository properties (00026). The enterprise defines them; a
// repo's values select rulesets, so by default only the enterprise's
// owners set them.

func definitionAPI(d db.PropertyDefinition) api.PropertyDefinition {
	out := api.PropertyDefinition{Name: d.Name, Type: api.PropertyType(d.Type), Description: d.Description,
		AllowedValues: d.AllowedValues, Required: d.Required, EditableBy: api.PropertyEditableBy(d.EditableBy),
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
	if out.AllowedValues == nil {
		out.AllowedValues = []string{}
	}
	if len(d.DefaultValue) > 0 {
		var v any
		_ = json.Unmarshal(d.DefaultValue, &v)
		out.DefaultValue = v
	}
	return out
}

func definitions(ctx context.Context, eid uuid.UUID, name *string) ([]db.PropertyDefinition, error) {
	rows, err := q(ctx).ListPropertyDefinitions(ctx, db.ListPropertyDefinitionsParams{EnterpriseID: eid, Name: name})
	if err != nil {
		return nil, internalError(err)
	}
	return rows, nil
}

func definition(ctx context.Context, eid uuid.UUID, name string) (db.PropertyDefinition, error) {
	rows, err := definitions(ctx, eid, &name)
	if err != nil {
		return db.PropertyDefinition{}, err
	}
	if len(rows) == 0 {
		return db.PropertyDefinition{}, problem(http.StatusNotFound, "not_found", "The enterprise defines no such property.")
	}
	return rows[0], nil
}

// checkValue says whether v (decoded JSON) is a value of a property of
// type typ with these allowed values.
func checkValue(typ string, allowed []string, v any) error {
	switch typ {
	case "string":
		s, ok := v.(string)
		if !ok || s == "" || len([]rune(s)) > 75 {
			return errors.New("want a string of 1 to 75 characters")
		}
	case "true_false":
		if _, ok := v.(bool); !ok {
			return errors.New("want true or false")
		}
	case "single_select":
		s, ok := v.(string)
		if !ok || !slices.Contains(allowed, s) {
			return errors.New("want one of the allowed values")
		}
	case "multi_select":
		a, ok := v.([]any)
		if !ok || len(a) == 0 || len(a) > 50 {
			return errors.New("want 1 to 50 of the allowed values")
		}
		for _, e := range a {
			if s, ok := e.(string); !ok || !slices.Contains(allowed, s) {
				return errors.New("want only allowed values")
			}
		}
	}
	return nil
}

func encodeDefault(v any) []byte {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return b
}

func (s *Server) ListPropertyDefinitions(ctx context.Context, req api.ListPropertyDefinitionsRequestObject) (api.ListPropertyDefinitionsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := definitions(ctx, eid, nil)
	if err != nil {
		return nil, err
	}
	page := api.PropertyDefinitionPage{Items: []api.PropertyDefinition{}}
	for _, d := range rows {
		page.Items = append(page.Items, definitionAPI(d))
	}
	return api.ListPropertyDefinitions200JSONResponse(page), nil
}

func (s *Server) GetPropertyDefinition(ctx context.Context, req api.GetPropertyDefinitionRequestObject) (api.GetPropertyDefinitionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	d, err := definition(ctx, eid, req.Property)
	if err != nil {
		return nil, err
	}
	return api.GetPropertyDefinition200JSONResponse(definitionAPI(d)), nil
}

// checkDefinition checks a definition's allowed values and default.
func checkDefinition(typ string, allowed []string, required bool, def any) error {
	selects := typ == "single_select" || typ == "multi_select"
	if selects != (len(allowed) > 0) {
		if selects {
			return invalid("allowed_values", "a select property lists its allowed values")
		}
		return invalid("allowed_values", "only a select property has allowed values")
	}
	seen := map[string]bool{}
	for _, v := range allowed {
		if seen[v] {
			return invalid("allowed_values", "listed twice: "+v)
		}
		seen[v] = true
	}
	if required && def == nil {
		return invalid("default_value", "a required property needs a default")
	}
	if def != nil {
		if err := checkValue(typ, allowed, def); err != nil {
			return invalid("default_value", err.Error())
		}
	}
	return nil
}

func (s *Server) CreatePropertyDefinition(ctx context.Context, req api.CreatePropertyDefinitionRequestObject) (api.CreatePropertyDefinitionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if err := checkDefinition(string(b.Type), b.AllowedValues, b.Required, b.DefaultValue); err != nil {
		return nil, err
	}
	editable := string(b.EditableBy)
	if editable == "" {
		editable = "enterprise"
	}
	allowed := b.AllowedValues
	if allowed == nil {
		allowed = []string{}
	}
	err = q(ctx).CreatePropertyDefinition(ctx, db.CreatePropertyDefinitionParams{EnterpriseID: eid, Name: b.Name,
		Type: string(b.Type), Description: b.Description, AllowedValues: allowed, Required: b.Required,
		DefaultValue: encodeDefault(b.DefaultValue), EditableBy: editable, At: s.now()})
	if store.IsUniqueViolation(err, "property_definitions_name") {
		return nil, problem(http.StatusConflict, "already_exists", "The enterprise already defines that property.")
	}
	if err != nil {
		return nil, dbWriteErr(err, "Only the enterprise's owners define properties.")
	}
	d, err := definition(ctx, eid, b.Name)
	if err != nil {
		return nil, err
	}
	out := definitionAPI(d)
	st := stateFrom(ctx)
	st.resource, st.detail = "property:"+b.Name, map[string]any{"property": out}
	return api.CreatePropertyDefinition201JSONResponse(out), nil
}

// dbWriteErr is a refused write under RLS as 403, anything else 500.
func dbWriteErr(err error, forbidden string) error {
	if store.IsCode(err, "42501") {
		return problem(http.StatusForbidden, "forbidden", forbidden)
	}
	return internalError(err)
}

func (s *Server) UpdatePropertyDefinition(ctx context.Context, req api.UpdatePropertyDefinitionRequestObject) (api.UpdatePropertyDefinitionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	d, err := definition(ctx, eid, req.Property)
	if err != nil {
		return nil, err
	}
	was := definitionAPI(d)
	b := req.Body
	arg := db.UpdatePropertyDefinitionParams{EnterpriseID: eid, Name: d.Name, Description: d.Description,
		AllowedValues: d.AllowedValues, Required: d.Required, DefaultValue: d.DefaultValue, EditableBy: d.EditableBy, At: s.now()}
	if b.Description != nil {
		arg.Description = *b.Description
	}
	if b.AllowedValues != nil {
		arg.AllowedValues = *b.AllowedValues
	}
	if b.Required != nil {
		arg.Required = *b.Required
	}
	if b.EditableBy != nil {
		arg.EditableBy = string(*b.EditableBy)
	}
	if b.ClearDefault != nil && *b.ClearDefault {
		if b.DefaultValue != nil {
			return nil, invalid("clear_default", "give a default_value or clear it, not both")
		}
		arg.DefaultValue = nil
	}
	if b.DefaultValue != nil {
		arg.DefaultValue = encodeDefault(*b.DefaultValue)
	}
	var def any
	if len(arg.DefaultValue) > 0 {
		_ = json.Unmarshal(arg.DefaultValue, &def)
	}
	if err := checkDefinition(d.Type, arg.AllowedValues, arg.Required, def); err != nil {
		return nil, err
	}
	var removed []string
	for _, v := range d.AllowedValues {
		if !slices.Contains(arg.AllowedValues, v) {
			removed = append(removed, v)
		}
	}
	if len(removed) > 0 {
		use, err := q(ctx).PropertyInUse(ctx, db.PropertyInUseParams{EnterpriseID: eid, Name: d.Name, Vals: removed})
		if err != nil {
			return nil, internalError(err)
		}
		if use.ByRepos {
			return nil, problem(http.StatusConflict, "in_use", "Some repo still holds a value being removed: "+strings.Join(removed, ", ")+".")
		}
	}
	n, err := q(ctx).UpdatePropertyDefinition(ctx, arg)
	if err != nil {
		return nil, dbWriteErr(err, "Only the enterprise's owners change properties.")
	}
	if n == 0 {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners change properties.")
	}
	d, err = definition(ctx, eid, d.Name)
	if err != nil {
		return nil, err
	}
	out := definitionAPI(d)
	st := stateFrom(ctx)
	st.resource, st.detail = "property:"+d.Name, map[string]any{"property": out, "was": was}
	return api.UpdatePropertyDefinition200JSONResponse(out), nil
}

func (s *Server) DeletePropertyDefinition(ctx context.Context, req api.DeletePropertyDefinitionRequestObject) (api.DeletePropertyDefinitionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if _, err := definition(ctx, eid, req.Property); err != nil {
		return nil, err
	}
	use, err := q(ctx).PropertyInUse(ctx, db.PropertyInUseParams{EnterpriseID: eid, Name: req.Property, Vals: []string{}})
	if err != nil {
		return nil, internalError(err)
	}
	if use.ByRulesets {
		return nil, problem(http.StatusConflict, "in_use", "A ruleset selects on this property: change the ruleset first.")
	}
	n, err := q(ctx).DeletePropertyDefinition(ctx, db.DeletePropertyDefinitionParams{EnterpriseID: eid, Name: req.Property})
	if err != nil {
		return nil, dbWriteErr(err, "Only the enterprise's owners delete properties.")
	}
	if n == 0 {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners delete properties.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "property:"+req.Property, map[string]any{"name": req.Property}
	return api.DeletePropertyDefinition204Response{}, nil
}

// effective is a repo's values with the defaults filled in, as JSON.
func effective(defs []db.PropertyDefinition, stored []byte) map[string]json.RawMessage {
	set := map[string]json.RawMessage{}
	_ = json.Unmarshal(stored, &set)
	out := map[string]json.RawMessage{}
	for _, d := range defs {
		if v, ok := set[d.Name]; ok {
			out[d.Name] = v
		} else if len(d.DefaultValue) > 0 {
			out[d.Name] = d.DefaultValue
		}
	}
	return out
}

func propertiesAPI(vals map[string]json.RawMessage) (api.Properties, error) {
	raw, _ := json.Marshal(vals)
	out := api.Properties{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, internalError(err)
	}
	return out, nil
}

func (s *Server) repoProperties(ctx context.Context, r *repoRow) (map[string]json.RawMessage, []db.PropertyDefinition, error) {
	defs, err := definitions(ctx, uuid.MustParse(r.Enterprise), nil)
	if err != nil {
		return nil, nil, err
	}
	stored, err := q(ctx).RepoProperties(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return nil, nil, internalError(err)
	}
	return effective(defs, stored), defs, nil
}

func (s *Server) GetProperties(ctx context.Context, _ api.GetPropertiesRequestObject) (api.GetPropertiesResponseObject, error) {
	vals, _, err := s.repoProperties(ctx, s.repoFrom(ctx))
	if err != nil {
		return nil, err
	}
	out, err := propertiesAPI(vals)
	if err != nil {
		return nil, err
	}
	return api.GetProperties200JSONResponse(out), nil
}

func propertyProblem(msg string) *Problem {
	field, _, _ := strings.Cut(msg, ":")
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: msg,
		Errors: []FieldError{{Field: field, Message: msg}}}
}

// ReplaceProperties sets the repo's values of the properties its admins
// may set: those left out go back to their defaults. Properties only the
// enterprise sets may be sent back unchanged, as getProperties gave them.
func (s *Server) ReplaceProperties(ctx context.Context, req api.ReplacePropertiesRequestObject) (api.ReplacePropertiesResponseObject, error) {
	r := s.repoFrom(ctx)
	cur, defs, err := s.repoProperties(ctx, r)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(req.Body)
	body := map[string]json.RawMessage{}
	_ = json.Unmarshal(raw, &body)
	vals := map[string]json.RawMessage{}
	for _, d := range defs {
		v, given := body[d.Name]
		switch {
		case d.EditableBy != "repo_admins":
			if given && !sameJSON(v, cur[d.Name]) {
				vals[d.Name] = v // refused below, naming it
			}
		case given:
			vals[d.Name] = v
		default:
			vals[d.Name] = json.RawMessage("null")
		}
		delete(body, d.Name)
	}
	for k, v := range body {
		vals[k] = v // undefined: refused below
	}
	if err := s.setProperties(ctx, uuid.MustParse(r.ID), vals, false); err != nil {
		return nil, err
	}
	now, _, err := s.repoProperties(ctx, r)
	if err != nil {
		return nil, err
	}
	out, err := propertiesAPI(now)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.detail = map[string]any{"properties": now, "was": cur}
	return api.ReplaceProperties200JSONResponse(out), nil
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ea, _ := json.Marshal(x)
	eb, _ := json.Marshal(y)
	return bytes.Equal(ea, eb)
}

func (s *Server) setProperties(ctx context.Context, rid uuid.UUID, vals map[string]json.RawMessage, byEnterprise bool) error {
	raw, _ := json.Marshal(vals)
	p, err := q(ctx).SetRepoProperties(ctx, db.SetRepoPropertiesParams{ID: rid, Vals: raw, ByEnterprise: byEnterprise, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	switch p {
	case "":
		return nil
	case "forbidden":
		return problem(http.StatusForbidden, "forbidden", "You may not set this repo's properties.")
	}
	if strings.Contains(p, "only the enterprise") {
		f, _, _ := strings.Cut(p, ":")
		return &Problem{Status: 403, Code: "forbidden", Title: "Forbidden", Detail: p, Errors: []FieldError{{Field: f, Message: p}}}
	}
	return propertyProblem(p)
}

func (s *Server) SetEnterpriseRepoProperties(ctx context.Context, req api.SetEnterpriseRepoPropertiesRequestObject) (api.SetEnterpriseRepoPropertiesResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(req.Body.Properties)
	vals := map[string]json.RawMessage{}
	_ = json.Unmarshal(raw, &vals)
	if len(vals) == 0 {
		return nil, invalid("properties", "set at least one property")
	}
	seen := map[uuid.UUID]bool{}
	for _, full := range req.Body.Repositories {
		org, name, _ := strings.Cut(full, "/")
		id, err := q(ctx).EnterpriseRepo(ctx, db.EnterpriseRepoParams{EnterpriseID: eid, Org: org, Repo: name})
		if err != nil {
			return nil, internalError(err)
		}
		if id == uuid.Nil {
			return nil, problem(http.StatusNotFound, "not_found", fmt.Sprintf("The enterprise has no repo %s.", full))
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := s.setProperties(ctx, id, vals, true); err != nil {
			return nil, err
		}
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"repositories": req.Body.Repositories, "properties": vals}
	return api.SetEnterpriseRepoProperties204Response{}, nil
}
