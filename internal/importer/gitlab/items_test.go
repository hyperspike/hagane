package gitlab

import (
	"net/http"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/importer"
)

const ann, bob = `{"id":1,"username":"ann","web_url":"https://gl.example/ann"}`, `{"id":2,"username":"bob"}`

// reader answers each path, without its query, with a body of its own.
func reader(t *testing.T, bodies map[string]string) (*Reader, map[string]int) {
	asked := map[string]int{}
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		asked[r.URL.Path]++
		b, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			b = `{"message":"404 Not found"}`
		}
		if r.URL.Query().Get("per_page") == "1" {
			w.Header().Set("X-Total", "42")
		}
		_, _ = w.Write([]byte(b))
	})
	return &Reader{Client: c, Project: 7}, asked
}

const base = "/api/v4/projects/7"

func TestIssues(t *testing.T) {
	r, asked := reader(t, map[string]string{
		base + "/labels": `[{"id":9,"name":"bug","color":"#ff0000","is_project_label":false},{"id":11,"name":"bug","color":"#00ff00","is_project_label":true},
			{"id":3,"name":"p::high","color":"#0000ff","is_project_label":false}]`,
		base + "/issues": `[{"id":5,"iid":1,"title":"a","state":"closed","author":` + ann + `,"closed_by":` + bob + `,"labels":["bug","new"],"milestone":{"id":4},
			"confidential":false,"user_notes_count":3,"closed_at":"2024-01-02T00:00:00Z","created_at":"2024-01-01T00:00:00Z","updated_at":"2024-01-02T00:00:00Z"},
			{"id":6,"iid":2,"state":"opened","author":null,"labels":[],"confidential":true},{"id":7,"iid":3,"state":"opened"}]`,
		base + "/merge_requests": `[{"id":5,"iid":1,"state":"merged","merged_at":"2024-02-01T00:00:00Z","merge_user":` + bob + `},{"id":6,"iid":2,"state":"locked"}]`,
	})
	is, next, err := r.IssuesPage(t.Context(), false, "")
	if err != nil || len(is) != 3 || next != "" {
		t.Fatalf("%+v, %q, %v", is, next, err)
	}
	a := is[0]
	if a.ID != "5" || !a.Closed || a.Confidential || a.Author.Login != "ann" || a.ClosedBy.Login != "bob" || len(a.Labels) != 1 || a.Labels[0] != "11" || a.Milestone != "4" || a.Comments != 3 {
		t.Errorf("%+v", a)
	}
	if !is[1].Confidential || is[1].Author.ID != 0 || !is[2].Confidential { // the last doesn't say
		t.Errorf("%+v", is[1:])
	}
	ms, _, err := r.IssuesPage(t.Context(), true, "")
	if err != nil || ms[0].ID != "mr5" || !ms[0].Pull || !ms[0].Closed || ms[0].ClosedAt == nil || ms[0].ClosedBy.Login != "bob" || ms[0].Confidential || ms[1].Closed {
		t.Errorf("%+v, %v", ms, err)
	}
	if asked[base+"/labels"] != 1 {
		t.Errorf("labels were read %d times", asked[base+"/labels"])
	}
	if n, err := r.Count(t.Context(), false); n != 42 || err != nil {
		t.Error(n, err)
	}
	if _, err := r.Issue(t.Context(), Key{IID: 99}); importer.Status(err) != 404 {
		t.Error(err)
	}
}

func TestTalk(t *testing.T) {
	r, _ := reader(t, map[string]string{base + "/merge_requests/8/discussions": `[
		{"notes":[{"id":3,"body":"later","author":` + ann + `,"internal":false,"created_at":"2024-01-03T00:00:00Z"}]},
		{"notes":[{"id":1,"body":"first","internal":false,"created_at":"2024-01-01T00:00:00Z"},{"id":2,"body":"closed","system":true}]},
		{"notes":[{"id":4,"body":"secret","internal":true},{"id":5,"body":"re","internal":false}]},
		{"notes":[{"id":6,"body":"old server"}]},
		{"notes":[{"id":7,"body":"here","internal":false,"resolved":true,"resolved_by":` + bob + `,"resolved_at":"2024-01-04T00:00:00Z","position":{"head_sha":"h","old_path":"a","new_path":"b",
			"position_type":"text","old_line":null,"new_line":9,"line_range":{"start":{"new_line":6}}}},{"id":8,"body":"yes","confidential":false,"position":{"new_path":"b","new_line":9}}]},
		{"notes":[{"id":9,"internal":false,"position":{"old_path":"a","new_path":"a","position_type":"text","old_line":4,"new_line":null}}]},
		{"notes":[{"id":10,"internal":false,"position":{"new_path":"c.png","position_type":"image"}}]}]`})
	k, err := r.Talk(t.Context(), Key{Merge: true, IID: 8})
	// Internal notes, an answer to one and one that doesn't say come as
	// confidential comments.
	var plain, secret []string
	for _, c := range k.Comments {
		if c.Confidential {
			secret = append(secret, c.ID)
		} else {
			plain = append(plain, c.ID)
		}
	}
	if err != nil || k.Internal != 0 || !slices.Equal(plain, []string{"1", "3"}) || !slices.Equal(secret, []string{"4", "5", "6"}) ||
		k.Comments[4].By.Login != "ann" || len(k.Threads) != 3 {
		t.Fatalf("%+v, %v", k, err)
	}
	a, b, c := k.Threads[0], k.Threads[1], k.Threads[2]
	if a.Path != "b" || a.Line != 9 || a.Start != 6 || a.Left || a.Commit != "h" || !a.Resolved || a.ResolvedAt == nil || a.ResolvedBy.Login != "bob" || len(a.Comments) != 2 {
		t.Errorf("%+v", a)
	}
	if b.Line != 4 || !b.Left || c.Line != 0 || c.Left || c.Path != "c.png" {
		t.Errorf("%+v, %+v", b, c)
	}
}

