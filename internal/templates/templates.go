// Package templates reads issue and pull request templates, as GitHub,
// Gitea and Forgejo write them: Markdown with front matter, YAML forms,
// and a directory's config.yml. It returns data, never HTML.
package templates

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// Dirs are where templates are looked for, first to last; "" is the root.
var Dirs = []string{".hagane", ".forgejo", ".gitea", ".github", "", "docs"}

// Limits: a larger file is an error, and more files aren't read.
const (
	MaxSize   = 64 << 10
	MaxFiles  = 50
	maxFields = 100
	maxChoice = 200
	maxNames  = 50
)

// IsIssueDir says whether a directory of Dirs holds issue templates.
func IsIssueDir(name string) bool { return strings.EqualFold(name, "ISSUE_TEMPLATE") }

// IsPull says whether a file of Dirs is the pull request template.
func IsPull(name string) bool {
	switch strings.ToLower(name) {
	case "pull_request_template", "pull_request_template.md", "pull_request_template.txt":
		return true
	}
	return false
}

// IsConfig says whether a file of an issue directory is its settings.
func IsConfig(name string) bool {
	n := strings.ToLower(name)
	return n == "config.yml" || n == "config.yaml"
}

// IsIssue says whether a file of an issue directory is a template.
func IsIssue(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".yml", ".yaml":
		return !IsConfig(name)
	}
	return false
}

// Issue is an issue template: a Body to start from, or a form's Fields.
type Issue struct {
	Name, About, Title string
	Labels, Assignees  []string
	// Type is an issue type's name, as GitHub's type: (planning, PL2).
	Type   string
	Body   string
	Fields []Field
}

// Field is one element of a form.
type Field struct {
	Type                                string // markdown, input, textarea, dropdown, checkboxes
	ID, Label, Description, Placeholder string
	Value                               string // markdown's text, or what a field starts with
	Render                              string // a textarea's answer is code in this language
	Multiple, Required                  bool
	Options                             []Option
	Default                             int // the option a dropdown starts at, or -1
}

// Option is a dropdown's or checkboxes' choice; Required is a checkbox's.
type Option struct {
	Label    string
	Required bool
}

// Config is a directory's config.yml.
type Config struct {
	Blank bool // whether an issue may be opened without a template
	Links []Link
}

// Link sends people elsewhere, such as a forum.
type Link struct{ Name, URL, About string }

// names is a list of names, or one string with commas between them.
type names []string

func (n *names) UnmarshalYAML(v *yaml.Node) error {
	var in []string
	if v.Kind == yaml.ScalarNode {
		if v.Tag != "!!null" {
			in = strings.Split(v.Value, ",")
		}
	} else if err := v.Decode(&in); err != nil {
		return err
	}
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(*n, s) {
			*n = append(*n, s)
		}
	}
	if len(*n) > maxNames {
		return fmt.Errorf("more than %d names", maxNames)
	}
	return nil
}

type meta struct {
	Name        string `yaml:"name"`
	About       string `yaml:"about"`
	Description string `yaml:"description"`
	Title       string `yaml:"title"`
	Labels      names  `yaml:"labels"`
	Assignees   names  `yaml:"assignees"`
	Type        string `yaml:"type"`
}

func (m meta) issue(file string) (Issue, error) {
	i := Issue{Name: strings.TrimSpace(m.Name), About: strings.TrimSpace(m.About), Title: m.Title, Labels: m.Labels, Assignees: m.Assignees,
		Type: strings.TrimSpace(m.Type)}
	if i.About == "" {
		i.About = strings.TrimSpace(m.Description)
	}
	if i.Name == "" {
		i.Name = strings.TrimSuffix(file, path.Ext(file))
	}
	if utf8.RuneCountInString(i.Title) > 256 {
		return i, errors.New("title is over 256 characters")
	}
	return i, nil
}

