// Package scim is Hagane's SCIM 2.0 service provider (RFC 7643, 7644): an
// enterprise's identity provider provisions and deprovisions its people
// and groups here, so access is removed at the IdP and not by a sync.
//
//	GET  /scim/v2/ServiceProviderConfig, /ResourceTypes, /Schemas
//	GET  POST              /scim/v2/Users     (filter: userName, externalId or id eq)
//	GET  PUT PATCH DELETE  /scim/v2/Users/{id}
//	GET  POST              /scim/v2/Groups    (filter: displayName, externalId or id eq)
//	GET  PUT PATCH DELETE  /scim/v2/Groups/{id}
//
// Each IdP authenticates with a bearer token of its own (hagane
// scim-token), and sees and changes only the users and groups it
// provisioned. A user is a Hagane principal; its login is the userName, or
// the userName's part before "@". It signs in through the IdP as its
// externalId, which is required: the IdP's immutable id for the person,
// the subject its ID tokens carry in the IdP's subject claim. Never the
// userName, which an IdP may give to someone else.
//
// active false, or a DELETE, deactivates the account at once: it can't
// sign in, its tokens, sessions and agents stop, and gitdb's
// AuthzProvider refuses it. Its gitdb identity is unlinked too.
// Reactivating restores the account but not its old credentials. Creating
// or reactivating a user also makes its gitdb user and links it, when
// Hagane runs on gitdb; a failure there is logged, and hagane
// sync-gitdb-users catches up.
//
// Groups are the enterprise's IdP groups, for teams and org memberships
// to link to. Every change is audited (scim.user.*, scim.group.*) with the
// IdP as the actor.
package scim

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Gitdb provisions SCIM users in gitdb (gitdb.Git does).
type Gitdb interface {
	// ProvisionUser makes login's gitdb user, or finds it, and returns its id
	// and name.
	ProvisionUser(ctx context.Context, login string) (id int64, name string, err error)
	// LinkIdentity links issuer's subject to the gitdb user.
	LinkIdentity(ctx context.Context, user, issuer, subject string) error
	// UnlinkIdentity removes the link; the subject's tokens stop at once.
	UnlinkIdentity(ctx context.Context, issuer, subject string) error
}

// Options configure the service provider.
type Options struct {
	// BaseURL is Hagane's external URL; resources' meta.location is under it.
	BaseURL string
	// Gitdb, when set, provisions users in gitdb as they come and go.
	Gitdb Gitdb
	// Issuer is Hagane's issuer URL as gitdb trusts it, for linking users'
	// subjects (their principal ids). Empty skips linking.
	Issuer string
	// Now is the clock (tests).
	Now func() time.Time
	// Refusing, when set, says whether writes are refused just now
	// (maintenance mode), why, and when to retry: then every request but
	// a read is 503 with Retry-After, which IdPs retry.
	Refusing func() (why string, retry time.Duration, refused bool)
}

// Handler serves /scim/v2.
type Handler struct {
	q   *db.Queries
	opt Options
}

// New returns the service provider on pool (as hagane_app).
func New(pool *pgxpool.Pool, opt Options) *Handler {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	opt.BaseURL = strings.TrimRight(opt.BaseURL, "/")
	return &Handler{q: db.New(pool), opt: opt}
}

const prefix = "/scim/v2"

// Register adds the routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	route := func(pattern string, f func(http.ResponseWriter, *http.Request, idp)) {
		method, path, _ := strings.Cut(pattern, " ")
		next := h.auth(f)
		if method != http.MethodGet && h.opt.Refusing != nil {
			inner := next
			next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if why, retry, refused := h.opt.Refusing(); refused {
					w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
					writeError(w, http.StatusServiceUnavailable, "", why)
					return
				}
				inner.ServeHTTP(w, r)
			})
		}
		mux.Handle(method+" "+prefix+path, next)
	}
	route("GET /ServiceProviderConfig", h.serviceProviderConfig)
	route("GET /ResourceTypes", h.resourceTypes)
	route("GET /ResourceTypes/{name}", h.resourceTypes)
	route("GET /Schemas", h.schemas)
	route("GET /Schemas/{id}", h.schemas)
	route("GET /Users", h.listUsers)
	route("POST /Users", h.createUser)
	route("GET /Users/{id}", h.getUser)
	route("PUT /Users/{id}", h.replaceUser)
	route("PATCH /Users/{id}", h.patchUser)
	route("DELETE /Users/{id}", h.deleteUser)
	route("GET /Groups", h.listGroups)
	route("POST /Groups", h.createGroup)
	route("GET /Groups/{id}", h.getGroup)
	route("PUT /Groups/{id}", h.replaceGroup)
	route("PATCH /Groups/{id}", h.patchGroup)
	route("DELETE /Groups/{id}", h.deleteGroup)
	mux.Handle(prefix+"/", h.auth(func(w http.ResponseWriter, _ *http.Request, _ idp) {
		writeError(w, http.StatusNotFound, "", "No such SCIM endpoint.")
	}))
}

