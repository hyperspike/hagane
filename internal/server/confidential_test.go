package server_test

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/webhook"
)

const secretWord = "xylophonic"

// sweep calls every read operation of the spec as token, with the issue
// numbers in place of {number}, and gives those whose answer has the word.
func (h *harness) sweep(token string, numbers ...int64) []string {
	h.t.Helper()
	return h.sweepWith(token, nil, numbers...)
}

// sweepWith is sweep with more path parameters' values (a security
// advisory's ghsa_id).
func (h *harness) sweepWith(token string, more map[string]string, numbers ...int64) []string {
	h.t.Helper()
	param := regexp.MustCompile(`\{(\w+)\}`)
	known := map[string]string{"owner": "acme", "org": "acme", "repo": "site", "enterprise": "acme", "login": "dave", "username": "dave",
		"branch": "main", "ref": "main", "sha": "main", "path": "README.md",
		"project_number": "1", "view_number": "1", "workflow": "status_closes"}
	maps.Copy(known, more)
	var out []string
	for id, op := range specmeta.Operations {
		if op.Method != http.MethodGet {
			continue
		}
		for _, n := range numbers {
			path := param.ReplaceAllStringFunc(op.Path, func(p string) string {
				p = strings.Trim(p, "{}")
				if p == "number" {
					return strconv.FormatInt(n, 10)
				}
				if v, ok := known[p]; ok {
					return v
				}
				return "00000000-0000-4000-8000-000000000000"
			})
			for _, query := range []string{"", "?render=html", "?state=all", "?q=" + secretWord, "?q=is:confidential", "?confidential=true"} {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.ts.URL+"/api/v1"+path+query, nil)
				if err != nil {
					h.t.Fatal(err)
				}
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					h.t.Fatal(err)
				}
				b, err := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if err != nil {
					h.t.Fatal(err)
				}
				if strings.Contains(string(b), secretWord) && !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func (h *harness) sees(c *client.ClientWithResponses, n int64) bool {
	h.t.Helper()
	r, err := c.GetIssueWithResponse(ctx, "acme", "site", n, nil)
	if err != nil || (r.StatusCode() != 200 && r.StatusCode() != 404) {
		h.t.Fatalf("get %d: %v %s", n, err, r.Body)
	}
	return r.StatusCode() == 200
}

func (h *harness) total(c *client.ClientWithResponses, q string) int {
	h.t.Helper()
	r, err := c.SearchIssuesWithResponse(ctx, &client.SearchIssuesParams{Q: q})
	want(h.t, "search "+q, r, err, 200)
	return r.JSON200.TotalCount
}

// TestConfidentialIssues: who sees one, through every read there is; who may
// make one, or make it public; and what each does to what was already there.
func TestConfidentialIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)

	// carol, an outsider, reports a hole in a public repo.
	r, err := carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "A hole: " + secretWord,
		Body: ptr("The " + secretWord + " is open."), Confidential: ptr(true)})
	want(t, "carol reports", r, err, 201)
	n := r.JSON201.Number
	if !r.JSON201.Confidential || r.JSON201.ViewerCan.SetConfidential {
		t.Fatalf("carol's report %+v", r.JSON201)
	}
	if a := h.srv.Last(t); strings.Contains(fmt.Sprintf("%+v", a), secretWord) {
		t.Errorf("the audit log has the title: %+v", a)
	}
	cm, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "Indeed, " + secretWord})
	want(t, "alice comments", cm, err, 201)
	pub, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Ordinary", Body: ptr("Like #" + strconv.FormatInt(n, 10) + "?")})
	want(t, "dave opens another", pub, err, 201)
	about := pub.JSON201.Number
	// A reference from the confidential issue, and one to it by who sees it.
	ref, err := alice.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "See #" + strconv.FormatInt(about, 10)})
	want(t, "alice refers", ref, err, 201)
	ref, err = alice.CreateIssueCommentWithResponse(ctx, "acme", "site", about, client.IssueCommentBody{Body: "Part of #" + strconv.FormatInt(n, 10)})
	want(t, "alice refers back", ref, err, 201)

	for who, token := range map[string]string{"dave": fixture.TokenDave, "anonymous": "", "bob, whose app has repo:read": fixture.TokenBobReadOnly} {
		if got := h.sweep(token, n, about); len(got) != 0 {
			t.Errorf("%s reads it from %v", who, got)
		}
	}
	// The sweep finds it where it should be.
	got := h.sweep(fixture.TokenAlice, n, about)
	t.Logf("alice reads it from %v", got)
	for _, op := range []string{"getIssue", "listIssues", "listIssueComments", "listIssueTimeline", "listRepoEvents", "searchIssues"} {
		if !slices.Contains(got, op) {
			t.Errorf("alice doesn't read it from %s, only %v", op, got)
		}
	}
	if !h.sees(carol, n) || h.sees(dave, n) {
		t.Error("carol sees her own; dave doesn't")
	}
	for _, q := range []string{secretWord, "is:confidential"} {
		if a, c, d := h.total(alice, q), h.total(carol, q), h.total(dave, q); a != 1 || c != 1 || d != 0 {
			t.Errorf("%q: alice finds %d, carol %d, dave %d", q, a, c, d)
		}
	}
	// To dave its number is one nobody has.
	x, err := dave.CreateIssueCommentWithResponse(ctx, "acme", "site", n, client.IssueCommentBody{Body: "hm"})
	want(t, "dave comments", x, err, 404)
	missing, _ := dave.GetIssueWithResponse(ctx, "acme", "site", n+1000, nil)
	hidden, _ := dave.GetIssueWithResponse(ctx, "acme", "site", n, nil)
	if a, b := strings.ReplaceAll(string(missing.Body), strconv.FormatInt(n+1000, 10), "N"), strings.ReplaceAll(string(hidden.Body), " "+strconv.FormatInt(n, 10)+".", " N."); a != b {
		t.Errorf("a hidden issue answers %s, a missing one %s", b, a)
	}

	// Assigned, dave sees it; unassigned, no more, even by his own hand.
	as, err := alice.AddIssueAssigneesWithResponse(ctx, "acme", "site", n, client.IssueAssigneeLogins{Assignees: []string{"dave"}})
	want(t, "assign dave", as, err, 200)
	if !h.sees(dave, n) || h.total(dave, secretWord) != 1 {
		t.Error("dave, assigned, doesn't see it")
	}
	un, err := alice.RemoveIssueAssigneeWithResponse(ctx, "acme", "site", n, "dave")
	want(t, "unassign dave", un, err, 200)
	if h.sees(dave, n) {
		t.Error("dave, unassigned, sees it")
	}

	// Only a triager who reads them all may publish one.
	set := func(c *client.ClientWithResponses, n int64, v bool, status int) {
		t.Helper()
		r, err := c.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Confidential: &v})
		want(t, "set confidential", r, err, status)
	}
	set(carol, n, false, 403)
	set(dave, n, false, 404)
	// An edit made with the publishing keeps what it took out.
	pr, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Confidential: ptr(false), Body: ptr("Fixed.")})
	want(t, "alice publishes", pr, err, 200)
	if !h.sees(dave, n) {
		t.Error("dave doesn't see it once public")
	}
	ev, err := dave.ListRepoEventsWithResponse(ctx, "acme", "site", nil)
	want(t, "events", ev, err, 200)
	if strings.Contains(string(ev.Body), "is open.") || !strings.Contains(string(ev.Body), "issue.made_public") {
		t.Errorf("dave's events: %s", ev.Body)
	}

	// Made confidential, its past goes with it.
	o, err := dave.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Oops " + secretWord + "2"})
	want(t, "dave posts a secret", o, err, 201)
	set(carol, o.JSON201.Number, true, 403)
	set(dave, o.JSON201.Number, true, 200)
	ev, err = carol.ListRepoEventsWithResponse(ctx, "acme", "site", nil)
	want(t, "events", ev, err, 200)
	if h.sees(carol, o.JSON201.Number) || strings.Contains(string(ev.Body), secretWord+"2") || h.total(carol, secretWord+"2") != 0 {
		t.Error("carol still finds what dave hid")
	}
	set(dave, o.JSON201.Number, false, 403)
}

