package scim_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/scim"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

const (
	idpAcme  = "99999999-9999-4999-8999-999999999999"
	idpOther = "88888888-8888-4888-8888-888888888888"
	issuer   = "https://hagane.test"
)

// fakeGitdb records what SCIM asks of gitdb.
type fakeGitdb struct {
	mu     sync.Mutex
	nextID int64
	calls  []string
}

func (f *fakeGitdb) ProvisionUser(_ context.Context, login string) (int64, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.calls = append(f.calls, "create "+strings.ToLower(login))
	return f.nextID, strings.ToLower(login), nil
}

func (f *fakeGitdb) LinkIdentity(_ context.Context, user, iss, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "link "+user+" "+subject)
	return nil
}

func (f *fakeGitdb) UnlinkIdentity(_ context.Context, iss, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "unlink "+subject)
	return nil
}

func (f *fakeGitdb) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

type harness struct {
	t          *testing.T
	db         *pgtest.DB
	ts         *httptest.Server
	git        *fakeGitdb
	tok, other string
}

// newHarness is SCIM on the fixture, with an IdP for acme (alice is linked
// to it as sub-alice, bob as sub-bob) and one for the other enterprise.
func newHarness(t *testing.T) *harness {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id) VALUES
		($1, $2, 'acme', 'https://idp.acme.test', 'hagane'), ($3, $4, 'other', 'https://idp.other.test', 'hagane')`,
		idpAcme, fixture.EnterpriseAcme, idpOther, fixture.EnterpriseOther); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id)
		VALUES ($1, 'sub-alice', $2), ($1, 'sub-bob', $3)`, idpAcme, fixture.Alice, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, db: d, git: &fakeGitdb{}}
	var err error
	if h.tok, err = scim.MintToken(ctx, d.Super, "acme", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if h.other, err = scim.MintToken(ctx, d.Super, "other", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.ts = httptest.NewServer(mux)
	t.Cleanup(h.ts.Close)
	scim.New(d.App, scim.Options{BaseURL: h.ts.URL, Gitdb: h.git, Issuer: issuer}).Register(mux)
	return h
}

type resp struct {
	code int
	body map[string]any
	hdr  http.Header
}

func (h *harness) do(tok, method, path string, body any) resp {
	h.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, h.ts.URL+"/scim/v2"+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/scim+json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	out := resp{code: res.StatusCode, hdr: res.Header}
	if res.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(res.Body).Decode(&out.body); err != nil {
			h.t.Fatalf("%s %s: %d, body: %v", method, path, res.StatusCode, err)
		}
	}
	return out
}

func (h *harness) want(r resp, code int, what string) {
	h.t.Helper()
	if r.code != code {
		h.t.Fatalf("%s: %d, want %d: %v", what, r.code, code, r.body)
	}
}

// authenticates says the fixture token still signs its principal in.
func (h *harness) authenticates(secret string) bool {
	h.t.Helper()
	sum := sha256.Sum256([]byte(secret))
	_, err := db.New(h.db.App).Authenticate(ctx, db.AuthenticateParams{SecretHash: sum[:], At: time.Now()})
	if err != nil && !store.NotFound(err) {
		h.t.Fatal(err)
	}
	return err == nil
}

func patch(ops ...map[string]any) map[string]any {
	return map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": ops}
}

