package authz_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"
	"github.com/hyperspike/gitdb/gitdbtest"
	"google.golang.org/grpc"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/authz"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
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

func TestDecide(t *testing.T) {
	writer := db.GitdbCheckRow{Known: true, Kind: "user", RepoFound: true, DefaultBranch: "main",
		Perms: []string{"repo.contents.read", "repo.branches.write", "repo.branches.delete"}}
	agent := writer
	agent.Kind = "agent"
	reader := writer
	reader.Perms = []string{"repo.contents.read"}
	none := writer
	none.Perms = nil
	for _, c := range []struct {
		name  string
		op    authzv1.Op
		ref   string
		row   db.GitdbCheckRow
		allow bool
	}{
		{"read", authzv1.Op_OP_READ, "", reader, true},
		{"reader pushes", authzv1.Op_OP_WRITE, "refs/heads/x", reader, false},
		{"writer pushes", authzv1.Op_OP_WRITE, "refs/heads/x", writer, true},
		{"writer deletes a branch", authzv1.Op_OP_DELETE_REF, "refs/heads/x", writer, true},
		{"nobody deletes the default branch", authzv1.Op_OP_DELETE_REF, "refs/heads/main", writer, false},
		{"nobody rewrites the default branch", authzv1.Op_OP_FORCE_PUSH, "refs/heads/main", writer, false},
		{"agents push", authzv1.Op_OP_WRITE, "refs/heads/x", agent, true},
		{"agents don't delete over git", authzv1.Op_OP_DELETE_REF, "refs/heads/x", agent, false},
		{"agents don't rewrite over git", authzv1.Op_OP_FORCE_PUSH, "refs/heads/x", agent, false},
		{"writer isn't admin", authzv1.Op_OP_ADMIN, "", writer, false},
		{"invisible", authzv1.Op_OP_READ, "", none, false},
		{"unknown principal", authzv1.Op_OP_READ, "", db.GitdbCheckRow{RepoFound: true, Perms: reader.Perms}, false},
		{"unknown repo", authzv1.Op_OP_READ, "", db.GitdbCheckRow{Known: true}, false},
	} {
		if got, reason := authz.Decide(c.op, c.ref, c.row); got != c.allow {
			t.Errorf("%s: allow=%v (%s)", c.name, got, reason)
		}
	}
}

// TestGitdbAsksHagane runs gitdb under Hagane's AuthzProvider: git over
// HTTPS is allowed and refused on Hagane's grants alone, a grant applies
// at once through Watch, and a revoked write is refused at once.
func TestGitdbAsksHagane(t *testing.T) {
	ctx := context.Background()
	// The provider listens first: gitdb's router dials it lazily, and backs
	// off after a failed dial.
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	prov := authz.New(d.App, authz.Options{TTL: time.Minute})
	sock := gitdbtest.SocketPath(t, "authz.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	prov.Register(gs)
	go func() { _ = gs.Serve(lis) }()
	lctx, stop := context.WithCancel(ctx)
	go func() { _ = prov.Listen(lctx) }()
	t.Cleanup(func() { stop(); gs.Stop() })

	g := gitdbtest.Start(t, gitdbtest.Options{PostgresDSN: pgtest.Shared(t).SuperDSN(), AuthzProvider: "unix://" + sock})
	prov.SetForge(g.ForgeID)
	g.CreateOrg(t, "acme")
	git, err := gitdb.New(gitdb.Config{Addr: g.APIAddr, AdminURL: g.AdminURL, Token: g.ForgeToken, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = git.Close() })
	f := &servertest.Fixture{DB: d, Server: server.NewServer(&store.Store{Pool: d.App}, git, server.Options{})}

	// Hagane's users in gitdb, by gitdb's ids. gitdb's own roles for them
	// are irrelevant: dave is a gitdb org admin and still can't read.
	tokens := map[string]string{}
	for login, id := range map[string]string{"alice": fixture.Alice, "bob": fixture.Bob, "dave": fixture.Dave} {
		role := "read"
		if login == "dave" {
			role = "admin"
		}
		tokens[login] = g.CreateUser(t, login, "acme", role)
		if _, err := f.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, login), id); err != nil {
			t.Fatal(err)
		}
	}
	eve := g.CreateUser(t, "eve", "acme", "admin") // in gitdb only

	ts := httptest.NewServer(server.New(f.Server))
	t.Cleanup(ts.Close)
	alice, _ := client.NewClientWithResponses(ts.URL+"/api/v1", client.WithRequestEditorFn(
		func(_ context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
			return nil
		}))
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create through the provider: %d %s", c.StatusCode(), c.Body)
	}

	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets", "main", map[string]string{"a": "1\n"}); err != nil {
		t.Errorf("owner push: %v", err)
	}
	for _, who := range []string{"bob", "dave"} {
		if _, err := g.LsRemote(t, tokens[who], "acme/gadgets"); err == nil {
			t.Errorf("%s reads a private repo without a grant", who)
		}
	}
	if _, err := g.LsRemote(t, eve, "acme/gadgets"); err == nil {
		t.Error("a gitdb-only account reads")
	}

	// Grant bob write: the notice reaches gitdb's cache through Watch.
	waitFor(t, "a watcher", func() bool { return prov.Watchers() > 0 })
	if _, err := f.DB.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT r.id, $1, rl.id FROM repos r, roles rl
		WHERE r.name = 'gadgets' AND rl.enterprise_id IS NULL AND rl.level = 'repo' AND rl.name = 'write'`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bob's grant", func() bool { _, err := g.LsRemote(t, tokens["bob"], "acme/gadgets"); return err == nil })
	if _, err := g.PushAs(t, tokens["bob"], "acme/gadgets", "bob", map[string]string{"b": "1\n"}); err != nil {
		t.Errorf("bob pushes with the grant: %v", err)
	}

	// Revoke silently (no notice): gitdb's fresh check before the commit
	// still refuses the write.
	if _, err := f.DB.Super.Exec(ctx, `ALTER TABLE repo_grants DISABLE TRIGGER repo_grants_authz;
		DELETE FROM repo_grants WHERE principal_id = '`+fixture.Bob+`';
		ALTER TABLE repo_grants ENABLE TRIGGER repo_grants_authz`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.PushAs(t, tokens["bob"], "acme/gadgets", "bob", map[string]string{"b": "2\n"}); err == nil {
		t.Error("a revoked write went through")
	}
	// Reads ride the cache until the TTL (or a notice): that the read still
	// works shows the write was refused by the fresh check.
	if _, err := g.LsRemote(t, tokens["bob"], "acme/gadgets"); err != nil {
		t.Errorf("cached read after a silent revoke: %v", err)
	}
	g.Advance(2 * time.Minute)
	if _, err := g.LsRemote(t, tokens["bob"], "acme/gadgets"); err == nil {
		t.Error("read after the TTL")
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func ptr[T any](v T) *T { return &v }