func TestPull(t *testing.T) {
	r, asked := reader(t, map[string]string{
		base + "/merge_requests/1": `{"id":50,"state":"merged","merged_at":"2024-02-01T00:00:00Z","merged_by":` + ann + `,"source_branch":"f","target_branch":"main",
			"source_project_id":8,"target_project_id":7,"sha":"h","squash_commit_sha":"s","merge_commit_sha":null,"diff_refs":{"base_sha":"b"},"reviewers":[` + bob + `]}`,
		base + "/merge_requests/1/approvals": `{"approved":true,"approved_by":[{"user":` + bob + `,"approved_at":"2024-01-31T00:00:00Z"}]}`,
		base + "/merge_requests/2":           `{"id":51,"state":"opened","source_project_id":null,"target_project_id":7,"diff_refs":null}`,
		base + "/merge_requests/2/approvals": `{"approved":true,"approved_by":[]}`,
		base + "/merge_requests/3":           `{"id":52,"state":"opened","source_project_id":8,"target_project_id":7}`,
		base + "/merge_requests/3/approvals": `{"approved_by":[]}`,
	})
	p, err := r.Pull(t.Context(), 1)
	if err != nil || p.MergeCommit != "s" || p.MergedBy.Login != "ann" || !p.Cross || p.HeadRepo != "" || p.BaseSHA != "b" || len(p.Reviewers) != 1 {
		t.Fatalf("%+v, %v", p, err)
	}
	if len(p.Reviews) != 1 || p.Reviews[0].ID != "approval50-2" || p.Reviews[0].Commit != "h" || p.Reviews[0].At.Year() != 2024 {
		t.Errorf("%+v", p.Reviews)
	}
	if p, err = r.Pull(t.Context(), 2); err != nil || !p.Cross || p.MergedAt != nil || p.MergeCommit != "" || p.Reviews != nil {
		t.Errorf("%+v, %v", p, err)
	}
	if _, err = r.Pull(t.Context(), 3); err != nil || asked["/api/v4/projects/8"] != 1 {
		t.Errorf("%v; the fork was asked for %d times", err, asked["/api/v4/projects/8"])
	}
}

func TestEvents(t *testing.T) {
	i := base + "/issues/1/"
	r, _ := reader(t, map[string]string{
		i + "resource_state_events": `[{"user":` + ann + `,"created_at":"2024-01-02T00:00:00Z","state":"closed","source_merge_request_id":5},
			{"created_at":"2024-01-04T00:00:00Z","state":"opened"},{"created_at":"2024-01-05T00:00:00Z","state":"closed","source_commit":"c"},{"created_at":"2024-01-06T00:00:00Z","state":"merged"}]`,
		i + "resource_label_events": `[{"created_at":"2024-01-01T00:00:00Z","action":"add","label":{"name":"bug","color":"#ff0000"}},{"action":"add","label":null},
			{"created_at":"2024-01-03T00:00:00Z","action":"remove","label":{"name":"bug","color":"#ff0000"}}]`,
		i + "resource_milestone_events": `[{"created_at":"2024-01-07T00:00:00Z","action":"add","milestone":{"title":"v1"}}]`,
		i + "award_emoji":               `[{"name":"thumbsup","user":` + bob + `},{"name":"microphone"}]`,
	})
	es, err := r.Events(t.Context(), Key{IID: 1})
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range es {
		got += e.Kind + " "
	}
	if got != "labeled closed unlabeled reopened closed milestoned " || es[0].Color != "ff0000" || es[1].CloserPull != "mr5" || es[4].CloserCommit != "c" || es[5].Milestone != "v1" {
		t.Errorf("%s: %+v", got, es)
	}
	rs, others, err := r.Reactions(t.Context(), Key{IID: 1})
	if err != nil || len(rs) != 1 || rs[0].Content != "+1" || rs[0].By.Login != "bob" || others != 1 {
		t.Errorf("%+v, %d, %v", rs, others, err)
	}
}
