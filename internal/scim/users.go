package scim

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/store/db"
)

type email struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
	Display string `json:"display,omitempty"`
}

// nameKeys are the name sub-attributes Hagane keeps.
var nameKeys = map[string]string{"formatted": "formatted", "familyname": "familyName", "givenname": "givenName",
	"middlename": "middleName", "honorificprefix": "honorificPrefix", "honorificsuffix": "honorificSuffix"}

type userResource struct {
	Schemas     []string          `json:"schemas"`
	ID          string            `json:"id"`
	ExternalID  string            `json:"externalId,omitempty"`
	UserName    string            `json:"userName"`
	Name        map[string]string `json:"name,omitempty"`
	DisplayName string            `json:"displayName,omitempty"`
	Emails      []email           `json:"emails,omitempty"`
	Active      bool              `json:"active"`
	Hagane      struct {
		Login string `json:"login"`
	} `json:"urn:hagane:params:scim:schemas:extension:2.0:User"`
	Meta meta `json:"meta"`
}

func (h *Handler) user(u db.SCIMUsersRow) userResource {
	out := userResource{Schemas: []string{schemaUser, schemaHagane}, ID: u.ID.String(), ExternalID: u.ExternalID,
		UserName: u.UserName, DisplayName: u.DisplayName, Active: u.Active,
		Meta: h.meta("User", u.ID.String(), u.Version, u.CreatedAt, u.UpdatedAt)}
	_ = json.Unmarshal(u.Name, &out.Name)
	_ = json.Unmarshal(u.Emails, &out.Emails)
	if len(out.Name) == 0 {
		out.Name = nil
	}
	out.Hagane.Login = u.Login
	return out
}

// userAttrs are a user's writable attributes.
type userAttrs struct {
	userName, externalID, displayName string
	name                              map[string]string
	emails                            []email
	active                            bool
}

func attrsOf(u db.SCIMUsersRow) userAttrs {
	a := userAttrs{userName: u.UserName, externalID: u.ExternalID, displayName: u.DisplayName, active: u.Active,
		name: map[string]string{}}
	_ = json.Unmarshal(u.Name, &a.name)
	_ = json.Unmarshal(u.Emails, &a.emails)
	return a
}

// userIn is a POST or PUT body.
type userIn struct {
	UserName    string            `json:"userName"`
	ExternalID  string            `json:"externalId"`
	Name        map[string]string `json:"name"`
	DisplayName string            `json:"displayName"`
	Emails      []email           `json:"emails"`
	Active      *flexBool         `json:"active"`
}

func (in userIn) attrs() userAttrs {
	a := userAttrs{userName: strings.TrimSpace(in.UserName), externalID: in.ExternalID, displayName: in.DisplayName,
		name: map[string]string{}, emails: in.Emails, active: in.Active == nil || bool(*in.Active)}
	for k, v := range in.Name {
		if key, ok := nameKeys[strings.ToLower(k)]; ok && v != "" {
			a.name[key] = v
		}
	}
	return a
}

// display is the display name, or one made from the name.
func (a userAttrs) display() string {
	if a.displayName != "" {
		return a.displayName
	}
	if f := a.name["formatted"]; f != "" {
		return f
	}
	return strings.TrimSpace(a.name["givenName"] + " " + a.name["familyName"])
}

func (a userAttrs) json() (name, emails []byte) {
	name, _ = json.Marshal(a.name)
	if a.emails == nil {
		a.emails = []email{}
	}
	emails, _ = json.Marshal(a.emails)
	return name, emails
}

// loginFor is the Hagane login for a userName: itself, or for an email
// address its part before "@". The store refuses one gitdb's rules don't
// allow.
func loginFor(userName string) string {
	if local, _, ok := strings.Cut(userName, "@"); ok {
		return local
	}
	return userName
}

const noExternalID = "externalId is required: the IdP's immutable id for the person (Entra: objectId; Okta: the user's id), which its ID tokens carry as the subject."

// --- handlers ---

func (h *Handler) loadUser(ctx context.Context, p idp, id uuid.UUID) (db.SCIMUsersRow, bool, error) {
	rows, err := h.q.SCIMUsers(ctx, db.SCIMUsersParams{Provider: p.id, Attr: "id", Val: id.String(), Off: 0, Lim: 1})
	if err != nil || len(rows) == 0 {
		return db.SCIMUsersRow{}, false, err
	}
	return rows[0], true, nil
}

