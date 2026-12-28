package gitdb_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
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
	"github.com/hyperspike/hagane/internal/signing"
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
	t.Parallel()
	_, a := start(t)
	k := newRepo(t, a, "widgets", true)

	main, ok, err := a.Branch(ctx, k, "main")
	if err != nil || !ok || len(main) != 40 {
		t.Fatalf("main after auto_init: %q %v %v", main, ok, err)
	}
	if _, ok, err := a.Branch(ctx, k, "nope"); ok || err != nil {
		t.Errorf("missing branch: %v %v", ok, err)
	}
	// A release's tag: made once.
	tag := server.RefUpdate{Name: "refs/tags/v1/a", New: main, Full: true}
	if err := a.UpdateRefs(ctx, k, tag); err != nil {
		t.Fatal(err)
	}
	if at, ok, err := a.ResolveCommit(ctx, k, tag.Name); err != nil || !ok || at != main {
		t.Errorf("the tag is at %q %v %v", at, ok, err)
	}
	if err := a.UpdateRefs(ctx, k, tag); !errors.Is(err, server.ErrRefConflict) {
		t.Errorf("the tag again: %v", err)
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
	t.Parallel()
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

// A login gitdb won't take, as one a gitdb org holds, is skipped and
// named: the others are still synced.
func TestSyncPrincipalsGoesOn(t *testing.T) {
	t.Parallel()
	_, a := start(t)
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	if err := a.CreateOrg(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	n, err := a.SyncPrincipals(ctx, d.Super, "")
	if err == nil || !strings.Contains(err.Error(), "sync alice") || n != 3 {
		t.Fatalf("synced %d: %v", n, err)
	}
	var id *int64
	if err := d.Super.QueryRow(ctx, `SELECT gitdb_id FROM principals WHERE login = 'bob'`).Scan(&id); err != nil || id == nil {
		t.Errorf("bob, after alice, isn't synced: %v %v", id, err)
	}
}

func TestPages(t *testing.T) {
	t.Parallel()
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

	// Grep, at a commit: a fixed string, case ignored, under a path.
	gr, err := a.Grep(ctx, k, second, server.GrepQuery{Pattern: "PRINTLN", Fixed: true, IgnoreCase: true, Paths: []string{"cmd/"}})
	if err != nil || len(gr.Matches) != 1 || gr.Matches[0] != (server.GrepLine{Path: "cmd/site/main.go", Line: 5, Text: "func main() { fmt.Println(1) }"}) || gr.Truncated {
		t.Errorf("grep: %+v %v", gr, err)
	}
	if gr, err := a.Grep(ctx, k, first, server.GrepQuery{Pattern: "^(package|func) ", Max: 1}); err != nil || len(gr.Matches) != 1 || !gr.Truncated {
		t.Errorf("grep, capped: %+v %v", gr, err)
	}

	// Archive: the commit's tree as tar, as the graph builder reads it.
	if rc, commit, err := a.Archive(ctx, k, second); err != nil || commit != second {
		t.Errorf("archive: %q %v", commit, err)
	} else {
		tr, found := tar.NewReader(rc), map[string]string{}
		for {
			h, err := tr.Next()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("archive: %v", err)
				}
				break
			}
			if h.Typeflag == tar.TypeReg {
				b, _ := io.ReadAll(tr)
				found[h.Name] = string(b)
			}
		}
		_ = rc.Close()
		if !strings.Contains(found["cmd/site/main.go"], "fmt.Println(1)") {
			t.Errorf("archive files: %v", found)
		}
	}

	// And as people download it, in one directory.
	for _, format := range []server.ArchiveFormat{server.ArchiveTarGz, server.ArchiveZip} {
		rc, err := a.SourceArchive(ctx, k, second, format, "site-1/")
		if err != nil {
			t.Errorf("%s: %v", format, err)
			continue
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		names := []string{}
		if format == server.ArchiveZip {
			zr, zerr := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			if zerr != nil {
				t.Fatal(err, zerr)
			}
			for _, f := range zr.File {
				names = append(names, f.Name)
			}
		} else {
			gz, zerr := gzip.NewReader(bytes.NewReader(b))
			if zerr != nil {
				t.Fatal(err, zerr)
			}
			tr := tar.NewReader(gz)
			for {
				h, terr := tr.Next()
				if terr != nil {
					break
				}
				names = append(names, h.Name)
			}
		}
		if err != nil || !slices.Contains(names, "site-1/cmd/site/main.go") {
			t.Errorf("%s: %v %v", format, names, err)
		}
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
	t.Parallel()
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

// TestMerge merges on real gitdb: a merge commit, a squash, a conflict
// (its paths), a fast-forward that isn't one, and a target that moved.
func TestMerge(t *testing.T) {
	t.Parallel()
	g, a := start(t)
	k := newRepo(t, a, "merges", true)
	tip := func(b string) string {
		t.Helper()
		c, ok, err := a.Branch(ctx, k, b)
		if err != nil || !ok {
			t.Fatalf("branch %s: %v %v", b, ok, err)
		}
		return c
	}
	branch := func(name string) {
		t.Helper()
		if err := a.UpdateRefs(ctx, k, server.RefUpdate{Name: name, New: tip("main")}); err != nil {
			t.Fatal(err)
		}
	}
	who := api.Signature{Name: "alice", Email: "alice@acme.test", Date: time.Now()}
	branch("f")
	f := g.Push(t, "acme/merges", "f", map[string]string{"f.txt": "f\n"})
	g.Push(t, "acme/merges", "main", map[string]string{"m.txt": "m\n"})
	main := tip("main")

	if _, err := a.Merge(ctx, k, server.Merge{Target: "main", ExpectedTarget: main, Source: f, Method: "fast_forward", Author: who}); err == nil {
		t.Fatal("fast-forwarded a branch that's behind")
	} else if c, ok := errors.AsType[*server.MergeConflict](err); !ok || len(c.Paths) != 0 {
		t.Fatalf("fast-forward: %v", err)
	}
	if _, err := a.Merge(ctx, k, server.Merge{Target: "main", ExpectedTarget: f, Source: f, Method: "merge", Author: who}); !errors.Is(err, server.ErrRefConflict) {
		t.Fatalf("a moved target: %v", err)
	}
	m, err := a.Merge(ctx, k, server.Merge{Target: "main", ExpectedTarget: main, Source: f, Method: "merge", Message: "Merge f\n", Author: who})
	if err != nil {
		t.Fatal(err)
	}
	if m != tip("main") {
		t.Fatalf("main is %s, the merge %s", tip("main"), m)
	}
	cv, _, err := a.CompareView(ctx, k, m, f, true, false)
	if err != nil || cv.Ahead != 0 {
		t.Fatalf("f after the merge: %d ahead, %v", cv.Ahead, err)
	}
	c, _, err := a.CommitView(ctx, k, m)
	if err != nil || len(c.Commit.ParentIds) != 2 || c.Commit.Author.Name != "alice" {
		t.Fatalf("the merge commit %+v: %v", c.Commit, err)
	}

	// Both sides change the README: a conflict, with its path.
	branch("g")
	gt := g.Push(t, "acme/merges", "g", map[string]string{"README.md": "# one way\n"})
	g.Push(t, "acme/merges", "main", map[string]string{"README.md": "# the other\n"})
	cv, _, err = a.CompareView(ctx, k, tip("main"), gt, true, true)
	if err != nil || cv.Mergeable.Mergeable || cv.Mergeable.ConflictedPaths != 1 {
		t.Fatalf("mergeable %+v: %v", cv.Mergeable, err)
	}
	_, err = a.Merge(ctx, k, server.Merge{Target: "main", ExpectedTarget: tip("main"), Source: gt, Method: "squash", Message: "x\n", Author: who})
	if c, ok := errors.AsType[*server.MergeConflict](err); !ok || !slices.Equal(c.Paths, []string{"README.md"}) {
		t.Fatalf("conflict: %v", err)
	}
	// The conflict, its file marked up; resolving it merges main into g.
	cs, err := a.ListConflicts(ctx, k, gt, tip("main"))
	if err != nil || len(cs) != 1 || cs[0].Path != "README.md" || cs[0].Type != "content" ||
		!strings.Contains(cs[0].Merged, "<<<<<<< ") || !strings.Contains(cs[0].Merged, "# one way\n=======\n# the other\n") {
		t.Fatalf("conflicts %+v: %v", cs, err)
	}
	both := "# both ways\n"
	if _, err := a.ResolveConflicts(ctx, k, server.Resolve{Target: "g", ExpectedTarget: tip("main"), Source: tip("main"),
		Message: "Merge main\n", Author: who, Files: map[string]*string{"README.md": &both}}); !errors.Is(err, server.ErrRefConflict) {
		t.Fatalf("a moved head: %v", err)
	}
	r, err := a.ResolveConflicts(ctx, k, server.Resolve{Target: "g", ExpectedTarget: gt, Source: tip("main"),
		Message: "Merge main\n", Author: who, Files: map[string]*string{"README.md": &both}})
	if err != nil || r != tip("g") {
		t.Fatalf("resolve: %s %v", r, err)
	}
	if cs, err := a.ListConflicts(ctx, k, r, tip("main")); err != nil || len(cs) != 0 {
		t.Fatalf("after: %+v %v", cs, err)
	}
	b, _, err := a.BlobView(ctx, k, r, "README.md")
	if err != nil || b.File.Content != both {
		t.Fatalf("README after: %+v %v", b, err)
	}
}

func TestCommitFiles(t *testing.T) {
	t.Parallel()
	_, a := start(t)
	k := newRepo(t, a, "commits", true)
	main, _, err := a.Branch(ctx, k, "main")
	if err != nil {
		t.Fatal(err)
	}
	who := api.Signature{Name: "bob", Email: "bob@acme.test", Date: time.Now()}
	if _, err := a.CommitFiles(ctx, k, server.Commit{Branch: "main", ExpectedTarget: "0000000000000000000000000000000000000000",
		Message: "x\n", Author: who, Files: map[string]string{"README.md": "x\n"}}); !errors.Is(err, server.ErrRefConflict) {
		t.Fatalf("a moved branch: %v", err)
	}
	c, err := a.CommitFiles(ctx, k, server.Commit{Branch: "main", ExpectedTarget: main, Message: "Apply suggestions\n", Author: who,
		Files: map[string]string{"README.md": "# commits, edited\n"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := a.BlobView(ctx, k, c, "README.md")
	if err != nil || b.File.Content != "# commits, edited\n" {
		t.Fatalf("README %q: %v", b.File.Content, err)
	}
	cv, _, err := a.CommitView(ctx, k, c)
	if err != nil || len(cv.Commit.ParentIds) != 1 || cv.Commit.ParentIds[0] != main || cv.Commit.Author.Name != "bob" {
		t.Fatalf("commit %+v: %v", cv.Commit, err)
	}

	// A new branch from c: a file made, over a megabyte and binary, one
	// moved and changed.
	big := bytes.Repeat([]byte{0, 1, 2, 3}, 700<<10)
	n, err := a.CommitFiles(ctx, k, server.Commit{Branch: "edit/x", StartPoint: c, Message: "Edit\n", Author: who, Changes: []server.FileChange{
		{Kind: "create", Path: "data/big.bin", Content: big},
		{Kind: "create", Path: "run.sh", Content: []byte("#!/bin/sh\n"), Executable: true},
		{Kind: "create", Path: "empty"},
		{Kind: "move", Path: "docs/README.md", From: "README.md"},
		{Kind: "update", Path: "docs/README.md", Content: []byte("# moved\n")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if tip, ok, err := a.Branch(ctx, k, "edit/x"); err != nil || !ok || tip != n {
		t.Fatalf("the new branch %s %v %v", tip, ok, err)
	}
	r, size, _, err := a.RawBlob(ctx, k, n, "data/big.bin")
	if err != nil || size != int64(len(big)) {
		t.Fatalf("big.bin: %d %v", size, err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("big.bin came back as %d bytes: %v", len(got), err)
	}
	if b, _, err = a.BlobView(ctx, k, n, "run.sh"); err != nil || b.Mode != api.BlobViewModeN100755 {
		t.Fatalf("run.sh %s: %v", b.Mode, err)
	}
	if b, _, err = a.BlobView(ctx, k, n, "docs/README.md"); err != nil || b.File.Content != "# moved\n" {
		t.Fatalf("the moved file %q: %v", b.File.Content, err)
	}
	if _, err = a.CommitFiles(ctx, k, server.Commit{Branch: "edit/x", ExpectedTarget: n, Message: "Gone\n", Author: who,
		Changes: []server.FileChange{{Kind: "delete", Path: "empty"}}}); err != nil {
		t.Fatal(err)
	}
	var pr *server.Problem
	if _, err = a.CommitFiles(ctx, k, server.Commit{Branch: "main", ExpectedTarget: c, Message: "Again\n", Author: who,
		Changes: []server.FileChange{{Kind: "create", Path: "README.md"}}}); !errors.As(err, &pr) || pr.Status != 409 {
		t.Fatalf("creating over a file: %v", err)
	}

	// An empty repo's first commit.
	bare := newRepo(t, a, "bare", false)
	if _, err = a.CommitFiles(ctx, bare, server.Commit{Branch: "main", Message: "First\n", Author: who,
		Changes: []server.FileChange{{Kind: "create", Path: "a.txt", Content: []byte("a\n")}}}); err != nil {
		t.Fatal(err)
	}
}

// TestForkNetwork: a fork, its branch mirrored into the upstream as
// refs/pull/1/head and merged there, and the upstream fast-forwarded into
// the fork.
func TestForkNetwork(t *testing.T) {
	t.Parallel()
	g, a := start(t)
	g.CreateOrg(t, "bobs")
	up := newRepo(t, a, "widgets", true)
	id := uuid.NewString()
	gid, err := a.Fork(ctx, up, id, "bobs", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	fork := server.RepoKey{ID: id, GitdbID: gid}
	main, ok, err := a.Branch(ctx, fork, "main")
	if err != nil || !ok {
		t.Fatalf("the fork's main: %v %v", ok, err)
	}
	if err := a.UpdateRefs(ctx, fork, server.RefUpdate{Name: "fix", New: main}); err != nil {
		t.Fatal(err)
	}
	who := api.Signature{Name: "bob", Email: "bob@acme.test", Date: time.Now()}
	fix, err := a.CommitFiles(ctx, fork, server.Commit{Branch: "fix", ExpectedTarget: main, Message: "Fix\n", Author: who,
		Files: map[string]string{"README.md": "# fixed\n"}})
	if err != nil {
		t.Fatal(err)
	}
	// The mirror, as Hagane makes it.
	if err := a.UpdateRefs(ctx, up, server.RefUpdate{Name: "refs/pull/1/head", New: fix, Full: true, Source: &fork}); err != nil {
		t.Fatalf("mirror: %v", err)
	}
	if m, ok, err := a.Ref(ctx, up, "refs/pull/1/head"); err != nil || !ok || m != fix {
		t.Fatalf("the mirror: %q %v %v", m, ok, err)
	}
	cv, _, err := a.CompareView(ctx, up, main, fix, true, true)
	if err != nil || cv.Ahead != 1 || !cv.Mergeable.Mergeable {
		t.Fatalf("compare: %d ahead, %+v, %v", cv.Ahead, cv.Mergeable, err)
	}
	merged, err := a.Merge(ctx, up, server.Merge{Target: "main", ExpectedTarget: main, Source: fix, Method: "merge", Message: "Merge\n", Author: who})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	// Sync: the fork's main fast-forwards to the upstream's.
	got, err := a.Merge(ctx, fork, server.Merge{Target: "main", ExpectedTarget: main, Source: merged, Method: "fast_forward", Author: who, SourceRepo: &up})
	if err != nil || got != merged {
		t.Fatalf("sync: %s, %v", got, err)
	}
}

// TestRefStream: a write comes through StreamRefUpdates, with a cursor
// that resumes after it.
func TestRefStream(t *testing.T) {
	t.Parallel()
	_, a := start(t)
	k := newRepo(t, a, "stream", true)
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	got := make(chan server.RefEvent, 16)
	cursors := make(chan string, 16)
	ready := make(chan struct{})
	go func() {
		_ = a.StreamRefUpdates(sctx, "", func(evs []server.RefEvent, c string) error {
			select {
			case <-ready:
			default:
				close(ready)
			}
			for _, e := range evs {
				got <- e
			}
			cursors <- c
			return nil
		})
	}()
	main, _, err := a.Branch(ctx, k, "main")
	if err != nil {
		t.Fatal(err)
	}
	// The stream starts from now: write until it has seen one.
	deadline := time.After(20 * time.Second)
	for n := 0; ; n++ {
		if err := a.UpdateRefs(ctx, k, server.RefUpdate{Name: fmt.Sprintf("b%d", n), New: main}); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-got:
			// On a busy machine the stream can start before the repo's
			// first commit is published, and see that first.
			if len(e.Updates) == 1 && e.Updates[0].Name == "refs/heads/main" && e.Updates[0].Old == "" {
				continue
			}
			if e.Repo.GitdbID != k.GitdbID || len(e.Updates) != 1 || !strings.HasPrefix(e.Updates[0].Name, "refs/heads/b") ||
				e.Updates[0].New != main || e.Updates[0].Old != "" || e.Generation == 0 {
				t.Fatalf("event %+v", e)
			}
			return
		case <-time.After(500 * time.Millisecond):
		case <-deadline:
			t.Fatal("no event from the stream")
		}
	}
}

// TestSpeculativeMerge: a batch on main's tip publishes each candidate at
// its ref and leaves main alone; a conflicting entry is skipped, and one
// already in the stack adds nothing.
func TestSpeculativeMerge(t *testing.T) {
	t.Parallel()
	_, a := start(t)
	k := newRepo(t, a, "queue", true)
	main, _, err := a.Branch(ctx, k, "main")
	if err != nil {
		t.Fatal(err)
	}
	who := api.Signature{Name: "bob", Email: "bob@acme.test", Date: time.Now()}
	tips := map[string]string{}
	for _, b := range []string{"one", "two"} {
		if err := a.UpdateRefs(ctx, k, server.RefUpdate{Name: b, New: main}); err != nil {
			t.Fatal(err)
		}
		c, err := a.CommitFiles(ctx, k, server.Commit{Branch: b, ExpectedTarget: main, Message: b + "\n", Author: who,
			Files: map[string]string{"README.md": "# " + b + "\n"}})
		if err != nil {
			t.Fatal(err)
		}
		tips[b] = c
	}
	if _, err := a.SpeculativeMerge(ctx, k, "main", tips["one"],
		[]server.SpecEntry{{Source: tips["one"], Method: "merge", Author: who}}); !errors.Is(err, server.ErrRefConflict) {
		t.Fatalf("a moved branch: %v", err)
	}
	rs, err := a.SpeculativeMerge(ctx, k, "main", main, []server.SpecEntry{
		{Source: tips["one"], Method: "squash", Message: "One (#1)\n", Ref: "refs/merge-queue/main/1", Author: who},
		{Source: tips["two"], Method: "merge", Message: "Two\n", Ref: "refs/merge-queue/main/2", Author: who},
		{Source: tips["one"], Method: "merge", Message: "One again\n", Ref: "refs/merge-queue/main/3", Author: who},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 3 || rs[0].Skipped || rs[0].Commit == main || !rs[1].Skipped || rs[1].Commit != rs[0].Commit {
		t.Fatalf("results %+v", rs)
	}
	if c, ok, err := a.Ref(ctx, k, "refs/merge-queue/main/1"); err != nil || !ok || c != rs[0].Commit {
		t.Fatalf("candidate ref %q %v %v", c, ok, err)
	}
	if _, ok, _ := a.Ref(ctx, k, "refs/merge-queue/main/2"); ok {
		t.Fatal("a skipped entry's ref was published")
	}
	if now, _, _ := a.Branch(ctx, k, "main"); now != main {
		t.Fatalf("main moved to %s", now)
	}
	// A squash leaves its commits out of the stack: merging them again is a new merge.
	if rs[2].Skipped || rs[2].Commit == rs[0].Commit {
		t.Fatalf("third entry %+v", rs[2])
	}
}

// TestCreateOrg: an org made twice is one org, which takes repos.
func TestCreateOrg(t *testing.T) {
	t.Parallel()
	g, a := start(t)
	for range 2 {
		if err := a.CreateOrg(ctx, "beta"); err != nil {
			t.Fatal(err)
		}
	}
	// Without Hagane as its authz provider (which lets the forge do
	// anything), gitdb needs the forge granted the new org.
	g.Admin(t, "grant", "add", "beta", "--principal", g.Forge, "--role", "admin")
	if _, err := a.CreateRepo(ctx, server.NewRepo{ID: uuid.NewString(), Org: "beta", Name: "first", ObjectFormat: "sha1",
		DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
}

// TestForgeSignatures: with gitdb signing what API writes make, a commit
// Hagane writes verifies as signed by hagane, through ListSigningKeys and
// include_signature; a pushed unsigned commit has no signature.
func TestForgeSignatures(t *testing.T) {
	t.Parallel()
	g := gitdbtest.Start(t, gitdbtest.Options{PostgresDSN: pgtest.Shared(t).SuperDSN(), SigningKeyDir: t.TempDir()})
	g.CreateOrg(t, "acme")
	a, err := gitdb.New(gitdb.Config{Addr: g.APIAddr, Token: g.ForgeToken, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	k := newRepo(t, a, "signed", true)
	main, _, err := a.Branch(ctx, k, "main")
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.CommitFiles(ctx, k, server.Commit{Branch: "main", ExpectedTarget: main, Message: "Edit\n",
		Author: api.Signature{Name: "alice", Email: "alice@acme.test", Date: time.Now()}, Files: map[string]string{"README.md": "x\n"}})
	if err != nil {
		t.Fatal(err)
	}
	pushed := g.Push(t, "acme/signed", "main", map[string]string{"p.txt": "p\n"})
	sigs, err := a.CommitSignatures(ctx, k, []string{c, pushed})
	if err != nil || len(sigs) != 1 || len(sigs[c].Signature) == 0 {
		t.Fatalf("signatures %v: %v", sigs, err)
	}
	fks, err := a.ForgeKeys(ctx)
	if err != nil || len(fks) == 0 {
		t.Fatalf("forge keys %v: %v", fks, err)
	}
	var forge []signing.Key
	for _, f := range fks {
		ks, err := f.Keys()
		if err != nil {
			t.Fatal(err)
		}
		forge = append(forge, ks...)
	}
	none := func([]string) ([]signing.Owned, error) { return nil, nil }
	res, err := signing.Check(sigs[c].Signature, sigs[c].Payload, forge, none, time.Now())
	if err != nil || !res.Verified || res.Signer != "hagane" {
		t.Fatalf("verification %+v: %v", res, err)
	}
}

// TestHistory: commits newest first, each with the paths it changed
// against its parent, the root's against the empty tree; asking again is
// answered the same, from the cache.
func TestHistory(t *testing.T) {
	t.Parallel()
	_, a := start(t)
	k := newRepo(t, a, "history", true)
	tip, _, err := a.Branch(ctx, k, "main")
	if err != nil {
		t.Fatal(err)
	}
	who := api.Signature{Name: "bob", Email: "bob@acme.test", Date: time.Now()}
	for i, files := range []map[string]string{{"README.md": "# one\n"}, {"README.md": "# two\n"}} {
		who.Date = who.Date.Add(time.Minute)
		if tip, err = a.CommitFiles(ctx, k, server.Commit{Branch: "main", ExpectedTarget: tip, Message: fmt.Sprintf("c%d\n", i),
			Author: who, Files: files}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		h, err := a.History(ctx, k, tip, 10, false)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range h {
			s := ""
			for _, ch := range c.Changes {
				s += fmt.Sprintf("%s%v ", ch.Path, ch.Added)
			}
			got = append(got, s)
		}
		if len(h) != 3 || h[0].ID != tip || got[0] != "README.mdfalse " || got[1] != "README.mdfalse " ||
			!strings.Contains(got[2], "README.mdtrue") {
			t.Fatalf("history %q", got)
		}
		if h, err := a.History(ctx, k, tip, 2, true); err != nil || len(h) != 2 {
			t.Fatalf("first-parent history %+v %v", h, err)
		}
	}
}