func (h *Handler) now() time.Time { return h.opt.Now().UTC().Truncate(time.Microsecond) }

// idp is the identity provider a request authenticated as.
type idp struct {
	id         uuid.UUID
	enterprise uuid.UUID
	slug       string
}

// maxBody bounds a request body. Big groups are PATCHed, not PUT whole.
const maxBody = 4 << 20

func (h *Handler) auth(f func(http.ResponseWriter, *http.Request, idp)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="scim"`)
			writeError(w, http.StatusUnauthorized, "", "A SCIM bearer token is required.")
			return
		}
		sum := sha256.Sum256([]byte(tok))
		row, err := h.q.SCIMAuthenticate(r.Context(), db.SCIMAuthenticateParams{SecretHash: sum[:], At: h.now()})
		if store.NotFound(err) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="scim", error="invalid_token"`)
			writeError(w, http.StatusUnauthorized, "", "Invalid SCIM token.")
			return
		}
		if err != nil {
			internal(w, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		f(w, r, idp{id: row.ProviderID, enterprise: row.EnterpriseID, slug: row.Slug})
	})
}

// --- responses ---

const (
	mediaType     = "application/scim+json"
	schemaError   = "urn:ietf:params:scim:api:messages:2.0:Error"
	schemaList    = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	schemaPatch   = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	schemaUser    = "urn:ietf:params:scim:schemas:core:2.0:User"
	schemaGroup   = "urn:ietf:params:scim:schemas:core:2.0:Group"
	schemaHagane  = "urn:hagane:params:scim:schemas:extension:2.0:User"
	schemaSPC     = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	schemaResType = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	schemaSchema  = "urn:ietf:params:scim:schemas:core:2.0:Schema"
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", mediaType)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError is a SCIM error (RFC 7644 §3.12). scimType may be empty.
func writeError(w http.ResponseWriter, code int, scimType, detail string) {
	body := map[string]any{"schemas": []string{schemaError}, "status": strconv.Itoa(code), "detail": detail}
	if scimType != "" {
		body["scimType"] = scimType
	}
	writeJSON(w, code, body)
}

// fail answers a failed write to user: the licence refusing them a seat
// is the IdP admin's to see (403, audited), anything else internal.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, p idp, user string, err error) {
	msg, ok := licence.SeatRefused(err)
	if !ok {
		internal(w, err)
		return
	}
	if err := h.q.LicenceSeatRefused(r.Context(), db.LicenceSeatRefusedParams{EnterpriseID: p.enterprise, Login: user,
		Via: "scim", Now: h.now()}); err != nil {
		slog.Error("scim: audit a refused seat", "err", err)
	}
	writeError(w, http.StatusForbidden, "", "Hagane can't add this person: "+msg+". Deactivate someone, or install a licence with more seats.")
}

func internal(w http.ResponseWriter, err error) {
	slog.Error("scim", "err", err)
	writeError(w, http.StatusInternalServerError, "", "Internal error.")
}

func notFound(w http.ResponseWriter, what string) {
	writeError(w, http.StatusNotFound, "", "No such "+what+".")
}

type listResponse struct {
	Schemas      []string `json:"schemas"`
	TotalResults int64    `json:"totalResults"`
	StartIndex   int      `json:"startIndex"`
	ItemsPerPage int      `json:"itemsPerPage"`
	Resources    []any    `json:"Resources"`
}

type meta struct {
	ResourceType string    `json:"resourceType"`
	Created      time.Time `json:"created"`
	LastModified time.Time `json:"lastModified"`
	Location     string    `json:"location"`
	Version      string    `json:"version"`
}

func (h *Handler) meta(kind, id string, version int64, created, modified time.Time) meta {
	return meta{ResourceType: kind, Created: created, LastModified: modified,
		Location: h.opt.BaseURL + prefix + "/" + kind + "s/" + id, Version: `W/"` + strconv.FormatInt(version, 10) + `"`}
}