func (h *Handler) listUsers(w http.ResponseWriter, r *http.Request, p idp) {
	attr, val, err := filter(r, "username", "externalid", "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidFilter", err.Error())
		return
	}
	pg := pageOf(r)
	total, err := h.q.SCIMUsersCount(r.Context(), db.SCIMUsersCountParams{Provider: p.id, Attr: attr, Val: val})
	if err != nil {
		internal(w, err)
		return
	}
	out := listResponse{Schemas: []string{schemaList}, TotalResults: total, StartIndex: pg.start, Resources: []any{}}
	if pg.count > 0 {
		rows, err := h.q.SCIMUsers(r.Context(), db.SCIMUsersParams{Provider: p.id, Attr: attr, Val: val,
			Off: int32(pg.start - 1), Lim: int32(pg.count)}) // #nosec G115 -- pageOf caps start at MaxInt32 and count at maxCount
		if err != nil {
			internal(w, err)
			return
		}
		for _, u := range rows {
			out.Resources = append(out.Resources, h.user(u))
		}
	}
	out.ItemsPerPage = len(out.Resources)
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) getUser(w http.ResponseWriter, r *http.Request, p idp) {
	uid, ok := id(w, r, "user")
	if !ok {
		return
	}
	u, found, err := h.loadUser(r.Context(), p, uid)
	switch {
	case err != nil:
		internal(w, err)
	case !found:
		notFound(w, "user")
	default:
		writeJSON(w, http.StatusOK, h.user(u))
	}
}

func (h *Handler) createUser(w http.ResponseWriter, r *http.Request, p idp) {
	var in userIn
	if !decode(w, r, &in) {
		return
	}
	a := in.attrs()
	if a.userName == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", "userName is required.")
		return
	}
	if a.externalID == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", noExternalID)
		return
	}
	name, emails := a.json()
	login := loginFor(a.userName)
	res, err := h.q.SCIMCreateUser(r.Context(), db.SCIMCreateUserParams{Provider: p.id, Login: login,
		UserName: a.userName, ExternalID: a.externalID, DisplayName: a.display(), Name: name, Emails: emails,
		Active: a.active, At: h.now()})
	if err != nil {
		h.fail(w, r, p, login, err)
		return
	}
	switch res.Outcome {
	case "created", "adopted":
	case "exists":
		writeError(w, http.StatusConflict, "uniqueness", "A user with this userName or externalId exists.")
		return
	case "taken_login":
		writeError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("The Hagane login %q is taken.", login))
		return
	case "no_external_id":
		writeError(w, http.StatusBadRequest, "invalidValue", noExternalID)
		return
	case "invalid_login":
		writeError(w, http.StatusBadRequest, "invalidValue",
			fmt.Sprintf("%q can't be a Hagane login: letters, digits, '.', '_' and '-', starting with a letter or digit.", login))
		return
	default:
		internal(w, fmt.Errorf("scim: create user: outcome %q", res.Outcome))
		return
	}
	u, ok := h.afterWrite(w, r, p, res.PrincipalID, "")
	if !ok {
		return
	}
	w.Header().Set("Location", u.Meta.Location)
	writeJSON(w, http.StatusCreated, u)
}

func (h *Handler) replaceUser(w http.ResponseWriter, r *http.Request, p idp) {
	uid, ok := id(w, r, "user")
	if !ok {
		return
	}
	var in userIn
	if !decode(w, r, &in) {
		return
	}
	a := in.attrs()
	if a.userName == "" {
		writeError(w, http.StatusBadRequest, "invalidValue", "userName is required.")
		return
	}
	h.writeUser(w, r, p, uid, 0, a)
}

func (h *Handler) patchUser(w http.ResponseWriter, r *http.Request, p idp) {
	uid, ok := id(w, r, "user")
	if !ok {
		return
	}
	req, ok := decodePatch(w, r)
	if !ok {
		return
	}
	for range staleRetries {
		u, found, err := h.loadUser(r.Context(), p, uid)
		if err != nil {
			internal(w, err)
			return
		}
		if !found {
			notFound(w, "user")
			return
		}
		a := attrsOf(u)
		for _, op := range req.Operations {
			if err := applyUserOp(&a, op); err != nil {
				writeError(w, http.StatusBadRequest, "invalidValue", err.Error())
				return
			}
		}
		if a.userName == "" {
			writeError(w, http.StatusBadRequest, "invalidValue", "userName is required.")
			return
		}
		if h.writeUser(w, r, p, uid, u.Version, a) {
			return
		}
	}
	writeError(w, http.StatusConflict, "", "The user kept changing; try again.")
}

