package authz_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/authz"
	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/detect/counter"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
)

// callCounter is the process's own counts, counting the calls made.
type callCounter struct {
	c     *counter.Memory
	calls atomic.Int64
}

func (c *callCounter) Add(ctx context.Context, at time.Time, cs []detect.Count) ([]detect.Counted, error) {
	c.calls.Add(1)
	return c.c.Add(ctx, at, cs)
}

// cloneAs clones url into a new directory, and says how it went.
func cloneAs(t *testing.T, url string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", "-c", "credential.helper=", "-c", "protocol.version=2", "clone", "-q", url, t.TempDir())
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestInLineGit runs gitdb under the provider with in-line rules
// (security-signals.md §4.2, §4.5). While no rule counting git enforces,
// clones cost no count and gitdb asks for none, its role answers cached.
// With a threshold of three clones an hour enforcing, gitdb asks for each
// exchange to be counted though it still caches the role: so the third
// clone in a row is refused, not the second (every exchange counted as a
// clone) nor none (one per cached answer), and its finding raised.
func TestInLineGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sig, _ := signalstest.New(t)
	cc := &callCounter{c: counter.NewMemory()}
	st := newStackOpts(t, stackOptions{sig: sig, counter: cc})
	g := st.g
	token := g.CreateUser(t, "alice", "acme", "read")
	if _, err := st.db.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "alice"), fixture.Alice); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	c, err := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "one", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if err != nil || c.StatusCode() != 201 {
		t.Fatalf("create: %v %s", err, c.Body)
	}
	url := g.RemoteURL("acme/one", token)

	for range 3 {
		if out, err := cloneAs(t, url); err != nil {
			t.Fatalf("clone with no rule in force: %v\n%s", err, out)
		}
	}
	if n, m := st.calls.get("CountExchange"), cc.calls.Load(); n != 0 || m != 0 {
		t.Fatalf("no rule in force: %d exchanges counted by gitdb, %d counter calls", n, m)
	}

	def := client.SecurityRuleBody{Name: "Three clones", Kind: client.DefThreshold, Severity: client.SecurityRuleBodySeverityHigh,
		Response: client.SecurityRuleBodyResponseThrottle,
		Match:    client.SecurityRuleMatch{Classes: []client.SecurityRuleMatchClasses{client.MatchGitAccess}, Detail: &map[string][]string{"kind": {"clone"}}},
		Limits:   []client.SecurityRuleLimitBody{{Group: client.SecurityRuleLimitBodyGroupPrincipal, WindowSeconds: 3600, Threshold: 3}}}
	if r, err := alice.CreateEnterpriseSecurityRuleWithResponse(ctx, "acme", nil, client.CreateSecurityRule{Id: "three-clones", Definition: def}); err != nil || r.StatusCode() != 201 {
		t.Fatalf("create the rule: %v %s", err, r.Body)
	}
	mode := client.SecurityRuleEnforce
	if u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "three-clones", nil, client.UpdateSecurityRule{Mode: &mode}); err != nil || u.StatusCode() != 200 {
		t.Fatalf("enforce: %v %s", err, u.Body)
	}
	// The change dropped gitdb's role answers (NOTIFY hagane_authz): the
	// next is marked, and gitdb counts what it admits. ls-remote isn't a
	// clone, so it's counted without counting towards the rule.
	waitFor(t, "a marked answer", func() bool {
		_, _ = g.LsRemote(t, token, "acme/one")
		return st.calls.get("CountExchange") > 0
	})
	if m := cc.calls.Load(); m != 0 {
		t.Fatalf("ls-remote: %d counter calls for a rule that counts clones", m)
	}
	checks, exchanges := st.calls.get("Check"), st.calls.get("CountExchange")
	for i := 1; i <= 3; i++ {
		out, err := cloneAs(t, url)
		if i < 3 && err != nil {
			t.Fatalf("clone %d refused: %v\n%s", i, err, out)
		}
		if i == 3 && (err == nil || !strings.Contains(out, "Three clones: 3 in 1h0m0s")) {
			t.Fatalf("clone %d not refused (%v):\n%s", i, err, out)
		}
	}
	if m := cc.calls.Load(); m != 3 {
		t.Fatalf("%d counter calls for three clones", m)
	}
	// Each clone is several exchanges (an advertisement, ls-refs, the
	// fetch), each counted; the role answer that admitted them is cached.
	if n, c := st.calls.get("CountExchange")-exchanges, st.calls.get("Check")-checks; n < 9 || c > 3 {
		t.Fatalf("three clones: %d exchanges counted, %d role checks", n, c)
	}
	st.srv.FlushInLine()
	var findings int
	if err := st.db.Super.QueryRow(ctx, `SELECT count(*) FROM security_findings WHERE rule_id = 'three-clones'`).Scan(&findings); err != nil || findings != 1 {
		t.Fatalf("%d findings (%v)", findings, err)
	}

	// A gitdb that wouldn't count is refused rather than let in uncounted.
	var repo int64
	if err := st.db.Super.QueryRow(ctx, `SELECT gitdb_id FROM repos WHERE name = 'one'`).Scan(&repo); err != nil {
		t.Fatal(err)
	}
	_, err = st.prov.Check(ctx, &authzv1.CheckRequest{PrincipalId: g.PrincipalID(t, "alice"), RepositoryId: repo, Op: authzv1.Op_OP_READ,
		AuthMethod: "token"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("a gitdb that doesn't count exchanges: %v", err)
	}
}