// clean is a file's text: UTF-8, no BOM, and \n line ends.
func clean(b []byte) (string, error) {
	if len(b) > MaxSize {
		return "", fmt.Errorf("over %d KiB", MaxSize>>10)
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(b) {
		return "", errors.New("not UTF-8 text")
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

// ParseIssue reads the template in file, a name of an issue directory.
// With an error, the Issue still has a name.
func ParseIssue(file string, content []byte) (Issue, error) {
	fallback, _ := meta{}.issue(file)
	s, err := clean(content)
	if err != nil {
		return fallback, err
	}
	var i Issue
	if strings.EqualFold(path.Ext(file), ".md") {
		i, err = parseMarkdown(file, s)
	} else {
		i, err = parseForm(file, s)
	}
	if err != nil {
		if i.Name != "" {
			fallback.Name = i.Name
		}
		return fallback, err
	}
	return i, nil
}

var frontMatter = regexp.MustCompile(`\A---[ \t]*\n((?s:.*?)\n)?---[ \t]*(?:\n|\z)`)

func parseMarkdown(file, s string) (Issue, error) {
	var m meta
	if f := frontMatter.FindStringSubmatch(s); f != nil {
		if err := yaml.Unmarshal([]byte(f[1]), &m); err != nil {
			return Issue{}, fmt.Errorf("front matter: %w", err)
		}
		s = s[len(f[0]):]
	}
	i, err := m.issue(file)
	i.Body = strings.TrimLeft(s, "\n")
	return i, err
}

type form struct {
	meta `yaml:",inline"`
	Body []struct {
		Type       string `yaml:"type"`
		ID         string `yaml:"id"`
		Attributes struct {
			Label       string      `yaml:"label"`
			Description string      `yaml:"description"`
			Placeholder string      `yaml:"placeholder"`
			Value       string      `yaml:"value"`
			Render      string      `yaml:"render"`
			Multiple    bool        `yaml:"multiple"`
			Options     []yaml.Node `yaml:"options"`
			Default     *int        `yaml:"default"`
		} `yaml:"attributes"`
		Validations struct {
			Required bool `yaml:"required"`
		} `yaml:"validations"`
	} `yaml:"body"`
}

var (
	fieldID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
	language = regexp.MustCompile(`^[A-Za-z0-9_+#.-]{1,50}$`)
)

func parseForm(file, s string) (Issue, error) {
	var f form
	if err := yaml.Unmarshal([]byte(s), &f); err != nil {
		return Issue{}, err
	}
	i, err := f.issue(file)
	if err != nil {
		return i, err
	}
	if len(f.Body) == 0 {
		return i, errors.New("body is missing or empty")
	}
	if len(f.Body) > maxFields {
		return i, fmt.Errorf("body has over %d elements", maxFields)
	}
	seen := map[string]bool{}
	asks := false
	for n, e := range f.Body {
		bad := func(format string, a ...any) error {
			return fmt.Errorf("body[%d]: %s", n, fmt.Sprintf(format, a...))
		}
		a := e.Attributes
		x := Field{Type: e.Type, ID: e.ID, Label: strings.TrimSpace(a.Label), Description: a.Description, Placeholder: a.Placeholder,
			Value: a.Value, Render: a.Render, Multiple: a.Multiple, Required: e.Validations.Required, Default: -1}
		if x.ID != "" {
			if !fieldID.MatchString(x.ID) {
				return i, bad("id %q isn't letters, digits, - and _", x.ID)
			}
			if seen[x.ID] {
				return i, bad("id %q is used twice", x.ID)
			}
			seen[x.ID] = true
		}
		switch e.Type {
		case "markdown":
			if strings.TrimSpace(x.Value) == "" {
				return i, bad("markdown needs a value")
			}
		case "input", "textarea", "dropdown", "checkboxes":
			asks = true
			if x.Label == "" {
				return i, bad("%s needs a label", e.Type)
			}
		case "":
			return i, bad("type is missing")
		default:
			return i, bad("unknown type %q", e.Type)
		}
		if x.Render != "" && !language.MatchString(x.Render) {
			return i, bad("render %q isn't a language", x.Render)
		}
		if e.Type == "dropdown" || e.Type == "checkboxes" {
			if len(a.Options) == 0 {
				return i, bad("%s needs options", e.Type)
			}
			if len(a.Options) > maxChoice {
				return i, bad("over %d options", maxChoice)
			}
			for _, o := range a.Options {
				var c Option
				if e.Type == "dropdown" {
					err = o.Decode(&c.Label)
				} else {
					var b struct {
						Label    string `yaml:"label"`
						Required bool   `yaml:"required"`
					}
					err = o.Decode(&b)
					c = Option(b)
				}
				if c.Label = strings.TrimSpace(c.Label); err != nil || c.Label == "" {
					return i, bad("an option has no label")
				}
				if slices.ContainsFunc(x.Options, func(p Option) bool { return p.Label == c.Label }) {
					return i, bad("option %q is there twice", c.Label)
				}
				x.Options = append(x.Options, c)
			}
			if a.Default != nil && e.Type == "dropdown" {
				if *a.Default < 0 || *a.Default >= len(x.Options) {
					return i, bad("default %d isn't an option", *a.Default)
				}
				x.Default = *a.Default
			}
		}
		i.Fields = append(i.Fields, x)
	}
	if !asks {
		return i, errors.New("body asks for nothing: it is all markdown")
	}
	return i, nil
}

// ParseConfig reads a config.yml. With an error, blank issues are allowed.
func ParseConfig(content []byte) (Config, error) {
	out := Config{Blank: true}
	s, err := clean(content)
	if err != nil {
		return out, err
	}
	var c struct {
		Blank *bool `yaml:"blank_issues_enabled"`
		Links []struct {
			Name  string `yaml:"name"`
			URL   string `yaml:"url"`
			About string `yaml:"about"`
		} `yaml:"contact_links"`
	}
	if err := yaml.Unmarshal([]byte(s), &c); err != nil {
		return out, err
	}
	if len(c.Links) > MaxFiles {
		return out, fmt.Errorf("over %d contact_links", MaxFiles)
	}
	var links []Link
	for n, l := range c.Links {
		u, err := url.Parse(l.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return out, fmt.Errorf("contact_links[%d]: url isn't an http or https address", n)
		}
		if strings.TrimSpace(l.Name) == "" {
			return out, fmt.Errorf("contact_links[%d]: name is missing", n)
		}
		links = append(links, Link{Name: strings.TrimSpace(l.Name), URL: u.String(), About: strings.TrimSpace(l.About)})
	}
	out.Links = links
	if c.Blank != nil {
		out.Blank = *c.Blank
	}
	return out, nil
}

// ParsePull is a pull request template's text.
func ParsePull(content []byte) (string, error) { return clean(content) }
