package gitdb_test

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
	"github.com/hyperspike/gitdb/gitdbtest"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

var ctx = context.Background()

// start runs gitdb in-process on Hagane's test PostgreSQL, with org acme.
func start(t *testing.T) (*gitdbtest.GitDB, *gitdb.Git) {
	t.Helper()
	g := gitdbtest.Start(t, gitdbtest.Options{PostgresDSN: pgtest.Shared(t).SuperDSN()})
	g.CreateOrg(t, "acme")
	a, err := gitdb.New(gitdb.Config{Addr: g.APIAddr, Token: g.ForgeToken, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return g, a
}

func newRepo(t *testing.T, a *gitdb.Git, name string, init bool) server.RepoKey {
	t.Helper()
	id := uuid.NewString()
	gid, err := a.CreateRepo(ctx, server.NewRepo{ID: id, Org: "acme", Name: name, ObjectFormat: "sha1", DefaultBranch: "main",
		AutoInit: init, Author: api.Signature{Name: "alice", Email: "alice@acme.test", Date: time.Now()}})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return server.RepoKey{ID: id, GitdbID: gid}
}

func TestReposAndRefs(t *testing.T) {
	_, a := start(t)
	k := newRepo(t, a, "widgets", true)

	main, ok, err := a.Branch(ctx, k, "main")
	if err != nil || !ok || len(main) != 40 {
		t.Fatalf("main after auto_init: %q %v %v", main, ok, err)
	}
	if _, ok, err := a.Branch(ctx, k, "nope"); ok || err != nil {
		t.Errorf("missing branch: %v %v", ok, err)
	}
	// Create, then a lost compare-and-set, then a rename in one transaction.
	if err := a.UpdateRefs(ctx, k, server.RefUpdate{Name: "dev", New: main}); err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateRefs(ctx, k, server.RefUpdate{Name: "dev", New: main}); !errors.Is(err, server.ErrRefConflict) {
		t.Errorf("create over an existing branch: %v", err)
	}
	if err := a.UpdateRefs(ctx, k, server.RefUpdate{Name: "feature/x", New: main}, server.RefUpdate{Name: "dev", Old: main}); err != nil {
		t.Fatal(err)
	}
	// Paging by gitdb's token.
	var names []string
	token := ""
	for {
		refs, next, err := a.ListBranches(ctx, k, token, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range refs {
			names = append(names, r.Name)
		}
		if next == "" {
			break
		}
		token = next
	}
	if !slices.Equal(names, []string{"feature/x", "main"}) {
		t.Errorf("branches %v", names)
	}
	if err := a.SetHead(ctx, k, "feature/x"); err != nil {
		t.Fatal(err)
	}
	// Renames keep the id: the repo still answers by it.
	if err := a.RenameRepo(ctx, k, "gadgets", 0); err != nil {
		t.Fatal(err)
	}
	if gen, err := a.Generation(ctx, k); err != nil || gen == 0 {
		t.Errorf("generation after rename: %d %v", gen, err)
	}
	if _, err := a.CreateRepo(ctx, server.NewRepo{ID: uuid.NewString(), Org: "acme", Name: "x", ObjectFormat: "sha256", DefaultBranch: "main"}); err == nil {
		t.Error("sha256 accepted")
	}
}

// SyncPrincipals creates Hagane's users and bots in gitdb (not agents,
// which act through Hagane) and records gitdb's ids.
func TestSyncPrincipals(t *testing.T) {
	g, a := start(t)
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	// bob exists in gitdb already, as if a sync had created him and then
	// failed to record his id: the sync recovers it.
	g.CreateUser(t, "bob", "acme", "read")
	n, err := a.SyncPrincipals(ctx, d.Super, "")
	if err != nil || n != 4 {
		t.Fatalf("synced %d: %v", n, err)
	}
	var id int64
	if err := d.Super.QueryRow(ctx, `SELECT gitdb_id FROM principals WHERE login = 'alice'`).Scan(&id); err != nil || id != g.PrincipalID(t, "alice") {
		t.Errorf("alice's gitdb id %d, gitdb says %d: %v", id, g.PrincipalID(t, "alice"), err)
	}
	if err := d.Super.QueryRow(ctx, `SELECT gitdb_id FROM principals WHERE login = 'bob'`).Scan(&id); err != nil || id != g.PrincipalID(t, "bob") {
		t.Errorf("bob's recovered gitdb id %d, gitdb says %d: %v", id, g.PrincipalID(t, "bob"), err)
	}
	if _, err := a.GetUser(ctx, "acme"); !isStatus(err, 404) {
		t.Errorf("an org's name as a user: %v", err)
	}
	var agent *int64
	_ = d.Super.QueryRow(ctx, `SELECT gitdb_id FROM principals WHERE login = 'agent-bob'`).Scan(&agent)
	if agent != nil {
		t.Error("the agent was synced")
	}
	if n, err := a.SyncPrincipals(ctx, d.Super, ""); n != 0 || err != nil {
		t.Errorf("second sync: %d %v", n, err)
	}
}

func TestPages(t *testing.T) {
	g, a := start(t)
	k := newRepo(t, a, "site", false)
	first := g.Push(t, "acme/site", "main", map[string]string{
		"README.md": "# site\n", "cmd/site/main.go": "package main\n\nfunc main() {}\n", "logo.png": "\x89PNG\x00\x01"})
	// Git dates are in whole seconds: the tags below, one on each commit,
	// sort by date only if the two commits' differ.
	time.Sleep(1100 * time.Millisecond)
	second := g.Push(t, "acme/site", "main", map[string]string{"cmd/site/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(1) }\n"})
	if err := a.SetHead(ctx, k, "main"); err != nil {
		t.Fatal(err)
	}

	tree, p, err := a.TreeView(ctx, k, "main", "", "", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if tree.CommitId != second || p.Generation == 0 || tree.TotalEntries != 3 || len(tree.Entries) != 2 ||
		tree.Entries[0].Type != "tree" || tree.Entries[0].Name != "cmd" || tree.NextCursor == "" ||
		!strings.HasPrefix(tree.Readme.Content, "# site") || tree.CommitCount != 2 {
		t.Errorf("tree: %+v", tree)
	}
	rest, _, err := a.TreeView(ctx, k, "main", "", tree.NextCursor, 2, false)
	if err != nil || len(rest.Entries) != 1 || rest.Entries[0].Name != "logo.png" || rest.NextCursor != "" {
		t.Errorf("tree page 2: %+v %v", rest, err)
	}

	blob, _, err := a.BlobView(ctx, k, "main", "cmd/site/main.go")
	if err != nil || blob.Lines != 5 || blob.Language != "Go" || blob.LastCommit.Id != second || blob.File.Encoding != "utf-8" {
		t.Errorf("blob: %+v %v", blob, err)
	}
	png, _, err := a.BlobView(ctx, k, "main", "logo.png")
	if err != nil || !png.File.Binary || png.File.Encoding != "base64" {
		t.Errorf("binary blob: %+v %v", png.File, err)
	}
	if _, _, err := a.BlobView(ctx, k, "main", "nope"); !isStatus(err, 404) {
		t.Errorf("missing blob: %v", err)
	}
	body, size, _, err := a.RawBlob(ctx, k, "main", "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(body); string(b) != "# site\n" || size != 7 {
		t.Errorf("raw: %q %d", b, size)
	}

	c, _, err := a.CommitView(ctx, k, second)
	if err != nil || c.Commit.Id != second || len(c.Files) != 1 || c.Files[0].Status != "modified" || c.Files[0].Patch == "" {
		t.Errorf("commit: %+v %v", c, err)
	}
	cmp, _, err := a.CompareView(ctx, k, first, second, true, true)
	if err != nil || cmp.Ahead != 1 || cmp.Behind != 0 || len(cmp.Files) != 1 || cmp.DiffBaseId != first || !cmp.Mergeable.Mergeable {
		t.Errorf("compare: %+v %v", cmp, err)
	}
	files, total, _, err := a.CompareFiles(ctx, k, first, second, 0, 10)
	if err != nil || total != 1 || len(files) != 1 || files[0].Path != "cmd/site/main.go" {
		t.Errorf("compare files: %+v %d %v", files, total, err)
	}
	bl, _, err := a.Blame(ctx, k, "main", "cmd/site/main.go", 1, 0)
	if err != nil || bl.CommitId != second || len(bl.Ranges) == 0 || len(bl.Commits) == 0 {
		t.Errorf("blame: %+v %v", bl, err)
	}

	// History: newest first, paged, and by path.
	log, next, lp, err := a.ListCommits(ctx, k, "main", "", "", 1)
	if err != nil || len(log) != 1 || log[0].Id != second || log[0].Body != "" || next == "" || lp.Generation == 0 {
		t.Errorf("log: %+v %q %v", log, next, err)
	}
	log, next, _, err = a.ListCommits(ctx, k, "main", "", next, 1)
	if err != nil || len(log) != 1 || log[0].Id != first || next != "" {
		t.Errorf("log page 2: %+v %q %v", log, next, err)
	}
	log, _, _, err = a.ListCommits(ctx, k, second, "README.md", "", 10)
	if err != nil || len(log) != 1 || log[0].Id != first {
		t.Errorf("log of a path: %+v %v", log, err)
	}
	if _, _, _, err := a.ListCommits(ctx, k, "nope", "", "", 10); !isStatus(err, 404) {
		t.Errorf("log of a missing ref: %v", err)
	}

	// Tags, newest first and by name.
	if _, err := g.Client(t, g.ForgeToken).Ref.UpdateRefs(ctx, &gitv1.UpdateRefsRequest{
		Header:  &gitv1.WriteHeader{Repository: &gitv1.Repository{Repo: &gitv1.Repository_Id{Id: k.GitdbID}}, IdempotencyKey: uuid.NewString()},
		Changes: []*gitv1.RefChange{{Name: "refs/tags/v1.0.0", NewTarget: second}, {Name: "refs/tags/v0.9.0", NewTarget: first}}}); err != nil {
		t.Fatal(err)
	}
	tags, next, err := a.ListTags(ctx, k, "name", "", 1)
	if err != nil || len(tags) != 1 || tags[0].Name != "v0.9.0" || tags[0].CommitID != first || tags[0].Target != first ||
		tags[0].Annotated || tags[0].Created.IsZero() || next == "" {
		t.Errorf("tags: %+v %q %v", tags, next, err)
	}
	if tags, next, err = a.ListTags(ctx, k, "name", next, 1); err != nil || len(tags) != 1 || tags[0].Name != "v1.0.0" || next != "" {
		t.Errorf("tags page 2: %+v %q %v", tags, next, err)
	}
	if tags, _, err = a.ListTags(ctx, k, "created", "", 10); err != nil || len(tags) != 2 || tags[0].Name != "v1.0.0" ||
		tags[0].CommitID != second || tags[0].Created.Before(tags[1].Created) {
		t.Errorf("tags, newest first: %+v %v", tags, err)
	}
}

func isStatus(err error, code int) bool {
	var p *server.Problem
	return errors.As(err, &p) && p.Status == code
}

// TestCheckActAs: the startup probe tells whether gitdb lets Hagane act for
// its users.
func TestCheckActAs(t *testing.T) {
	ctx := context.Background()
	g, a := start(t)
	if err := a.CheckActAs(ctx); err != nil {
		t.Fatalf("with act_as: %v", err)
	}
	org, account, _ := strings.Cut(g.Forge, "/")
	g.Admin(t, "service-account", "act-as", org, account, "off")
	if err := a.CheckActAs(ctx); !errors.Is(err, gitdb.ErrNoActAs) {
		t.Fatalf("without act_as: %v", err)
	}
}