// TestConfidentialNarrowed: an agent, and a token that doesn't name the
// permission, don't get it from whom they act for.
func TestConfidentialNarrowed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, agent := h.as(fixture.TokenBob), h.as(fixture.TokenAgentBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO credentials (principal_id, kind, secret_hash, permissions) VALUES
		($1, 'token', $2, $3), ($1, 'token', $4, $5), ($6, 'token', $7, $5)`, fixture.Bob, fixture.Hash("bob-issues"), specmeta.Scopes["issues:write"],
		fixture.Hash("bob-confidential"), append(slices.Clone(specmeta.Scopes["issues:write"]), specmeta.Scopes["issues:confidential"]...),
		fixture.AgentBob, fixture.Hash("agent-confidential")); err != nil {
		t.Fatal(err)
	}
	r, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Hush", Confidential: ptr(true)})
	want(t, "bob opens one", r, err, 201)
	for name, c := range map[string]struct {
		c      *client.ClientWithResponses
		status int
	}{"bob": {bob, 200}, "his agent": {agent, 404}, "issues:write": {h.as("bob-issues"), 404},
		"issues:confidential": {h.as("bob-confidential"), 200}, "an agent whose token names it": {h.as("agent-confidential"), 200}} {
		g, err := c.c.GetIssueWithResponse(ctx, "acme", "widgets", r.JSON201.Number, nil)
		want(t, name, g, err, c.status)
	}
	// Such a token can't make one either: it couldn't see it.
	n, err := h.as("bob-issues").CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "x", Confidential: ptr(true)})
	want(t, "a narrow token opens one", n, err, 403)
	// The agent sees the one it writes, and so does its human.
	a, err := agent.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Found", Confidential: ptr(true)})
	want(t, "the agent opens one", a, err, 201)
	g, err := agent.GetIssueWithResponse(ctx, "acme", "widgets", a.JSON201.Number, nil)
	want(t, "the agent reads it", g, err, 200)
}

// TestConfidentialAssigneeLeaves: an assignee without the permission takes
// themselves off, and that works though they can't see it after.
func TestConfidentialAssigneeLeaves(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Hush", Confidential: ptr(true), Assignees: &[]string{"dave"}})
	want(t, "open", r, err, 201)
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH x AS (INSERT INTO roles (enterprise_id, level, name) VALUES ($1, 'repo', 'triager') RETURNING id),
		p AS (INSERT INTO role_permissions (role_id, permission) SELECT id, unnest(ARRAY['repo.metadata.read', 'repo.issues.read', 'repo.issues.create', 'repo.issues.triage']) FROM x)
		INSERT INTO repo_grants (repo_id, principal_id, role_id) SELECT $2, $3, id FROM x`, fixture.EnterpriseAcme, fixture.RepoSite, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	u, err := dave.RemoveIssueAssigneeWithResponse(ctx, "acme", "site", r.JSON201.Number, "dave")
	want(t, "dave leaves", u, err, 200)
	if h.sees(dave, r.JSON201.Number) {
		t.Error("dave still sees it")
	}
	// Nor may such a triager hide what they'd lose sight of.
	o, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Plain"})
	want(t, "open", o, err, 201)
	c, err := dave.UpdateIssueWithResponse(ctx, "acme", "site", o.JSON201.Number, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "hide", c, err, 403)
}

