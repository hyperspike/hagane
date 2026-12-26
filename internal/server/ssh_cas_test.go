package server_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func caKey(t *testing.T) (string, string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := ssh.NewPublicKey(pub)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), ssh.FingerprintSHA256(k)
}

func TestEnterpriseSSHCAs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	key, fp := caKey(t)

	for what, b := range map[string]client.AddSSHCertificateAuthority{
		"no name":     {Name: " ", Key: key},
		"not a key":   {Name: "x", Key: "ssh-ed25519 nope"},
		"two keys":    {Name: "x", Key: key + "\n" + key},
		"no such org": {Name: "x", Key: key, Orgs: &[]string{"globex"}},
	} {
		r, err := alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", b)
		want(t, what, r, err, 400)
	}
	r, err := h.as(fixture.TokenBob).AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "x", Key: key})
	want(t, "bob trusts one", r, err, 403)

	r, err = alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "Vault", Key: key + " ca@vault",
		Orgs: &[]string{"ACME", "acme"}})
	want(t, "trust", r, err, 201)
	ca := r.JSON201
	if ca.Name != "Vault" || ca.Fingerprint != fp || !ca.Registered || ca.CreatedBy != "alice" || len(ca.Orgs) != 1 || ca.Orgs[0] != "acme" ||
		ca.RemovedAt != nil {
		t.Fatalf("ca %+v", ca)
	}
	r, err = alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "again", Key: key})
	want(t, "the same key again", r, err, 409)

	l, err := alice.ListEnterpriseSSHCertificateAuthoritiesWithResponse(ctx, "acme")
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Id != ca.Id {
		t.Fatalf("list %+v", l.JSON200.Items)
	}
	l, err = h.as(fixture.TokenBob).ListEnterpriseSSHCertificateAuthoritiesWithResponse(ctx, "acme")
	want(t, "bob lists", l, err, 403)

	// What authz asks: the CA vouches for alice on acme's repos, not for an
	// agent, not with another CA, not outside its orgs.
	check := func(fp string, principal, repo int64) string {
		t.Helper()
		var why string
		if err := h.srv.DB.App.QueryRow(ctx, `SELECT hagane_gitdb_ssh_cert($1, $2, $3)`, fp, principal, repo).Scan(&why); err != nil {
			t.Fatal(err)
		}
		return why
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 9001 WHERE id = $1;`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 9002 WHERE id = $1`, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	widgets := int64(9100)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET gitdb_id = $1 WHERE name = 'widgets'`, widgets); err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		fp        string
		principal int64
		want      string
	}{
		"alice":      {fp, 9001, ""},
		"an agent":   {fp, 9002, "not_user"},
		"nobody":     {fp, 9999, "not_user"},
		"another CA": {"SHA256:other", 9001, "unknown_ca"},
	} {
		if got := check(c.fp, c.principal, widgets); got != c.want {
			t.Errorf("%s: %q, want %q", what, got, c.want)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES (gen_random_uuid(), $1, 'labs', 'Labs', 'labs')`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	key2, fp2 := caKey(t)
	r, err = alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "Labs", Key: key2, Orgs: &[]string{"labs"}})
	want(t, "trust a labs CA", r, err, 201)
	if got := check(fp2, 9001, widgets); got != "other_org" {
		t.Errorf("a labs CA on widgets: %q", got)
	}

	// Removed: gone from authz at once, disabled in gitdb, and final.
	d, err := alice.RemoveEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", ca.Id)
	want(t, "remove", d, err, 204)
	if got := check(fp, 9001, widgets); got != "unknown_ca" {
		t.Errorf("a removed CA: %q", got)
	}
	d, err = alice.RemoveEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", ca.Id)
	want(t, "remove again", d, err, 404)
	r, err = alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "back", Key: key})
	want(t, "a removed CA again", r, err, 409)
	l, _ = alice.ListEnterpriseSSHCertificateAuthoritiesWithResponse(ctx, "acme")
	if len(l.JSON200.Items) != 2 || l.JSON200.Items[1].Id != ca.Id || l.JSON200.Items[1].RemovedAt == nil {
		t.Fatalf("list %+v", l.JSON200.Items)
	}
	var audited int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event LIKE 'enterprise.sshca.%'`).Scan(&audited); err != nil || audited != 3 {
		t.Fatalf("audited %d (%v)", audited, err)
	}
}
