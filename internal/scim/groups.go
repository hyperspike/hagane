package scim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

type member struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
	Ref     string `json:"$ref,omitempty"`
}

type groupResource struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	ExternalID  string   `json:"externalId,omitempty"`
	DisplayName string   `json:"displayName"`
	Members     []member `json:"members,omitempty"`
	Meta        meta     `json:"meta"`
}

func (h *Handler) group(g db.SCIMGroupsRow) groupResource {
	out := groupResource{Schemas: []string{schemaGroup}, ID: g.ID.String(), ExternalID: g.ExternalID,
		DisplayName: g.DisplayName, Meta: h.meta("Group", g.ID.String(), g.Version, g.CreatedAt, g.UpdatedAt)}
	_ = json.Unmarshal(g.Members, &out.Members)
	for i := range out.Members {
		out.Members[i].Ref = h.opt.BaseURL + prefix + "/Users/" + out.Members[i].Value
	}
	return out
}

// withMembers says whether to return members: not when
// excludedAttributes names them, or attributes is given without them.
// IdPs ask so for big groups.
func withMembers(r *http.Request) bool {
	has := func(param string) (bool, bool) {
		v := r.URL.Query().Get(param)
		if v == "" {
			return false, false
		}
		for _, a := range strings.Split(v, ",") {
			a = strings.ToLower(strings.TrimSpace(a))
			if a == "members" || strings.HasSuffix(a, ":members") {
				return true, true
			}
		}
		return false, true
	}
	if ex, _ := has("excludedAttributes"); ex {
		return false
	}
	if in, given := has("attributes"); given {
		return in
	}
	return true
}

func memberIDs(ms []member) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(ms))
	for _, m := range ms {
		id, err := uuid.Parse(m.Value)
		if err != nil {
			return nil, fmt.Errorf("member %q isn't a user of this SCIM service", m.Value)
		}
		out = append(out, id)
	}
	return out, nil
}

func (h *Handler) loadGroup(r *http.Request, p idp, gid uuid.UUID, members bool) (db.SCIMGroupsRow, bool, error) {
	rows, err := h.q.SCIMGroups(r.Context(), db.SCIMGroupsParams{Provider: p.id, Attr: "id", Val: gid.String(),
		WithMembers: members, Off: 0, Lim: 1})
	if err != nil || len(rows) == 0 {
		return db.SCIMGroupsRow{}, false, err
	}
	return rows[0], true, nil
}

func (h *Handler) listGroups(w http.ResponseWriter, r *http.Request, p idp) {
	attr, val, err := filter(r, "displayname", "externalid", "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidFilter", err.Error())
		return
	}
	pg := pageOf(r)
	total, err := h.q.SCIMGroupsCount(r.Context(), db.SCIMGroupsCountParams{Provider: p.id, Attr: attr, Val: val})
	if err != nil {
		internal(w, err)
		return
	}
	out := listResponse{Schemas: []string{schemaList}, TotalResults: total, StartIndex: pg.start, Resources: []any{}}
	if pg.count > 0 {
		rows, err := h.q.SCIMGroups(r.Context(), db.SCIMGroupsParams{Provider: p.id, Attr: attr, Val: val,
			WithMembers: withMembers(r), Off: int32(pg.start - 1), Lim: int32(pg.count)}) // #nosec G115 -- pageOf caps start at MaxInt32 and count at maxCount
		if err != nil {
			internal(w, err)
			return
		}
		for _, g := range rows {
			out.Resources = append(out.Resources, h.group(g))
		}
	}
	out.ItemsPerPage = len(out.Resources)
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) getGroup(w http.ResponseWriter, r *http.Request, p idp) {
	gid, ok := id(w, r, "group")
	if !ok {
		return
	}
	g, found, err := h.loadGroup(r, p, gid, withMembers(r))
	switch {
	case err != nil:
		internal(w, err)
	case !found:
		notFound(w, "group")
	default:
		writeJSON(w, http.StatusOK, h.group(g))
	}
}