// TestConfidentialWebhooks: a hook gets confidential issues' events only
// when it asks; one queued before the issue became confidential isn't sent.
func TestConfidentialWebhooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	rcv := newReceiver(t)
	now := fixture.Now
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, Now: func() time.Time { return now }})
	tick := func() {
		t.Helper()
		if _, err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	hook := func(path string, conf bool) client.Webhook {
		t.Helper()
		r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "site", client.CreateWebhook{Url: rcv.URL + path, Events: []string{"issue.*"}, Confidential: &conf})
		want(t, "hook "+path, r, err, 201)
		return *r.JSON201
	}
	plain, _ := hook("/plain", false), hook("/asked", true)
	tick()
	open := func(conf bool) int64 {
		t.Helper()
		r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: secretWord, Confidential: &conf})
		want(t, "open", r, err, 201)
		return r.JSON201.Number
	}
	open(true)
	tick()
	if p, a := rcv.take("/plain"), rcv.take("/asked"); len(p) != 0 || len(a) != 1 {
		t.Fatalf("plain got %d, asked %d", len(p), len(a))
	}
	n := open(false)
	tick()
	if p := rcv.take("/plain"); len(p) != 1 {
		t.Fatalf("plain got %d of a public issue", len(p))
	}
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "hide", u, err, 200)
	ds, err := alice.ListRepoWebhookDeliveriesWithResponse(ctx, "acme", "site", plain.Id, nil)
	want(t, "deliveries", ds, err, 200)
	rd, err := alice.RedeliverRepoWebhookDeliveryWithResponse(ctx, "acme", "site", plain.Id, ds.JSON200.Items[0].Id)
	want(t, "redeliver", rd, err, 200)
	now = now.Add(time.Hour)
	tick()
	if p := rcv.take("/plain"); len(p) != 0 {
		t.Errorf("plain was redelivered %s", p[0].body)
	}
}

// TestConfidentialNotifications: only those who see a confidential issue are
// told of it, and one who no longer does loses it from the inbox.
func TestConfidentialNotifications(t *testing.T) {
	t.Parallel()
	h := newInboxHarness(t)
	alice, bob, carol, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol), h.as(fixture.TokenDave)
	count := func(c *client.ClientWithResponses) int {
		t.Helper()
		h.notify()
		r, err := c.CountNotificationsWithResponse(ctx, nil)
		want(t, "count", r, err, 200)
		return int(r.JSON200.Unread)
	}
	set := func(n int64, conf bool) {
		t.Helper()
		r, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", n, client.UpdateIssue{Confidential: &conf})
		want(t, "set confidential", r, err, 200)
	}

	// Naming someone, or their watching the repo, doesn't let them in; its
	// author hears without the permission.
	h.watch(dave, "site", client.RepoWatching)
	r, err := carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: secretWord, Body: ptr("@bob @dave @alice"), Confidential: ptr(true)})
	want(t, "open", r, err, 201)
	n := r.JSON201.Number
	at := fmt.Sprintf("site#%d", n)
	h.check("alice holds the permission", alice, at+" mention issue.opened by carol")
	h.check("bob is only named", bob)
	h.check("dave only watches", dave)
	h.comment(alice, "site", n, "@dave look")
	h.check("carol wrote it", carol, at+" author issue_comment.created by alice")
	h.check("dave is named in a comment", dave)

	// Assigned, dave sees it and is told; then no longer.
	as, err := alice.AddIssueAssigneesWithResponse(ctx, "acme", "site", n, client.IssueAssigneeLogins{Assignees: []string{"dave"}})
	want(t, "assign", as, err, 200)
	if l := h.list(dave, client.ListUnread); len(l) != 1 || l[0].Number != n || count(dave) != 1 {
		t.Errorf("dave, assigned, has %+v", l)
	}
	un, err := alice.RemoveIssueAssigneeWithResponse(ctx, "acme", "site", n, "dave")
	want(t, "unassign", un, err, 200)
	if l := h.list(dave, client.ListInbox); len(l) != 0 || count(dave) != 0 {
		t.Errorf("dave, unassigned, still has %+v", l)
	}

	// Nobody was told behind the scenes: once it is public, bob, only named
	// while it was hidden, still has nothing.
	set(n, false)
	if l := h.list(bob, client.ListInbox); len(l) != 0 {
		t.Errorf("bob was told of a confidential issue: %+v", l)
	}
	set(n, true)

	// One made confidential leaves the inboxes of those it is hidden from,
	// and comes back with it.
	pub := h.issue(alice, "site", "Hello", "@dave")
	if count(dave) != 1 {
		t.Error("dave wasn't told of a public issue")
	}
	set(pub, true)
	if l := h.list(dave, client.ListInbox); len(l) != 0 || count(dave) != 0 {
		t.Errorf("dave still has the hidden %+v", l)
	}
	set(pub, false)
	if count(dave) != 1 {
		t.Error("dave didn't get it back")
	}
}

