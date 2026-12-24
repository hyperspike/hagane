package gitlab

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

func TestWorkItems(t *testing.T) {
	var asked map[string]any
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/graphql" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(404)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &asked)
		_, _ = w.Write([]byte(`{"data":{"project":{"workItems":{"pageInfo":{"hasNextPage":false},"nodes":[
			{"iid":"1","workItemType":{"name":"Issue"},"widgets":[
				{"type":"HIERARCHY","parent":{"iid":"3","workItemType":{"name":"Epic"},"namespace":{"fullPath":"grp"}},
				 "children":{"nodes":[{"iid":"2","workItemType":{"name":"Task"},"namespace":{"fullPath":"grp/app"}},
				   {"iid":"9","workItemType":{"name":"Task"},"namespace":{"fullPath":"grp/lib"}}]}},
				{"type":"LINKED_ITEMS","linkedItems":{"nodes":[{"linkType":"is_blocked_by","workItem":{"iid":"4","namespace":{"fullPath":"grp/app"}}},
				  {"linkType":"blocks","workItem":{"iid":"5","namespace":{"fullPath":"grp/lib"}}},
				  {"linkType":"relates_to","workItem":{"iid":"6","namespace":{"fullPath":"GRP/App"}}}]}},
				{"type":"WEIGHT","weight":3},
				{"type":"ITERATION","iteration":{"id":"gid://it/1","title":"","startDate":"2025-01-06","dueDate":"2025-01-19","iterationCadence":{"id":"gid://c/1","durationInWeeks":2}}},
				{"type":"STATUS","status":{"id":"gid://s/2","name":"In progress","color":"#1f75cb","category":"IN_PROGRESS"}},
				{"type":"CUSTOM_FIELDS","customFieldValues":[{"customField":{"id":"cf1","name":"Team","fieldType":"SINGLE_SELECT"},"selectedOptions":[{"id":"o1","value":"Core"}]},
				  {"customField":{"id":"cf2","name":"Score","fieldType":"NUMBER"},"value":7.5},
				  {"customField":{"id":"cf3","name":"Tags","fieldType":"MULTI_SELECT"},"selectedOptions":[{"id":"o2","value":"a"},{"id":"o3","value":"b"}]},
				  {"customField":{"id":"cf4","name":"Note","fieldType":"TEXT"},"value":null}]}]},
			{"iid":"2","workItemType":{"name":"Task"},"widgets":[{"type":"HIERARCHY","parent":{"iid":"1","workItemType":{"name":"Issue"},"namespace":{"fullPath":"grp/app"}},"children":{"nodes":[]}}]}]}}}}`))
	})
	ws, err := c.WorkItems(t.Context(), "grp/app", []int64{1, 2})
	if err != nil || len(ws) != 2 {
		t.Fatal(ws, err)
	}
	if ids, _ := asked["variables"].(map[string]any)["iids"].([]any); len(ids) != 2 || ids[0] != "1" {
		t.Errorf("asked %v", asked["variables"])
	}
	r := ws[0].Relations("grp/app")
	if len(r.Children) != 2 || r.Children[0] != (importer.IssueRef{Number: 2}) || r.Children[1] != (importer.IssueRef{Repo: "grp/lib", Number: 9}) {
		t.Errorf("children %+v", r.Children)
	}
	if r.Parent != nil { // an epic's issues are its children, as Epics says
		t.Errorf("parent %+v", r.Parent)
	}
	if len(r.BlockedBy) != 1 || r.BlockedBy[0].Number != 4 || len(r.Blocking) != 1 || r.Blocking[0].Repo != "grp/lib" || len(r.Related) != 1 || r.Related[0].Repo != "" {
		t.Errorf("links %+v", r)
	}
	if p := ws[1].Relations("grp/app").Parent; p == nil || p.Number != 1 {
		t.Errorf("task's parent %+v", p)
	}
	left := map[string]int{}
	p := ws[0].Plan(left)
	if p.Type != nil || p.SubIssues != 2 || p.BlockedBy != 3 {
		t.Errorf("plan %+v", p)
	}
	var got []string
	for _, v := range p.Values {
		switch {
		case v.Number != nil:
			got = append(got, v.Name+"="+strconv.FormatFloat(*v.Number, 'f', -1, 64))
		case v.Option != nil:
			got = append(got, v.Name+"="+v.Option.Name)
		}
	}
	if strings.Join(got, " ") != "Effort=3 Team=Core Score=7.5" || left[LeftCustomField] != 1 {
		t.Errorf("values %v, left %v", got, left)
	}
	if typ := ws[1].Plan(left).Type; typ == nil || typ.Name != "Task" || typ.Color != "blue" {
		t.Errorf("type %+v", typ)
	}
	if w := ws[0]; w.Status == nil || w.Status.Category != "in_progress" || w.Iteration == nil || w.Iteration.Cadence.Weeks != 2 {
		t.Errorf("%+v", w)
	}
}

func TestFields(t *testing.T) {
	left := map[string]int{}
	fs := Fields([]CustomField{{ID: "1", Name: "Team", Kind: "SINGLE_SELECT", Options: []struct{ ID, Value string }{{"a", "Core"}}},
		{ID: "2", Name: "Tags", Kind: "MULTI_SELECT"}, {ID: "3", Name: "Due", Kind: "TEXT"}}, left)
	if len(fs) != 3 || fs[0].Name != Effort || fs[0].Kind != "number" || fs[1].Options[0].Name != "Core" || fs[2].Kind != "text" || left[LeftCustomField] != 1 {
		t.Errorf("%+v %v", fs, left)
	}
}