type groupIn struct {
	DisplayName string   `json:"displayName"`
	ExternalID  string   `json:"externalId"`
	Members     []member `json:"members"`
}

func (h *Handler) createGroup(w http.ResponseWriter, r *http.Request, p idp) {
	var in groupIn
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.DisplayName) == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", "displayName is required.")
		return
	}
	ids, err := memberIDs(in.Members)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	res, err := h.q.SCIMCreateGroup(r.Context(), db.SCIMCreateGroupParams{Provider: p.id, DisplayName: in.DisplayName,
		ExternalID: in.ExternalID, Members: ids, At: h.now()})
	if err != nil {
		internal(w, err)
		return
	}
	if !h.groupOutcome(w, res.Outcome) {
		return
	}
	g, found, err := h.loadGroup(r, p, res.GroupID, true)
	if err != nil || !found {
		internal(w, fmt.Errorf("scim: reload group: found %v: %w", found, err))
		return
	}
	out := h.group(g)
	w.Header().Set("Location", out.Meta.Location)
	writeJSON(w, http.StatusCreated, out)
}

// groupOutcome answers a refused group write and says whether it went
// through.
func (h *Handler) groupOutcome(w http.ResponseWriter, outcome string) bool {
	switch outcome {
	case "created", "updated":
		return true
	case "not_found":
		notFound(w, "group")
	case "exists":
		writeError(w, http.StatusConflict, "uniqueness", "A group with this displayName exists.")
	case "bad_member":
		writeError(w, http.StatusBadRequest, "invalidValue", "Every member must be a user of this SCIM service.")
	default:
		internal(w, fmt.Errorf("scim: group: outcome %q", outcome))
	}
	return false
}

func (h *Handler) replaceGroup(w http.ResponseWriter, r *http.Request, p idp) {
	gid, ok := id(w, r, "group")
	if !ok {
		return
	}
	var in groupIn
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.DisplayName) == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", "displayName is required.")
		return
	}
	ids, err := memberIDs(in.Members)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	c := groupChange{name: &in.DisplayName, ext: &in.ExternalID, set: true, setTo: ids}
	if !h.updateGroup(w, r, p, gid, c) {
		return
	}
	g, found, err := h.loadGroup(r, p, gid, true)
	if err != nil || !found {
		internal(w, fmt.Errorf("scim: reload group: found %v: %w", found, err))
		return
	}
	writeJSON(w, http.StatusOK, h.group(g))
}

// patchGroup answers 204: a group's members can be many, and IdPs don't
// need them back.
func (h *Handler) patchGroup(w http.ResponseWriter, r *http.Request, p idp) {
	gid, ok := id(w, r, "group")
	if !ok {
		return
	}
	req, ok := decodePatch(w, r)
	if !ok {
		return
	}
	var c groupChange
	for _, op := range req.Operations {
		if err := c.apply(op); err != nil {
			writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
	}
	if c.name != nil && strings.TrimSpace(*c.name) == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", "displayName can't be empty.")
		return
	}
	if h.updateGroup(w, r, p, gid, c) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Handler) updateGroup(w http.ResponseWriter, r *http.Request, p idp, gid uuid.UUID, c groupChange) bool {
	outcome, err := h.q.SCIMUpdateGroup(r.Context(), db.SCIMUpdateGroupParams{Provider: p.id, ID: gid,
		DisplayName: c.name, ExternalID: c.ext, SetMembers: c.set, SetTo: nonNil(c.setTo),
		AddMembers: nonNil(c.add), RemoveMembers: nonNil(c.remove), At: h.now()})
	if err != nil {
		internal(w, err)
		return false
	}
	return h.groupOutcome(w, outcome)
}

