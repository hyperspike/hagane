package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var prNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func ghJSON(n int, base string, mutate func(map[string]any)) map[string]any {
	p := map[string]any{"number": n, "title": fmt.Sprintf("PR %d", n), "headRefName": fmt.Sprintf("b%d", n),
		"baseRefName": base, "author": map[string]any{"login": "dev"}, "isDraft": false, "reviewDecision": "",
		"statusCheckRollup": []any{map[string]any{"status": "COMPLETED", "conclusion": "SUCCESS"}},
		"updatedAt":         prNow.Add(-24 * time.Hour).Format(time.RFC3339)}
	if mutate != nil {
		mutate(p)
	}
	return p
}

// fakeSource serves pull requests from gh-shaped JSON.
type fakeSource struct {
	prs   []map[string]any
	files map[int][]string
}

func (f fakeSource) decode(p map[string]any) GitHubPR {
	b, _ := json.Marshal(p)
	var out GitHubPR
	_ = json.Unmarshal(b, &out)
	return out
}

func (f fakeSource) DefaultBranch(context.Context, string) (string, error) { return "main", nil }

func (f fakeSource) OpenPRs(_ context.Context, _ string, _ int) ([]GitHubPR, error) {
	var out []GitHubPR
	for _, p := range f.prs {
		out = append(out, f.decode(p))
	}
	return out, nil
}

func (f fakeSource) PR(_ context.Context, _ string, n int) (GitHubPR, error) {
	for _, p := range f.prs {
		if fmt.Sprint(p["number"]) == fmt.Sprint(n) {
			return f.decode(p), nil
		}
	}
	return GitHubPR{}, errors.New("no such pull request")
}

func (f fakeSource) PRFiles(_ context.Context, _ string, n int) ([]string, error) {
	return f.files[n], nil
}

