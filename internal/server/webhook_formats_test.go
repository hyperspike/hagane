package server_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// at walks m by a dotted path ("pull_request.head.ref"; numbers index).
func at(m any, path string) any {
	for _, k := range strings.Split(path, ".") {
		switch v := m.(type) {
		case map[string]any:
			m = v[k]
		case []any:
			var i int
			if _, err := fmt.Sscan(k, &i); err != nil || i >= len(v) {
				return nil
			}
			m = v[i]
		default:
			return nil
		}
	}
	return m
}

// TestWebhookFormats: a github and a gitea hook get the same events as
// GitHub's and Gitea's webhooks, headers, signatures and all; events
// neither has aren't delivered.
func TestWebhookFormats(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	git, W := h.srv.Git, fixture.RepoWidgets
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	rcv := newReceiver(t)
	now := fixture.Now
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, URL: "https://forge.example/",
		Now: func() time.Time { return now }})
	const secret = "sixteen-chars-or-more"
	hooks := map[string]client.Webhook{}
	for _, f := range []client.WebhookFormat{client.WebhookGitHub, client.WebhookGitea} {
		r, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/" + string(f),
			Events: []string{"*"}, Secret: ptr(secret), Format: ptr(f)})
		want(t, "a "+string(f)+" hook", r, err, 201)
		if r.JSON201.Format != f {
			t.Fatalf("format %q", r.JSON201.Format)
		}
		hooks[string(f)] = *r.JSON201
	}
	bad, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL, Events: []string{"*"}, Format: ptr(client.WebhookFormat("gitlab"))})
	want(t, "no such format", bad, err, 400)

	dump := os.Getenv("HAGANE_TEST_DUMP_HOOKS") // a directory, to try other parsers on them
	step := 0
	// expect delivers what's due and checks what each hook got: message
	// by message, its event name, then "path=value"s in its body.
	expect := func(what string, by map[string][][]string) {
		t.Helper()
		step++
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"github", "gitea"} {
			prefix := map[string]string{"github": "X-GitHub-", "gitea": "X-Gitea-"}[f]
			var msgs []received
			var names []string
			got := rcv.take("/" + f)
			// Deliveries go out side by side; a delivery's messages in order.
			used := make([]bool, len(got))
			for _, x := range by[f] {
				for i, g := range got {
					if !used[i] && g.header.Get(prefix+"Event") == x[0] {
						used[i] = true
						msgs = append(msgs, g)
						break
					}
				}
			}
			for _, g := range got {
				names = append(names, g.header.Get(prefix+"Event"))
			}
			if len(got) != len(by[f]) || len(msgs) != len(got) {
				t.Fatalf("%s: %s got %v, want %d", what, f, names, len(by[f]))
			}
			for i, x := range by[f] {
				g := msgs[i]
				mac := hmac.New(sha1.New, []byte(secret))
				mac.Write(g.body)
				sum := webhook.HubSignature(secret, g.body)
				if g.header.Get("X-Hub-Signature-256") != sum || g.header.Get("X-Hub-Signature") != "sha1="+hex.EncodeToString(mac.Sum(nil)) ||
					f == "gitea" && (g.header.Get("X-Gitea-Signature") != strings.TrimPrefix(sum, "sha256=") || g.header.Get("X-Gogs-Signature") != g.header.Get("X-Gitea-Signature") ||
						g.header.Get("X-Gogs-Event") != x[0]) || g.header.Get(prefix+"Delivery") == "" {
					t.Errorf("%s: %s headers %v", what, f, g.header)
				}
				var body any
				if err := json.Unmarshal(g.body, &body); err != nil {
					t.Fatal(err)
				}
				for _, c := range append([]string{"repository.full_name=acme/widgets", "repository.html_url=https://forge.example/acme/widgets",
					"repository.clone_url=https://forge.example/acme/widgets.git", "repository.private=true"}, x[1:]...) {
					path, v, _ := strings.Cut(c, "=")
					if s := fmt.Sprint(at(body, path)); s != v {
						t.Errorf("%s: %s %s: %s is %q, want %q", what, f, x[0], path, s, v)
					}
				}
				if dump != "" {
					name := fmt.Sprintf("%02d-%s-%d.%s.json", step, f, i, x[0])
					if err := os.WriteFile(filepath.Join(dump, name), g.body, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	both := func(xs ...[]string) map[string][][]string { return map[string][][]string{"github": xs, "gitea": xs} }

	zero := strings.Repeat("0", 40)
	base := git.Tip(W, "main")
	one := git.PushAs(W, "main", "One", map[string]string{"a.txt": "a"}, 42)
	expect("a push", map[string][][]string{
		"github": {{"push", "ref=refs/heads/main", "before=" + base, "after=" + one, "created=false", "forced=false", "head_commit.id=" + one,
			"head_commit.message=One", "commits.0.id=" + one, "commits.0.url=https://forge.example/acme/widgets/commit/" + one, "pusher.name=bob",
			"sender.login=bob", "sender.type=User", "organization.login=acme", "repository.owner.type=Organization"}},
		"gitea": {{"push", "ref=refs/heads/main", "before=" + base, "after=" + one, "head_commit.id=" + one, "commits.0.message=One",
			"total_commits=1", "pusher.username=bob", "sender.login=bob", "repository.owner.login=acme", "repository.default_branch=main"}},
	})

	br, err := bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "feat", From: "main"})
	want(t, "a branch", br, err, 201)
	created := []string{"create", "ref=feat", "ref_type=branch"}
	expect("a new branch", both([]string{"push", "ref=refs/heads/feat", "before=" + zero, "after=" + one, "head_commit.id=" + one}, created))
	two := git.PushAs(W, "feat", "Two", map[string]string{"b.txt": "b"}, 42)
	expect("a push to it", both([]string{"push", "after=" + two}))

	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Feat", Body: ptr("Why"), Head: "feat", Base: "main"})
	want(t, "a pull request", pr, err, 201)
	n := pr.JSON201.Number
	is := func(s string) string { return fmt.Sprintf(s, n) }
	common := []string{is("number=%d"), is("pull_request.number=%d"), "pull_request.title=Feat", "pull_request.body=Why", "pull_request.state=open",
		"pull_request.user.login=bob", "pull_request.head.ref=feat", "pull_request.base.ref=main", "pull_request.head.repo.full_name=acme/widgets",
		is("pull_request.html_url=https://forge.example/acme/widgets/pulls/%d")}
	msg := func(event string, extra ...string) []string {
		return append(append([]string{event}, extra...), common...)
	}
	expect("opened", both(msg("pull_request", "action=opened", "pull_request.head.sha="+two, "pull_request.merged=false")))

	three := git.PushAs(W, "feat", "Three", map[string]string{"c.txt": "c"}, 42)
	expect("pushed to", map[string][][]string{
		"github": {{"push", "after=" + three}, msg("pull_request", "action=synchronize", "after="+three, "pull_request.head.sha="+three)},
		"gitea":  {{"push", "after=" + three}, msg("pull_request", "action=synchronized", "pull_request.head.sha="+three)},
	})

	lb, err := alice.CreateLabelWithResponse(ctx, "acme", "widgets", client.CreateLabel{Name: "bug", Color: "#d73a4a"})
	want(t, "a label", lb, err, 201)
	expect("a label made: neither has it", both())
	al, err := alice.AddIssueLabelsWithResponse(ctx, "acme", "widgets", n, client.IssueLabelNames{Labels: []string{"bug"}})
	want(t, "labelled", al, err, 200)
	expect("labelled", map[string][][]string{
		"github": {msg("pull_request", "action=labeled", "label.name=bug", "label.color=d73a4a", "pull_request.labels.0.name=bug")},
		"gitea":  {msg("pull_request", "action=label_updated", "pull_request.labels.0.name=bug")},
	})

	cm, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", n, client.IssueCommentBody{Body: "Look"})
	want(t, "a comment", cm, err, 201)
	expect("a comment on it", map[string][][]string{
		"github": {{"issue_comment", "action=created", "comment.body=Look", "comment.user.login=bob", is("issue.number=%d"), "issue.title=Feat",
			is("issue.pull_request.html_url=https://forge.example/acme/widgets/pulls/%d")}},
		"gitea": {{"issue_comment", "action=created", "comment.body=Look", "is_pull=true", is("issue.number=%d"), "pull_request.head.ref=feat"}},
	})

	st, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", three, client.CreateCommitStatus{State: client.StatusSuccess, Context: ptr("ci")})
	want(t, "a status", st, err, 201)
	expect("a status", both([]string{"status", "sha=" + three, "context=ci", "state=success"}))

	rv, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", n, client.CreatePullReview{Event: client.ReviewEventApprove, Body: ptr("Good")})
	want(t, "a review", rv, err, 201)
	expect("approved", map[string][][]string{
		"github": {msg("pull_request_review", "action=submitted", "review.state=approved", "review.body=Good", "review.user.login=alice")},
		"gitea":  {msg("pull_request_approved", "action=reviewed", "review.type=pull_request_review_approved", "review.content=Good")},
	})

	mg, err := bob.MergePullWithResponse(ctx, "acme", "widgets", n, nil, client.MergePull{})
	want(t, "merge", mg, err, 200)
	common[4] = "pull_request.state=closed"
	merged := msg("pull_request", "action=closed", "pull_request.merged=true", "pull_request.merged_by.login=bob",
		"pull_request.merge_commit_sha="+*mg.JSON200.MergeCommitSha, "sender.login=bob")
	expect("merged", both(merged, []string{"push", "ref=refs/heads/main", "after=" + *mg.JSON200.MergeCommitSha}))

	io, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "It breaks"})
	want(t, "an issue", io, err, 201)
	in := io.JSON201.Number
	expect("an issue", both([]string{"issues", "action=opened", fmt.Sprintf("issue.number=%d", in), "issue.title=It breaks", "issue.user.login=bob",
		fmt.Sprintf("issue.html_url=https://forge.example/acme/widgets/issues/%d", in), "issue.pull_request=<nil>"}))
	ui, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", in, client.UpdateIssue{Title: ptr("It broke")})
	want(t, "edit it", ui, err, 200)
	expect("edited", both([]string{"issues", "action=edited", "issue.title=It broke", "changes.title.from=It breaks"}))
	// A type is GitHub's only; values go in its issue.
	ty, err := bob.UpdateIssueWithResponse(ctx, "acme", "widgets", in, client.UpdateIssue{Type: ptr("Bug"),
		IssueFieldValues: &[]client.SetIssueFieldValue{{Field: "Priority", Value: "High"}}})
	want(t, "type it", ty, err, 200)
	expect("typed", map[string][][]string{
		"github": {{"issues", "action=typed", "type.name=Bug", "type.color=red", "issue.type.name=Bug",
			"issue.issue_field_values.0.single_select_option.name=High", "issue.issue_field_values.0.data_type=single_select"}},
	})
	ty, err = bob.UpdateIssueWithResponse(ctx, "acme", "widgets", in, client.UpdateIssue{ClearType: ptr(true)})
	want(t, "untype it", ty, err, 200)
	expect("untyped", map[string][][]string{"github": {{"issues", "action=untyped", "type.name=Bug", "issue.type=<nil>"}}})

	tag := git.Tip(W, "main")
	git.Tag(W, "v1/a", tag)
	rl, err := bob.CreateReleaseWithResponse(ctx, "acme", "widgets", nil, client.CreateRelease{Tag: "v1/a", Title: ptr("One"), Body: ptr("Notes")})
	want(t, "a release", rl, err, 201)
	rel := []string{"release.tag_name=v1/a", "release.name=One", "release.body=Notes", "release.draft=false", "release.prerelease=false",
		"release.target_commitish=main", "release.author.login=bob", "release.html_url=https://forge.example/acme/widgets/releases/tag/v1%2Fa"}
	expect("a release", both(append([]string{"release", "action=published"}, rel...)))
	ur, err := bob.UpdateReleaseWithResponse(ctx, "acme", "widgets", rl.JSON201.Id, nil, client.UpdateRelease{Title: ptr("Uno")})
	want(t, "rename it", ur, err, 200)
	expect("a release edited", map[string][][]string{
		"github": {{"release", "action=edited", "release.name=Uno"}},
		"gitea":  {{"release", "action=updated", "release.name=Uno"}},
	})
	dr, err := bob.DeleteReleaseWithResponse(ctx, "acme", "widgets", rl.JSON201.Id, nil)
	want(t, "delete it", dr, err, 204)
	expect("a release deleted", both([]string{"release", "action=deleted", "release.name=Uno"}))

	// A receiver that turns down the create beside a push (as Argo CD does)
	// has still taken the delivery; one that turns down the push hasn't.
	u := hooks["gitea"]
	up, err := alice.UpdateRepoWebhookWithResponse(ctx, "acme", "widgets", u.Id, client.UpdateWebhook{Url: ptr(rcv.URL + "/argo"), Events: ptr([]string{"push.*"})})
	want(t, "point it at Argo CD", up, err, 200)
	if up.JSON200.Format != client.WebhookGitea {
		t.Fatalf("an update that doesn't say changed the format to %s", up.JSON200.Format)
	}
	br, err = bob.CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "other", From: "main"})
	want(t, "another branch", br, err, 201)
	if err := h.srv.Pushes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rcv.take("/argo"); len(got) != 2 || got[0].header.Get("X-Gogs-Event") != "push" || got[1].header.Get("X-Gogs-Event") != "create" ||
		got[0].header.Get("webhook-id") == got[1].header.Get("webhook-id") {
		t.Fatalf("Argo CD got %d", len(got))
	}
	ds, err := alice.ListRepoWebhookDeliveriesWithResponse(ctx, "acme", "widgets", u.Id, nil)
	want(t, "deliveries", ds, err, 200)
	if d := ds.JSON200.Items[0]; d.State != client.DeliveryDelivered || *d.LastStatus != 200 {
		t.Fatalf("the push whose create was refused: %+v", d)
	}
}

// TestWebhookTranslates: the fan-out's list of the events each format has
// is the translator's.
func TestWebhookTranslates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	types := []string{"issue.pinned", "label.created", "milestone.edited", "repo.created", "branch.created", "pull_review_thread.resolved", "nope"}
	for typ := range webhook.Translated() {
		types = append(types, typ)
	}
	for _, f := range []string{"hagane", "github", "gitea"} {
		for _, typ := range types {
			var got bool
			if err := h.srv.DB.Super.QueryRow(ctx, `SELECT hagane_webhook_translates($1, $2)`, f, typ).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := webhook.Translates(f, typ); got != want {
				t.Errorf("%s %s: the database says %v, the translator %v", f, typ, got, want)
			}
		}
	}
}
