package store_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store"
)

// TestRepoPermsSetGrants: of the set form of the permission function
// (migration 00079), hagane_app may call only the request's own, and it
// names only the repos the request may do something on. The others take
// any principal and answer for every repo, so they'd list every
// enterprise's repos. That the set form agrees with the per-repo one is
// checked as every test ends (pgtest.DB.CheckRepoPermsSet).
func TestRepoPermsSetGrants(t *testing.T) {
	s := seeded(t)
	for _, call := range []string{
		`SELECT count(*) FROM hagane_effective_repos_perms(NULL, NULL, NULL)`,
		`SELECT count(*) FROM hagane_principal_repos_perms(NULL, NULL)`,
		`SELECT count(*) FROM hagane_own_repos_perms(NULL, NULL)`,
		`SELECT count(*) FROM hagane_visibility_repos_perms(NULL, NULL)`,
	} {
		var n int
		err := s.Pool.QueryRow(ctx, call).Scan(&n)
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s as hagane_app: %v, want permission denied", call, err)
		}
	}
	for _, tc := range []struct {
		name string
		c    store.Caller
		want []string
	}{
		{"anonymous", store.Caller{}, []string{"site"}},
		{"dave (member, no role)", credential(t, s, fixture.TokenDave), []string{"handbook", "site"}},
		{"carol (another enterprise)", credential(t, s, fixture.TokenCarol), []string{"site"}},
		{"alice (owner)", credential(t, s, fixture.TokenAlice), []string{"handbook", "site", "widgets"}},
	} {
		tx, _, err := s.Tx(ctx, tc.c, true)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		var empty int
		err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(r.name ORDER BY r.name) FILTER (WHERE r.name IS NOT NULL), '{}'),
			count(*) FILTER (WHERE cardinality(x.perms) = 0)
			FROM hagane_request_repos_perms(NULL) x LEFT JOIN repos r ON r.id = x.repo_id`).Scan(&got, &empty)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") || empty != 0 {
			t.Errorf("%s: repos %v (%d with no permissions), want %v", tc.name, got, empty, tc.want)
		}
	}
}