func TestEpics(t *testing.T) {
	at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	one := int64(10)
	es := []Epic{{ID: 11, IID: 2, Title: "Child", ParentID: &one, Created: at.Add(time.Hour), State: "closed", ClosedAt: &at},
		{ID: 10, IID: 1, Title: "Big", Created: at, State: "opened", Confidential: true}}
	is, rs := Epics(es, map[int64][]importer.IssueRef{10: {{Number: 4}, {Repo: "grp/lib", Number: 2}}}, 100)
	if len(is) != 2 || is[0].Number != 100 || is[0].Title != "Big" || !is[0].Confidential || is[0].Plan.Type.Name != "Epic" || is[1].Number != 101 || !is[1].Closed {
		t.Fatalf("%+v", is)
	}
	if c := rs[0].Children; len(c) != 3 || c[0].Number != 101 || c[1].Number != 4 || c[2].Repo != "grp/lib" || is[0].Plan.SubIssues != 3 {
		t.Errorf("children %+v", c)
	}
	if len(rs[1].Children) != 0 {
		t.Errorf("%+v", rs[1])
	}
}

func TestBoards(t *testing.T) {
	var b Board
	if err := json.Unmarshal([]byte(`{"id":3,"name":"Development","lists":[{"id":2,"list_type":"label","position":1,"label":{"name":"Doing","color":"#ed9121"}},
		{"id":1,"list_type":"label","position":0,"label":{"name":"To Do","color":"#6699cc"}},{"id":4,"list_type":"assignee","position":2}]}`), &b); err != nil {
		t.Fatal(err)
	}
	left := map[string]int{}
	p := BoardProject("grp/app", b, left)
	var names []string
	for _, o := range p.Fields[0].Options {
		names = append(names, o.Name+":"+o.Color)
	}
	if strings.Join(names, " ") != "Open:green To Do:blue Doing:orange Closed:purple" || left[LeftBoard] != 1 {
		t.Errorf("%v %v", names, left)
	}
	if v := p.Views[0]; v.Layout != "board" || v.Column != "field:status" || p.Title != "grp/app Development" {
		t.Errorf("%+v", p)
	}
	if w := p.Workflows[3]; w.Kind != "status_closes" || !w.Enabled || w.Options[0] != "closed" {
		t.Errorf("%+v", w)
	}
	items := BoardItems(p, []Card{{IID: 1, Path: "grp/app", Labels: []string{"doing", "To Do"}}, {IID: 2, Path: "grp/app", Closed: true, Labels: []string{"Doing"}}, {IID: 3, Path: "grp/app"}})
	var at []string
	for _, it := range items {
		at = append(at, it.Values[0].Option)
	}
	if strings.Join(at, " ") != "label:To Do closed open" {
		t.Errorf("%v", at)
	}
}

func TestPlanProject(t *testing.T) {
	c1, c2 := Cadence{ID: "c1", Weeks: 2}, Cadence{ID: "c2", Weeks: 1}
	s1 := &Sprint{ID: "i1", Title: "One", Start: "2025-01-06", Due: "2025-01-19", Cadence: c1}
	s2 := &Sprint{ID: "i2", Start: "2025-01-20", Due: "2025-02-02", Cadence: c1}
	other := &Sprint{ID: "x", Start: "2025-01-06", Due: "2025-01-12", Cadence: c2}
	done := &Status{ID: "s3", Name: "Done", Category: "done"}
	left := map[string]int{}
	p, items := PlanProject("grp/app", []Status{{ID: "s1", Name: "To do", Category: "to_do", Color: "#737278"}, {ID: "s2", Name: "Doing", Category: "in_progress"}, *done,
		{ID: "s4", Name: "Won't do", Category: "canceled"}},
		[]Card{{IID: 1, Path: "grp/app", Work: &WorkItem{Iteration: s2, Status: done}}, {IID: 2, Path: "grp/app", Work: &WorkItem{Iteration: s1}},
			{IID: 3, Path: "grp/app", Work: &WorkItem{Iteration: other}}, {IID: 4, Path: "grp/app"}}, left)
	if len(p.Fields) != 2 || p.Fields[1].Kind != "iteration" || p.Fields[1].Iteration.Duration != 14 || p.Fields[1].Iteration.Start != "2025-01-06" {
		t.Fatalf("%+v", p.Fields)
	}
	if sp := p.Fields[1].Iteration.Spans; len(sp) != 2 || sp[0].ID != "i1" || sp[1].Title != "2025-01-20" || sp[0].Duration != 14 {
		t.Errorf("%+v", sp)
	}
	if w := p.Workflows[0]; w.Kind != "status_closes" || !w.Enabled || strings.Join(w.Options, ",") != "s3,s4" {
		t.Errorf("%+v", w)
	}
	if len(items) != 2 || len(items[0].Values) != 2 || items[0].Values[0].Option != "s3" || items[1].Values[0].Span != "i1" || left[LeftIteration] != 1 {
		t.Errorf("%+v %v", items, left)
	}
	if p.Views[0].Column != "field:status" {
		t.Errorf("%+v", p.Views)
	}
	for in, want := range map[string]string{"#1f75cb": "blue", "#737278": "gray", "#ff0000": "red", "#c91c00": "red", "#108548": "green", "nonsense": "gray"} {
		if got := color(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
