package server_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
)

func TestImportPlanning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	zoe := githubtest.Account{ID: 502, Login: "zoe"}
	bug, epic := &githubtest.IssueType{ID: 1, Name: "Bug", Color: "red"}, &githubtest.IssueType{ID: 2, Name: "Saga", Color: "purple"}
	prio := &githubtest.Field{ID: 31, Name: "Priority", Kind: "single_select", Options: []githubtest.FieldOption{{ID: 1, Name: "P0", Color: "red"}, {ID: 2, Name: "P1", Color: "orange"}}}
	effort := &githubtest.Field{ID: 32, Name: "Effort", Kind: "number"}
	notes := &githubtest.Field{ID: 33, Name: "Notes", Kind: "text"}
	five := 5.0
	ids := int64(1000)
	issue := func(n int64, title string) *githubtest.Issue {
		ids++
		return &githubtest.Issue{ID: ids, Number: n, Title: title, By: zoe, At: at, Updated: at}
	}
	k1, k2, k3 := issue(1, "Saga"), issue(2, "Part one"), issue(3, "Part two")
	k1.Type, k1.Values = epic, []githubtest.Value{{Field: effort, Value: 5}, {Field: notes, Value: "see the doc", Nameless: true}}
	k1.SubIssues = []githubtest.Ref{{Number: 2}, {Repo: "old-acme/lib", Number: 1}, {Number: 3}, {Repo: "far-co/away", Number: 1}}
	k1.BlockedBy = []githubtest.Ref{{Repo: "old-acme/outside", Number: 1}}
	k2.Type, k2.Values = bug, []githubtest.Value{{Field: prio, Option: 2}}
	k3.BlockedBy = []githubtest.Ref{{Number: 2}}
	pull := issue(5, "A pull")
	pull.Pull = &githubtest.Pull{HeadRef: "p", BaseRef: "main", HeadSHA: "x", BaseSHA: "y"}
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{k1, k2, k3, pull}}
	l1 := issue(1, "In lib")
	l1.Values = []githubtest.Value{{Field: prio, Option: 1}, {Field: effort, Value: five}}
	lib := &githubtest.Repo{ID: 8, FullName: "old-acme/lib", Branches: []string{"main"}, Issues: []*githubtest.Issue{l1}}
	outside := &githubtest.Repo{ID: 9, FullName: "old-acme/outside", Branches: []string{"main"}, Issues: []*githubtest.Issue{issue(1, "Outside")}}
	away := &githubtest.Repo{ID: 10, FullName: "far-co/away", Branches: []string{"main"}, Issues: []*githubtest.Issue{issue(1, "Far away")}}
	gh := h.github(kit, lib, outside, away)
	three := 3.0
	board := &githubtest.Project{ID: 1, Owner: "old-acme", Number: 4, Title: "Roadmap", Linked: []string{"old-acme/kit"},
		Fields: []*githubtest.ProjectField{{ID: "F_title", Name: "Title", Type: "TITLE"},
			{ID: "F_status", Name: "Status", Type: "SINGLE_SELECT", Options: []githubtest.ProjectOption{{ID: "s1", Name: "Todo", Color: "GREEN"}, {ID: "s2", Name: "In progress", Color: "YELLOW"}, {ID: "s3", Name: "Done", Color: "PURPLE"}}},
			{ID: "F_size", Name: "Size", Type: "NUMBER"},
			{ID: "F_sprint", Name: "Sprint", Type: "ITERATION", Duration: 14, Spans: []githubtest.Span{{ID: "i2", Title: "Sprint 2", Start: "2021-05-15", Duration: 14}},
				Completed: []githubtest.Span{{ID: "i1", Title: "Sprint 1", Start: "2021-05-01", Duration: 14}}},
			{ID: "F_tracks", Name: "Tracks", Type: "TRACKS"}},
		Views: []*githubtest.ProjectView{{Number: 1, Name: "Board", Layout: "BOARD_LAYOUT", Fields: []string{"F_title", "F_status", "F_size"}, Column: "F_status"},
			{Number: 2, Name: "Plan", Layout: "ROADMAP_LAYOUT", Filter: "is:open", SortBy: "F_size"}},
		Workflows: []*githubtest.Workflow{{Number: 1, Name: "Item added to project", Enabled: true}, {Number: 2, Name: "Item closed", Enabled: false},
			{Number: 3, Name: "Auto-add to project", Enabled: true}},
		Items: []*githubtest.Item{
			{ID: "I1", Repo: "old-acme/kit", Number: 1, Values: []githubtest.ItemValue{{Field: "F_status", Option: "s2"}, {Field: "F_size", Number: &three}, {Field: "F_sprint", Span: "i1"}}},
			{ID: "I2", Repo: "old-acme/kit", Number: 5},
			{ID: "I3", Repo: "old-acme/lib", Number: 1, Archived: true},
			{ID: "I4", Draft: "Write the docs", Body: "soon"},
			{ID: "I5", Repo: "old-acme/outside", Number: 1},
			{ID: "I6", Repo: "old-acme/hidden", Number: 1}}}
	// zoe's own project, linked to lib: it comes. mallory's holds kit#1,
	// as anyone's may hold a public issue: it doesn't.
	lone := &githubtest.Project{ID: 2, Owner: "zoe", User: true, Number: 5, Title: "Lib only", Linked: []string{"old-acme/lib"},
		Items: []*githubtest.Item{{ID: "J1", Repo: "old-acme/lib", Number: 1}}}
	theirs := &githubtest.Project{ID: 3, Owner: "mallory", User: true, Number: 1, Title: "Mallory's",
		Items: []*githubtest.Item{{ID: "M1", Repo: "old-acme/kit", Number: 1}}}
	gh.With(func() {
		gh.Fields = map[string][]*githubtest.Field{"old-acme": {prio, effort, notes}}
		gh.Projects = []*githubtest.Project{board, lone, theirs}
	})
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"},
		gh.URL + "/old-acme/lib.git": {"refs/heads/main": "# lib\n"}}
	conn := h.connect(gh, "acme")
	super := h.srv.DB.Super
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := super.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	// far-co/away came before, to another org of the enterprise: alice may
	// read it, but sub-issues stay within one owner.
	exec(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ('77777777-7777-4777-8777-777777777777', $1, 'beta', 'Beta', 'beta')`, fixture.EnterpriseAcme)
	exec(`INSERT INTO org_members (org_id, principal_id, role_id) SELECT '77777777-7777-4777-8777-777777777777', $1, r.id FROM roles r
		WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`, fixture.Alice)
	// As an earlier import into beta left it.
	exec(`INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
			VALUES ('88888888-8888-4888-8888-888888888888', $1, '77777777-7777-4777-8777-777777777777', 'away', 'private', 'main', 'sha1', now(), now())`, fixture.EnterpriseAcme)
	exec(`INSERT INTO issues (repo_id, number, title, created_at, updated_at, imported_at)
			VALUES ('88888888-8888-4888-8888-888888888888', 1, 'Far away', now(), now(), now())`)
	exec(`INSERT INTO imports (id, enterprise_id, org_id, kind, host, created_by, created_at) SELECT gen_random_uuid(), $1,
			'77777777-7777-4777-8777-777777777777', c.kind, c.host, $2, now() FROM import_connections c WHERE c.id = $3`, fixture.EnterpriseAcme, fixture.Alice, conn)
	exec(`INSERT INTO import_repos (import_id, position, source, name, visibility, state, phase, repo_id, not_before, updated_at)
			SELECT i.id, 0, 'far-co/away', 'away', 'private', 'imported', 'scan', '88888888-8888-4888-8888-888888888888', now(), now()
			FROM imports i WHERE i.org_id = '77777777-7777-4777-8777-777777777777'`)

	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn,
		Repos: []client.CreateImportRepo{{Source: "old-acme/kit"}, {Source: "old-acme/lib"}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	reports := func() map[string]client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		out := map[string]client.ImportRepo{}
		for _, r := range *g.JSON200.Repos {
			if r.State != client.ImportRepoStateImported {
				t.Fatalf("%s: %s in %s: %s", r.Source, r.State, r.Phase, r.Problem)
			}
			out[r.Source] = r
		}
		return out
	}
	rs := reports()
	kr, lr := rs["old-acme/kit"].Report, rs["old-acme/lib"].Report
	n := func(c *client.ImportCount) string {
		if c == nil {
			return "none"
		}
		w := 0
		if c.Waiting != nil {
			w = *c.Waiting
		}
		return fmt.Sprintf("%d/%d/%d", c.Arrived, c.Source, w)
	}
	left := func(r client.ImportReport) []string {
		var out []string
		for _, l := range *r.LeftOut {
			out = append(out, fmt.Sprintf("%s %d", l.Kind, l.Count))
		}
		slices.Sort(out)
		return out
	}
	// Four sub-issues of kit#1: away's is another owner's. One link is to
	// a repo not brought.
	if got := n(kr.SubIssues) + " " + n(kr.IssueLinks) + " " + n(kr.FieldValues) + " " + n(kr.Projects) + " " + n(kr.ProjectItems); got != "3/4/0 1/2/0 3/3/0 1/1/0 3/5/0" {
		t.Errorf("kit counts %s", got)
	}
	if got := n(lr.FieldValues) + " " + n(lr.Projects) + " " + n(lr.ProjectItems); got != "2/2/0 2/2/0 2/2/0" {
		t.Errorf("lib counts %s", got)
	}
	// zoe's own project came into acme, and the report says so.
	if p := lr.PersonalProjects; p == nil || *p != 1 || kr.PersonalProjects != nil {
		t.Errorf("personal projects %v %v", p, kr.PersonalProjects)
	}
	if got, want := strings.Join(left(kr), ", "), "issue_link 1, project 1, project_field 1, project_item 1, project_item 1, project_workflow 1, sub_issue 1"; got != want {
		t.Errorf("kit left out %s, want %s", got, want)
	}

	// The sub-issues, in their order.
	var order string
	if err := super.QueryRow(ctx, `SELECT string_agg(r.name || '#' || c.number, ' ' ORDER BY c.sub_issue_rank) FROM issues c
		JOIN issues p ON p.id = c.parent_id JOIN repos r ON r.id = c.repo_id JOIN repos pr ON pr.id = p.repo_id
		WHERE pr.name = 'kit' AND p.number = 1`).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if order != "kit#2 lib#1 kit#3" {
		t.Errorf("sub-issues %q", order)
	}
	if n := count(`SELECT count(*) FROM issue_links l JOIN issues s ON s.id = l.source_id JOIN issues g ON g.id = l.target_id
		WHERE s.number = 2 AND g.number = 3 AND l.kind = 'blocks' AND l.created_by IS NULL`); n != 1 {
		t.Errorf("%d blocks", n)
	}
	// Types and fields, the owner's by name or made.
	if got := count(`SELECT count(*) FROM issues i JOIN issue_types y ON y.id = i.type_id JOIN repos r ON r.id = i.repo_id
		WHERE r.name = 'kit' AND ((i.number = 1 AND y.name = 'Saga') OR (i.number = 2 AND y.name = 'Bug'))`); got != 2 {
		t.Errorf("%d typed", got)
	}
	if got := count(`SELECT count(*) FROM issue_fields WHERE org_id = $1 AND name IN ('Priority', 'Effort', 'Notes')`, fixture.OrgAcme); got != 3 {
		t.Errorf("%d fields", got)
	}
	if got := count(`SELECT count(*) FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id JOIN issues i ON i.id = v.issue_id
		WHERE (f.name = 'Notes' AND v.text_value = 'see the doc') OR (f.name = 'Effort' AND v.number_value = 5)
		   OR (f.name = 'Priority' AND v.option_id::text = (SELECT o->>'id' FROM jsonb_array_elements(f.options) o WHERE o->>'name' = 'P1'))`); got != 4 {
		t.Errorf("%d values", got)
	}
	// The project, private, with its fields, views and workflows.
	var pid, title, base string
	var public bool
	if err := super.QueryRow(ctx, `SELECT id::text, title, public, base_role FROM projects WHERE org_id = $1 AND title = 'Roadmap'`, fixture.OrgAcme).
		Scan(&pid, &title, &public, &base); err != nil {
		t.Fatal(err)
	}
	if public || base != "none" {
		t.Errorf("public %v, base %s", public, base)
	}
	var fields, views, flows string
	if err := super.QueryRow(ctx, `SELECT (SELECT string_agg(name || ':' || kind, ' ' ORDER BY position) FROM project_fields WHERE project_id = $1),
		(SELECT string_agg(number || ':' || name || ':' || layout || ':' || coalesce((SELECT f.name FROM project_fields f WHERE f.id::text = v.column_field), '-')
		  || ':' || cardinality(v.fields), ' ' ORDER BY number) FROM project_views v WHERE project_id = $1),
		(SELECT string_agg(w.kind || ':' || w.enabled || ':' || coalesce((SELECT o->>'name' FROM project_fields f, jsonb_array_elements(f.options) o
		  WHERE f.id = w.field_id AND o->>'id' = w.option_id::text), '-'), ' ' ORDER BY w.kind) FROM project_workflows w WHERE project_id = $1)`, pid).
		Scan(&fields, &views, &flows); err != nil {
		t.Fatal(err)
	}
	if fields != "Status:single_select Size:number Sprint:iteration" {
		t.Errorf("fields %s", fields)
	}
	if views != "1:Board:board:Status:3 2:Plan:roadmap:-:0" {
		t.Errorf("views %s", views)
	}
	if !strings.Contains(flows, "item_added:true:Todo") || !strings.Contains(flows, "item_closed:false:Done") || !strings.Contains(flows, "auto_add:false:-") {
		t.Errorf("workflows %s", flows)
	}
	var items string
	if err := super.QueryRow(ctx, `SELECT string_agg(coalesce(r.name || '#' || i.number, it.draft_title) || ':' || (it.archived_at IS NOT NULL) || ':' ||
		coalesce((SELECT string_agg(f.name || '=' || coalesce(v.text_value, v.number_value::text, (SELECT o->>'name' FROM jsonb_array_elements(f.options) o
		  WHERE o->>'id' = v.option_id::text), (SELECT x->>'title' FROM jsonb_array_elements(f.iteration->'iterations') x WHERE x->>'id' = v.iteration_id::text)), ','
		  ORDER BY f.position) FROM project_item_values v JOIN project_fields f ON f.id = v.field_id WHERE v.item_id = it.id), ''), ' '
		ORDER BY coalesce(r.name || '#' || i.number, it.draft_title))
		FROM project_items it LEFT JOIN issues i ON i.id = it.issue_id LEFT JOIN repos r ON r.id = i.repo_id WHERE it.project_id = $1`, pid).Scan(&items); err != nil {
		t.Fatal(err)
	}
	// Values as the source has them: none is set here that isn't there.
	if want := "Write the docs:false: kit#1:false:Status=In progress,Size=3,Sprint=Sprint 1 kit#5:false: lib#1:true:"; items != want {
		t.Errorf("items %s\nwant  %s", items, want)
	}
	if n := count(`SELECT count(*) FROM issue_events e JOIN issues i ON i.id = e.issue_id JOIN repos r ON r.id = i.repo_id WHERE r.name IN ('kit', 'lib')
		AND e.kind NOT IN ('labeled', 'closed', 'reopened', 'renamed', 'milestoned', 'assigned')`); n != 0 {
		t.Errorf("%d events", n)
	}
	if n := count(`SELECT count(*) FROM projects WHERE title = 'Mallory''s'`); n != 0 {
		t.Errorf("someone else's project came")
	}

	// A sync with nothing new writes nothing; one with a sub-issue gone
	// takes it away, and an item gone there goes here.
	written := func() string {
		var s string
		if err := super.QueryRow(ctx, `SELECT string_agg(x, ' ' ORDER BY x) FROM (
			SELECT 'i' || id || xmin::text AS x FROM issues UNION ALL SELECT 'l' || source_id || target_id || xmin::text FROM issue_links
			UNION ALL SELECT 'v' || issue_id || field_id || xmin::text FROM issue_field_values
			UNION ALL SELECT 'p' || id || xmin::text FROM project_items UNION ALL SELECT 'f' || id || xmin::text FROM project_fields
			UNION ALL SELECT 'w' || item_id || field_id || xmin::text FROM project_item_values) w`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := written()
	h.srv.Advance(time.Hour)
	y, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	reports()
	if after := written(); after != before {
		b, a := strings.Fields(before), strings.Fields(after)
		t.Errorf("an idle sync wrote rows: %v", slices.DeleteFunc(a, func(x string) bool { return slices.Contains(b, x) }))
	}
	// What people do here meanwhile stands: kit#3 is given another
	// parent, kit#2 another type and a value of its own, kit#1 and kit#3
	// a link, and the board kit#3 and a view, and loses view 2.
	issueID := func(repo string, n int) (id string) {
		t.Helper()
		if err := super.QueryRow(ctx, `SELECT i.id::text FROM issues i JOIN repos r ON r.id = i.repo_id WHERE r.name = $1 AND i.number = $2`, repo, n).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	kit1, kit2, kit3 := issueID("kit", 1), issueID("kit", 2), issueID("kit", 3)
	exec(`UPDATE issues SET parent_id = NULL WHERE id = $1`, kit3)
	exec(`UPDATE issues SET parent_id = $1 WHERE id = $2`, issueID("lib", 1), kit3)
	exec(`UPDATE issues SET type_id = (SELECT id FROM issue_types WHERE org_id = $1 AND name = 'Saga') WHERE id = $2`, fixture.OrgAcme, kit2)
	exec(`UPDATE issue_field_values SET option_id = (SELECT (o->>'id')::uuid FROM issue_fields f, jsonb_array_elements(f.options) o
		WHERE f.org_id = $1 AND f.name = 'Priority' AND o->>'name' = 'P0') WHERE issue_id = $2`, fixture.OrgAcme, kit2)
	exec(`INSERT INTO issue_links (source_id, target_id, kind, created_at, created_by) VALUES (least($1::uuid, $2::uuid), greatest($1::uuid, $2::uuid), 'relates_to', now(), $3)`,
		kit1, kit3, fixture.Alice)
	exec(`INSERT INTO project_items (project_id, issue_id, repo_id, created_at, updated_at, creator_id) SELECT $1, i.id, i.repo_id, now(), now(), $3
		FROM issues i WHERE i.id = $2`, pid, kit3, fixture.Alice)
	exec(`DELETE FROM project_views WHERE project_id = $1 AND name = 'Plan'`, pid)
	// And takes away what the import made: the link kit#2 to kit#3, the
	// board's Size field and its kit#1 item. lib#1 is taken from kit#1
	// and given it again, which makes it theirs.
	exec(`DELETE FROM issue_links WHERE source_id = $1 AND target_id = $2 AND kind = 'blocks'`, kit2, kit3)
	exec(`DELETE FROM project_fields WHERE project_id = $1 AND name = 'Size'`, pid)
	exec(`DELETE FROM project_items WHERE project_id = $1 AND issue_id = $2`, pid, kit1)
	lib1 := issueID("lib", 1)
	exec(`UPDATE issues SET parent_id = NULL WHERE id = $1`, lib1)
	exec(`UPDATE issues SET parent_id = $1 WHERE id = $2`, kit1, lib1)
	exec(`INSERT INTO project_views (project_id, name, layout, created_at, updated_at) VALUES ($1, 'Mine', 'table', now(), now())`, pid)
	h.srv.Advance(time.Hour)
	gh.With(func() {
		k3.Updated = at.Add(time.Hour)
		k2.Updated = at.Add(time.Hour)
		board.Views[0].Name = "Board two"
		// Neither kit#2 nor lib#1 is kit#1's there any more.
		k1.SubIssues = k1.SubIssues[2:]
		k1.Updated = at.Add(time.Hour)
		board.Items = slices.DeleteFunc(board.Items, func(it *githubtest.Item) bool { return it.ID == "I2" })
	})
	y, err = alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	reports()
	if got := count(`SELECT count(*) FROM issues c JOIN issues p ON p.id = c.parent_id WHERE p.number = 1 AND p.repo_id = c.repo_id AND c.number = 2`); got != 0 {
		t.Errorf("kit#2 is still a sub-issue")
	}
	if got := count(`SELECT count(*) FROM project_items WHERE project_id = $1`, pid); got != 3 {
		t.Errorf("%d items after the sync", got)
	}
	if got := count(`SELECT count(*) FROM project_items WHERE project_id = $1 AND issue_id = $2`, pid, kit1); got != 0 {
		t.Errorf("the item deleted here came again")
	}
	if got := count(`SELECT count(*) FROM project_fields WHERE project_id = $1 AND name = 'Size'`, pid); got != 0 {
		t.Errorf("the field deleted here came again")
	}
	if got := count(`SELECT count(*) FROM issue_links WHERE source_id = $1 AND target_id = $2`, kit2, kit3); got != 0 {
		t.Errorf("the link taken away here came again")
	}
	if got := count(`SELECT count(*) FROM issues WHERE id = $1 AND parent_id = $2`, lib1, kit1); got != 1 {
		t.Errorf("lib#1, given kit#1 again here, was taken from it")
	}
	if got := count(`SELECT count(*) FROM issues WHERE id = $1 AND parent_id = $2`, kit3, issueID("lib", 1)); got != 1 {
		t.Errorf("kit#3's parent set here was replaced")
	}
	if got := count(`SELECT count(*) FROM issues i JOIN issue_types y ON y.id = i.type_id WHERE i.id = $1 AND y.name = 'Saga'`, kit2); got != 1 {
		t.Errorf("kit#2's type set here was replaced")
	}
	if got := count(`SELECT count(*) FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id, jsonb_array_elements(f.options) o
		WHERE v.issue_id = $1 AND o->>'id' = v.option_id::text AND o->>'name' = 'P0'`, kit2); got != 1 {
		t.Errorf("kit#2's value set here was replaced")
	}
	if got := count(`SELECT count(*) FROM issue_links WHERE kind = 'relates_to' AND created_by = $1`, fixture.Alice); got != 1 {
		t.Errorf("the link made here went")
	}
	if got := count(`SELECT count(*) FROM project_items WHERE project_id = $1 AND issue_id = $2 AND creator_id = $3`, pid, kit3, fixture.Alice); got != 1 {
		t.Errorf("the item added here went")
	}
	var names string
	if err := super.QueryRow(ctx, `SELECT string_agg(name, ' ' ORDER BY name) FROM project_views WHERE project_id = $1`, pid).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != "Board two Mine" {
		t.Errorf("views after the sync %q", names)
	}
	kr = reports()["old-acme/kit"].Report
	if !slices.ContainsFunc(*kr.LeftOut, func(l client.ImportLeftOut) bool {
		return l.Kind == "sub_issue" && strings.Contains(l.Why, "took it away")
	}) {
		t.Errorf("the report doesn't say kit#3 kept its parent: %v", *kr.LeftOut)
	}

	// A project deleted here isn't made again, and the report says so.
	exec(`DELETE FROM projects WHERE id = $1`, pid)
	h.srv.Advance(time.Hour)
	y, err = alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	kr = reports()["old-acme/kit"].Report
	if n := count(`SELECT count(*) FROM projects WHERE org_id = $1 AND title = 'Roadmap'`, fixture.OrgAcme); n != 0 {
		t.Errorf("the project deleted here came again")
	}
	if !slices.ContainsFunc(*kr.LeftOut, func(l client.ImportLeftOut) bool {
		return l.Kind == "project" && strings.Contains(l.Why, "deleted here")
	}) {
		t.Errorf("the report doesn't say the project was deleted here: %v", *kr.LeftOut)
	}
}

// Without the projects permission, the rest comes and the report says so.
func TestImportPlanningNoProjects(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	one := &githubtest.Issue{ID: 1, Number: 1, Title: "One", At: at, Updated: at, SubIssues: []githubtest.Ref{{Number: 2}}}
	two := &githubtest.Issue{ID: 2, Number: 2, Title: "Two", At: at, Updated: at}
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{one, two}}
	gh := h.github(kit)
	gh.With(func() {
		gh.Missing = []string{"organization_projects"}
		gh.Projects = []*githubtest.Project{{ID: 1, Owner: "old-acme", Number: 1, Title: "P", Linked: []string{"old-acme/kit"}}}
	})
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"}}
	conn := h.connect(gh, "acme")
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/kit"}}})
	want(t, "plan", c, err, 201)
	h.work()
	s, err := alice.StartImportWithResponse(ctx, "acme", c.JSON201.Id)
	want(t, "start", s, err, 200)
	h.work()
	g, err := alice.GetImportWithResponse(ctx, "acme", c.JSON201.Id)
	want(t, "get", g, err, 200)
	r := (*g.JSON200.Repos)[0]
	if r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if r.Report.SubIssues == nil || r.Report.SubIssues.Arrived != 1 {
		t.Errorf("sub-issues %+v", r.Report.SubIssues)
	}
	if l := *r.Report.LeftOut; len(l) != 1 || l[0].Kind != client.ImportLeftProject || !strings.Contains(l[0].Why, "organization projects") {
		t.Errorf("left out %+v", l)
	}
	if n := r.Report.Projects; n == nil || n.Source != 0 {
		t.Errorf("projects %+v", n)
	}
}

// TestImportPlanningConfidential: an issue the import's starter can't read
// isn't linked, and nothing of it shows: not in the report, the project,
// the events or a timeline. An issue made confidential here stays so
// through its links and its project item, and a sync keeps it so.
func TestImportPlanningConfidential(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	super := h.srv.DB.Super
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := super.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// dave may import, and reads the org's repos, but not their
	// confidential issues, and not beta's private vault.
	exec(`INSERT INTO roles (id, enterprise_id, level, name, repo_role_id) SELECT '99999999-9999-4999-8999-999999999999', $1, 'org', 'importer', r.id
		FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'read'`, fixture.EnterpriseAcme)
	exec(`INSERT INTO role_permissions (role_id, permission) SELECT '99999999-9999-4999-8999-999999999999'::uuid, p.permission FROM role_permissions p
		JOIN roles r ON r.id = p.role_id WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member'
		UNION SELECT '99999999-9999-4999-8999-999999999999'::uuid, x FROM unnest(ARRAY['org.imports.read', 'org.imports.write']) x`)
	exec(`UPDATE org_members SET role_id = '99999999-9999-4999-8999-999999999999' WHERE org_id = $1 AND principal_id = $2`, fixture.OrgAcme, fixture.Dave)
	exec(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ('77777777-7777-4777-8777-777777777777', $1, 'beta', 'Beta', 'beta')`, fixture.EnterpriseAcme)
	exec(`INSERT INTO repos (id, enterprise_id, org_id, name, visibility, default_branch, object_format, created_at, updated_at)
		VALUES ('88888888-8888-4888-8888-888888888888', $1, '77777777-7777-4777-8777-777777777777', 'vault', 'private', 'main', 'sha1', now(), now())`, fixture.EnterpriseAcme)
	exec(`INSERT INTO issues (id, repo_id, number, title, created_at, updated_at, imported_at)
		VALUES ('aaaaaaaa-0000-4000-8000-000000000001', '88888888-8888-4888-8888-888888888888', 901, 'Secret plans', now(), now(), now())`)
	exec(`INSERT INTO issues (id, repo_id, number, title, confidential, author_id, created_at, updated_at, imported_at)
		VALUES ('aaaaaaaa-0000-4000-8000-000000000002', $1, 902, 'Hidden thing', true, $2, now(), now(), now())`, fixture.RepoSite, fixture.Alice)

	zoe := githubtest.Account{ID: 502, Login: "zoe"}
	issue := func(id, n int64, title string) *githubtest.Issue {
		return &githubtest.Issue{ID: id, Number: n, Title: title, By: zoe, At: at, Updated: at}
	}
	k1, k2, k3 := issue(1, 1, "Top"), issue(2, 2, "Middle"), issue(3, 3, "Last")
	// dave may not make acme's types or fields, nor add an option.
	k1.Type = &githubtest.IssueType{ID: 1, Name: "Saga", Color: "purple"}
	size := &githubtest.Field{ID: 40, Name: "Size", Kind: "number"}
	tier := &githubtest.Field{ID: 41, Name: "Tier", Kind: "single_select", Options: []githubtest.FieldOption{{ID: 1, Name: "Gold", Color: "yellow"}}}
	k1.Values = []githubtest.Value{{Field: size, Value: 3}, {Field: tier, Option: 1}}
	exec(`INSERT INTO issue_fields (org_id, name, kind, options, position, created_at, updated_at) VALUES ($1, 'Tier', 'single_select',
		jsonb_build_array(jsonb_build_object('id', gen_random_uuid(), 'name', 'Silver', 'color', 'gray')), 0, now(), now())`, fixture.OrgAcme)
	k1.SubIssues = []githubtest.Ref{{Repo: "old-acme/widgets", Number: 901}, {Number: 2}}
	k2.BlockedBy = []githubtest.Ref{{Repo: "old-acme/site", Number: 902}}
	k3.BlockedBy = []githubtest.Ref{{Number: 2}}
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{k1, k2, k3}}
	widgets := &githubtest.Repo{ID: 8, FullName: "old-acme/widgets", Branches: []string{"main"}, Issues: []*githubtest.Issue{issue(11, 901, "Secret plans")}}
	site := &githubtest.Repo{ID: 9, FullName: "old-acme/site", Branches: []string{"main"}, Issues: []*githubtest.Issue{issue(12, 902, "Hidden thing")}}
	gh := h.github(kit, widgets, site)
	board := &githubtest.Project{ID: 1, Owner: "old-acme", Number: 1, Title: "Board", Linked: []string{"old-acme/kit"},
		Items: []*githubtest.Item{{ID: "I1", Repo: "old-acme/kit", Number: 1}, {ID: "I2", Repo: "old-acme/kit", Number: 2}, {ID: "I3", Repo: "old-acme/kit", Number: 3},
			{ID: "I4", Repo: "old-acme/widgets", Number: 901}, {ID: "I5", Repo: "old-acme/site", Number: 902}}}
	gh.With(func() {
		gh.Projects = []*githubtest.Project{board}
		gh.Fields = map[string][]*githubtest.Field{"old-acme": {size, tier}}
	})
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"}}
	conn := h.connect(gh, "acme")
	// old-acme/widgets came before, into beta's vault, and old-acme/site
	// into acme's site, from the same host.
	exec(`INSERT INTO imports (id, enterprise_id, org_id, kind, host, created_by, created_at) SELECT ('bbbbbbbb-0000-4000-8000-00000000000' || n)::uuid, $1, o, c.kind, c.host, $3, now()
		FROM import_connections c, (VALUES (1, '77777777-7777-4777-8777-777777777777'::uuid), (2, $2::uuid)) v(n, o) WHERE c.id = $4`,
		fixture.EnterpriseAcme, fixture.OrgAcme, fixture.Alice, conn)
	exec(`INSERT INTO import_repos (import_id, position, source, name, visibility, state, phase, repo_id, not_before, updated_at)
		VALUES ('bbbbbbbb-0000-4000-8000-000000000001', 0, 'old-acme/widgets', 'vault', 'private', 'finished', 'scan', '88888888-8888-4888-8888-888888888888', now(), now()),
		       ('bbbbbbbb-0000-4000-8000-000000000002', 0, 'old-acme/site', 'site', 'public', 'finished', 'scan', $1, now(), now())`, fixture.RepoSite)
	if d, _ := dave.GetIssueWithResponse(ctx, "beta", "vault", 901, nil); d.StatusCode() != 404 {
		t.Fatalf("dave reads the vault: %d", d.StatusCode())
	}
	if d, _ := dave.GetIssueWithResponse(ctx, "acme", "site", 902, nil); d.StatusCode() != 404 {
		t.Fatalf("dave reads the confidential issue: %d", d.StatusCode())
	}

	c, err := dave.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/kit", Visibility: ptr(client.Public)}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	s, err := dave.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	report := func() (client.ImportRepo, string) {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		r := (*g.JSON200.Repos)[0]
		if r.State != client.ImportRepoStateImported {
			t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
		}
		return r, string(g.Body)
	}
	r, body := report()
	for _, secret := range []string{"Secret plans", "Hidden thing", "widgets", "vault", "beta", "site", "aaaaaaaa-0000-4000-8000-00000000000", "unreadable"} {
		if strings.Contains(body, secret) {
			t.Errorf("the import tells of %q", secret)
		}
	}
	// The hidden issues' numbers, only as numbers: a random UUID or a
	// timestamp's fraction (".901Z") may hold the digits too.
	if m := regexp.MustCompile(`(^|[^0-9A-Za-z.])90[12]([^0-9A-Za-z]|$)`).FindString(body); m != "" {
		t.Errorf("the import tells of a hidden issue's number: %q", m)
	}
	var left []string
	for _, l := range *r.Report.LeftOut {
		left = append(left, fmt.Sprintf("%s %d %s", l.Kind, l.Count, l.Why))
	}
	slices.Sort(left)
	if want := []string{"field_value 1 Its field didn't come.", "field_value 1 Its option didn't come.",
		"issue_field 1 Whoever started the import may not add options to the owner's issue fields.",
		"issue_field 1 Whoever started the import may not make the owner's issue fields.",
		"issue_link 1 The other issue isn't here, or whoever started the import can't read it, or can't triage its repo.",
		"issue_type 1 An issue's type didn't come, so it has none here.", "issue_type 1 Whoever started the import may not make the owner's issue types.",
		"project 1 Whoever started the import may not link the project to the repo, as the source has it: that takes the project's admin and the repo's settings.",
		"project_item 2 Its issue isn't here, or whoever started the import can't read it. Nothing of it is kept.",
		"sub_issue 1 The other issue isn't here, or whoever started the import can't read it, or can't triage its repo."}; !slices.Equal(left, want) {
		t.Errorf("left out %q", left)
	}
	if n := count(`SELECT count(*) FROM issue_types WHERE org_id = $1 AND name = 'Saga'`, fixture.OrgAcme) + count(`SELECT count(*) FROM issue_fields WHERE org_id = $1 AND name = 'Size'`, fixture.OrgAcme) +
		count(`SELECT count(*) FROM issue_fields f, jsonb_array_elements(f.options) o WHERE f.org_id = $1 AND o->>'name' = 'Gold'`, fixture.OrgAcme); n != 0 {
		t.Errorf("dave made %d of acme's types, fields and options", n)
	}
	const targets = `('aaaaaaaa-0000-4000-8000-000000000001', 'aaaaaaaa-0000-4000-8000-000000000002')`
	if n := count(`SELECT count(*) FROM issues WHERE parent_id IN ` + targets); n != 0 {
		t.Errorf("%d under them", n)
	}
	if n := count(`SELECT count(*) FROM issue_links WHERE source_id IN ` + targets + ` OR target_id IN ` + targets); n != 0 {
		t.Errorf("%d links to them", n)
	}
	if n := count(`SELECT count(*) FROM project_items WHERE issue_id IN ` + targets + ` OR draft_title IN ('Secret plans', 'Hidden thing')`); n != 0 {
		t.Errorf("%d items of them", n)
	}
	if n := count(`SELECT count(*) FROM issue_events WHERE issue_id IN ` + targets + ` OR data::text LIKE '%aaaaaaaa-0000-4000-8000%'`); n != 0 {
		t.Errorf("%d events of them", n)
	}
	if n := count(`SELECT count(*) FROM events WHERE payload::text LIKE '%Secret plans%' OR payload::text LIKE '%Hidden thing%'`); n != 0 {
		t.Errorf("%d events tell of them", n)
	}
	for _, n := range []int64{1, 2} {
		tl, err := alice.ListIssueTimelineWithResponse(ctx, "acme", "kit", n, nil)
		want(t, "timeline", tl, err, 200)
		if b := string(tl.Body); strings.Contains(b, "Secret") || strings.Contains(b, "Hidden") || strings.Contains(b, "aaaaaaaa-0000") {
			t.Errorf("kit#%d's timeline tells of them: %s", n, b)
		}
	}
	// What could be linked was.
	if n := count(`SELECT count(*) FROM issues c JOIN issues p ON p.id = c.parent_id WHERE p.repo_id = c.repo_id AND p.number = 1 AND c.number = 2`); n != 1 {
		t.Errorf("kit#2 under kit#1: %d", n)
	}

	var pid string
	var number int64
	hidden := func(when string) {
		t.Helper()
		if g, _ := bob.GetIssueWithResponse(ctx, "acme", "kit", 2, nil); g.StatusCode() != 404 {
			t.Errorf("%s: bob reads kit#2: %d", when, g.StatusCode())
		}
		if g, _ := alice.GetIssueWithResponse(ctx, "acme", "kit", 2, nil); g.StatusCode() != 200 || !g.JSON200.Confidential {
			t.Errorf("%s: kit#2 isn't confidential: %d", when, g.StatusCode())
		}
		sub, err := bob.ListSubIssuesWithResponse(ctx, "acme", "kit", 1)
		want(t, "sub-issues", sub, err, 200)
		if len(sub.JSON200.Items) != 0 {
			t.Errorf("%s: bob sees kit#1's sub-issues %+v", when, sub.JSON200.Items)
		}
		by, err := bob.ListIssueBlockedByWithResponse(ctx, "acme", "kit", 3)
		want(t, "blocked by", by, err, 200)
		if len(by.JSON200.Items) != 0 {
			t.Errorf("%s: bob sees what blocks kit#3 %+v", when, by.JSON200.Items)
		}
		if by, err := alice.ListIssueBlockedByWithResponse(ctx, "acme", "kit", 3); err != nil || len(by.JSON200.Items) != 1 {
			t.Errorf("%s: alice doesn't see what blocks kit#3", when)
		}
		for _, q := range []*string{nil, ptr("is:open"), ptr("Middle")} {
			items, err := bob.ListProjectItemsWithResponse(ctx, "acme", number, &client.ListProjectItemsParams{Q: q, Count: ptr(true)})
			want(t, "items", items, err, 200)
			var got []int64
			for _, it := range items.JSON200.Items {
				if it.Content != nil {
					got = append(got, it.Content.Number)
				}
			}
			if slices.Contains(got, 2) || items.JSON200.TotalCount == nil || *items.JSON200.TotalCount != len(items.JSON200.Items) || strings.Contains(string(items.Body), "Middle") {
				t.Errorf("%s: bob's items for %v: %v of %v", when, q, got, items.JSON200.TotalCount)
			}
		}
		items, err := alice.ListProjectItemsWithResponse(ctx, "acme", number, &client.ListProjectItemsParams{Count: ptr(true)})
		want(t, "items", items, err, 200)
		if items.JSON200.TotalCount == nil || *items.JSON200.TotalCount != 3 {
			t.Errorf("%s: alice sees %v items", when, items.JSON200.TotalCount)
		}
	}
	// A sync, with kit#2 edited there, and the import is done: kit is
	// read as its visibility says. (A sync makes an issue as confidential
	// as the source has it, 00131, so it is marked here after.)
	h.srv.Advance(time.Hour)
	gh.With(func() { k2.Body, k2.Updated = "edited", at.Add(time.Hour) })
	y, err := dave.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	h.work()
	report()
	f, err := dave.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	h.work()
	// kit#2 is made confidential here. bob reads kit, and the
	// project, but not it.
	if err := super.QueryRow(ctx, `SELECT id::text, number FROM projects WHERE org_id = $1 AND title = 'Board'`, fixture.OrgAcme).Scan(&pid, &number); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE issues i SET confidential = true FROM repos r WHERE r.id = i.repo_id AND r.name = 'kit' AND i.number = 2`)
	exec(`INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES ($1, $2, 'read', now())`, pid, fixture.Bob)
	hidden("once done")
}

// planningRun imports repos from gh into acme as tok's holder, and gives
// each repo's state as the import has it.
func planningRun(t *testing.T, h *harness, tok string, conn uuid.UUID, sources ...string) (uuid.UUID, func() map[string]client.ImportRepo) {
	t.Helper()
	as := h.as(tok)
	var repos []client.CreateImportRepo
	for _, s := range sources {
		repos = append(repos, client.CreateImportRepo{Source: s})
	}
	c, err := as.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: repos})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	s, err := as.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	h.work()
	return id, func() map[string]client.ImportRepo {
		t.Helper()
		g, err := h.as(fixture.TokenAlice).GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		out := map[string]client.ImportRepo{}
		for _, r := range *g.JSON200.Repos {
			out[r.Source] = r
		}
		return out
	}
}

// TestImportPlanningSiblings: what waits for a repo of the import that
// fails isn't written when it is tried again, and a repo of the import
// that is open is anyone's: changing its issues takes triage, and it
// mustn't be archived.
func TestImportPlanningSiblings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	super := h.srv.DB.Super
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := super.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	k1 := &githubtest.Issue{ID: 1, Number: 1, Title: "Top", At: at, Updated: at, SubIssues: []githubtest.Ref{{Repo: "old-acme/lib", Number: 1}}}
	k2 := &githubtest.Issue{ID: 2, Number: 2, Title: "Blocker", At: at, Updated: at}
	l1 := &githubtest.Issue{ID: 3, Number: 1, Title: "Child", At: at, Updated: at, BlockedBy: []githubtest.Ref{{Repo: "old-acme/kit", Number: 2}}}
	l2 := &githubtest.Issue{ID: 4, Number: 2, Title: "Skipped", At: at, Updated: at, Skipped: true}
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{k1, k2}}
	lib := &githubtest.Repo{ID: 8, FullName: "old-acme/lib", Branches: []string{"main"}, Issues: []*githubtest.Issue{l1, l2}}
	gh := h.github(kit, lib)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"},
		gh.URL + "/old-acme/lib.git": {"refs/heads/main": "# lib\n"}}
	conn := h.connect(gh, "acme")
	id, repos := planningRun(t, h, fixture.TokenAlice, conn, "old-acme/kit", "old-acme/lib")
	rs := repos()
	if rs["old-acme/lib"].State != client.ImportRepoStateFailed || rs["old-acme/kit"].State != client.ImportRepoStateImported {
		t.Fatalf("lib %s, kit %s", rs["old-acme/lib"].State, rs["old-acme/kit"].State)
	}
	if n := count(`SELECT count(*) FROM import_pending`); n != 0 {
		t.Errorf("%d still wait for the failed repo", n)
	}
	if c := rs["old-acme/kit"].Report.SubIssues; c == nil || c.Arrived != 0 || (c.Waiting != nil && *c.Waiting != 0) {
		t.Errorf("kit's sub-issues %+v", c)
	}

	// kit is opened, and archived; there, kit#1 has lib#1 no more.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE repos SET importing = false, archived = true WHERE org_id = $1 AND name = 'kit'`, fixture.OrgAcme)
	exec(`UPDATE import_repos SET state = 'finished' WHERE import_id = $1 AND source = 'old-acme/kit'`, id)
	gh.With(func() {
		k1.SubIssues = nil
		l2.Skipped = false
	})
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "try again", s, err, 200)
	h.work()
	rs = repos()
	if r := rs["old-acme/lib"]; r.State != client.ImportRepoStateImported {
		t.Fatalf("lib %s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if n := count(`SELECT count(*) FROM issues i JOIN repos r ON r.id = i.repo_id WHERE r.name = 'lib' AND i.parent_id IS NOT NULL`); n != 0 {
		t.Errorf("lib#1 was given the parent that waited")
	}
	if n := count(`SELECT count(*) FROM issue_links`); n != 0 {
		t.Errorf("%d links into the archived repo", n)
	}
	if c := rs["old-acme/lib"].Report.IssueLinks; c == nil || c.Source != 1 || c.Arrived != 0 {
		t.Errorf("lib's links %+v", c)
	}
}

