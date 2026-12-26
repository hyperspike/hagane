package server_test

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestSearchScale times forge-wide search on a large forge, to say when
// Postgres stops being enough (docs/design/search.md §5). It runs only
// with HAGANE_SEARCH_SCALE=1, and HAGANE_SEARCH_REPOS (default 2000) sets
// the size: 100 issues a repo, two comments an issue. A third of the
// repos are public, a third internal, a third private, with bob writing
// 100 of the private ones.
func TestSearchScale(t *testing.T) {
	t.Parallel()
	if os.Getenv("HAGANE_SEARCH_SCALE") == "" {
		t.Skip("HAGANE_SEARCH_SCALE=1 runs it")
	}
	repos := 2000
	if n, err := strconv.Atoi(os.Getenv("HAGANE_SEARCH_REPOS")); err == nil {
		repos = n
	}
	h, sync := newHarness(t), func() {}
	if n, err := strconv.Atoi(os.Getenv("HAGANE_SEARCH_NODES")); err == nil { // on the distributed index
		ih := newIndexHarness(t, n)
		h, sync = ih.harness, ih.sync
	}
	db := h.srv.DB.Super
	start := time.Now()
	for _, st := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO repos (id, enterprise_id, org_id, name, description, visibility, default_branch, object_format, created_at, updated_at)
		 SELECT gen_random_uuid(), $1, $2, 'repo-' || i, 'Service number ' || i || ' of the ' ||
		        (ARRAY['payments','search','billing','auth','storage'])[1 + i % 5] || ' team',
		        (ARRAY['public','internal','private'])[1 + i % 3], 'main', 'sha1', now(), now()
		 FROM generate_series(1, $3::int) i`, []any{fixture.EnterpriseAcme, fixture.OrgAcme, repos}},
		{`INSERT INTO repo_grants (repo_id, principal_id, role_id)
		 SELECT r.id, $1, (SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'repo' AND name = 'write')
		 FROM repos r WHERE r.visibility = 'private' AND r.name LIKE 'repo-%' ORDER BY r.name LIMIT 100`, []any{fixture.Bob}},
		{`INSERT INTO issues (repo_id, number, title, body, state, closed_at, created_at, updated_at)
		 SELECT r.id, n,
		        (ARRAY['Crash','Panic','Timeout','Leak','Typo','Slow','Flaky'])[1 + (n + length(r.name)) % 7] || ' in ' ||
		        (ARRAY['login','checkout','the importer','search','the cache','webhooks'])[1 + n % 6] ||
		        CASE WHEN n % 97 = 0 AND length(r.name) % 7 = 0 THEN ' zanzibar' ELSE '' END,
		        'Steps to reproduce: open the page, wait, see the error. Expected it to work. Version ' || n,
		        CASE WHEN n % 3 = 0 THEN 'closed' ELSE 'open' END, CASE WHEN n % 3 = 0 THEN now() END,
		        now() - n * interval '1 hour', now()
		 FROM repos r, generate_series(1, 100) n WHERE r.name LIKE 'repo-%'`, nil},
		{`INSERT INTO issue_comments (issue_id, repo_id, body, created_at, updated_at)
		 SELECT i.id, i.repo_id, (ARRAY['Same here','Still broken on main','Fixed by the retry','Can you share logs?'])[1 + (i.number + k) % 4], now(), now()
		 FROM issues i, generate_series(1, 2) k`, nil},
		{`ANALYZE`, nil},
	} {
		if _, err := db.Exec(ctx, st.sql, st.args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, st.sql)
		}
	}
	if os.Getenv("HAGANE_SEARCH_EXPLAIN") != "" {
		// Plans of searches over a second, in the server's log (docker logs).
		var dbname string
		if err := db.QueryRow(ctx, `SELECT current_database()`).Scan(&dbname); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`ALTER DATABASE "` + dbname + `" SET session_preload_libraries = 'auto_explain'`,
			`ALTER DATABASE "` + dbname + `" SET auto_explain.log_min_duration = '1s'`,
			`ALTER DATABASE "` + dbname + `" SET auto_explain.log_analyze = on`,
			`ALTER DATABASE "` + dbname + `" SET auto_explain.log_nested_statements = on`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		h.srv.DB.App.Reset()
	}
	t.Logf("seeded %d repos, %d issues, %d comments in %s", repos, repos*100, repos*200, time.Since(start).Round(time.Millisecond))

	indexing := time.Now()
	sync()
	t.Logf("indexed in %s", time.Since(indexing).Round(time.Millisecond))

	callers := []struct{ name, token string }{
		{"bob (100 private)", fixture.TokenBob}, {"dave (member)", fixture.TokenDave},
		{"carol (public only)", fixture.TokenCarol}, {"anonymous", ""},
	}
	time3 := func(f func() (int, int)) (time.Duration, int, int) {
		var best time.Duration
		var status, total int
		for i := range 3 {
			s := time.Now()
			status, total = f()
			if d := time.Since(s); i == 0 || d < best {
				best = d
			}
		}
		return best, status, total
	}
	issueQs := []string{"crash", "zanzibar", `"the importer" -leak`, "crash is:open", "is:open", "label:bug", "crash sort:updated"}
	repoQs := []string{"repo-17", "billing", "org:acme", "rep"}
	if q := os.Getenv("HAGANE_SEARCH_QUERY"); q != "" { // one issue search, as bob, to read its plan
		issueQs, repoQs, callers = []string{q}, nil, callers[:1]
	}
	for _, q := range issueQs {
		for _, c := range callers {
			cl := h.as(c.token)
			d, status, total := time3(func() (int, int) {
				r, err := cl.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
				if err != nil || r.JSON200 == nil {
					return r.StatusCode(), 0
				}
				return r.StatusCode(), r.JSON200.TotalCount
			})
			t.Logf("issues %-22q %-20s %4d %8d matches %8s", q, c.name, status, total, d.Round(time.Millisecond))
		}
	}
	for _, q := range repoQs {
		for _, c := range callers {
			cl := h.as(c.token)
			d, status, total := time3(func() (int, int) {
				r, err := cl.SearchRepositoriesWithResponse(ctx, &client.SearchRepositoriesParams{Q: q})
				if err != nil || r.JSON200 == nil {
					return r.StatusCode(), 0
				}
				return r.StatusCode(), r.JSON200.TotalCount
			})
			t.Logf("repos  %-22q %-20s %4d %8d matches %8s", q, c.name, status, total, d.Round(time.Millisecond))
		}
	}
}