// fakeInLine is in-line rules that count everyone's git and answer as told.
type fakeInLine struct {
	why   string
	err   error
	asked atomic.Int64
}

func (f *fakeInLine) GitCounting(context.Context, int64, int64, int64) (bool, error) { return true, nil }
func (f *fakeInLine) ForgetRules()                                                  {}

func (f *fakeInLine) GitExchange(_ context.Context, rec server.GitAccessRecord) (string, error) {
	f.asked.Add(1)
	if rec.Kind != "fetch" || rec.Transport != "ssh" || rec.Haves != 2 || rec.Principal != 7 {
		return "", errors.New("not the exchange asked")
	}
	return f.why, f.err
}

// TestCountExchange: the provider's CountExchange refuses with the rules'
// reason, fails closed when they can't be checked, and asks nothing for
// Hagane's own account.
func TestCountExchange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	req := &authzv1.CountExchangeRequest{Check: &authzv1.CheckRequest{PrincipalId: 7, RepositoryId: 3}, Kind: "fetch", Service: "upload-pack",
		Transport: "ssh", Haves: 2}
	for _, c := range []struct {
		name  string
		il    *fakeInLine
		allow bool
		code  codes.Code
	}{
		{"allowed", &fakeInLine{}, true, codes.OK},
		{"refused", &fakeInLine{why: "over the limit"}, false, codes.OK},
		{"unchecked", &fakeInLine{err: errors.New("valkey is down")}, false, codes.Unavailable},
	} {
		p := authz.New(nil, authz.Options{ForgeID: 1})
		p.SetInLine(c.il)
		resp, err := p.CountExchange(ctx, req)
		if status.Code(err) != c.code || resp.GetAllow() != c.allow || (c.il.why != "" && resp.GetReason() != c.il.why) || c.il.asked.Load() != 1 {
			t.Errorf("%s: %v %v (asked %d)", c.name, resp, err, c.il.asked.Load())
		}
	}
	il := &fakeInLine{err: errors.New("never asked")}
	p := authz.New(nil, authz.Options{ForgeID: 7})
	p.SetInLine(il)
	if resp, err := p.CountExchange(ctx, req); err != nil || !resp.GetAllow() || il.asked.Load() != 0 {
		t.Fatalf("Hagane's own: %v %v (asked %d)", resp, err, il.asked.Load())
	}
}