// TestImportPlanningNoCreate: one who may import but not make projects
// brings the rest, and the report says why the projects didn't come.
func TestImportPlanningNoCreate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	super := h.srv.DB.Super
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO roles (id, enterprise_id, level, name, repo_role_id) SELECT '99999999-9999-4999-8999-999999999999', $1, 'org', 'importer', r.id
		FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'read'`, fixture.EnterpriseAcme)
	exec(`INSERT INTO role_permissions (role_id, permission) SELECT '99999999-9999-4999-8999-999999999999'::uuid, p.permission FROM role_permissions p
		JOIN roles r ON r.id = p.role_id WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member' AND p.permission <> 'org.projects.create'
		UNION SELECT '99999999-9999-4999-8999-999999999999'::uuid, x FROM unnest(ARRAY['org.imports.read', 'org.imports.write']) x`)
	exec(`UPDATE org_members SET role_id = '99999999-9999-4999-8999-999999999999' WHERE org_id = $1 AND principal_id = $2`, fixture.OrgAcme, fixture.Dave)
	one := &githubtest.Issue{ID: 1, Number: 1, Title: "One", At: at, Updated: at}
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{one}}
	gh := h.github(kit)
	gh.With(func() {
		gh.Projects = []*githubtest.Project{{ID: 1, Owner: "old-acme", Number: 1, Title: "Board", Linked: []string{"old-acme/kit"},
			Items: []*githubtest.Item{{ID: "I1", Repo: "old-acme/kit", Number: 1}}}}
	})
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"}}
	conn := h.connect(gh, "acme")
	_, repos := planningRun(t, h, fixture.TokenDave, conn, "old-acme/kit")
	r := repos()["old-acme/kit"]
	if r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	var n int
	if err := super.QueryRow(ctx, `SELECT count(*) FROM projects WHERE title = 'Board'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d projects made, %v", n, err)
	}
	if r.Report.LeftOut == nil || !slices.ContainsFunc(*r.Report.LeftOut, func(l client.ImportLeftOut) bool {
		return l.Kind == "project" && strings.Contains(l.Why, "may not make projects")
	}) {
		t.Errorf("left out %+v", r.Report.LeftOut)
	}
}