// checkedFunctions are the SECURITY DEFINER functions that read issues, their
// comments or timelines past row security, and why each is safe: "checks"
// when it asks whether the caller sees a confidential issue. One that isn't
// here fails TestConfidentialFunctions: make the check, or say why not.
var checkedFunctions = map[string]string{
	"hagane_sees_issue":              "checks",
	"hagane_sees_comment":            "checks",
	"hagane_create_agent_task":       "checks",
	"hagane_agent_tasks":             "checks",
	"hagane_agent_task_trigger":      "checks",
	"hagane_agent_task_review":       "checks",
	"hagane_agent_task_untrigger":    "a worker's: cancels tasks on an issue, and says nothing of it",
	"hagane_agent_task_timeline":     "a trigger: writes the task's own issue's timeline",
	"hagane_agent_task_for_run":      "a worker's: a confidential issue's number isn't given to the run",
	"hagane_hide_issue_events":       "checks",
	"hagane_reads_issue":             "checks",
	"hagane_may_link":                "sees both through hagane_reads_issue, and asks for triage",
	"hagane_rank_sub_issue":          "sees both through hagane_reads_issue, and writes a rank",
	"hagane_issues_nest":             "a trigger",
	"hagane_issue_links_check":       "a trigger",
	"hagane_issue_relations_moved":   "a trigger",
	"hagane_issue_relations_deleted": "a trigger",
	"hagane_lock_issue_pair":         "takes locks, and gives only an owner's id",
	"hagane_sub_issues_closed":       "answers only a reader of the parent (hagane_reads_issue), with a yes or no",
	"hagane_ref_links":               "checks",
	"hagane_set_issue_refs":          "checks",
	"hagane_issue_referrers":         "checks",
	"hagane_closing_links":           "checks",
	"hagane_close_issues":            "checks",
	"hagane_search_issues":           "checks",
	"hagane_apply_issue_template":    "checks",
	"hagane_set_attachments":         "checks",
	"hagane_webhook_context":         "checks",
	"hagane_actions_issue":           "checks",
	"hagane_actions_status":          "names the issues event, and reads no issue",
	"hagane_reads_thread":            "checks",
	"hagane_email_take":              "a worker's: takes only what hagane_reads_thread lets, and no confidential title or text",
	"hagane_notify":                  "a worker's: tells only those hagane_reads_thread lets",
	"hagane_worker_close_issues":     "a worker's: gives a count, and events their permission",
	"hagane_search_docs":             "a worker's: indexes the flag, which searches check",
	"hagane_search_scan":             "a worker's: ids",
	"hagane_search_changed":          "a trigger",
	"hagane_issues_changed":          "a worker's: what it embeds is checked by hagane_search_issues",
	"hagane_issue_comment_count":     "a trigger",
	"hagane_issue_field_value_check": "a trigger: reads the issue's repo and owner, and says nothing of it",
	"hagane_issue_planning_moved":    "a trigger: remaps a moved repo's types and values",
	"hagane_issue_values_prune":      "a trigger's: deletes values that no longer fit, and writes the issue's own timeline",
	"hagane_import_issues":           "a worker's, under its lease: writes them",
	"hagane_import_find":             "a worker's helper, granted to no one: an issue is found only if the import's starter may read it, a confidential one too, and nothing of one not found is given",
	"hagane_import_may":              "a worker's helper, granted to no one: says whether the import's starter reads an issue, a confidential one too, and may change it",
	"hagane_import_relate":           "a worker's helper, granted to no one: writes a relation between two issues found, within one owner",
	"hagane_import_unrelate":         "a worker's helper, granted to no one: undoes a relation its import made, between issues the worker found",
	"hagane_import_values":           "a worker's, under its lease: sets its own issues' types and values",
	"hagane_import_gone":             "a worker's, under its lease: deletes one",
	"hagane_import_comments":         "a worker's, under its lease: writes them",
	"hagane_import_even":             "a worker's, under its lease: deletes some",
	"hagane_import_reactions":        "a worker's, under its lease: writes them",
	// GitHub's advisories (00204) take numbers past the highest in the repo.
	"hagane_import_bump":            "a worker's helper, granted to no one: reads only the repo's highest number, and moves its own advisory",
	"hagane_import_spare":           "a worker's, under its lease: reads only the repo's highest number, and gives its own advisories theirs",
	"hagane_import_link":            "a worker's, under its lease: writes them",
	"hagane_import_unlinked":        "a worker's, under its lease: reads the texts it wrote, to write them back",
	"hagane_import_progress":        "a worker's, under its lease: counts",
	"hagane_import_nodes":           "a worker's, under its lease: the source's ids of those it brought",
	"hagane_import_events":          "a worker's, under its lease: writes them",
	"hagane_import_apply":           "a worker's: fills in who wrote what, as owners mapped them",
	"hagane_import_confidential":    "counts alone, not granted: for owners, to warn whom a mapping lets read them",
	"hagane_import_identities":      "counts alone, for the enterprise's owners",
	"hagane_import_open_pulls":      "a worker's, under its lease: numbers of pull requests alone",
	"hagane_import_open":            "takes the highest number, and says nothing of it",
	"hagane_ref_targets":            "not hagane_app's to call: its callers check",
	"hagane_pull_closing":           "not hagane_app's to call: its callers check",
	"hagane_actions_actor":          "pull requests only",
	"hagane_actions_contributed":    "pull requests only",
	"hagane_actions_merge_group":    "pull requests only",
	"hagane_auto_merge_cancel":      "pull requests only",
	"hagane_auto_merge_due":         "pull requests only",
	"hagane_pull_merged_outside":    "pull requests only",
	"hagane_pull_restack_queue":     "pull requests only",
	"hagane_pull_synchronize":       "pull requests only",
	"hagane_push_pulls":             "pull requests only",
	"hagane_queue_batch":            "pull requests only",
	"hagane_queue_land":             "pull requests only",
	"hagane_queue_remove":           "pull requests only",
	"hagane_lfs_expire":             "pull requests only",
	"hagane_lfs_merged":             "pull requests only",
	"hagane_queue_state":            "pull requests only",
	"hagane_rename_pull_refs":       "pull requests only",
	"hagane_restack_due":            "pull requests only",
	"hagane_reads_project_issue":    "checks",
	"hagane_project_item_check":     "a trigger: reads the issue's repo, for an item the caller may write (its policy checks)",
	"hagane_project_workflow_set":   "a trigger's: notes the project's own entry, which only the project's readers who read the issue see",
	"hagane_project_issue_moved":    "a trigger: sets the issue's items' values, and notes it as hagane_project_workflow_set does",
	"hagane_project_auto_add":       "a trigger: adds an issue of the project owner's own repo, and notes it only to those who read both",
	"hagane_project_items_count":    "a trigger: counts a project's items when it may be full, and says nothing of them",
	"hagane_project_items_readable": "checks",
	"hagane_graph_queue":            "a worker's: repo ids only",
	// After a restore (00210): open pull requests, and a note to each one's own author.
	"hagane_restore_pulls":        "a worker's: pull requests only",
	"hagane_restore_mark_pull":    "a worker's: pull requests only, noted to their own authors",
	"hagane_graph_planning_queue": "repo ids only, returns void",
	// The org export (00232): the worker's, for an org.export holder's export of the whole org, confidential issues
	// included and marked (docs/design/org-export.md).
	"hagane_export_issues":          "a worker's: the org export, for org.export",
	"hagane_export_comments":        "a worker's: the org export, for org.export",
	"hagane_export_events":          "a worker's: the org export, for org.export",
	"hagane_export_refs":            "a worker's: the org export, for org.export",
	"hagane_export_reactions":       "a worker's: the org export, for org.export",
	"hagane_export_reviews":         "a worker's: the org export, for org.export",
	"hagane_export_review_comments": "a worker's: the org export, for org.export",
	"hagane_export_files":           "a worker's: the org export, for org.export",
	"hagane_export_evidence":        "a worker's: the org export, for org.export; issue numbers of the org's own repos",
	"hagane_evidence_sign_claim":    "a worker's: signs a version with its issue's number and kind; the bundle is read through the version's row security",
	"hagane_evidence_signed":        "a worker's: audits a signing with numbers only, never a confidential issue's title or the evidence's name",
	"hagane_export_agent_tasks":     "a worker's: the org export, for org.export; issue numbers of the org's own repos",
	"hagane_export_conversations":   "a worker's: the org export, for org.export; issue numbers of the org's own repos",
	"hagane_export_project_items":   "a worker's: the org export, for org.export; only issues in the org's own repos",
	"hagane_export_edits":           "a worker's: the org export, for org.export; edits of the repo's own issues and comments",
	"hagane_export_pins":            "a worker's: the org export, for org.export; issue numbers of the repo's own pins",
	"hagane_export_forwards":        "a worker's: the org export, for org.export; where its issues went, named as issues' links are",
	"hagane_export_estimates":       "a worker's: the org export, for org.export; issue numbers of the repo's own",
	"hagane_export_time_entries":    "a worker's: the org export, for org.export; issue numbers of the repo's own",
	"hagane_org_import_pins":        "checks",
	// The org import (00241): the worker's, writing an export brought in by
	// an org.export holder into an empty org, confidential issues as they
	// were marked.
	"hagane_org_import_issues":   "a worker's, under its import: writes the export's issues, marked as they were",
	"hagane_org_import_comments": "a worker's, under its import: writes comments on the import's own issues",
	"hagane_org_import_events":   "a worker's, under its import: writes events on the import's own issues",
	"hagane_org_import_issue":    "a worker's helper, granted to no one: an imported repo's issue's id by number, for the import's own records",
	"hagane_org_import_target":   "a worker's helper, granted to no one: the id of an issue a link names, in the import's repos or, for an export of this enterprise's, its own; gives out nothing of it",
	"hagane_org_import_finish":   "a worker's, under its lease: links the import's own issues and rewrites their attachments' links",
	// It excludes confidential issues, at either end of a link.
	"hagane_graph_planning": "checks",
	// It refuses an issue the caller can't see (hagane_sees_issue).
	"hagane_override_start": "checks",
	"hagane_override_end":   "an override's own issue, seen when it started: notes its end there and returns nothing of it",
	// Chat (00169): a thread is read by whoever reads its issue.
	"hagane_chat_reads_issue":   "checks",
	"hagane_chat_thread_access": "nothing unless hagane_chat_reads_issue, which checks",
	"hagane_chat_post":          "writes only after hagane_chat_access, which for a thread is hagane_chat_thread_access, which checks",
	"hagane_chat_conversation":  "a thread only when hagane_chat_reads_issue, which checks",
	// Chat in the inbox (00212): a worker's, telling of a thread's message
	// on its issue only those hagane_chat_reads_as admits, which for a
	// thread is hagane_reads_thread, which checks.
	"hagane_chat_notify_message":     "a worker's: tells only whom hagane_chat_reads_as admits (hagane_reads_thread checks)",
	"hagane_chat_mention_task":       "reads its thread's issue only after hagane_chat_reads, which checks a confidential one, admits the caller",
	"hagane_project_issue_notify":    "a trigger's: sends only the ids of the projects an issue is on, nothing of the issue",
	"hagane_agent_task_conversation": "a trigger's, not granted: makes the row of its own task's issue's thread, read nothing out",
	// Edit history (00265): a trigger's, keeping the body an edit replaces;
	// the versions are read through issue_edits' row security.
	"hagane_issue_body_edited": "a trigger's, not granted: copies the edited row's old body into issue_edits, read nothing out",
	// Issue transfer (00267): it refuses an issue the caller can't see.
	"hagane_issue_transfer": "checks",
	// A check run's pull requests for on: check_run (00288): none confidential.
	"hagane_actions_sha_pulls": "checks",
	// A pull request for its pull_request runs' github.event (00005):
	// pull requests are never confidential; it checks anyway.
	"hagane_actions_pull": "checks",
	// Approval rules' review requests (00471): a request's caller must see
	// the pull request (hagane_sees_issue); the ref stream's is its own
	// pull request's. It returns approvers, nothing of the issue.
	"hagane_request_rule_reviews": "checks",
	// Abuse reports and hidden comments (00501): a report's thread or
	// comment is one its reporter saw (hagane_sees_issue); a maintainer
	// decides only while they see it (hagane_abuse_maintains), an admin as
	// enterprise.abuse.write.
	"hagane_abuse_report":    "checks",
	"hagane_comment_hide":    "checks",
	"hagane_comment_hide_as": "not hagane_app's to call: hagane_comment_hide and hagane_abuse_decide check",
	"hagane_abuse_decide":    "a report's own thread or comment, for a maintainer who sees it (hagane_abuse_maintains) or an admin; returns nothing of it",
	// A pull request's timeline by either permission (00570): it says only
	// whether the request's permissions read the issue's kind; the
	// policies pair it with hagane_sees_issue, or a lookup of issues under
	// row security.
	"hagane_request_reads_issue_events": "a policy's helper: whether the request reads the issue's kind, nothing of it; paired with hagane_sees_issue or issues' row security",
	// The same for read, create or triage (00620): comments, reactions.
	// Who may be assigned an issue or pull request (00620), by its kind:
	// an id, nothing of the issue.
	"hagane_issue_assignee_on": "returns only a principal's id, by whether they and the request read the issue's kind",
	"hagane_request_on_issue":  "a policy's helper: whether the request's permissions do a level on the issue's kind, nothing of it; paired with hagane_sees_issue",
	// A board column's count for its hard limit (00008): a number, for a
	// project writer; it reads issues only for whether they are deleted.
	"hagane_project_column_count": "returns a count of a project's items, nothing of any issue; for those with project.write",
}

