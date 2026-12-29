package authz_test

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
)

// TestInLineGitRead: with repo-fan-out enforcing at two repos an hour,
// gitdb's check of alice's read of a second repo is refused before the
// clone (security-signals.md §4.2, §4.5), and she is frozen.
func TestInLineGitRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sig, _ := signalstest.New(t)
	st := newStackOpts(t, stackOptions{sig: sig})
	g := st.g
	token := g.CreateUser(t, "alice", "acme", "read")
	if _, err := st.db.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "alice"), fixture.Alice); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	for _, name := range []string{"one", "two"} {
		c, err := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if err != nil || c.StatusCode() != 201 {
			t.Fatalf("create %s: %v %s", name, err, c.Body)
		}
	}
	mode := client.SecurityRuleEnforce
	u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "repo-fan-out", nil,
		client.UpdateSecurityRule{Mode: &mode, Thresholds: &[]int{2}})
	if err != nil || u.StatusCode() != 200 {
		t.Fatalf("enforce: %v %s", err, u.Body)
	}
	if _, err := g.LsRemote(t, token, "acme/one"); err != nil {
		t.Fatalf("the first repo: %v", err)
	}
	if _, err := g.LsRemote(t, token, "acme/two"); err == nil {
		t.Fatal("the second repo was read")
	}
	st.srv.FlushInLine()
	var frozen bool
	if err := st.db.Super.QueryRow(ctx, `SELECT frozen_at IS NOT NULL FROM principals WHERE id = $1`, fixture.Alice).Scan(&frozen); err != nil || !frozen {
		t.Fatalf("alice not frozen (%v)", err)
	}
}