// --- requests ---

// decode reads a JSON body (application/scim+json or application/json).
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "", "The request body is too large.")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalidSyntax", "The body isn't valid JSON: "+err.Error())
		return false
	}
	return true
}

// page is startIndex (1-based) and count, as RFC 7644 §3.4.2.4 has them.
type page struct{ start, count int }

const (
	defaultCount = 100
	maxCount     = 200
)

func pageOf(r *http.Request) page {
	p := page{start: 1, count: defaultCount}
	if n, err := strconv.Atoi(r.URL.Query().Get("startIndex")); err == nil && n > 1 {
		p.start = min(n, math.MaxInt32) // past the end anyway: an empty page
	}
	if n, err := strconv.Atoi(r.URL.Query().Get("count")); err == nil {
		p.count = min(max(n, 0), maxCount)
	}
	return p
}

// filterRe is the one filter form Hagane takes: attr eq "value", which is
// what IdPs send to find a resource before creating it.
var filterRe = regexp.MustCompile(`(?i)^\s*([a-z][a-z0-9._:-]*)\s+eq\s+("(?:[^"\\]|\\.)*")\s*$`)

// filter parses ?filter= into an attribute (lowercased, schema prefix
// dropped) among allowed and a value. No filter is "", "".
func filter(r *http.Request, allowed ...string) (attr, val string, err error) {
	f := r.URL.Query().Get("filter")
	if f == "" {
		return "", "", nil
	}
	m := filterRe.FindStringSubmatch(f)
	if m == nil {
		return "", "", fmt.Errorf("only filters of the form attribute eq \"value\" are supported")
	}
	attr = strings.ToLower(m[1])
	if i := strings.LastIndex(attr, ":"); i >= 0 {
		attr = attr[i+1:]
	}
	if err := json.Unmarshal([]byte(m[2]), &val); err != nil {
		return "", "", fmt.Errorf("bad filter value")
	}
	for _, a := range allowed {
		if attr == a {
			return attr, val, nil
		}
	}
	return "", "", fmt.Errorf("filtering on %s isn't supported; use one of %s", m[1], strings.Join(allowed, ", "))
}

// id is the {id} path value, or false (and a 404) when it isn't one of ours.
func id(w http.ResponseWriter, r *http.Request, what string) (uuid.UUID, bool) {
	v, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound(w, what)
		return uuid.Nil, false
	}
	return v, true
}

// flexBool takes true, false, "true" or "false" (any case): some IdPs send
// active as a string in PATCH.
type flexBool bool

func (b *flexBool) UnmarshalJSON(p []byte) error {
	var v any
	if err := json.Unmarshal(p, &v); err != nil {
		return err
	}
	switch x := v.(type) {
	case bool:
		*b = flexBool(x)
		return nil
	case string:
		switch strings.ToLower(x) {
		case "true":
			*b = true
			return nil
		case "false":
			*b = false
			return nil
		}
	}
	return fmt.Errorf("not a boolean: %s", p)
}

// patchRequest is a PATCH body (RFC 7644 §3.5.2).
type patchRequest struct {
	Schemas    []string  `json:"schemas"`
	Operations []patchOp `json:"Operations"`
}

type patchOp struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

func decodePatch(w http.ResponseWriter, r *http.Request) (patchRequest, bool) {
	var p patchRequest
	if !decode(w, r, &p) {
		return p, false
	}
	if len(p.Operations) == 0 {
		writeError(w, http.StatusBadRequest, "invalidSyntax", "A PATCH needs Operations.")
		return p, false
	}
	for i := range p.Operations {
		p.Operations[i].Op = strings.ToLower(p.Operations[i].Op)
		switch p.Operations[i].Op {
		case "add", "replace", "remove":
		default:
			writeError(w, http.StatusBadRequest, "invalidSyntax", "Unknown PATCH op "+p.Operations[i].Op+".")
			return p, false
		}
	}
	return p, true
}

// staleRetries is how often a PATCH re-reads and re-applies after another
// write to the same resource got in between.
const staleRetries = 3

// --- discovery (RFC 7643 §5, §6, §7) ---