// writeUser replaces the user's attributes and answers, unless the user
// changed since version (non-zero), when it answers nothing and returns
// false.
func (h *Handler) writeUser(w http.ResponseWriter, r *http.Request, p idp, uid uuid.UUID, version int64, a userAttrs) bool {
	name, emails := a.json()
	res, err := h.q.SCIMReplaceUser(r.Context(), db.SCIMReplaceUserParams{Provider: p.id, ID: uid, Version: version,
		UserName: a.userName, ExternalID: a.externalID, DisplayName: a.display(), Name: name, Emails: emails,
		Active: a.active, At: h.now()})
	if err != nil {
		h.fail(w, r, p, a.userName, err)
		return true
	}
	switch res.Outcome {
	case "updated":
	case "stale":
		return false
	case "not_found":
		notFound(w, "user")
		return true
	case "exists":
		writeError(w, http.StatusConflict, "uniqueness", "Another user has this userName or externalId.")
		return true
	case "no_external_id":
		writeError(w, http.StatusBadRequest, "invalidValue", noExternalID)
		return true
	default:
		internal(w, fmt.Errorf("scim: replace user: outcome %q", res.Outcome))
		return true
	}
	if u, ok := h.afterWrite(w, r, p, uid, res.Change); ok {
		writeJSON(w, http.StatusOK, u)
	}
	return true
}

func (h *Handler) deleteUser(w http.ResponseWriter, r *http.Request, p idp) {
	uid, ok := id(w, r, "user")
	if !ok {
		return
	}
	deleted, err := h.q.SCIMDeleteUser(r.Context(), db.SCIMDeleteUserParams{Provider: p.id, ID: uid, At: h.now()})
	if err != nil {
		internal(w, err)
		return
	}
	if !deleted {
		notFound(w, "user")
		return
	}
	h.unlink(r, uid)
	w.WriteHeader(http.StatusNoContent)
}

// afterWrite brings gitdb in step with a user just written (change is
// set_active's: "", deactivated or reactivated) and returns the resource.
func (h *Handler) afterWrite(w http.ResponseWriter, r *http.Request, p idp, uid uuid.UUID, change string) (userResource, bool) {
	u, found, err := h.loadUser(r.Context(), p, uid)
	if err != nil || !found {
		internal(w, fmt.Errorf("scim: reload user %s: found %v: %w", uid, found, err))
		return userResource{}, false
	}
	if change == "deactivated" {
		h.unlink(r, uid)
	} else if u.Active {
		h.provision(r, p, u)
	}
	return h.user(u), true
}

// gitdbTimeout bounds the gitdb calls a SCIM request makes.
const gitdbTimeout = 10 * time.Second

func (h *Handler) gitdbCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), gitdbTimeout)
}

// provision makes the user's gitdb user and links its subject, where not
// yet done. A failure is logged: Hagane's AuthzProvider is what grants
// access, and hagane sync-gitdb-users retries.
func (h *Handler) provision(r *http.Request, p idp, u db.SCIMUsersRow) {
	if h.opt.Gitdb == nil || (u.GitdbID != 0 && (h.opt.Issuer == "" || u.GitdbIssuer == h.opt.Issuer)) {
		return
	}
	ctx, cancel := h.gitdbCtx(r)
	defer cancel()
	gid, name := u.GitdbID, strings.ToLower(u.Login)
	if gid == 0 {
		var err error
		if gid, name, err = h.opt.Gitdb.ProvisionUser(ctx, u.Login); err != nil {
			slog.Warn("scim: create the gitdb user", "login", u.Login, "err", err)
			return
		}
		if err := h.q.SCIMSetGitdb(ctx, db.SCIMSetGitdbParams{Provider: p.id, ID: u.ID, GitdbID: gid}); err != nil {
			slog.Error("scim: record the gitdb user", "login", u.Login, "err", err)
			return
		}
	}
	if h.opt.Issuer == "" || u.GitdbIssuer == h.opt.Issuer {
		return
	}
	if err := h.opt.Gitdb.LinkIdentity(ctx, name, h.opt.Issuer, u.ID.String()); err != nil {
		slog.Warn("scim: link the gitdb user", "login", u.Login, "err", err)
		return
	}
	if err := h.q.SCIMSetGitdb(ctx, db.SCIMSetGitdbParams{Provider: p.id, ID: u.ID, Issuer: h.opt.Issuer}); err != nil {
		slog.Error("scim: record the gitdb link", "login", u.Login, "err", err)
	}
}

