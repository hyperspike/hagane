package authz_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"
	"github.com/hyperspike/gitdb/gitdbtest"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"google.golang.org/grpc"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/authz"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/giteacompat"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
	"github.com/hyperspike/hagane/internal/webhook"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

func TestDecide(t *testing.T) {
	t.Parallel()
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
		{"nobody pushes refs/pull", authzv1.Op_OP_WRITE, "refs/pull/1/head", writer, false},
		{"reading refs/pull", authzv1.Op_OP_READ, "refs/pull/1/head", reader, true},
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
// stack is Hagane (API, issuer, AuthzProvider) and gitdb under it, with
// gitdb org acme. Hagane serves over plain HTTP, which gitdb fetches the
// issuer's keys over in tests.
type stack struct {
	srv  *server.Server
	runs *actions.Service
	g    *gitdbtest.GitDB
	git  *gitdb.Git
	prov *authz.Provider
	db   *pgtest.DB
	ts   *httptest.Server
	// blobs is the forge's file store.
	blobs blobstore.Store
	// calls are gitdb's calls to the provider.
	calls *rpcCalls
}

func newStack(t *testing.T) *stack { t.Helper(); return newStackOpts(t, stackOptions{}) }

// newStackWith runs gitdb's reconciler too when reconciler is set (it moves
// accepted transfers).
func newStackWith(t *testing.T, reconciler bool) *stack {
	t.Helper()
	return newStackOpts(t, stackOptions{reconciler: reconciler})
}

type stackOptions struct {
	reconciler bool
	// hook has gitdb run Hagane's policy hook.
	hook bool
	// signing has gitdb sign what API writes make.
	signing bool
	// mirrorPort lets gitdb fetch from a server on this loopback port.
	mirrorPort int
	secretDir  string
	// blobs keeps the forge's files, in place of a directory; git-lfs is
	// sent there itself, once direct uploads are checked. seen has each of
	// git-lfs's requests to Hagane.
	blobs blobstore.Direct
	seen  func(*http.Request)
	// sig records security signals, and in-line rules check reads over git.
	sig *signals.Store
	// counter keeps the in-line rules' counts, in place of the server's.
	counter detect.Counter
	// spiffe has the server accept bots' JWT-SVIDs, addressed to its URL.
	spiffe bool
}

// rpcCalls counts the provider's calls by method.
type rpcCalls struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *rpcCalls) get(method string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n["/gitdb.authz.v1.AuthzProviderService/"+method]
}

