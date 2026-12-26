package authz_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/gitdb/gitdbtest"
	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// testCA is an SSH user-certificate authority.
type testCA struct {
	t      *testing.T
	signer ssh.Signer
	public string
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{t: t, signer: s, public: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))}
}

var certSerial uint64

// certify writes a certificate for key's public key, for principals, and
// returns an sshKey that presents it.
func (ca *testCA) certify(key sshKey, opts map[string]string, principals ...string) sshKey {
	ca.t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.public))
	if err != nil {
		ca.t.Fatal(err)
	}
	certSerial++
	c := &ssh.Certificate{Key: pub, Serial: certSerial, CertType: ssh.UserCert, KeyId: "test", ValidPrincipals: principals,
		ValidAfter: uint64(time.Now().Add(-time.Minute).Unix()), ValidBefore: uint64(time.Now().Add(time.Hour).Unix()),
		Permissions: ssh.Permissions{CriticalOptions: opts, Extensions: map[string]string{"permit-pty": ""}}}
	if err := c.SignCert(rand.Reader, ca.signer); err != nil {
		ca.t.Fatal(err)
	}
	f := filepath.Join(ca.t.TempDir(), "id-cert.pub")
	if err := os.WriteFile(f, ssh.MarshalAuthorizedKey(c), 0o600); err != nil {
		ca.t.Fatal(err)
	}
	return sshKey{file: key.file, public: key.public, cert: f}
}

// certGit runs git ls-remote url over SSH with key's certificate.
func certLsRemote(t *testing.T, key sshKey, url string) error {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "-c", "core.sshCommand="+gitdbtest.SSHCommand(key.file)+" -o CertificateFile="+key.cert+
		" -o IdentitiesOnly=yes", "ls-remote", url)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return &lsErr{err: err, out: string(out)}
	}
	return nil
}

type lsErr struct {
	err error
	out string
}

func (e *lsErr) Error() string { return e.err.Error() + ": " + e.out }

// TestSSHCertificatesOverGit: a CA the enterprise trusts logs its
// certificates' people in, as themselves; not bots or agents, not past
// the orgs it's limited to, and not once it's removed.
func TestSSHCertificatesOverGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
	}
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
	g, su := st.g, st.db.Super
	for login, id := range map[string]string{"alice": fixture.Alice, "bob": fixture.Bob, "agent-bob": fixture.AgentBob} {
		g.CreateUser(t, login, "acme", "read")
		if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, login), id); err != nil {
			t.Fatal(err)
		}
	}
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	url := g.SSHURL() + "/acme/gadgets.git"
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })

	// Before the enterprise trusts it, the CA's certificates do nothing.
	ca := newTestCA(t)
	key := newSSHKey(t)
	if err := certLsRemote(t, ca.certify(key, nil, "alice"), url); err == nil {
		t.Fatal("an untrusted CA's certificate logged in")
	}
	r, err := alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "Vault", Key: ca.public})
	if err != nil || r.StatusCode() != 201 || !r.JSON201.Registered {
		t.Fatalf("trust: %v %d %s", err, r.StatusCode(), r.Body)
	}

	// A person, as themselves: alice reads; bob, with no role on the repo, doesn't.
	if err := certLsRemote(t, ca.certify(key, nil, "alice"), url); err != nil {
		t.Fatalf("alice's certificate: %v", err)
	}
	if err := certLsRemote(t, ca.certify(key, nil, "bob"), url); err == nil {
		t.Fatal("bob's certificate read a repo bob can't")
	}
	// Not an agent, though gitdb has it as a user.
	if err := certLsRemote(t, ca.certify(key, nil, "agent-bob"), url); err == nil {
		t.Fatal("an agent's certificate logged in")
	}
	// gitdb refuses force-command.
	if err := certLsRemote(t, ca.certify(key, map[string]string{"force-command": "/bin/true"}, "alice"), url); err == nil {
		t.Fatal("a force-command certificate logged in")
	}

	// A CA limited to another org doesn't reach acme's repos.
	other := newTestCA(t)
	if _, err := su.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES (gen_random_uuid(), $1, 'acme-labs', 'Labs', 'acme-labs')`,
		fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	r2, _ := alice.AddEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", client.AddSSHCertificateAuthority{Name: "Labs",
		Key: other.public, Orgs: &[]string{"acme-labs"}})
	if r2.StatusCode() != 201 {
		t.Fatalf("trust the labs CA: %d %s", r2.StatusCode(), r2.Body)
	}
	if err := certLsRemote(t, other.certify(key, nil, "alice"), url); err == nil { // gitdb shows a refused read as not found
		t.Fatalf("a CA limited to another org: %v", err)
	}

	// Removed, it stops, as gitdb drops its cached answers.
	if d, _ := alice.RemoveEnterpriseSSHCertificateAuthorityWithResponse(ctx, "acme", r.JSON201.Id); d.StatusCode() != 204 {
		t.Fatalf("remove: %d %s", d.StatusCode(), d.Body)
	}
	alicesCert := ca.certify(key, nil, "alice")
	waitFor(t, "the removed CA to stop", func() bool { return certLsRemote(t, alicesCert, url) != nil })
}