func TestConfidentialFunctions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rows, err := h.srv.DB.Super.Query(ctx, `SELECT p.proname, p.prosrc FROM pg_proc p
		WHERE p.pronamespace = 'public'::regnamespace AND p.prosecdef AND p.prosrc ~ '(^|[^.\w])(issues|issue_comments|issue_events)\y'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var name, src string
		if err := rows.Scan(&name, &src); err != nil {
			t.Fatal(err)
		}
		seen[name] = true
		why, ok := checkedFunctions[name]
		switch {
		case !ok:
			t.Errorf("%s reads issues past row security: check confidential ones, and list it here", name)
		case why == "checks" && !strings.Contains(src, "confidential") && !strings.Contains(src, "hagane_sees_issue"):
			t.Errorf("%s is listed as checking, and doesn't", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name := range checkedFunctions {
		if !seen[name] {
			t.Errorf("%s is listed, and doesn't read issues", name)
		}
	}
}

// TestConfidentialIndex: the word index counts a confidential issue only for
// those who see it, as Postgres does.
func TestConfidentialIndex(t *testing.T) {
	t.Parallel()
	h := newIndexHarness(t, 1)
	h.sync()
	alice, dave, carol, agent := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenCarol), h.as(fixture.TokenAgentBob)
	open := func(c *client.ClientWithResponses, conf bool) int64 {
		t.Helper()
		r, err := c.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: secretWord, Confidential: &conf})
		want(t, "open", r, err, 201)
		return r.JSON201.Number
	}
	n := open(carol, true)
	open(agent, true)
	pub := open(dave, false)
	check := func(when string, wants map[string]int) {
		t.Helper()
		h.sync()
		before := h.ix.answered.Load()
		for who, token := range map[string]string{"alice": fixture.TokenAlice, "bob": fixture.TokenBob, "carol": fixture.TokenCarol,
			"dave": fixture.TokenDave, "agent": fixture.TokenAgentBob, "anonymous": ""} {
			if got := h.total(h.as(token), secretWord); got != wants[who] {
				t.Errorf("%s: %s finds %d, want %d", when, who, got, wants[who])
			}
		}
		if h.ix.answered.Load() == before {
			t.Fatal("the index answered nothing")
		}
	}
	check("opened", map[string]int{"alice": 3, "bob": 2, "carol": 2, "dave": 1, "agent": 2, "anonymous": 1})
	if got := h.total(alice, "is:confidential"); got != 2 {
		t.Errorf("alice finds %d confidential", got)
	}
	as, err := alice.AddIssueAssigneesWithResponse(ctx, "acme", "site", n, client.IssueAssigneeLogins{Assignees: []string{"dave"}})
	want(t, "assign", as, err, 200)
	hide, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", pub, client.UpdateIssue{Confidential: ptr(true)})
	want(t, "hide", hide, err, 200)
	check("assigned and hidden", map[string]int{"alice": 3, "bob": 1, "carol": 1, "dave": 2, "agent": 1, "anonymous": 0})
}

// TestConfidentialClosing: a commit or a pull request that names a
// confidential issue closes it only as someone who sees it.
func TestConfidentialClosing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	r, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Hush", Confidential: ptr(true)})
	want(t, "open", r, err, 201)
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH x AS (INSERT INTO roles (enterprise_id, level, name) VALUES ($1, 'repo', 'triager') RETURNING id),
		p AS (INSERT INTO role_permissions (role_id, permission) SELECT id, unnest(ARRAY['repo.metadata.read', 'repo.issues.read', 'repo.issues.create', 'repo.issues.triage']) FROM x)
		INSERT INTO repo_grants (repo_id, principal_id, role_id) SELECT $2, $3, id FROM x`, fixture.EnterpriseAcme, fixture.RepoSite, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who    string
		closed int
	}{{fixture.Dave, 0}, {fixture.Alice, 1}} {
		var n int
		if err := h.srv.DB.App.QueryRow(ctx, `SELECT hagane_worker_close_issues($1, NULL, $2, ARRAY[$3::bigint], '{"commit": "abc"}', 'push', $4)`,
			c.who, fixture.RepoSite, r.JSON201.Number, fixture.Now).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != c.closed {
			t.Errorf("%s closed %d, want %d", c.who, n, c.closed)
		}
	}
	ev, err := h.as(fixture.TokenDave).ListRepoEventsWithResponse(ctx, "acme", "site", nil)
	want(t, "events", ev, err, 200)
	if len(ev.JSON200.Items) != 0 {
		t.Errorf("dave reads %s", ev.Body)
	}
}