func newStackOpts(t *testing.T, o stackOptions) *stack {
	t.Helper()
	ctx := context.Background()
	// The provider listens first: gitdb's router dials it lazily, and backs
	// off after a failed dial.
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	prov := authz.New(d.App, authz.Options{TTL: time.Minute, PolicyHook: o.hook})
	sock := gitdbtest.SocketPath(t, "authz.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	calls := &rpcCalls{n: map[string]int{}}
	gs := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		calls.mu.Lock()
		calls.n[info.FullMethod]++
		calls.mu.Unlock()
		return h(ctx, req)
	}))
	prov.Register(gs)
	prov.RegisterHook(gs)
	go func() { _ = gs.Serve(lis) }()
	lctx, stop := context.WithCancel(ctx)
	go func() { _ = prov.Listen(lctx) }()
	t.Cleanup(func() { stop(); gs.Stop() })

	gopt := gitdbtest.Options{PostgresDSN: pgtest.Shared(t).SuperDSN(), AuthzProvider: "unix://" + sock, Reconciler: o.reconciler}
	if o.hook {
		gopt.PolicyHook = "unix://" + sock
	}
	if o.signing {
		gopt.SigningKeyDir = t.TempDir()
	}
	if o.mirrorPort != 0 {
		gopt.MirrorPorts, gopt.MirrorSecretDir = []int{o.mirrorPort}, o.secretDir
	}
	g := gitdbtest.Start(t, gopt)
	prov.SetForge(g.ForgeID)
	g.CreateOrg(t, "acme")
	git, err := gitdb.New(gitdb.Config{Addr: g.APIAddr, Token: g.ForgeToken, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = git.Close() })
	prov.SetHistory(git)

	mux := http.NewServeMux()
	// The same server, as another host whose root is Gitea's API.
	var giteaHost string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		giteacompat.OnHost(giteaHost, func(r *http.Request) bool { return server.IsGitPath(r) || server.IsLFSPath(r) }, mux).ServeHTTP(w, r)
	}))
	giteaHost = strings.Replace(strings.TrimPrefix(ts.URL, "http://"), "127.0.0.1", "localhost", 1)
	t.Cleanup(ts.Close)
	is := issuer.New(d.App, issuer.Options{URL: ts.URL})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	is.Register(mux)
	var blobs blobstore.Store = o.blobs
	if o.blobs == nil {
		if blobs, err = blobstore.NewDir(t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	var sv *spiffe.Verifier
	if o.spiffe {
		sv = spiffe.New(d.App, spiffe.Options{Audience: ts.URL})
	}
	srv := server.NewServer(&store.Store{Pool: d.App}, git, server.Options{Issuer: is, Blobs: blobs, LFSDirect: o.blobs != nil, GitURL: ts.URL, GitSSHURL: g.SSHURL(), Secrets: secrets.RandomKey(),
		Import: server.ImportOptions{HTTP: egress.Client(true, 10*time.Second), Handoff: secrets.FileHandoff{Dir: o.secretDir, Prefix: "mirrors"}, Insecure: true},
		Signals: o.sig, SPIFFE: sv})
	if o.counter != nil {
		srv.SetInLineCounter(o.counter)
	}
	native := server.New(srv)
	mux.Handle("/api/", native)
	mux.Handle(webhook.GiteaPath+"/", giteacompat.New(native, srv.NumLookup(), ts.URL))
	oidc := actions.NewOIDCIssuer(d.App, ts.URL, nil, nil)
	if err := oidc.Init(ctx); err != nil {
		t.Fatal(err)
	}
	runs := actions.NewService(&store.Store{Pool: d.App}, actions.Options{URL: ts.URL, OIDC: oidc, Blobs: blobs})
	mux.Handle(actions.Prefix+"/", runs.Handler())
	mux.Handle(actions.ArtifactPath, runs.ArtifactHandler())
	gitURL, err := url.Parse(strings.TrimSuffix(g.RemoteURL("x", ""), "/x.git"))
	if err != nil {
		t.Fatal(err)
	}
	prov.SetLFS(srv)
	prov.SetInLine(srv)
	gitp, lfs := srv.GitProxy(gitURL, nil), srv.LFS()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if server.IsLFSPath(r) {
			if o.seen != nil {
				o.seen(r)
			}
			lfs.ServeHTTP(w, r)
			return
		}
		gitp.ServeHTTP(w, r)
	})
	return &stack{g: g, git: git, prov: prov, db: d, ts: ts, runs: runs, srv: srv, blobs: blobs, calls: calls}
}

