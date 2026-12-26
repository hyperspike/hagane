package gitlabtest_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/importer/gitlabtest"
)

var at = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

func now() time.Time { return at.Add(100 * 24 * time.Hour) }

func fixture() *gitlabtest.Project {
	return &gitlabtest.Project{ID: 7, FullPath: "acme/sub/app", Branches: []string{"main", "dev"}, Tags: []string{"v1"}, LFS: true, Size: 4096,
		Files:      map[string]string{".gitlab/CODEOWNERS": "* @ann\n"},
		Labels:     []*gitlabtest.Label{{ID: 9, Name: "bug", Color: "#ff0000", Group: true}, {ID: 11, Name: "bug", Color: "#00ff00"}, {ID: 3, Name: "p::high", Color: "#0000ff"}},
		Milestones: []*gitlabtest.Milestone{{ID: 4, Title: "v1", Due: "2024-03-01"}},
		Issues: []*gitlabtest.Item{
			{IID: 1, Title: "a", Body: "first", State: "closed", Author: "ann", ClosedBy: "bob", Created: at, Updated: at.Add(time.Hour), Labels: []string{"bug"}, Milestone: "v1",
				Notes: []gitlabtest.Note{
					{Body: "hi", Author: "bob", At: at.Add(time.Minute)},
					{Body: "changed the description", System: true, At: at.Add(2 * time.Minute)},
					{Body: "secret", Author: "ann", Internal: true, At: at.Add(3 * time.Minute)},
					{Body: "an answer to it", Author: "bob", Reply: true, At: at.Add(4 * time.Minute)},
				},
				Awards: []gitlabtest.Award{{Name: "thumbsup", By: "bob"}, {Name: "cat", By: "ann"}},
				Events: []gitlabtest.Event{
					{Kind: "label", Action: "add", Label: "bug", By: "ann", At: at.Add(time.Second)},
					{Kind: "milestone", Action: "add", Milestone: "v1", By: "ann", At: at.Add(2 * time.Second)},
					{Kind: "state", State: "closed", By: "bob", At: at.Add(time.Hour), Commit: "abc", Merge: 7001},
					{Kind: "label", Action: "remove", Label: "gone", By: "ann", At: at.Add(3 * time.Second)},
				}},
			{IID: 2, Title: "hush", State: "opened", Confidential: true, Author: "ann", Created: at.Add(time.Hour), Updated: at.Add(time.Hour)},
			{IID: 3, Title: "c", Author: "", Created: at.Add(2 * time.Hour), Updated: at.Add(2 * time.Hour)},
		},
		Merges: []*gitlabtest.Item{
			{IID: 1, Title: "fix", State: "merged", Author: "bob", MergedBy: "ann", Created: at.Add(30 * time.Minute), Updated: at.Add(50 * time.Minute),
				Source: "dev", Target: "main", SHA: "head1", Base: "base1", MergeSHA: "merge1", Approvers: []string{"ann"}, Reviewers: []string{"ann"},
				Notes: []gitlabtest.Note{
					{Body: "on a line", Author: "ann", At: at.Add(40 * time.Minute), Path: "a.go", Line: 12},
					{Body: "fixed", Author: "bob", At: at.Add(41 * time.Minute), Reply: true},
					{Body: "between us", Author: "ann", At: at.Add(41 * time.Minute), Reply: true, Internal: true},
					{Body: "lgtm", Author: "ann", At: at.Add(42 * time.Minute)},
				}},
			{IID: 2, Title: "draft", Draft: true, Author: "bob", Source: "x", Target: "main", From: 99, SHA: "head2", Created: at.Add(3 * time.Hour), Updated: at.Add(3 * time.Hour)},
		},
	}
}