func (h *Handler) serviceProviderConfig(w http.ResponseWriter, _ *http.Request, _ idp) {
	writeJSON(w, http.StatusOK, map[string]any{
		"schemas":        []string{schemaSPC},
		"patch":          map[string]bool{"supported": true},
		"bulk":           map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":         map[string]any{"supported": true, "maxResults": maxCount},
		"changePassword": map[string]bool{"supported": false},
		"sort":           map[string]bool{"supported": false},
		"etag":           map[string]bool{"supported": false},
		"authenticationSchemes": []map[string]any{{
			"type": "oauthbearertoken", "name": "Bearer token", "primary": true,
			"description": "A SCIM token from hagane scim-token, in the Authorization header.",
		}},
		"meta": map[string]string{"resourceType": "ServiceProviderConfig", "location": h.opt.BaseURL + prefix + "/ServiceProviderConfig"},
	})
}

func (h *Handler) resourceTypes(w http.ResponseWriter, r *http.Request, _ idp) {
	types := []map[string]any{
		{"schemas": []string{schemaResType}, "id": "User", "name": "User", "endpoint": "/Users", "schema": schemaUser,
			"schemaExtensions": []map[string]any{{"schema": schemaHagane, "required": false}},
			"meta":             map[string]string{"resourceType": "ResourceType", "location": h.opt.BaseURL + prefix + "/ResourceTypes/User"}},
		{"schemas": []string{schemaResType}, "id": "Group", "name": "Group", "endpoint": "/Groups", "schema": schemaGroup,
			"meta": map[string]string{"resourceType": "ResourceType", "location": h.opt.BaseURL + prefix + "/ResourceTypes/Group"}},
	}
	if name := r.PathValue("name"); name != "" {
		for _, t := range types {
			if t["id"] == name {
				writeJSON(w, http.StatusOK, t)
				return
			}
		}
		notFound(w, "resource type")
		return
	}
	writeJSON(w, http.StatusOK, list(types))
}

func attr(name, typ string, extra map[string]any) map[string]any {
	a := map[string]any{"name": name, "type": typ, "multiValued": false, "required": false, "caseExact": false,
		"mutability": "readWrite", "returned": "default", "uniqueness": "none"}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

func (h *Handler) schemas(w http.ResponseWriter, r *http.Request, _ idp) {
	str := func(n string) map[string]any { return attr(n, "string", nil) }
	all := []map[string]any{
		{"id": schemaUser, "name": "User", "description": "A person Hagane provisions from the IdP.", "attributes": []any{
			attr("userName", "string", map[string]any{"required": true, "uniqueness": "server"}),
			attr("name", "complex", map[string]any{"subAttributes": []any{str("formatted"), str("familyName"),
				str("givenName"), str("middleName"), str("honorificPrefix"), str("honorificSuffix")}}),
			str("displayName"),
			attr("emails", "complex", map[string]any{"multiValued": true, "subAttributes": []any{str("value"),
				str("type"), str("display"), attr("primary", "boolean", nil)}}),
			attr("active", "boolean", nil),
		}},
		{"id": schemaGroup, "name": "Group", "description": "An IdP group in the enterprise.", "attributes": []any{
			attr("displayName", "string", map[string]any{"required": true, "uniqueness": "server"}),
			attr("members", "complex", map[string]any{"multiValued": true, "subAttributes": []any{
				attr("value", "string", map[string]any{"mutability": "immutable"}),
				attr("display", "string", map[string]any{"mutability": "readOnly"})}}),
		}},
		{"id": schemaHagane, "name": "HaganeUser", "description": "What Hagane made of the user.", "attributes": []any{
			attr("login", "string", map[string]any{"mutability": "readOnly", "uniqueness": "global"}),
		}},
	}
	for _, s := range all {
		s["schemas"] = []string{schemaSchema}
		s["meta"] = map[string]string{"resourceType": "Schema", "location": h.opt.BaseURL + prefix + "/Schemas/" + s["id"].(string)}
	}
	if want := r.PathValue("id"); want != "" {
		for _, s := range all {
			if s["id"] == want {
				writeJSON(w, http.StatusOK, s)
				return
			}
		}
		notFound(w, "schema")
		return
	}
	writeJSON(w, http.StatusOK, list(all))
}

func list[T any](items []T) listResponse {
	out := listResponse{Schemas: []string{schemaList}, TotalResults: int64(len(items)), StartIndex: 1,
		ItemsPerPage: len(items), Resources: make([]any, 0, len(items))}
	for _, i := range items {
		out.Resources = append(out.Resources, i)
	}
	return out
}