func (s *stack) client(t *testing.T, token string) *client.ClientWithResponses {
	t.Helper()
	c, err := client.NewClientWithResponses(s.ts.URL+"/api/v1", client.WithRequestEditorFn(
		func(_ context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+token)
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGitdbAsksHagane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	g, prov := st.g, st.prov
	f := struct{ DB *pgtest.DB }{st.db}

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

	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create through the provider: %d %s", c.StatusCode(), c.Body)
	}

	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets", "main", map[string]string{"a": "1\n"}); err != nil {
		t.Errorf("owner push: %v", err)
	}
	// The wiki (00270): made by the first page saved, then read and pushed
	// over git as the repo is; bob, with no grant, doesn't read it.
	w, err := alice.SaveWikiPageWithResponse(ctx, "acme", "gadgets", &client.SaveWikiPageParams{Name: "Home"}, client.SaveWikiPage{Body: "# Gadgets\n"})
	if err != nil || w.StatusCode() != 200 {
		t.Fatalf("the first wiki page: %v %s", err, w.Body)
	}
	if _, err := g.LsRemote(t, tokens["alice"], "acme/gadgets.wiki"); err != nil {
		t.Errorf("alice reads the wiki over git: %v", err)
	}
	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets.wiki", "main", map[string]string{"Setup.md": "Steps\n"}); err != nil {
		t.Errorf("alice pushes to the wiki: %v", err)
	}
	if _, err := g.LsRemote(t, tokens["bob"], "acme/gadgets.wiki"); err == nil {
		t.Error("bob reads a private repo's wiki without a grant")
	}
	p, err := alice.GetWikiPageWithResponse(ctx, "acme", "gadgets", &client.GetWikiPageParams{Name: "Setup"})
	if err != nil || p.StatusCode() != 200 || p.JSON200.Body != "Steps\n" {
		t.Errorf("the pushed page: %v %s", err, p.Body)
	}
	// A pull mirror (00271) takes nothing but its remote's refs: not even
	// its owner pushes.
	if _, err := f.DB.Super.Exec(ctx, `INSERT INTO repo_mirrors (repo_id, direction, url, created_at, next_at)
		SELECT id, 'pull', 'https://example.com/x.git', now(), now() + interval '1 day' FROM repos WHERE name = 'gadgets'`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets", "main", map[string]string{"a": "mirrored\n"}); err == nil {
		t.Error("alice pushed to a pull mirror")
	}
	if _, err := g.LsRemote(t, tokens["alice"], "acme/gadgets"); err != nil {
		t.Errorf("alice reads the pull mirror: %v", err)
	}
	if _, err := f.DB.Super.Exec(ctx, `DELETE FROM repo_mirrors`); err != nil {
		t.Fatal(err)
	}
	// An agent task's branch is the agent's alone, written through Hagane's
	// API: over git, not even the org's owner pushes there. A branch named
	// so that no task has is anyone's.
	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets", "agent/agent-bob/2", map[string]string{"a": "3\n"}); err != nil {
		t.Errorf("alice pushes a branch no task has: %v", err)
	}
	if _, err := f.DB.Super.Exec(ctx, `INSERT INTO agent_tasks (enterprise_id, repo_id, number, agent_id, source, base, branch, max_cost, created_at)
		SELECT r.enterprise_id, r.id, 1, $1, 'api', 'main', 'agent/agent-bob/1', 1, now() FROM repos r WHERE r.name = 'gadgets'`, fixture.AgentBob); err != nil {
		t.Fatal(err)
	}
	if _, err := g.PushAs(t, tokens["alice"], "acme/gadgets", "agent/agent-bob/1", map[string]string{"a": "2\n"}); err == nil {
		t.Error("alice pushed to an agent task's branch")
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

// waitForLong is waitFor for gitdb's slower loops.
func waitForLong(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func ptr[T any](v T) *T { return &v }

// TestGitTokens: gitdb trusts Hagane as a user-token issuer, Hagane's
// users are synced and linked by subject, and the tokens Hagane signs work
// for git over HTTPS, within the user's access and the asking credential's.
func TestGitTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	var iss struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(st.g.Admin(t, "issuer", "add", "--oidc", st.ts.URL, "--audience", server.GitdbAudience,
		"--user-tokens")), &iss); err != nil {
		t.Fatal(err)
	}
	_ = iss
	if err := st.git.CheckIssuer(ctx, st.ts.URL, server.GitdbAudience); err != nil {
		t.Fatalf("gitdb's trust in Hagane: %v", err)
	}
	if err := st.git.CheckIssuer(ctx, st.ts.URL+"/other", server.GitdbAudience); !errors.Is(err, gitdb.ErrNotTrusted) {
		t.Errorf("an issuer gitdb doesn't know: %v", err)
	}
	// Users synced before Hagane issued tokens are then only linked.
	if _, err := st.git.SyncPrincipals(ctx, st.db.Super, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil || n != 4 {
		t.Fatalf("link: %d %v", n, err)
	}
	if n, err := st.git.SyncPrincipals(ctx, st.db.Super, st.ts.URL); err != nil || n != 0 {
		t.Errorf("a second sync: %d %v", n, err)
	}

	alice := st.client(t, fixture.TokenAlice)
	ids := map[string]string{}
	for _, name := range []string{"gadgets", "gizmos"} {
		c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
			Name: name, AutoInit: ptr(true), Visibility: ptr(client.Private)})
		if c.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", name, c.StatusCode(), c.Body)
		}
		ids[name] = c.JSON201.Id.String()
	}
	gitToken := func(as string, body client.CreateGitTokenJSONRequestBody) (string, int) {
		t.Helper()
		r, err := st.client(t, as).CreateGitTokenWithResponse(ctx, body)
		if err != nil {
			t.Fatal(err)
		}
		if r.JSON201 == nil {
			return string(r.Body), r.StatusCode()
		}
		if r.JSON201.Username == "" || time.Until(r.JSON201.ExpiresAt) < 5*time.Minute {
			t.Errorf("token %+v", r.JSON201)
		}
		return r.JSON201.Token, r.StatusCode()
	}
	ten := 600

	// alice's own token: read and push.
	tok, code := gitToken(fixture.TokenAlice, client.CreateGitTokenJSONRequestBody{TtlSeconds: &ten})
	if code != 201 {
		t.Fatalf("git token: %d %s", code, tok)
	}
	if _, err := st.g.PushAs(t, tok, "acme/gadgets", "main", map[string]string{"a": "1\n"}); err != nil {
		t.Errorf("push with a git token: %v", err)
	}
	// A token an org's policy refuses gets no git token: gitdb couldn't
	// tell which credential asked. alice's fixture token never expires.
	if _, err := st.db.Super.Exec(ctx, `UPDATE orgs SET token_max_lifetime_days = 7 WHERE login = 'acme'`); err != nil {
		t.Fatal(err)
	}
	if body, code := gitToken(fixture.TokenAlice, client.CreateGitTokenJSONRequestBody{TtlSeconds: &ten}); code != 403 || !strings.Contains(body, "token_policy") || !strings.Contains(body, "acme") {
		t.Fatalf("a git token for a refused token: %d %s", code, body)
	}
	if _, err := st.db.Super.Exec(ctx, `UPDATE orgs SET token_max_lifetime_days = NULL WHERE login = 'acme'`); err != nil {
		t.Fatal(err)
	}
	// Control: a token for alice from another key (another issuer at the
	// same URL, as far as the claims go) is refused.
	other := pgtest.Shared(t).NewDB(t)
	forger := issuer.New(other.App, issuer.Options{URL: st.ts.URL})
	if err := forger.Init(ctx); err != nil {
		t.Fatal(err)
	}
	forged, _, err := forger.Sign(ctx, issuer.Token{Subject: fixture.Alice, Audience: server.GitdbAudience, TTL: time.Minute,
		Claims: map[string]any{"preferred_username": "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.g.LsRemote(t, forged, "acme/gadgets"); err == nil {
		t.Error("gitdb accepted a token from a key Hagane never published")
	}
	// Read-only, asked for.
	ro, _ := gitToken(fixture.TokenAlice, client.CreateGitTokenJSONRequestBody{Access: ptr(client.Read), TtlSeconds: &ten})
	if _, err := st.g.LsRemote(t, ro, "acme/gadgets"); err != nil {
		t.Errorf("read with a read-only token: %v", err)
	}
	if _, err := st.g.PushAs(t, ro, "acme/gadgets", "main", map[string]string{"a": "2\n"}); err == nil {
		t.Error("push with a read-only token")
	}
	// Limited to one repository.
	one, _ := gitToken(fixture.TokenAlice, client.CreateGitTokenJSONRequestBody{
		Repositories: &[]openapi_types.UUID{uuid.MustParse(ids["gizmos"])}, TtlSeconds: &ten})
	if _, err := st.g.LsRemote(t, one, "acme/gizmos"); err != nil {
		t.Errorf("the token's repository: %v", err)
	}
	if _, err := st.g.LsRemote(t, one, "acme/gadgets"); err == nil {
		t.Error("another repository with a limited token")
	}
	// A read-only Hagane token gets only read-only git tokens.
	if body, code := gitToken(fixture.TokenBobReadOnly, client.CreateGitTokenJSONRequestBody{Access: ptr(client.Write)}); code != 403 {
		t.Errorf("write from a read-only credential: %d %s", code, body)
	}
	// bob's own git token can't read alice's private repo: gitdb asks Hagane.
	bobs, _ := gitToken(fixture.TokenBob, client.CreateGitTokenJSONRequestBody{TtlSeconds: &ten})
	if _, err := st.g.LsRemote(t, bobs, "acme/gadgets"); err == nil {
		t.Error("bob reads without a grant")
	}
	// Agents don't get git tokens.
	if _, code := gitToken(fixture.TokenAgentBob, client.CreateGitTokenJSONRequestBody{}); code != 403 {
		t.Errorf("agent: %d", code)
	}
	// A person gitdb doesn't know yet gets their account with their first git
	// token, as at sign-in.
	if _, err := st.db.Super.Exec(ctx, `UPDATE principals SET gitdb_id = NULL WHERE id = $1`, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	if body, code := gitToken(fixture.TokenDave, client.CreateGitTokenJSONRequestBody{}); code != 201 {
		t.Errorf("unsynced account: %d %s", code, body)
	}
	var linked bool
	if err := st.db.Super.QueryRow(ctx, `SELECT gitdb_id IS NOT NULL FROM principals WHERE id = $1`, fixture.Dave).Scan(&linked); err != nil || !linked {
		t.Errorf("unsynced account isn't linked after its first git token: %v %v", linked, err)
	}
}
