package login_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/login/idptest"
)

// wantGitdb checks that login's gitdb account was made and linked at
// sign-in: Hagane records it, and the fake gitdb links Hagane's subject
// (the principal's id) to it.
func (h *harness) wantGitdb(login, id string) {
	h.t.Helper()
	var gid int64
	var iss string
	if err := h.db.Super.QueryRow(ctx, `SELECT coalesce(gitdb_id, 0), coalesce(gitdb_issuer, '') FROM principals WHERE id = $1`,
		id).Scan(&gid, &iss); err != nil {
		h.t.Fatal(err)
	}
	if gid == 0 || iss != h.issuer || h.git.UserID(login) != gid {
		h.t.Fatalf("%s's gitdb account: id %d (gitdb's %d), issuer %q", login, gid, h.git.UserID(login), iss)
	}
	if got := h.git.Linked(h.issuer, id); got != login {
		h.t.Fatalf("%s is linked to %q in gitdb", id, got)
	}
}

// gitdbAudit is the gitdb account's audit records for the principal:
// event and operation.
func (h *harness) gitdbAudit(id string) []string {
	h.t.Helper()
	rows, err := h.db.Super.Query(ctx, `SELECT event || ' ' || operation FROM audit_log
		WHERE event LIKE 'gitdb.user_%' AND actor_id = $1 ORDER BY id`, id)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			h.t.Fatal(err)
		}
		got = append(got, s)
	}
	return got
}

// Signing in makes the person's gitdb account, for someone the IdP just
// provisioned as for someone Hagane knew without one; with gitdb down the
// sign-in still works, and the next one makes it.
func TestSignInMakesGitdbAccount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := h.db.Super.Exec(ctx, `UPDATE identity_providers SET auto_provision = true`); err != nil {
		t.Fatal(err)
	}
	erin := idptest.User{Subject: "sub-erin", PreferredUsername: "erin", Name: "Erin E"}

	// gitdb is down: erin is signed in all the same, without an account.
	h.git.SetUsersDown(true)
	b := h.browser()
	h.signIn(b, erin, "/")
	if ev, who, detail := h.lastAuth(); ev != "auth.login" || who != "erin" || !strings.Contains(detail, "provisioned") {
		t.Fatalf("audit: %s %s %s", ev, who, detail)
	}
	if got := h.get(b, "/api/ui/repos/acme/handbook"); got != 200 {
		t.Fatalf("signed in while gitdb is down: %d", got)
	}
	var id string
	var gid int64
	if err := h.db.Super.QueryRow(ctx, `SELECT id::text, coalesce(gitdb_id, 0) FROM principals WHERE login = 'erin'`).Scan(&id, &gid); err != nil {
		t.Fatal(err)
	}
	if gid != 0 || len(h.gitdbAudit(id)) != 0 {
		t.Fatalf("an account while gitdb is down: %d, %v", gid, h.gitdbAudit(id))
	}

	// Back up: the next sign-in makes and links it, and audits both once.
	h.git.SetUsersDown(false)
	h.signIn(h.browser(), erin, "/")
	h.wantGitdb("erin", id)
	want := "gitdb.user_created login,gitdb.user_linked login"
	if got := strings.Join(h.gitdbAudit(id), ","); got != want {
		t.Fatalf("audit %s, want %s", got, want)
	}
	// Again: nothing to do, nothing audited.
	h.signIn(h.browser(), erin, "/")
	if got := strings.Join(h.gitdbAudit(id), ","); got != want {
		t.Fatalf("audit after another sign-in %s, want %s", got, want)
	}

	// alice was in Hagane already, without a gitdb account.
	h.signIn(h.browser(), idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}, "/")
	h.wantGitdb("alice", fixture.Alice)
}

// A gitdb that holds the login as a plain org won't take the user: the
// person is signed in, without an account.
func TestSignInGitdbOrgInTheWay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if err := h.git.CreateOrg(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	if resp := h.signIn(b, idptest.User{Subject: "sub-alice", PreferredUsername: "alice"}, widgets); resp.StatusCode != 200 {
		t.Fatalf("sign-in: %d", resp.StatusCode)
	}
	var gid int64
	if err := h.db.Super.QueryRow(ctx, `SELECT coalesce(gitdb_id, 0) FROM principals WHERE id = $1`, fixture.Alice).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	if gid != 0 {
		t.Fatalf("gitdb id %d over an org", gid)
	}
}