// TestConfidentialRelations: the word test, with a confidential parent, a
// confidential sub-issue and links to a confidential issue. Nobody who
// can't see it finds it, through any read, nor counts it.
func TestConfidentialRelations(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	r, err := carol.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "A hole: " + secretWord, Confidential: ptr(true)})
	want(t, "carol reports", r, err, 201)
	n := r.JSON201.Number
	// A hook on site whose maker reads its issues, not its confidential ones.
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	hk, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "site", client.CreateWebhook{Url: rcv.URL + "/dave", Events: []string{"*"}})
	want(t, "a hook", hk, err, 201)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE webhooks SET created_by = $1 WHERE id = $2`, fixture.Dave, hk.JSON201.Id); err != nil {
		t.Fatal(err)
	}
	pub := h.openIssue(dave, "site", "Ordinary")
	parent := h.openIssue(alice, "site", "Plan")
	sec, err := alice.CreateIssueWithResponse(ctx, "acme", "site", client.CreateIssue{Title: "Fix the " + secretWord, Confidential: ptr(true)})
	want(t, "a confidential sub-issue", sec, err, 201)

	// pub's parent is the confidential one; it blocks pub and relates to it.
	s, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", n, client.AddSubIssue{Number: &pub.Number})
	want(t, "a confidential parent", s, err, 201)
	b, err := alice.AddIssueBlockedByWithResponse(ctx, "acme", "site", pub.Number, client.LinkIssue{Number: &n})
	want(t, "blocked by it", b, err, 201)
	rel, err := alice.AddRelatedIssueWithResponse(ctx, "acme", "site", pub.Number, client.LinkIssue{Number: &n})
	want(t, "related to it", rel, err, 201)
	// The public plan has a confidential sub-issue.
	a, err := alice.AddSubIssueWithResponse(ctx, "acme", "site", parent.Number, client.AddSubIssue{SubIssueId: &sec.JSON201.Id})
	want(t, "under the plan", a, err, 201)
	// Alice, who sees the parent, changes pub and the plan: their events
	// are for all of site's readers, and their webhooks.
	u, err := alice.UpdateIssueWithResponse(ctx, "acme", "site", pub.Number, client.UpdateIssue{Title: ptr("Ordinary, still")})
	want(t, "alice edits pub", u, err, 200)
	if u.JSON200.Parent == nil || !strings.Contains(u.JSON200.Parent.Title, secretWord) {
		t.Fatalf("alice's own answer names the parent: %+v", u.JSON200.Parent)
	}
	u, err = alice.UpdateIssueWithResponse(ctx, "acme", "site", parent.Number, client.UpdateIssue{Body: ptr("The plan")})
	want(t, "alice edits the plan", u, err, 200)
	var leaked []string
	rows, err := h.srv.DB.Super.Query(ctx, `SELECT type FROM events WHERE perm <> 'repo.issues.confidential.read' AND payload::text LIKE '%' || $1 || '%'`, secretWord)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var typ string
		if err := rows.Scan(&typ); err != nil {
			t.Fatal(err)
		}
		leaked = append(leaked, typ)
	}
	rows.Close()
	if len(leaked) > 0 {
		t.Errorf("events for every reader of site name the confidential issue: %v", leaked)
	}
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got := rcv.take("/dave")
	if len(got) == 0 {
		t.Error("the hook got nothing")
	}
	for _, m := range got {
		if strings.Contains(string(m.body), secretWord) {
			t.Errorf("a delivery names the confidential issue: %s", m.body)
		}
	}
	var kept int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM events WHERE jsonb_typeof(payload->'issue') = 'object'
		AND payload->'issue' ?| array['parent', 'sub_issues_summary', 'issue_dependencies_summary']`).Scan(&kept); err != nil || kept != 0 {
		t.Errorf("%d events keep a reader's fields of an issue (%v)", kept, err)
	}

	for who, token := range map[string]string{"dave": fixture.TokenDave, "anonymous": "", "bob, whose app has repo:read": fixture.TokenBobReadOnly} {
		if got := h.sweep(token, n, pub.Number, parent.Number); len(got) != 0 {
			t.Errorf("%s reads it from %v", who, got)
		}
	}
	if got := h.sweep(fixture.TokenAlice, pub.Number, parent.Number); !slices.Contains(got, "listSubIssues") || !slices.Contains(got, "getIssueParent") ||
		!slices.Contains(got, "listIssueBlockedBy") || !slices.Contains(got, "listRelatedIssues") || !slices.Contains(got, "listIssueTimeline") {
		t.Errorf("alice reads it only from %v", got)
	}
	// Not counted either.
	p := h.getIssue(dave, "site", pub.Number)
	if p.Parent != nil || p.IssueDependenciesSummary.TotalBlockedBy != 0 {
		t.Errorf("dave's view of pub %+v", p)
	}
	if s := h.getIssue(dave, "site", parent.Number).SubIssuesSummary; s.Total != 0 {
		t.Errorf("dave counts %+v", s)
	}
	if s := h.getIssue(alice, "site", parent.Number).SubIssuesSummary; s.Total != 1 {
		t.Errorf("alice counts %+v", s)
	}
	if got := h.total(dave, "is:blocked"); got != 0 {
		t.Errorf("dave finds %d blocked", got)
	}
	if got := h.total(alice, "is:blocked"); got != 1 {
		t.Errorf("alice finds %d blocked", got)
	}
}