func (h *Handler) deleteGroup(w http.ResponseWriter, r *http.Request, p idp) {
	gid, ok := id(w, r, "group")
	if !ok {
		return
	}
	deleted, err := h.q.SCIMDeleteGroup(r.Context(), db.SCIMDeleteGroupParams{Provider: p.id, ID: gid, At: h.now()})
	if err != nil {
		internal(w, err)
		return
	}
	if !deleted {
		notFound(w, "group")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func nonNil(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

// groupChange is a PATCH's operations folded into one change: a new name
// and externalId (nil keeps them), then the members set to setTo (when
// set), then add and remove. Folding keeps the operations' order: a later
// operation on a member wins.
type groupChange struct {
	name, ext   *string
	set         bool
	setTo       []uuid.UUID
	add, remove []uuid.UUID
}

func (c *groupChange) addMembers(ids []uuid.UUID) {
	for _, id := range ids {
		if c.set {
			if !slices.Contains(c.setTo, id) {
				c.setTo = append(c.setTo, id)
			}
			continue
		}
		c.remove = slices.DeleteFunc(c.remove, func(x uuid.UUID) bool { return x == id })
		if !slices.Contains(c.add, id) {
			c.add = append(c.add, id)
		}
	}
}

func (c *groupChange) removeMembers(ids []uuid.UUID) {
	for _, id := range ids {
		if c.set {
			c.setTo = slices.DeleteFunc(c.setTo, func(x uuid.UUID) bool { return x == id })
			continue
		}
		c.add = slices.DeleteFunc(c.add, func(x uuid.UUID) bool { return x == id })
		if !slices.Contains(c.remove, id) {
			c.remove = append(c.remove, id)
		}
	}
}

func (c *groupChange) setMembers(ids []uuid.UUID) {
	c.set, c.setTo, c.add, c.remove = true, append([]uuid.UUID{}, ids...), nil, nil
}

const groupSchemaPrefix = "urn:ietf:params:scim:schemas:core:2.0:group:"

var memberPath = regexp.MustCompile(`(?i)^members\[value eq "([^"]*)"\]$`)

func (c *groupChange) apply(op patchOp) error {
	if op.Path == "" {
		if op.Op == "remove" {
			return fmt.Errorf("remove needs a path")
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(op.Value, &obj); err != nil {
			return fmt.Errorf("%s without a path needs an object value", op.Op)
		}
		for k, v := range obj {
			if err := c.applyPath(op.Op, k, v); err != nil {
				return err
			}
		}
		return nil
	}
	return c.applyPath(op.Op, op.Path, op.Value)
}

func (c *groupChange) applyPath(op, path string, v json.RawMessage) error {
	p := strings.TrimPrefix(strings.ToLower(path), groupSchemaPrefix)
	members := func() ([]uuid.UUID, error) {
		var ms []member
		if err := json.Unmarshal(v, &ms); err != nil {
			var one member // some IdPs send a single member
			if json.Unmarshal(v, &one) != nil || one.Value == "" {
				return nil, fmt.Errorf("members must be a list of {\"value\": id}")
			}
			ms = []member{one}
		}
		return memberIDs(ms)
	}
	switch {
	case p == "displayname":
		if op == "remove" {
			return fmt.Errorf("displayName can't be removed")
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return fmt.Errorf("displayName must be a string")
		}
		c.name = &s
	case p == "externalid":
		s := ""
		if op != "remove" {
			if err := json.Unmarshal(v, &s); err != nil {
				return fmt.Errorf("externalId must be a string")
			}
		}
		c.ext = &s
	case p == "members":
		if op == "remove" && (len(v) == 0 || string(v) == "null") {
			c.setMembers(nil)
			return nil
		}
		ids, err := members()
		if err != nil {
			return err
		}
		switch op {
		case "add":
			c.addMembers(ids)
		case "replace":
			c.setMembers(ids)
		default:
			c.removeMembers(ids)
		}
	case memberPath.MatchString(path):
		id, err := uuid.Parse(memberPath.FindStringSubmatch(path)[1])
		if op != "remove" {
			return fmt.Errorf("%s isn't supported on a member filter; use add with path members", op)
		}
		if err == nil {
			c.removeMembers([]uuid.UUID{id})
		}
	case p == "id", p == "schemas", p == "meta":
		// Some IdPs echo these back; they don't change.
	default:
		return fmt.Errorf("can't change %s on a group", path)
	}
	return nil
}