// TestImportPlanningShared: a project a later import into the same owner
// from the same host finds is the one the earlier import made.
func TestImportPlanningShared(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	super := h.srv.DB.Super
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{{ID: 1, Number: 1, Title: "In kit", At: at, Updated: at}}}
	lib := &githubtest.Repo{ID: 8, FullName: "old-acme/lib", Branches: []string{"main"}, Issues: []*githubtest.Issue{{ID: 2, Number: 1, Title: "In lib", At: at, Updated: at}}}
	gh := h.github(kit, lib)
	gh.With(func() {
		gh.Projects = []*githubtest.Project{{ID: 1, Owner: "old-acme", Number: 1, Title: "Roadmap", Linked: []string{"old-acme/kit", "old-acme/lib"},
			Items: []*githubtest.Item{{ID: "I1", Repo: "old-acme/kit", Number: 1}, {ID: "I2", Repo: "old-acme/lib", Number: 1}}}}
	})
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"},
		gh.URL + "/old-acme/lib.git": {"refs/heads/main": "# lib\n"}}
	conn := h.connect(gh, "acme")
	first, _ := planningRun(t, h, fixture.TokenAlice, conn, "old-acme/kit")
	f, err := alice.FinishImportWithResponse(ctx, "acme", first)
	want(t, "finish", f, err, 200)
	_, repos := planningRun(t, h, fixture.TokenAlice, conn, "old-acme/lib")
	if r := repos()["old-acme/lib"]; r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	var projects, items int
	if err := super.QueryRow(ctx, `SELECT count(DISTINCT p.id), count(it.id) FROM projects p LEFT JOIN project_items it ON it.project_id = p.id
		WHERE p.org_id = $1 AND p.title = 'Roadmap'`, fixture.OrgAcme).Scan(&projects, &items); err != nil {
		t.Fatal(err)
	}
	if projects != 1 || items != 2 {
		t.Errorf("%d projects with %d items", projects, items)
	}
}

