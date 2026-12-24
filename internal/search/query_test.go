package search

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseIssues(t *testing.T) {
	for _, c := range []struct {
		q    string
		want Issues
	}{
		{"", Issues{Sort: "created", Desc: true}},
		{"crash", Issues{Text: "crash", Sort: "best-match", Desc: true}},
		{`crash "out of memory" -flaky is:open label:bug label:"good first issue" repo:acme/widgets`, Issues{
			Text: `crash "out of memory" -flaky`, State: "open", Labels: []string{"bug", "good first issue"},
			Repos: []RepoName{{"acme", "widgets"}}, Sort: "best-match", Desc: true}},
		{"is:pr is:merged author:bob org:acme sort:updated-asc", Issues{
			Kind: "pull", Merged: ptr(true), Authors: []string{"bob"}, Orgs: []string{"acme"}, Sort: "updated"}},
		{"is:draft state:closed type:pr", Issues{Kind: "pull", Draft: ptr(true), State: "closed", Sort: "created", Desc: true}},
		{"IS:Issue Label:BUG", Issues{Kind: "issue", Labels: []string{"bug"}, Sort: "created", Desc: true}},
		// Colons that aren't qualifiers stay text.
		{"std::vector http://x.io C:path", Issues{Text: "std::vector http://x.io C:path", Sort: "best-match", Desc: true}},
		{"sort:comments", Issues{Sort: "comments", Desc: true}},
		{"parent-issue:acme/site#12 is:blocked", Issues{Kind: "issue", Parent: &IssueName{RepoName{"acme", "site"}, 12}, Blocked: true,
			Sort: "created", Desc: true}},
		{"has:sub-issues is:blocking e-mail:x", Issues{Text: "e-mail:x", Kind: "issue", SubIssues: true, Blocking: true, Sort: "best-match", Desc: true}},
		// Issue types and fields (planning, PL2).
		{`type:Bug type:"Big task" field.effort:>3 field."Start date":2026-01-01..2026-02-01`, Issues{Kind: "issue",
			Types: []string{"Bug", "Big task"}, Fields: []FieldTerm{{"effort", ">3"}, {"Start date", "2026-01-01..2026-02-01"}},
			Sort: "created", Desc: true}},
	} {
		got, err := ParseIssues(c.q)
		if err != nil {
			t.Errorf("%q: %v", c.q, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", c.q, got, c.want)
		}
	}
}

func TestParseIssuesErrors(t *testing.T) {
	for q, msg := range map[string]string{
		"labels:bug":             "labels: is not a qualifier here",
		"is:issue is:pr":         "not both",
		"is:open is:closed":      "match nothing",
		"is:merged is:unmerged":  "match nothing",
		"is:issue is:merged":     "not both",
		"is:wontfix":             "is: takes",
		"state:pr":               "is: takes",
		"repo:widgets":           "owner/name",
		"repo:a/b/c":             "owner/name",
		"-label:bug":             "isn't supported yet",
		"label:":                 "needs a value",
		`label:"good first`:      "not closed",
		"author:a author:b":      "give author: once",
		"sort:stars":             "sort: takes",
		"sort:created-up":        "sort: takes",
		"parent-issue:acme/site": "owner/name#number",
		"has:parents":            "has: takes",
		"is:pr is:blocked":       "not both",
		"type:pr type:Bug":       "not both",
		"type:open":              "is: takes",
		"type:closed":            "is: takes",
		"type:merged":            "is: takes",
		"field.x:":               "needs a name and a value",
		"-field.x:1":             "isn't supported yet",
	} {
		_, err := ParseIssues(q)
		var e *Error
		if !errors.As(err, &e) || !strings.Contains(e.Msg, msg) {
			t.Errorf("%q: got %v, want an error with %q", q, err, msg)
		}
	}
}

func TestParseRepos(t *testing.T) {
	got, err := ParseRepos("web site topic:Go user:acme is:public archived:false")
	if err != nil {
		t.Fatal(err)
	}
	want := Repos{Text: "web site", Topics: []string{"go"}, Orgs: []string{"acme"}, Visibility: "public", Archived: ptr(false),
		Sort: "best-match", Desc: true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if got, _ := ParseRepos("org:acme"); got.Sort != "name" || got.Desc {
		t.Fatalf("no text sorts by name, ascending: %+v", got)
	}
	if got, _ := ParseRepos("sort:name-desc"); got.Sort != "name" || !got.Desc {
		t.Fatalf("sort:name-desc %+v", got)
	}
	for _, q := range []string{"is:pr", "is:public is:private", "archived:maybe", "label:x"} {
		if _, err := ParseRepos(q); err == nil {
			t.Errorf("%q: no error", q)
		}
	}
}

func TestParseOrgs(t *testing.T) {
	got, err := ParseOrgs("acme")
	if err != nil || got != (Orgs{Text: "acme", Sort: "best-match", Desc: true}) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, _ := ParseOrgs(""); got.Sort != "login" || got.Desc {
		t.Fatalf("%+v", got)
	}
	if _, err := ParseOrgs("is:public"); err == nil {
		t.Fatal("orgs take no is:")
	}
}

func TestParseCode(t *testing.T) {
	for q, want := range map[string]Code{
		"func Run":                                 {Pattern: "func Run"},
		`"a  b" repo:acme/widgets`:                 {Pattern: "a  b", Repos: []RepoName{{"acme", "widgets"}}},
		`/^func (Run|Helper)/ path:lib`:            {Pattern: "^func (Run|Helper)", Regex: true, Path: "lib/"},
		"Clean case:sensitive org:acme branch:dev": {Pattern: "Clean", CaseSensitive: true, Orgs: []string{"acme"}, Branch: "dev"},
		"std::vector":                              {Pattern: "std::vector"},
	} {
		got, err := ParseCode(q)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v %v, want %+v", q, got, err, want)
		}
	}
	for _, q := range []string{"x", "repo:acme/widgets", "Run case:maybe", "Run path:a path:b", "Run label:bug", "Run branch:a branch:b"} {
		if _, err := ParseCode(q); err == nil {
			t.Errorf("%q: no error", q)
		}
	}
}

func TestParseSymbols(t *testing.T) {
	got, err := ParseSymbols("cleans up temp files kind:Function kind:method org:acme")
	want := Symbols{Text: "cleans up temp files", Kinds: []string{"function", "method"}, Orgs: []string{"acme"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := ParseSymbols("kind:function"); err == nil {
		t.Fatal("no words")
	}
}
