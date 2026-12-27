package authz_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestOrgExportImportOnGitdb: an org's export, brought into an empty org
// on a real gitdb under Hagane's provider (E3). The repo's history comes
// over as a bundle, which gitdb takes only for a repo that is being
// imported, and the new repo is the old one's branches at their commits.
func TestOrgExportImportOnGitdb(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// The reconciler scans imported history; the hook holds writes to the rules.
	s := newStackOpts(t, stackOptions{hook: true, reconciler: true})
	alice := s.client(t, fixture.TokenAlice)
	// An org of its own: the fixture's repos aren't in this gitdb.
	if o, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "solo"}); err != nil || o.StatusCode() != 201 {
		t.Fatalf("org: %v %s", err, o.Body)
	}
	c, err := alice.CreateOrgRepositoryWithResponse(ctx, "solo", nil, client.CreateOrgRepositoryJSONRequestBody{Name: "carried", AutoInit: new(true)})
	if err != nil || c.StatusCode() != 201 {
		t.Fatalf("repo: %v %s", err, c.Body)
	}
	topic := s.g.Push(t, "solo/carried", "topic", map[string]string{"b.txt": "two\n"})
	main, _, err := s.git.Branch(ctx, server.RepoKey{GitdbID: gitdbID(t, s, "solo")}, "main")
	if err != nil {
		t.Fatal(err)
	}

	ex := export.New(export.Options{Pool: s.db.App, Blobs: s.blobs, Bundles: s.git, TempDir: t.TempDir()})
	x, err := alice.CreateOrgExportWithResponse(ctx, "solo", client.CreateOrgExport{})
	if err != nil || x.StatusCode() != 202 {
		t.Fatalf("export: %v %s", err, x.Body)
	}
	drain(t, ex.Once)
	if f, err := alice.GetOrgExportWithResponse(ctx, "solo", x.JSON202.Id); err != nil || f.JSON200 == nil || f.JSON200.State != client.ExportFinished {
		t.Fatalf("export: %v %s", err, f.Body)
	}
	o, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "solo-copy"})
	if err != nil || o.StatusCode() != 201 {
		t.Fatalf("org: %v %s", err, o.Body)
	}
	repos := s.srv.ExportRepos()
	if repos == nil {
		t.Fatal("gitdb can't take bundles")
	}
	im := export.NewImporter(export.ImportOptions{Pool: s.db.App, Blobs: s.blobs, Repos: repos, TempDir: t.TempDir()})
	r, err := alice.CreateOrgExportImportWithResponse(ctx, "solo-copy", client.CreateOrgExportImport{FromExport: &x.JSON202.Id})
	if err != nil || r.StatusCode() != 202 {
		t.Fatalf("import: %v %s", err, r.Body)
	}
	drain(t, im.Once)
	g, err := alice.GetOrgExportImportWithResponse(ctx, "solo-copy", r.JSON202.Id)
	if err != nil || g.JSON200 == nil || g.JSON200.State != client.ExportImportFinished {
		t.Fatalf("import: %v %s", err, g.Body)
	}

	k := server.RepoKey{GitdbID: gitdbID(t, s, "solo-copy")}
	for b, want := range map[string]string{"main": main, "topic": topic} {
		if got, ok, err := s.git.Branch(ctx, k, b); err != nil || !ok || got != want {
			t.Errorf("%s: %q %v %v, want %q", b, got, ok, err, want)
		}
	}
	// Open now, the repo takes no bundle: the provider says it isn't
	// being imported.
	if _, err := s.git.ImportBundle(ctx, k.GitdbID, strings.NewReader("# v2 git bundle\n\n")); err == nil {
		t.Error("an open repo took a bundle")
	}
}

// drain runs a worker's Once until it has nothing to do.
func drain(t *testing.T, once func(ctx context.Context) (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		worked, err := once(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatal("the worker didn't finish")
}

// gitdbID is org's repo carried's, in gitdb.
func gitdbID(t *testing.T, s *stack, org string) int64 {
	t.Helper()
	var id int64
	if err := s.db.Super.QueryRow(t.Context(), `SELECT r.gitdb_id FROM repos r JOIN orgs o ON o.id = r.org_id
		WHERE o.login = $1 AND r.name = 'carried' AND NOT r.importing`, org).Scan(&id); err != nil {
		t.Fatalf("%s/carried: %v", org, err)
	}
	return id
}
