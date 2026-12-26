package authz_test

import (
	"testing"

	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"

	"github.com/hyperspike/hagane/internal/authz"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// An import skips the secret scan and every ref rule, so OP_IMPORT is for
// Hagane's own account, acting for no one, on a repo being imported.
func TestImportOp(t *testing.T) {
	t.Parallel()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(t.Context(), d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	const forge, alice, site, widgets = 7, 8, 101, 102
	for _, x := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE principals SET gitdb_id = $1 WHERE id = $2`, []any{alice, fixture.Alice}},
		{`UPDATE repos SET gitdb_id = $1, importing = true WHERE id = $2`, []any{site, fixture.RepoSite}},
		{`UPDATE repos SET gitdb_id = $1 WHERE id = $2`, []any{widgets, fixture.RepoWidgets}},
	} {
		if _, err := d.Super.Exec(t.Context(), x.sql, x.args...); err != nil {
			t.Fatal(err)
		}
	}
	p := authz.New(d.App, authz.Options{ForgeID: forge})
	ask := func(op authzv1.Op, who, acting, repo int64) bool {
		t.Helper()
		res, err := p.Check(t.Context(), &authzv1.CheckRequest{PrincipalId: who, ActingForPrincipalId: acting, RepositoryId: repo, Op: op})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetAllow()
	}
	for _, tc := range []struct {
		name              string
		who, acting, repo int64
		want              bool
	}{
		{"Hagane, importing", forge, 0, site, true},
		{"Hagane, not importing", forge, 0, widgets, false},
		{"Hagane, no such repo", forge, 0, 999, false},
		{"Hagane for an owner", forge, alice, site, false},
		{"an owner", alice, 0, site, false},
		{"nobody", 0, 0, site, false},
	} {
		if got := ask(authzv1.Op_OP_IMPORT, tc.who, tc.acting, tc.repo); got != tc.want {
			t.Errorf("%s: import = %v, want %v", tc.name, got, tc.want)
		}
	}
	// Over git an owner may read a repo being imported, and not write to it.
	if !ask(authzv1.Op_OP_READ, alice, 0, site) || ask(authzv1.Op_OP_WRITE, alice, 0, site) || ask(authzv1.Op_OP_READ, 0, 0, site) {
		t.Error("git access to a repo being imported is wrong")
	}
}