// TestImportPlanningSharedNoLink: a later import whose starter (dave, who
// may import but administers neither the project an earlier import made
// nor the repo) doesn't link it, as linkProjectRepo wouldn't let him; the
// report says so.
func TestImportPlanningSharedNoLink(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2021, 5, 1, 12, 0, 0, 0, time.UTC)
	super := h.srv.DB.Super
	for _, sql := range []string{
		`INSERT INTO roles (id, enterprise_id, level, name, repo_role_id) SELECT '99999999-9999-4999-8999-999999999999', $1, 'org', 'importer', r.id
		FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'repo' AND r.name = 'read'`,
		`INSERT INTO role_permissions (role_id, permission) SELECT '99999999-9999-4999-8999-999999999999'::uuid, p.permission FROM role_permissions p
		JOIN roles r ON r.id = p.role_id WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member' AND $1::uuid IS NOT NULL
		UNION SELECT '99999999-9999-4999-8999-999999999999'::uuid, x FROM unnest(ARRAY['org.imports.read', 'org.imports.write']) x`,
		`UPDATE org_members SET role_id = '99999999-9999-4999-8999-999999999999' WHERE org_id = (SELECT org_id FROM repos WHERE enterprise_id = $1 LIMIT 1)
		AND principal_id = '` + fixture.Dave + `'`,
	} {
		if _, err := super.Exec(ctx, sql, fixture.EnterpriseAcme); err != nil {
			t.Fatal(err)
		}
	}
	kit := &githubtest.Repo{ID: 7, FullName: "old-acme/kit", Branches: []string{"main"}, Issues: []*githubtest.Issue{{ID: 1, Number: 1, Title: "In kit", At: at, Updated: at}}}
	lib := &githubtest.Repo{ID: 8, FullName: "old-acme/lib", Branches: []string{"main"}, Issues: []*githubtest.Issue{{ID: 2, Number: 1, Title: "In lib", At: at, Updated: at}}}
	gh := h.github(kit, lib)
	gh.With(func() {
		gh.Projects = []*githubtest.Project{{ID: 1, Owner: "old-acme", Number: 1, Title: "Roadmap", Linked: []string{"old-acme/kit", "old-acme/lib"},
			Items: []*githubtest.Item{{ID: "I1", Repo: "old-acme/kit", Number: 1}, {ID: "I2", Repo: "old-acme/lib", Number: 1}}}}
	})
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/kit.git": {"refs/heads/main": "# kit\n"},
		gh.URL + "/old-acme/lib.git": {"refs/heads/main": "# lib\n"}}
	conn := h.connect(gh, "acme")
	first, _ := planningRun(t, h, fixture.TokenAlice, conn, "old-acme/kit")
	f, err := alice.FinishImportWithResponse(ctx, "acme", first)
	want(t, "finish", f, err, 200)
	linked := func(repo string) int {
		t.Helper()
		var n int
		if err := super.QueryRow(ctx, `SELECT count(*) FROM project_repos l JOIN repos r ON r.id = l.repo_id JOIN projects p ON p.id = l.project_id
			WHERE r.name = $1 AND p.title = 'Roadmap'`, repo).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if linked("kit") != 1 {
		t.Fatal("alice's import didn't link kit")
	}
	_, repos := planningRun(t, h, fixture.TokenDave, conn, "old-acme/lib")
	r := repos()["old-acme/lib"]
	if r.State != client.ImportRepoStateImported {
		t.Fatalf("%s in %s: %s", r.State, r.Phase, r.Problem)
	}
	if linked("lib") != 0 {
		t.Error("dave's import linked a project he doesn't administer")
	}
	if r.Report.LeftOut == nil || !slices.ContainsFunc(*r.Report.LeftOut, func(l client.ImportLeftOut) bool {
		return l.Kind == "project" && strings.Contains(l.Why, "may not link")
	}) {
		t.Errorf("left out %+v", r.Report.LeftOut)
	}
}
