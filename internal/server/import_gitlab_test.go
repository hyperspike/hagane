package server_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestImportedNumbers: in a repo that came from GitLab, a commit written
// before it came closes the issue it meant, by its old number, and one
// written since closes the issue of that number here.
func TestImportedNumbers(t *testing.T) {
	h := refsHarness{newHarness(t), t}
	alice := h.as(fixture.TokenAlice)
	git, W := h.srv.Git, fixture.RepoWidgets
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var is [4]int64
	for i := range is {
		is[i] = h.issue(alice, "widgets", "Issue "+strconv.Itoa(i), "")
	}
	was, meant, linked, elsewhere := is[0], is[1], is[2], is[3]
	n := func(i int64) string { return strconv.FormatInt(i, 10) }
	// The fake's commits are of 21 December 2026. The old issue was: the new
	// one's number is another issue's here.
	finished := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	exec(`INSERT INTO imports (id, enterprise_id, org_id, kind, host, created_at) SELECT '00000000-0000-0000-0000-0000000000a1', enterprise_id, org_id, 'gitlab', 'https://gl.example', now()
		FROM repos WHERE id = $1`, W)
	exec(`INSERT INTO import_repos (id, import_id, position, source, name, visibility, state, repo_id, not_before, updated_at, finished_at)
		VALUES ('00000000-0000-0000-0000-0000000000a2', '00000000-0000-0000-0000-0000000000a1', 1, 'group/sub/widgets', 'widgets', 'private', 'finished', $1, now(), now(), $2)`, W, finished)
	for iid, number := range map[int64]int64{was: meant, 7001: linked, 7002: elsewhere} {
		exec(`INSERT INTO import_numbers VALUES ('00000000-0000-0000-0000-0000000000a2', false, $1, $2)`, iid, number)
	}
	merge := func(branch, message string) {
		t.Helper()
		git.Push(W, branch, message, map[string]string{branch: "x"})
		c, err := alice.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Merge " + branch, Head: branch, Base: "main"})
		want(t, "open", c, err, 201)
		m, err := alice.MergePullWithResponse(ctx, "acme", "widgets", c.JSON201.Number, nil, client.MergePull{})
		want(t, "merge", m, err, 200)
	}
	check := func(what string, open map[int64]bool) {
		t.Helper()
		for i, o := range open {
			if got := h.state(alice, "widgets", i); (got == "open") != o {
				t.Errorf("%s: #%d is %s", what, i, got)
			}
		}
	}
	merge("feature/x", "Old\n\nCloses #"+n(was)+" and https://gl.example/group/sub/widgets/-/issues/7001, closes other/project#7002, closes !7002, closes #9999")
	check("old", map[int64]bool{was: true, meant: false, linked: false, elsewhere: true})

	exec(`UPDATE import_repos SET finished_at = $1`, finished.AddDate(0, 0, -7))
	git.Push(W, "main", "New\n\nFixes nothing", map[string]string{"m": "1"})
	merge("feature/x", "New\n\nCloses #"+n(was)+", closes #7002")
	check("new", map[int64]bool{was: false, elsewhere: true})
}

// TestImportRows: an issue that is confidential there, or doesn't say, is
// confidential from the moment it is here; and a number is given once.
func TestImportRows(t *testing.T) {
	h := newHarness(t)
	W := fixture.RepoWidgets
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const row, lease = "00000000-0000-0000-0000-0000000000a2", "00000000-0000-0000-0000-0000000000a3"
	exec(`INSERT INTO imports (id, enterprise_id, org_id, kind, host, created_at) SELECT '00000000-0000-0000-0000-0000000000a1', enterprise_id, org_id, 'gitlab', 'https://gl.example', now()
		FROM repos WHERE id = $1`, W)
	exec(`INSERT INTO import_repos (id, import_id, position, source, name, visibility, state, repo_id, not_before, updated_at, lease)
		VALUES ($1, '00000000-0000-0000-0000-0000000000a1', 1, 'g/widgets', 'widgets', 'private', 'importing', $2, now(), now(), $3)`, row, W, lease)
	exec(`UPDATE repos SET importing = true WHERE id = $1`, W)
	write := func(flags ...string) {
		t.Helper()
		rows := "["
		for i, f := range flags {
			if i > 0 {
				rows += ","
			}
			n := strconv.Itoa(9000 + i)
			rows += `{"id":"` + n + `","node":"","number":` + n + `,"title":"t","body":"b","state":"open","labels":[],"assignees":[],"locked":false,"comments":0,"reactions":0,
				"created_at":"2024-01-01T00:00:00Z","updated_at":"2024-01-01T00:00:00Z",` + f + `}`
		}
		exec(`SELECT hagane_import_issues($1, $2, $3::jsonb, '', now())`, row, lease, rows+"]")
	}
	check := func(what string, want ...bool) {
		t.Helper()
		for i, w := range want {
			var got bool
			if err := h.srv.DB.Super.QueryRow(ctx, `SELECT confidential FROM issues WHERE repo_id = $1 AND number = $2`, W, 9000+i).Scan(&got); err != nil || got != w {
				t.Errorf("%s, %d: %v, %v", what, 9000+i, got, err)
			}
		}
	}
	write(`"pull":false,"confidential":true`, `"pull":false,"confidential":false`, `"pull":false`, `"pull":true,"confidential":false`)
	check("at first", true, false, true, false)
	// A sync takes a change either way, whatever updated_at says.
	write(`"pull":false,"confidential":false`, `"pull":false,"confidential":true`)
	check("changed", false, true, true, false)

	exec(`SELECT hagane_import_number($1, $2, '[{"merge":false,"iid":1,"number":1},{"merge":true,"iid":1,"number":2}]')`, row, lease)
	exec(`SELECT hagane_import_number($1, $2, '[{"merge":false,"iid":1,"number":3},{"merge":true,"iid":2,"number":4}]')`, row, lease)
	var got string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT string_agg(merge || ' ' || iid || ' ' || number, ', ' ORDER BY number) FROM import_numbers`).Scan(&got); err != nil || got != "false 1 1, true 1 2, true 2 4" {
		t.Errorf("%s, %v", got, err)
	}
}