func client(t *testing.T, s *gitlabtest.Server, tok string) *gitlab.Client {
	host, err := gitlab.ParseHost(s.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	return &gitlab.Client{Host: host, HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Auth: func(context.Context) (string, error) { return tok, nil }, Now: now}
}

func TestAccount(t *testing.T) {
	s := gitlabtest.New(t, now, fixture())
	c := client(t, s, gitlabtest.Token)
	if u, err := c.User(t.Context()); err != nil || u.Login != gitlabtest.Login || u.ID != 1 || u.URL == "" {
		t.Errorf("%+v, %v", u, err)
	}
	if tok, err := c.Token(t.Context()); err != nil || len(tok.Scopes) != 2 || tok.Expires == nil || !tok.Expires.After(now()) {
		t.Errorf("%+v, %v", tok, err)
	}
	_, err := client(t, s, "nope").User(t.Context())
	var e *importer.Error
	if !errors.As(err, &e) || e.Status != 401 || e.Message != "401 Unauthorized" {
		t.Errorf("%v", err)
	}
	s.With(func() { s.Limited = now().Add(90 * time.Second) })
	_, err = c.User(t.Context())
	var rl *importer.RateLimited
	if !errors.As(err, &rl) || !rl.Until.Equal(now().Add(90*time.Second)) {
		t.Errorf("%v", err)
	}
}

func TestProject(t *testing.T) {
	s := gitlabtest.New(t, now, fixture(), &gitlabtest.Project{ID: 8, FullPath: "acme/other", Visibility: "public"}, &gitlabtest.Project{ID: 9, FullPath: "olga/third"})
	s.PageSize = 2
	c := client(t, s, gitlabtest.Token)
	p, err := c.Project(t.Context(), "Acme/Sub/App")
	if err != nil || p.ID != 7 || p.Path != "app" || p.FullPath != "acme/sub/app" || p.DefaultBranch != "main" || p.Visibility != "private" || p.Empty || !p.LFS ||
		p.Issues != "enabled" || p.Statistics == nil || p.Statistics.Repository != 4096 || p.Access() != gitlabtest.Developer {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := c.Project(t.Context(), "acme/none"); importer.Status(err) != 404 {
		t.Error(err)
	}
	var ids []int64
	for next := ""; ; {
		ps, after, err := c.ProjectsPage(t.Context(), next)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			ids = append(ids, p.ID)
		}
		if next = after; next == "" {
			break
		}
	}
	if len(ids) != 3 || ids[2] != 9 {
		t.Errorf("%v", ids)
	}
	names, whole, err := c.RefNames(t.Context(), 7, "branches", 10)
	if err != nil || !whole || len(names) != 2 {
		t.Errorf("%v %v %v", names, whole, err)
	}
	if f, err := c.File(t.Context(), 7, ".gitlab/CODEOWNERS", "main"); err != nil || f != "* @ann\n" {
		t.Errorf("%q %v", f, err)
	}
	if f, err := c.File(t.Context(), 7, "CODEOWNERS", "main"); err != nil || f != "" {
		t.Errorf("%q %v", f, err)
	}
	s.With(func() { s.Role = gitlabtest.Planner })
	if p, err := c.Project(t.Context(), "acme/sub/app"); err != nil || p.Statistics != nil || p.Access() != gitlab.Planner {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestItems(t *testing.T) {
	s := gitlabtest.New(t, now, fixture())
	s.PageSize = 2
	r := &gitlab.Reader{Client: client(t, s, gitlabtest.Token), Project: 7}
	read := func(merge bool) []importer.Issue {
		var out []importer.Issue
		pages := 0
		for next := ""; ; pages++ {
			is, after, err := r.IssuesPage(t.Context(), merge, next)
			if err != nil {
				t.Fatal(err)
			}
			if out = append(out, is...); after == "" {
				break
			}
			next = after
		}
		if pages != (len(out)+1)/2-1 {
			t.Errorf("%d pages for %d", pages+1, len(out))
		}
		return out
	}
	is := read(false)
	if len(is) != 3 {
		t.Fatalf("%+v", is)
	}
	a := is[0]
	if a.ID != "7001" || a.Number != 1 || !a.Closed || a.Confidential || a.Author.Login != "ann" || a.ClosedBy.Login != "bob" || len(a.Labels) != 1 || a.Labels[0] != "11" ||
		a.Milestone != "4" || a.Comments != 3 || a.ClosedAt == nil {
		t.Errorf("%+v", a)
	}
	if !is[1].Confidential || is[2].Author.ID != 0 {
		t.Errorf("%+v", is[1:])
	}
	ms := read(true)
	if len(ms) != 2 || ms[0].ID != "mr7001" || !ms[0].Pull || !ms[0].Closed || ms[0].ClosedBy.Login != "ann" || ms[1].Closed {
		t.Errorf("%+v", ms)
	}
	if n, err := r.Count(t.Context(), false); n != 3 || err != nil {
		t.Error(n, err)
	}
	if n, err := r.Count(t.Context(), true); n != 2 || err != nil {
		t.Error(n, err)
	}

	talk, err := r.Talk(t.Context(), gitlab.Key{IID: 1})
	if err != nil || len(talk.Comments) != 3 || talk.Comments[0].Body != "hi" || talk.Comments[0].By.Login != "bob" || talk.Comments[0].Confidential ||
		!talk.Comments[1].Confidential || !talk.Comments[2].Confidential || talk.Internal != 0 || len(talk.Threads) != 0 {
		t.Errorf("%+v, %v", talk, err)
	}
	talk, err = r.Talk(t.Context(), gitlab.Key{Merge: true, IID: 1})
	if err != nil || len(talk.Comments) != 1 || len(talk.Threads) != 1 || talk.Internal != 1 {
		t.Fatalf("%+v, %v", talk, err)
	}
	if th := talk.Threads[0]; th.Path != "a.go" || th.Line != 12 || th.Left || th.Commit != "head1" || len(th.Comments) != 2 || th.Comments[1].Body != "fixed" {
		t.Errorf("%+v", th)
	}

	p, err := r.Pull(t.Context(), 1)
	if err != nil || p.HeadRef != "dev" || p.BaseRef != "main" || p.HeadSHA != "head1" || p.BaseSHA != "base1" || p.MergeCommit != "merge1" || p.MergedAt == nil ||
		p.MergedBy.Login != "ann" || p.Cross || len(p.Reviews) != 1 || p.Reviews[0].By.Login != "ann" || p.Reviews[0].State != "APPROVED" || len(p.Reviewers) != 1 {
		t.Errorf("%+v, %v", p, err)
	}
	if p, err := r.Pull(t.Context(), 2); err != nil || !p.Draft || !p.Cross || p.HeadRepo != "" || p.MergedAt != nil {
		t.Errorf("%+v, %v", p, err)
	}

	es, err := r.Events(t.Context(), gitlab.Key{IID: 1})
	if err != nil || len(es) != 3 || es[0].Kind != "labeled" || es[0].Label != "bug" || es[0].Color != "00ff00" || es[1].Kind != "milestoned" || es[1].Milestone != "v1" ||
		es[2].Kind != "closed" || es[2].CloserCommit != "abc" || es[2].CloserPull != "mr7001" || es[2].By.Login != "bob" {
		t.Errorf("%+v, %v", es, err)
	}
	rs, others, err := r.Reactions(t.Context(), gitlab.Key{IID: 1})
	if err != nil || len(rs) != 1 || rs[0].Content != "+1" || rs[0].By.Login != "bob" || others != 1 {
		t.Errorf("%+v, %d, %v", rs, others, err)
	}
	if ws, err := r.WorkItems(t.Context(), "acme/sub/app", []int64{1, 2}); err != nil || len(ws) != 2 || ws[0].Type != "Issue" {
		t.Errorf("%+v, %v", ws, err)
	}
	if es, err := r.GroupEpics(t.Context(), "acme"); err != nil || es != nil {
		t.Errorf("%+v, %v", es, err)
	}
	if bs, err := r.Boards(t.Context()); err != nil || len(bs) != 0 {
		t.Errorf("%+v, %v", bs, err)
	}

	// A Guest sees neither confidential issues nor internal notes.
	s.With(func() { s.Role = gitlabtest.Guest })
	if is := read(false); len(is) != 2 || is[1].Number != 3 {
		t.Errorf("%+v", is)
	}
	if n, err := r.Count(t.Context(), false); n != 2 || err != nil {
		t.Error(n, err)
	}
	if _, err := r.Issue(t.Context(), gitlab.Key{IID: 2}); importer.Status(err) != 404 {
		t.Error(err)
	}
	if talk, err := r.Talk(t.Context(), gitlab.Key{IID: 1}); err != nil || len(talk.Comments) != 1 || talk.Internal != 0 {
		t.Errorf("%+v, %v", talk, err)
	}
}