func TestPRStatus(t *testing.T) {
	for want, mutate := range map[string]func(map[string]any){
		PRWrongBase: func(p map[string]any) { p["baseRefName"] = "release" },
		PRCIFail: func(p map[string]any) {
			p["statusCheckRollup"] = []any{map[string]any{"conclusion": "SUCCESS"}, map[string]any{"conclusion": "TIMED_OUT"}}
			p["isDraft"] = true
		},
		PRChangesReq: func(p map[string]any) { p["reviewDecision"] = "CHANGES_REQUESTED" },
		PRDraft:      func(p map[string]any) { p["isDraft"] = true },
		PRStale:      func(p map[string]any) { p["updatedAt"] = prNow.Add(-15 * 24 * time.Hour).Format(time.RFC3339) },
		PRPending: func(p map[string]any) {
			p["statusCheckRollup"] = []any{map[string]any{"status": "IN_PROGRESS"}}
			p["reviewDecision"] = "APPROVED"
		},
		PRApproved: func(p map[string]any) { p["reviewDecision"] = "APPROVED" },
		PRReady:    nil,
	} {
		b, _ := json.Marshal(ghJSON(1, "main", mutate))
		var raw GitHubPR
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		if got := toPR(raw, "main", prNow).Status; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestPRListAndTriage(t *testing.T) {
	prs := []map[string]any{
		ghJSON(1, "main", nil), // ready, small blast radius
		ghJSON(2, "main", func(p map[string]any) { p["reviewDecision"] = "CHANGES_REQUESTED" }),
		ghJSON(3, "release", nil),
		ghJSON(4, "main", func(p map[string]any) { p["updatedAt"] = prNow.Add(-30 * 24 * time.Hour).Format(time.RFC3339) }),
		ghJSON(5, "main", func(p map[string]any) { p["updatedAt"] = prNow.Add(-1 * time.Hour).Format(time.RFC3339) }), // ready, big
	}
	files := map[int][]string{1: {"a.go"}, 2: {"b.go"}, 4: {"c.go"}, 5: {"d.go", "e.go"}}
	var mu sync.Mutex
	var asked []string
	tools := &PRTools{Source: fakeSource{prs, files}, Now: func() time.Time { return prNow },
		Impact: func(_ context.Context, base, head string, fs []string) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, fmt.Sprintf("%s<-%s %v", base, head, fs))
			return json.RawMessage(fmt.Sprintf(`{"dependents": %d}`, 10*len(fs))), nil
		}}
	list, other, err := tools.List(context.Background(), "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var order []int
	for _, p := range list {
		order = append(order, p.Number)
	}
	// Changes requested, then stale, then the ready ones oldest first.
	if !slices.Equal(order, []int{2, 4, 1, 5}) || other != 1 {
		t.Fatalf("list order %v, other base %d", order, other)
	}
	tri, err := tools.Triage(context.Background(), "", "main", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	order = order[:0]
	for _, p := range tri {
		order = append(order, p.Number)
	}
	// Stale #4 is left out; among the ready ones the larger impact comes first.
	if !slices.Equal(order, []int{2, 5, 1}) {
		t.Fatalf("triage order %v", order)
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"main<-b1 [a.go]", "main<-b2 [b.go]", "main<-b5 [d.go e.go]"}) {
		t.Fatalf("impacts asked: %v", asked)
	}
	// One pull request, any base; an impact failure is reported, not fatal.
	tools.Impact = func(context.Context, string, string, []string) (json.RawMessage, error) {
		return nil, errors.New("no graph")
	}
	p, err := tools.One(context.Background(), "", 3, false)
	if err != nil || p.Base != "release" || p.Status != PRReady || p.ImpactError != "no graph" {
		t.Fatalf("one: %+v, %v", p, err)
	}
	if _, err := tools.One(context.Background(), "", 99, false); err == nil {
		t.Fatal("unknown pull request")
	}
}

// With diagram, pr_impact and pr_triage add each pull request's module
// diagram from graph_diff; a branch the server has no graph of gets the
// command that draws it locally instead.
func TestPRArchitecture(t *testing.T) {
	prs := []map[string]any{ghJSON(1, "main", nil), ghJSON(2, "main", nil)}
	files := map[int][]string{1: {"a.go"}, 2: {"b.go"}}
	var mu sync.Mutex
	var asked []string
	tools := &PRTools{Source: fakeSource{prs, files}, Now: func() time.Time { return prNow },
		Impact: func(context.Context, string, string, []string) (json.RawMessage, error) {
			return json.RawMessage(`{"dependents": 1}`), nil
		},
		Architecture: func(_ context.Context, base, head string, fs []string) (json.RawMessage, error) {
			mu.Lock()
			asked = append(asked, fmt.Sprintf("%s<-%s %v", base, head, fs))
			mu.Unlock()
			if head == "b2" {
				return nil, errors.New("graph not found")
			}
			return json.RawMessage(`{"notice": "x", "counts": {"modules_added": 1}, "introduced": [{"rule": "forbid a -> b"}],
				"fixed": [], "modules": [{"key": "a"}], "format": "mermaid", "diagram": "flowchart LR"}`), nil
		}}
	one, err := tools.One(context.Background(), "", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	a := one.Architecture
	if a == nil || a.Diagram != "flowchart LR" || !strings.Contains(string(a.Introduced), "forbid a -> b") ||
		!strings.Contains(string(a.Counts), "modules_added") || one.ArchitectureError != "" {
		t.Fatalf("architecture %+v, error %q", a, one.ArchitectureError)
	}
	if b, _ := json.Marshal(one); strings.Contains(string(b), `"modules"`) {
		t.Errorf("the module lists should be left to the diagram: %s", b)
	}
	tri, err := tools.Triage(context.Background(), "", "main", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range tri {
		switch p.Number {
		case 1:
			if p.Architecture == nil {
				t.Errorf("#1 has no architecture: %q", p.ArchitectureError)
			}
		case 2:
			if p.Architecture != nil || !strings.Contains(p.ArchitectureError, "codeboard client diagram --base origin/main --rev origin/b2") {
				t.Errorf("#2: %+v, %q", p.Architecture, p.ArchitectureError)
			}
		}
	}
	// Without diagram, graph_diff is not called.
	asked = nil
	if _, err := tools.Triage(context.Background(), "", "main", 0, false); err != nil || len(asked) != 0 {
		t.Errorf("asked %v without diagram, %v", asked, err)
	}
}
