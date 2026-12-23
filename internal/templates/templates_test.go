package templates

import (
	"reflect"
	"strings"
	"testing"
)

func TestMarkdown(t *testing.T) {
	got, err := ParseIssue("bug.md", []byte("---\r\nname: Bug\r\nabout: It broke\r\ntitle: \"[bug] \"\r\nlabels: 'bug, kind/ui, bug'\r\nassignees: ''\r\nother: 1\r\n---\r\n\r\n## What\r\n"))
	want := Issue{Name: "Bug", About: "It broke", Title: "[bug] ", Labels: []string{"bug", "kind/ui"}, Body: "## What\n"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := ParseIssue("plain.md", []byte("Just text\n---\n")); err != nil || got.Name != "plain" || got.Body != "Just text\n---\n" {
		t.Errorf("no front matter: %+v, %v", got, err)
	}
	if got, err := ParseIssue("x.md", []byte("---\nname: [\n---\nbody")); err == nil || got.Name != "x" || got.Body != "" {
		t.Errorf("broken: %+v, %v", got, err)
	}
}

func TestForm(t *testing.T) {
	got, err := ParseIssue("bug.yml", []byte(`
name: Bug
description: It broke
labels: [bug]
assignees: [alice]
body:
  - type: markdown
    attributes: {value: "Thanks!"}
  - type: input
    id: version
    attributes: {label: Version, placeholder: "1.0"}
    validations: {required: true}
  - type: textarea
    attributes: {label: Logs, render: shell}
  - type: dropdown
    attributes: {label: Worked before, options: [yes, 2, No], default: 1}
  - type: checkboxes
    attributes:
      label: Terms
      options: [{label: I looked, required: true}, {label: I can help}]
`))
	want := Issue{Name: "Bug", About: "It broke", Labels: []string{"bug"}, Assignees: []string{"alice"}, Fields: []Field{
		{Type: "markdown", Value: "Thanks!", Default: -1},
		{Type: "input", ID: "version", Label: "Version", Placeholder: "1.0", Required: true, Default: -1},
		{Type: "textarea", Label: "Logs", Render: "shell", Default: -1},
		{Type: "dropdown", Label: "Worked before", Options: []Option{{Label: "yes"}, {Label: "2"}, {Label: "No"}}, Default: 1},
		{Type: "checkboxes", Label: "Terms", Options: []Option{{"I looked", true}, {Label: "I can help"}}, Default: -1},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	field := func(s string) string { return "name: N\nbody:\n  - " + s }
	for in, want := range map[string]string{
		"name: N":               "body is missing",
		field("type: markdown"): "needs a value",
		field("{type: markdown, attributes: {value: x}}"):                                                       "asks for nothing",
		field("{type: input}"):                                                                                  "needs a label",
		field("{type: upload, attributes: {label: x}}"):                                                         `unknown type "upload"`,
		field("{type: dropdown, attributes: {label: x}}"):                                                       "needs options",
		field("{type: dropdown, attributes: {label: x, options: [a, a]}}"):                                      "twice",
		field("{type: dropdown, attributes: {label: x, options: [a], default: 1}}"):                             "isn't an option",
		field("{type: input, id: a b, attributes: {label: x}}"):                                                 "isn't letters",
		field("{type: textarea, attributes: {label: x, render: \"a`b\"}}"):                                      "isn't a language",
		field("{type: input, id: a, attributes: {label: x}}\n  - {type: input, id: a, attributes: {label: y}}"): "used twice",
		"a: [":                         "",
		strings.Repeat("#", MaxSize+1): "over 64 KiB",
		"\xff":                         "UTF-8",
	} {
		got, err := ParseIssue("f.yaml", []byte(in))
		if err == nil || !strings.Contains(err.Error(), want) || got.Name == "" || got.Fields != nil {
			t.Errorf("%.60q: %+v, %v; want %q", in, got, err, want)
		}
	}
}

func TestConfig(t *testing.T) {
	got, err := ParseConfig([]byte("blank_issues_enabled: false\ncontact_links:\n  - {name: Forum, url: 'https://forum.example/x', about: Ask}\n"))
	if want := (Config{Links: []Link{{"Forum", "https://forum.example/x", "Ask"}}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := ParseConfig(nil); err != nil || !got.Blank {
		t.Errorf("empty: %+v, %v", got, err)
	}
	if got, err := ParseConfig([]byte("blank_issues_enabled: false\ncontact_links: [{name: x, url: 'javascript:alert(1)'}]")); err == nil || !got.Blank || got.Links != nil {
		t.Errorf("a script link: %+v, %v", got, err)
	}
}