// unlink stops the user's git tokens in gitdb at once. Hagane's
// AuthzProvider refuses the deactivated user anyway; this is the second
// lock.
func (h *Handler) unlink(r *http.Request, uid uuid.UUID) {
	if h.opt.Gitdb == nil || h.opt.Issuer == "" {
		return
	}
	ctx, cancel := h.gitdbCtx(r)
	defer cancel()
	if err := h.opt.Gitdb.UnlinkIdentity(ctx, h.opt.Issuer, uid.String()); err != nil {
		slog.Warn("scim: unlink the gitdb user", "id", uid, "err", err)
	}
}

// --- PATCH ---

const userSchemaPrefix = "urn:ietf:params:scim:schemas:core:2.0:user:"

var emailPath = regexp.MustCompile(`(?i)^emails\[type eq "([^"]*)"\](\.value)?$`)

// applyUserOp applies one PATCH operation. Attributes Hagane doesn't keep
// (title, addresses, the enterprise extension, ...) are ignored, so an IdP
// can send its whole mapping.
func applyUserOp(a *userAttrs, op patchOp) error {
	if op.Path == "" {
		if op.Op == "remove" {
			return fmt.Errorf("remove needs a path")
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(op.Value, &obj); err != nil {
			return fmt.Errorf("%s without a path needs an object value", op.Op)
		}
		for k, v := range obj {
			if err := setUserPath(a, op.Op, k, v); err != nil {
				return err
			}
		}
		return nil
	}
	return setUserPath(a, op.Op, op.Path, op.Value)
}

func setUserPath(a *userAttrs, op, path string, v json.RawMessage) error {
	p := strings.ToLower(path)
	p = strings.TrimPrefix(p, userSchemaPrefix)
	remove := op == "remove"
	str := func() (string, error) {
		if remove {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", fmt.Errorf("%s must be a string", path)
		}
		return s, nil
	}
	switch {
	case p == "active":
		if remove {
			return nil
		}
		var b flexBool
		if err := json.Unmarshal(v, &b); err != nil {
			return fmt.Errorf("active must be a boolean")
		}
		a.active = bool(b)
	case p == "username":
		if remove {
			return fmt.Errorf("userName can't be removed")
		}
		s, err := str()
		if err != nil {
			return err
		}
		a.userName = strings.TrimSpace(s)
	case p == "externalid":
		s, err := str()
		if err != nil {
			return err
		}
		a.externalID = s
	case p == "displayname":
		s, err := str()
		if err != nil {
			return err
		}
		a.displayName = s
	case p == "name":
		if remove {
			a.name = map[string]string{}
			return nil
		}
		var m map[string]string
		if err := json.Unmarshal(v, &m); err != nil {
			return fmt.Errorf("name must be an object of strings")
		}
		if op == "replace" {
			a.name = map[string]string{}
		}
		for k, s := range m {
			if key, ok := nameKeys[strings.ToLower(k)]; ok {
				a.name[key] = s
			}
		}
	case strings.HasPrefix(p, "name."):
		key, ok := nameKeys[strings.TrimPrefix(p, "name.")]
		if !ok {
			return nil
		}
		s, err := str()
		if err != nil {
			return err
		}
		if s == "" {
			delete(a.name, key)
		} else {
			a.name[key] = s
		}
	case p == "emails":
		if remove {
			a.emails = nil
			return nil
		}
		var es []email
		if err := json.Unmarshal(v, &es); err != nil {
			return fmt.Errorf("emails must be a list of emails")
		}
		if op == "replace" {
			a.emails = es
		} else {
			a.emails = append(a.emails, es...)
		}
	case emailPath.MatchString(path):
		typ := emailPath.FindStringSubmatch(path)[1]
		i := -1
		for j, e := range a.emails {
			if strings.EqualFold(e.Type, typ) {
				i = j
				break
			}
		}
		if remove {
			if i >= 0 {
				a.emails = append(a.emails[:i], a.emails[i+1:]...)
			}
			return nil
		}
		s, err := str()
		if err != nil {
			return err
		}
		if i >= 0 {
			a.emails[i].Value = s
		} else {
			a.emails = append(a.emails, email{Value: s, Type: typ, Primary: len(a.emails) == 0})
		}
	}
	return nil
}
