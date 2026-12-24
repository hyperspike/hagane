package server_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
)

func TestImportPlanning(t *testing.T) {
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
	lone := &githubtest.Project{ID: 2, Owner: "old-acme", Number: 5, Title: "Lib only",
		Items: []*githubtest.Item{{ID: "J1", Repo: "old-acme/lib", Number: 1}}}
	gh.With(func() {
		gh.Fields = map[string][]*githubtest.Field{"old-acme": {prio, effort, notes}}
		gh.Projects = []*githubtest.Project{board, lone}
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
	if got, want := strings.Join(left(kr), ", "), "issue_link 1, project_field 1, project_item 1, project_item 1, project_workflow 1, sub_issue 1"; got != want {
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
	h.srv.Advance(time.Hour)
	gh.With(func() {
		k1.SubIssues = k1.SubIssues[1:]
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
}

// Without the projects permission, the rest comes and the report says so.
func TestImportPlanningNoProjects(t *testing.T) {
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
