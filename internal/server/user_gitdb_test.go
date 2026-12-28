package server_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
)

// A person without a gitdb account gets one when they ask for a git token,
// as when sign-in couldn't make it: refused while gitdb is down, made once
// it's back, and made once however many ask at the same time.
func TestUserInGitdb(t *testing.T) {
	t.Parallel()
	ts, f := limitedFixture(t, 1000)
	is := issuer.New(f.DB.App, issuer.Options{URL: "https://hagane.test"})
	if err := is.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.SetIssuer(is)
	audit := func(id string) (created, linked int) {
		t.Helper()
		if err := f.DB.Super.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE event = 'gitdb.user_created'),
			count(*) FILTER (WHERE event = 'gitdb.user_linked') FROM audit_log WHERE actor_id = $1`, id).Scan(&created, &linked); err != nil {
			t.Fatal(err)
		}
		return
	}

	// gitdb is down: no token, and a 503 that says to try again, not to
	// ask an administrator.
	f.Git.SetUsersDown(true)
	r, body := call{"POST", "/api/v1/user/git-tokens", fixture.TokenBob, ""}.do(t, ts)
	if r.StatusCode != http.StatusServiceUnavailable || code(t, body) != "unavailable" {
		t.Fatalf("a git token with gitdb down: %d %s", r.StatusCode, body)
	}
	if c, l := audit(fixture.Bob); c+l != 0 {
		t.Fatalf("audited %d, %d with gitdb down", c, l)
	}
	f.Git.SetUsersDown(false)
	r, body = call{"POST", "/api/v1/user/git-tokens", fixture.TokenBob, ""}.do(t, ts)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("a git token: %d %s", r.StatusCode, body)
	}
	if f.Git.UserID("bob") == 0 || f.Git.Linked(is.URL(), fixture.Bob) != "bob" {
		t.Fatalf("bob in gitdb: %d, linked %q", f.Git.UserID("bob"), f.Git.Linked(is.URL(), fixture.Bob))
	}
	if c, l := audit(fixture.Bob); c != 1 || l != 1 {
		t.Fatalf("audited %d created, %d linked", c, l)
	}
	var op string
	if err := f.DB.Super.QueryRow(t.Context(), `SELECT operation FROM audit_log WHERE event = 'gitdb.user_created' AND actor_id = $1`,
		fixture.Bob).Scan(&op); err != nil || op != "CreateGitToken" {
		t.Fatalf("operation %q: %v", op, err)
	}

	// Many at once, as a person's tabs signing in together.
	dave := uuid.MustParse(fixture.Dave)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- f.UserInGitdb(t.Context(), dave, "login") })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var gid int64
	if err := f.DB.Super.QueryRow(t.Context(), `SELECT coalesce(gitdb_id, 0) FROM principals WHERE id = $1`, fixture.Dave).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	if gid == 0 || gid != f.Git.UserID("dave") || f.Git.Linked(is.URL(), fixture.Dave) != "dave" {
		t.Fatalf("dave: %d, gitdb's %d", gid, f.Git.UserID("dave"))
	}
	if c, l := audit(fixture.Dave); c != 1 || l != 1 {
		t.Fatalf("dave audited %d created, %d linked", c, l)
	}

	// Not a person: nothing to do.
	if err := f.UserInGitdb(t.Context(), uuid.New(), "login"); err != nil {
		t.Fatal(err)
	}
}
