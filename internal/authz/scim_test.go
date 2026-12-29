package authz_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/scim"
	"github.com/hyperspike/hagane/internal/server"
)

// TestSCIMDeprovision: on real gitdb, SCIM provisioning makes and links the
// user's gitdb identity (no sync), so Hagane's git tokens work for it; and
// deactivating the user stops a git token already issued, at once.
func TestSCIMDeprovision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience, "--user-tokens")
	const idp = "99999999-9999-4999-8999-999999999999"
	if _, err := st.db.Super.Exec(ctx, `INSERT INTO identity_providers (id, enterprise_id, slug, issuer, client_id)
		VALUES ($1, $2, 'acme', 'https://idp.acme.test', 'hagane')`, idp, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Super.Exec(ctx, `INSERT INTO external_identities (provider_id, subject, principal_id)
		VALUES ($1, 'sub-alice', $2)`, idp, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	tok, err := scim.MintToken(ctx, st.db.Super, "acme", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	scim.New(st.db.App, scim.Options{BaseURL: ts.URL, Gitdb: st.git, Issuer: st.ts.URL}).Register(mux)
	call := func(method, path string, body any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, ts.URL+"/scim/v2"+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}

	if code := call("POST", "/Users", map[string]any{"userName": "alice@acme.test", "externalId": "sub-alice"}); code != 201 {
		t.Fatalf("provision alice: %d", code)
	}
	alice := st.client(t, fixture.TokenAlice)
	if c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)}); c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	ten := 600
	gt, err := alice.CreateGitTokenWithResponse(ctx, client.CreateGitTokenJSONRequestBody{TtlSeconds: &ten})
	if err != nil || gt.JSON201 == nil {
		t.Fatalf("git token (alice is in gitdb only through SCIM): %v %d %s", err, gt.StatusCode(), gt.Body)
	}
	git := gt.JSON201.Token
	if _, err := st.g.PushAs(t, git, "acme/gadgets", "main", map[string]string{"a": "1\n"}); err != nil {
		t.Fatalf("push before deprovisioning: %v", err)
	}

	if code := call("PATCH", "/Users/"+fixture.Alice, map[string]any{
		"schemas":    []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"},
		"Operations": []map[string]any{{"op": "replace", "path": "active", "value": false}}}); code != 200 {
		t.Fatalf("deactivate alice: %d", code)
	}
	if _, err := st.g.PushAs(t, git, "acme/gadgets", "main", map[string]string{"a": "2\n"}); err == nil {
		t.Error("a push with alice's git token after deprovisioning")
	}
	if _, err := st.g.LsRemote(t, git, "acme/gadgets"); err == nil {
		t.Error("a fetch with alice's git token after deprovisioning")
	}
	if r, err := alice.GetRepositoryWithResponse(ctx, "acme", "gadgets"); err != nil || r.StatusCode() != 401 {
		t.Errorf("alice's Hagane token after deprovisioning: %v %d", err, r.StatusCode())
	}
}