func TestAuth(t *testing.T) {
	h := newHarness(t)
	h.want(h.do("", "GET", "/Users", nil), 401, "no token")
	h.want(h.do("nope", "GET", "/Users", nil), 401, "a bad token")
	r := h.do(h.tok, "GET", "/ServiceProviderConfig", nil)
	h.want(r, 200, "service provider config")
	if p, _ := r.body["patch"].(map[string]any); p["supported"] != true {
		t.Errorf("patch: %v", r.body["patch"])
	}
	h.want(h.do(h.tok, "GET", "/ResourceTypes/User", nil), 200, "resource type")
	h.want(h.do(h.tok, "GET", "/Schemas", nil), 200, "schemas")

	// A new token leaves the old one working for a while.
	old := h.tok
	if _, err := scim.MintToken(ctx, h.db.Super, "acme", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.want(h.do(old, "GET", "/Users", nil), 200, "the previous token, within the overlap")
	if _, err := h.db.Super.Exec(ctx, `UPDATE scim_tokens SET expires_at = now() - interval '1 second' WHERE expires_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	h.want(h.do(old, "GET", "/Users", nil), 401, "the previous token, after the overlap")

	// Another holder's token neither retires the IdP's nor is retired by it.
	idp, err := scim.MintToken(ctx, h.db.Super, "acme", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	op, err := scim.MintToken(ctx, h.db.Super, "acme", "forge-operator", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scim.MintToken(ctx, h.db.Super, "acme", "forge-operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Super.Exec(ctx, `UPDATE scim_tokens SET expires_at = now() - interval '1 second' WHERE expires_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	h.want(h.do(idp, "GET", "/Users", nil), 200, "the IdP's token, after the operator's mints")
	h.want(h.do(op, "GET", "/Users", nil), 401, "the operator's first token, after its second")
	if _, err := scim.MintToken(ctx, h.db.Super, "acme", "Not Valid", time.Now()); err == nil {
		t.Error("a holder that isn't a slug was taken")
	}
}

func TestUsers(t *testing.T) {
	h := newHarness(t)
	carla := map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:User"},
		"userName": "carla@acme.test", "externalId": "ext-carla", "active": true,
		"name":   map[string]any{"givenName": "Carla", "familyName": "Ng"},
		"emails": []map[string]any{{"value": "carla@acme.test", "type": "work", "primary": true}}}
	r := h.do(h.tok, "POST", "/Users", carla)
	h.want(r, 201, "create carla")
	id := r.body["id"].(string)
	ext := r.body["urn:hagane:params:scim:schemas:extension:2.0:User"].(map[string]any)
	if ext["login"] != "carla" || r.body["displayName"] != "Carla Ng" || r.hdr.Get("Location") == "" {
		t.Errorf("created: %v, location %q", r.body, r.hdr.Get("Location"))
	}
	if got := h.git.take(); !slices.Equal(got, []string{"create carla", "link carla " + id}) {
		t.Errorf("gitdb on create: %v", got)
	}
	var subj string
	if err := h.db.Super.QueryRow(ctx, `SELECT subject FROM external_identities WHERE principal_id = $1`, id).Scan(&subj); err != nil || subj != "ext-carla" {
		t.Errorf("sign-in link: %q %v", subj, err)
	}
	h.want(h.do(h.tok, "POST", "/Users", carla), 409, "carla again")
	h.want(h.do(h.tok, "POST", "/Users", map[string]any{"userName": "dave@acme.test", "externalId": "ext-dave"}), 409, "a taken login")
	h.want(h.do(h.tok, "POST", "/Users", map[string]any{"userName": "-x@acme.test", "externalId": "ext-x"}), 400, "an invalid login")
	h.want(h.do(h.tok, "POST", "/Users", map[string]any{"externalId": "x"}), 400, "no userName")
	// The sign-in subject is the externalId, never the userName: an IdP can
	// give a userName (an email address) to someone else.
	r = h.do(h.tok, "POST", "/Users", map[string]any{"userName": "fred@acme.test"})
	h.want(r, 400, "no externalId")
	if !strings.Contains(r.body["detail"].(string), "externalId is required") {
		t.Errorf("no externalId: %v", r.body)
	}

	r = h.do(h.tok, "GET", `/Users?filter=userName+eq+%22CARLA@acme.test%22`, nil)
	h.want(r, 200, "filter by userName")
	if r.body["totalResults"] != 1.0 {
		t.Errorf("filter: %v", r.body)
	}
	r = h.do(h.tok, "GET", `/Users?filter=externalId+eq+%22nobody%22`, nil)
	if r.body["totalResults"] != 0.0 || len(r.body["Resources"].([]any)) != 0 {
		t.Errorf("filter, no match: %v", r.body)
	}
	h.want(h.do(h.tok, "GET", `/Users?filter=title+eq+%22x%22`, nil), 400, "an unsupported filter")

	// Entra's PATCH: paths, string booleans, capitalized ops.
	r = h.do(h.tok, "PATCH", "/Users/"+id, patch(
		map[string]any{"op": "Replace", "path": "name.givenName", "value": "Carlotta"},
		map[string]any{"op": "Replace", "path": `emails[type eq "work"].value`, "value": "carlotta@acme.test"},
		map[string]any{"op": "Add", "path": "title", "value": "ignored"}))
	h.want(r, 200, "patch carla")
	name := r.body["name"].(map[string]any)
	emails := r.body["emails"].([]any)
	if name["givenName"] != "Carlotta" || emails[0].(map[string]any)["value"] != "carlotta@acme.test" || len(emails) != 1 {
		t.Errorf("patched: %v", r.body)
	}
	if got := h.git.take(); len(got) != 0 {
		t.Errorf("gitdb on a patch that changes nothing there: %v", got)
	}
	h.want(h.do(h.tok, "PATCH", "/Users/"+id, patch(map[string]any{"op": "remove", "path": "externalId"})),
		400, "remove the externalId")

	// DELETE, then the IdP creates carla again: the same account comes back.
	h.want(h.do(h.tok, "DELETE", "/Users/"+id, nil), 204, "delete carla")
	h.want(h.do(h.tok, "GET", "/Users/"+id, nil), 404, "carla after delete")
	if got := h.git.take(); !slices.Equal(got, []string{"unlink " + id}) {
		t.Errorf("gitdb on delete: %v", got)
	}
	r = h.do(h.tok, "POST", "/Users", carla)
	h.want(r, 201, "carla again, after delete")
	if r.body["id"] != id || r.body["active"] != true {
		t.Errorf("re-created carla: %v, want id %s", r.body, id)
	}
	if got := h.git.take(); !slices.Equal(got, []string{"link carla " + id}) {
		t.Errorf("gitdb on re-create (the gitdb user is kept, linked again): %v", got)
	}

	// Another IdP sees none of it.
	h.want(h.do(h.other, "GET", "/Users/"+id, nil), 404, "carla from the other IdP")
	r = h.do(h.other, "GET", "/Users", nil)
	if r.body["totalResults"] != 0.0 {
		t.Errorf("the other IdP's users: %v", r.body)
	}
}

// TestDeactivate: an existing account is adopted by its sign-in subject;
// deactivating it stops its tokens and its agents at once, and
// reactivating brings the account back but not those tokens.
func TestDeactivate(t *testing.T) {
	h := newHarness(t)
	r := h.do(h.tok, "POST", "/Users", map[string]any{"userName": "bob@acme.test", "externalId": "sub-bob"})
	h.want(r, 201, "adopt bob")
	if r.body["id"] != fixture.Bob {
		t.Fatalf("adopted %v, want bob", r.body["id"])
	}
	h.git.take()
	if !h.authenticates(fixture.TokenBob) || !h.authenticates(fixture.TokenAgentBob) {
		t.Fatal("bob's tokens don't work before")
	}

	r = h.do(h.tok, "PATCH", "/Users/"+fixture.Bob, patch(map[string]any{"op": "Replace", "path": "active", "value": "False"}))
	h.want(r, 200, "deactivate bob")
	if r.body["active"] != false {
		t.Errorf("deactivated: %v", r.body)
	}
	for _, tok := range []string{fixture.TokenBob, fixture.TokenBobReadOnly, fixture.SessionBob, fixture.TokenAgentBob} {
		if h.authenticates(tok) {
			t.Errorf("%s works after deactivation", tok)
		}
	}
	if got := h.git.take(); !slices.Equal(got, []string{"unlink " + fixture.Bob}) {
		t.Errorf("gitdb on deactivate: %v", got)
	}
	var events []string
	rows, err := h.db.Super.Query(ctx, `SELECT event || ':' || coalesce(detail->>'change', '') FROM audit_log
		WHERE resource = 'principal:' || $1 ORDER BY id`, fixture.Bob)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var e string
		_ = rows.Scan(&e)
		events = append(events, e)
	}
	if !slices.Equal(events, []string{"scim.user.created:", "scim.user.updated:deactivated"}) {
		t.Errorf("audit: %v", events)
	}

	// Okta's PATCH: no path, a value object.
	r = h.do(h.tok, "PATCH", "/Users/"+fixture.Bob, patch(map[string]any{"op": "replace", "value": map[string]any{"active": true}}))
	h.want(r, 200, "reactivate bob")
	if r.body["active"] != true {
		t.Errorf("reactivated: %v", r.body)
	}
	if h.authenticates(fixture.TokenBob) || h.authenticates(fixture.TokenAgentBob) {
		t.Error("a token revoked by deactivation works again")
	}
	// Adopting bob made his gitdb user; reactivating links it again.
	if got := h.git.take(); !slices.Equal(got, []string{"link bob " + fixture.Bob}) {
		t.Errorf("gitdb on reactivate: %v", got)
	}
	var deleted *time.Time
	if err := h.db.Super.QueryRow(ctx, `SELECT deleted_at FROM principals WHERE id = $1`, fixture.AgentBob).Scan(&deleted); err != nil || deleted == nil {
		t.Errorf("agent-bob after bob's reactivation: deleted %v %v (agents stay off)", deleted, err)
	}

	// PUT replaces: active omitted is active.
	r = h.do(h.tok, "PUT", "/Users/"+fixture.Bob, map[string]any{"userName": "bob@acme.test", "externalId": "sub-bob", "displayName": "Bob"})
	h.want(r, 200, "put bob")
	if r.body["displayName"] != "Bob" || r.body["active"] != true || r.body["name"] != nil {
		t.Errorf("put: %v", r.body)
	}
	// Alice is linked under sub-alice: bob can't take that subject.
	h.want(h.do(h.tok, "PUT", "/Users/"+fixture.Bob, map[string]any{"userName": "bob@acme.test", "externalId": "sub-alice"}),
		409, "bob takes alice's subject")
}

func TestGroups(t *testing.T) {
	h := newHarness(t)
	var ids []string
	for _, u := range []string{"carla", "erin"} {
		r := h.do(h.tok, "POST", "/Users", map[string]any{"userName": u + "@acme.test", "externalId": "ext-" + u})
		h.want(r, 201, "create "+u)
		ids = append(ids, r.body["id"].(string))
	}
	carla, erin := ids[0], ids[1]

	r := h.do(h.tok, "POST", "/Groups", map[string]any{"displayName": "Engineering", "externalId": "g-eng",
		"members": []map[string]any{{"value": carla}}})
	h.want(r, 201, "create a group")
	gid := r.body["id"].(string)
	h.want(h.do(h.tok, "POST", "/Groups", map[string]any{"displayName": "engineering"}), 409, "a taken group name")
	h.want(h.do(h.tok, "POST", "/Groups", map[string]any{"displayName": "Ops",
		"members": []map[string]any{{"value": fixture.Alice}}}), 400, "a member the IdP didn't provision")

	// Entra adds, then removes by filter; the last word on a member wins.
	h.want(h.do(h.tok, "PATCH", "/Groups/"+gid, patch(
		map[string]any{"op": "Add", "path": "members", "value": []map[string]any{{"value": erin}}},
		map[string]any{"op": "Remove", "path": `members[value eq "` + carla + `"]`},
		map[string]any{"op": "Replace", "path": "displayName", "value": "Eng"})), 204, "patch the group")
	r = h.do(h.tok, "GET", "/Groups/"+gid, nil)
	h.want(r, 200, "get the group")
	ms := r.body["members"].([]any)
	if r.body["displayName"] != "Eng" || len(ms) != 1 || ms[0].(map[string]any)["value"] != erin || ms[0].(map[string]any)["display"] != "erin" {
		t.Errorf("after patch: %v", r.body)
	}
	r = h.do(h.tok, "GET", `/Groups?filter=displayName+eq+%22eng%22&excludedAttributes=members`, nil)
	res := r.body["Resources"].([]any)
	if r.body["totalResults"] != 1.0 || res[0].(map[string]any)["members"] != nil {
		t.Errorf("filtered, without members: %v", r.body)
	}
	// Okta replaces the members whole.
	h.want(h.do(h.tok, "PATCH", "/Groups/"+gid, patch(map[string]any{"op": "replace", "path": "members",
		"value": []map[string]any{{"value": carla}, {"value": erin}}})), 204, "replace members")
	r = h.do(h.tok, "GET", "/Groups/"+gid, nil)
	if len(r.body["members"].([]any)) != 2 {
		t.Errorf("after replace: %v", r.body)
	}
	// Deleting a user takes it out of its groups.
	h.want(h.do(h.tok, "DELETE", "/Users/"+erin, nil), 204, "delete erin")
	r = h.do(h.tok, "GET", "/Groups/"+gid, nil)
	if ms := r.body["members"].([]any); len(ms) != 1 || ms[0].(map[string]any)["value"] != carla {
		t.Errorf("after deleting erin: %v", r.body)
	}
	h.want(h.do(h.other, "GET", "/Groups/"+gid, nil), 404, "the group from the other IdP")
	h.want(h.do(h.tok, "DELETE", "/Groups/"+gid, nil), 204, "delete the group")
	h.want(h.do(h.tok, "GET", "/Groups/"+gid, nil), 404, "the group after delete")
	h.want(h.do(h.tok, "POST", "/Groups", map[string]any{"displayName": "Eng"}), 201, "the name is free again")
}
