// Package search parses forge-wide search queries and says what answers
// them (docs/design/search.md).
//
// A query is free text and qualifiers, as on GitHub and Forgejo:
//
//	crash "out of memory" -flaky is:open label:bug repo:acme/widgets
//
// The text goes to the backend as written (quoted phrases, -excluded
// words, "or"); each kind of search (Issues, Repos, Orgs) takes its own
// qualifiers and refuses the rest, so a typo is an error rather than
// words that match nothing.
//
// Backend is what answers. Postgres does today, in the request's
// transaction, under RLS. A distributed index (Bleve shards over gRPC) is
// to answer later, behind the same interface.
package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

// MaxResults is how far into a result a page may start: a query past the
// first thousand matches should be narrowed, not paged through.
const MaxResults = 1000

// Error is a query the caller must fix; its message says how.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// term is one qualifier, key:value; a field's, field.<name>:value, has
// the field's name too.
type term struct{ key, name, value string }

// split separates a query's text from its qualifiers. Quoted values keep
// their spaces (label:"good first issue"); a qualifier is a known key
// followed by a colon, so a word with a colon in it (std::vector, a URL)
// stays text.
func split(q string, keys []string) (text string, terms []term, err error) {
	var words []string
	rs := []rune(q)
	for i := 0; i < len(rs); {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		start := i
		quoted := false
		for i < len(rs) && (quoted || !unicode.IsSpace(rs[i])) {
			if rs[i] == '"' {
				quoted = !quoted
			}
			i++
		}
		if quoted {
			return "", nil, errorf("a quote in %q is not closed", string(rs[start:]))
		}
		w := string(rs[start:i])
		key, value, ok := strings.Cut(w, ":")
		neg := strings.HasPrefix(key, "-")
		bare := strings.ToLower(strings.TrimPrefix(key, "-"))
		// An issue field's: field.<name>, the name quoted if it has spaces.
		if f, isField := strings.CutPrefix(bare, "field."); ok && isField && slices.Contains(keys, "field") {
			name := strings.Trim(strings.TrimPrefix(key, "-")[len("field."):], `"`)
			value = strings.Trim(value, `"`)
			switch {
			case neg:
				return "", nil, errorf("-field.%s: excluding by a qualifier isn't supported yet", f)
			case strings.TrimSpace(name) == "" || value == "":
				return "", nil, errorf("field.<name>:<value> needs a name and a value")
			}
			terms = append(terms, term{key: "field", name: name, value: value})
			continue
		}
		// Text, not a qualifier: no key (C:x, "quoted:x"), a hyphenated
		// word that is no key here (e-mail:), or a value that is part of
		// the word (std::vector, http://x).
		if !ok || !isKey(bare) || (strings.Contains(bare, "-") && !slices.Contains(keys, bare)) ||
			strings.HasPrefix(value, ":") || strings.HasPrefix(value, "/") {
			words = append(words, w)
			continue
		}
		if !slices.Contains(keys, bare) {
			return "", nil, errorf("%s: is not a qualifier here; use %s", bare, strings.Join(qualify(keys), ", "))
		}
		if neg {
			return "", nil, errorf("-%s: excluding by a qualifier isn't supported yet", bare)
		}
		value = strings.Trim(value, `"`)
		if value == "" {
			return "", nil, errorf("%s: needs a value", bare)
		}
		terms = append(terms, term{key: bare, value: value})
	}
	return strings.Join(words, " "), terms, nil
}

// isKey: a qualifier's key is a word of letters, at least two, so a
// drive letter (C:) stays text. A hyphen may join two words
// (parent-issue).
func isKey(k string) bool {
	if len(k) < 2 || len(k) > 12 || k[0] == '-' || k[len(k)-1] == '-' {
		return false
	}
	for _, r := range k {
		if (r < 'a' || r > 'z') && r != '-' {
			return false
		}
	}
	return true
}

func qualify(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + ":"
	}
	return out
}

// RepoName is owner/name.
type RepoName struct{ Owner, Name string }

func repoName(v string) (RepoName, error) {
	o, n, ok := strings.Cut(v, "/")
	if !ok || o == "" || n == "" || strings.Contains(n, "/") {
		return RepoName{}, errorf("repo:%s: a repo is owner/name", v)
	}
	return RepoName{Owner: o, Name: n}, nil
}

// Page is where a result starts and how much of it to return.
type Page struct{ Offset, Limit int }

// Hit is a match: what it is (an issue's, repo's or org's id) and how well
// it matched, for best-match order; scores compare only within a search.
type Hit struct {
	ID    uuid.UUID
	Score float64
}

// Hits is a page of a result, best first (or in the order asked), and how
// many matched in all.
type Hits struct {
	Items []Hit
	Total int
}

// Issues is a search of issues and pull requests.
type Issues struct {
	Text string
	// Kind is "issue", "pull" or "" for both.
	Kind string
	// State is "open", "closed" or "" for either.
	State string
	// Merged and Draft, when set, keep to pull requests that are (or
	// aren't) merged or drafts.
	Merged, Draft *bool
	// Confidential, when set, keeps to confidential issues.
	Confidential *bool
	Repos        []RepoName
	Orgs         []string
	// Authors and Assignees are logins; the backend resolves them, and one
	// that names nobody matches nothing.
	Authors, Assignees []string
	// Labels must all be on an issue (by name, case-insensitively).
	Labels []string
	// Parent, when set, keeps to the sub-issues of that issue
	// (parent-issue:owner/name#N); the backend resolves it, and one the
	// request can't read has none.
	Parent *IssueName
	// SubIssues keeps to issues with sub-issues (has:sub-issues); Blocked
	// to those an open issue blocks (is:blocked), and Blocking to open
	// ones that block an open issue (is:blocking). Each counts only the
	// issues the request reads.
	SubIssues, Blocked, Blocking bool
	// Project, when set, keeps to the items of that project
	// (project:owner/N, an org's or a user's); the backend resolves it,
	// and one the request can't read has none.
	Project *ProjectName
	// Types are issue types' names: an issue of any of them matches.
	Types []string
	// Fields must each hold: an issue field's name, and what its value
	// must be (5, >3, 2026-01-01..2026-03-31, an option's name).
	Fields []FieldTerm
	// Sort is "best-match" (the default with text), "created" (without),
	// "updated" or "comments"; Desc orders largest first.
	Sort string
	Desc bool
	// Only, when set, keeps to these issues: the ones semantic search
	// found, checked against the filters and what the request may read.
	// Text is then empty. Never set from a query.
	Only []uuid.UUID
}

// FieldTerm is a field.<name>:value qualifier.
type FieldTerm struct{ Name, Value string }

// ProjectName is owner/number.
type ProjectName struct {
	Owner  string
	Number int64
}

// IssueName is owner/name#number.
type IssueName struct {
	Repo   RepoName
	Number int64
}

// Relational reports whether q filters on sub-issues or links, which
// only Postgres answers: whether a link counts depends on who asks.
func (q Issues) Relational() bool {
	return q.Parent != nil || q.SubIssues || q.Blocked || q.Blocking || q.Project != nil
}

// isWords are is:'s words. As a type: they stay errors, as they were
// before types: no issue type of these names can be searched for.
var isWords = map[string]bool{"open": true, "closed": true, "merged": true, "unmerged": true, "draft": true,
	"confidential": true, "blocked": true, "blocking": true}

var issueKeys = []string{"is", "state", "type", "repo", "org", "author", "assignee", "label", "sort", "parent-issue", "has", "field", "project"}

func issueName(v string) (IssueName, error) {
	repo, num, ok := strings.Cut(v, "#")
	n, err := strconv.ParseInt(num, 10, 64)
	if !ok || err != nil || n < 1 {
		return IssueName{}, errorf("parent-issue:%s: an issue is owner/name#number", v)
	}
	r, err := repoName(repo)
	if err != nil {
		return IssueName{}, errorf("parent-issue:%s: an issue is owner/name#number", v)
	}
	return IssueName{Repo: r, Number: n}, nil
}

// ParseIssues reads an issue search. is: takes issue, pr, open, closed,
// merged, unmerged, draft, confidential, blocked, blocking; has: takes
// sub-issues; parent-issue: an issue (owner/name#N); project: a project
// (owner/N), whose items whose issues the request reads match; sort: takes created,
// updated or comments, with -asc or -desc. type: takes issue or pr, as is:
// does, and otherwise an issue type's name (as GitHub's); field.<name>:
// an issue field's value.
func ParseIssues(q string) (Issues, error) {
	text, terms, err := split(q, issueKeys)
	if err != nil {
		return Issues{}, err
	}
	out := Issues{Text: text}
	kind := func(k string) error {
		if out.Kind != "" && out.Kind != k {
			return errorf("a search is of issues or of pull requests, not both; leave both out for either")
		}
		out.Kind = k
		return nil
	}
	state := func(s string) error {
		if out.State != "" && out.State != s {
			return errorf("is:open and is:closed together match nothing; leave both out for either")
		}
		out.State = s
		return nil
	}
	set := func(p **bool, v bool, name string) error {
		if *p != nil && **p != v {
			return errorf("is:%s and is:un%s together match nothing", name, name)
		}
		*p = &v
		return kind("pull")
	}
	for _, t := range terms {
		v := strings.ToLower(t.value)
		switch t.key {
		case "is", "state", "type":
			switch {
			case v == "issue" && t.key != "state":
				err = kind("issue")
			case (v == "pr" || v == "pull") && t.key != "state":
				err = kind("pull")
			case v == "open" && t.key != "type", v == "closed" && t.key != "type":
				err = state(v)
			case v == "merged" && t.key == "is":
				err = set(&out.Merged, true, "merged")
			case v == "unmerged" && t.key == "is":
				err = set(&out.Merged, false, "merged")
			case v == "draft" && t.key == "is":
				err = set(&out.Draft, true, "draft")
			case v == "confidential" && t.key == "is":
				out.Confidential = ptr(true)
				err = kind("issue")
			case v == "blocked" && t.key == "is":
				out.Blocked = true
				err = kind("issue")
			case v == "blocking" && t.key == "is":
				out.Blocking = true
			case t.key == "type" && !isWords[v]:
				out.Types = append(out.Types, t.value)
				err = kind("issue")
			default:
				err = errorf("%s:%s: is: takes issue, pr, open, closed, merged, unmerged, draft, confidential, blocked or blocking", t.key, t.value)
			}
		case "has":
			if v != "sub-issues" {
				err = errorf("has:%s: has: takes sub-issues", t.value)
				break
			}
			out.SubIssues = true
			err = kind("issue")
		case "parent-issue":
			if out.Parent != nil {
				err = errorf("an issue has one parent: give parent-issue: once")
				break
			}
			var n IssueName
			if n, err = issueName(t.value); err == nil {
				out.Parent = &n
				err = kind("issue")
			}
		case "project":
			if out.Project != nil {
				err = errorf("give project: once")
				break
			}
			owner, num, ok := strings.Cut(t.value, "/")
			n, perr := strconv.ParseInt(num, 10, 64)
			if !ok || owner == "" || perr != nil || n < 1 {
				err = errorf("project:%s: a project is owner/number", t.value)
				break
			}
			out.Project = &ProjectName{Owner: owner, Number: n}
		case "repo":
			var r RepoName
			if r, err = repoName(t.value); err == nil {
				out.Repos = append(out.Repos, r)
			}
		case "org":
			out.Orgs = append(out.Orgs, t.value)
		case "author":
			out.Authors = append(out.Authors, t.value)
		case "assignee":
			out.Assignees = append(out.Assignees, t.value)
		case "label":
			out.Labels = append(out.Labels, v)
		case "field":
			out.Fields = append(out.Fields, FieldTerm{Name: t.name, Value: t.value})
			err = kind("issue")
		case "sort":
			out.Sort, out.Desc, err = sortOf(v, []string{"created", "updated", "comments"})
		}
		if err != nil {
			return Issues{}, err
		}
	}
	if len(out.Authors) > 1 || len(out.Assignees) > 1 {
		return Issues{}, errorf("an issue has one author: give author: once (assignee: likewise)")
	}
	if out.Sort == "" {
		out.Sort, out.Desc = "best-match", true
		if out.Text == "" {
			out.Sort = "created"
		}
	}
	return out, nil
}

// Repos is a search of repositories.
type Repos struct {
	Text   string
	Orgs   []string
	Topics []string
	// Visibility is public, internal, limited, private or "" for any.
	Visibility string
	// Archived, when set, keeps to archived repos or to the rest.
	Archived *bool
	// Sort is "best-match" (the default with text), "name" (without) or
	// "updated".
	Sort string
	Desc bool
}

var repoKeys = []string{"org", "user", "topic", "is", "archived", "sort"}

// ParseRepos reads a repository search. user: is org:'s other name (a
// user's repos live in their own org).
func ParseRepos(q string) (Repos, error) {
	text, terms, err := split(q, repoKeys)
	if err != nil {
		return Repos{}, err
	}
	out := Repos{Text: text}
	for _, t := range terms {
		v := strings.ToLower(t.value)
		switch t.key {
		case "org", "user":
			out.Orgs = append(out.Orgs, t.value)
		case "topic":
			out.Topics = append(out.Topics, v)
		case "is":
			switch v {
			case "public", "internal", "limited", "private":
				if out.Visibility != "" && out.Visibility != v {
					return Repos{}, errorf("is:%s and is:%s together match nothing", out.Visibility, v)
				}
				out.Visibility = v
			case "archived":
				out.Archived = ptr(true)
			default:
				return Repos{}, errorf("is:%s: is: takes public, internal, limited, private or archived", t.value)
			}
		case "archived":
			switch v {
			case "true":
				out.Archived = ptr(true)
			case "false":
				out.Archived = ptr(false)
			default:
				return Repos{}, errorf("archived:%s: archived: takes true or false", t.value)
			}
		case "sort":
			if out.Sort, out.Desc, err = sortOf(v, []string{"name", "updated"}); err != nil {
				return Repos{}, err
			}
		}
	}
	if out.Sort == "" {
		out.Sort, out.Desc = "best-match", true
		if out.Text == "" {
			out.Sort, out.Desc = "name", false
		}
	}
	return out, nil
}

// Orgs is a search of organizations, by login and name.
type Orgs struct {
	Text string
	// Sort is "best-match" (the default with text) or "login".
	Sort string
	Desc bool
}

var orgKeys = []string{"sort"}

// ParseOrgs reads an organization search.
func ParseOrgs(q string) (Orgs, error) {
	text, terms, err := split(q, orgKeys)
	if err != nil {
		return Orgs{}, err
	}
	out := Orgs{Text: text}
	for _, t := range terms {
		if out.Sort, out.Desc, err = sortOf(strings.ToLower(t.value), []string{"login"}); err != nil {
			return Orgs{}, err
		}
	}
	if out.Sort == "" {
		out.Sort, out.Desc = "best-match", true
		if out.Text == "" {
			out.Sort, out.Desc = "login", false
		}
	}
	return out, nil
}

// Code is a search of the code in the repos the caller can read, by text,
// at the commit each branch's graph reflects.
type Code struct {
	// Pattern is the text to find: a fixed string, or a POSIX extended
	// regular expression when Regex (the query wrote it as /pattern/).
	Pattern       string
	Regex         bool
	CaseSensitive bool
	Repos         []RepoName
	Orgs          []string
	// Path keeps to files under it, such as internal/auth/.
	Path string
	// Branch is the branch searched in each repo; "" is each one's default.
	Branch string
}

var codeKeys = []string{"repo", "org", "path", "branch", "case"}

// ParseCode reads a code search. The rest of the query, past its
// qualifiers, is the text to find, as written: "quotes" around all of it
// keep its spaces, /slashes/ make it a regular expression. case: takes
// sensitive or insensitive (the default).
func ParseCode(q string) (Code, error) {
	text, terms, err := split(q, codeKeys)
	if err != nil {
		return Code{}, err
	}
	var out Code
	if out.Repos, out.Orgs, out.Branch, err = where(terms); err != nil {
		return Code{}, err
	}
	for _, t := range terms {
		switch t.key {
		case "path":
			if out.Path != "" {
				return Code{}, errorf("give path: once")
			}
			out.Path = strings.Trim(t.value, "/") + "/"
		case "case":
			switch strings.ToLower(t.value) {
			case "sensitive", "yes", "true":
				out.CaseSensitive = true
			case "insensitive", "no", "false":
			default:
				return Code{}, errorf("case:%s: case: takes sensitive or insensitive", t.value)
			}
		}
	}
	switch {
	case len(text) > 2 && strings.HasPrefix(text, "/") && strings.HasSuffix(text, "/"):
		out.Pattern, out.Regex = text[1:len(text)-1], true
	case len(text) > 2 && strings.HasPrefix(text, `"`) && strings.HasSuffix(text, `"`) && !strings.Contains(text[1:len(text)-1], `"`):
		out.Pattern = text[1 : len(text)-1]
	default:
		out.Pattern = text
	}
	if len(strings.TrimSpace(out.Pattern)) < 2 {
		return Code{}, errorf("give at least two characters of code to find")
	}
	return out, nil
}

// Symbols is a search of the code's declarations by what they do, in
// plain words, using the graph's embeddings.
type Symbols struct {
	Text   string
	Repos  []RepoName
	Orgs   []string
	Branch string
	// Kinds keeps to these node kinds (function, method, struct, ...).
	Kinds []string
}

var symbolKeys = []string{"repo", "org", "branch", "kind"}

// ParseSymbols reads a search of the code by meaning.
func ParseSymbols(q string) (Symbols, error) {
	text, terms, err := split(q, symbolKeys)
	if err != nil {
		return Symbols{}, err
	}
	out := Symbols{Text: text}
	if out.Repos, out.Orgs, out.Branch, err = where(terms); err != nil {
		return Symbols{}, err
	}
	for _, t := range terms {
		if t.key == "kind" {
			out.Kinds = append(out.Kinds, strings.ToLower(t.value))
		}
	}
	if strings.TrimSpace(out.Text) == "" {
		return Symbols{}, errorf("say what the code does, in words")
	}
	return out, nil
}

// where reads the repo:, org: and branch: qualifiers of a code search.
func where(terms []term) (repos []RepoName, orgs []string, branch string, err error) {
	for _, t := range terms {
		switch t.key {
		case "repo":
			r, err := repoName(t.value)
			if err != nil {
				return nil, nil, "", err
			}
			repos = append(repos, r)
		case "org":
			orgs = append(orgs, t.value)
		case "branch":
			if branch != "" {
				return nil, nil, "", errorf("give branch: once")
			}
			branch = t.value
		}
	}
	return repos, orgs, branch, nil
}

// sortOf reads sort:field, sort:field-asc or sort:field-desc. Names sort
// ascending by default, everything else descending.
func sortOf(v string, fields []string) (string, bool, error) {
	f, dir, _ := strings.Cut(v, "-")
	if !slices.Contains(fields, f) || (dir != "" && dir != "asc" && dir != "desc") {
		return "", false, errorf("sort:%s: sort: takes %s, each with -asc or -desc", v, strings.Join(fields, ", "))
	}
	desc := f != "name" && f != "login"
	if dir != "" {
		desc = dir == "desc"
	}
	return f, desc, nil
}

func ptr[T any](v T) *T { return &v }

// Backend answers searches for the request in ctx with ids, which the
// server then reads from Postgres under RLS: whatever answers, nothing
// shows that the request couldn't read anyway. Postgres answers in the
// request's own transaction. A distributed index must also keep to what
// the request may read (the repos and orgs Postgres says), so that pages
// aren't short and totals don't count what can't be seen.
type Backend interface {
	Issues(ctx context.Context, q Issues, p Page) (Hits, error)
	Repos(ctx context.Context, q Repos, p Page) (Hits, error)
	Orgs(ctx context.Context, q Orgs, p Page) (Hits, error)
}

// IssueIndex answers issue searches from an index outside Postgres
// (internal/searchidx), in the repos it's given. It gives ids only, and
// may be a moment behind.
type IssueIndex interface {
	SearchIssues(ctx context.Context, scope []RepoScope, q IndexedIssues, p Page) (Hits, error)
}

// RepoScope is a repo whose issues a request may read, and whether it may
// read its pull requests. Of its confidential issues it may read all
// (Confidential), those the viewer wrote (Authored) and those they are
// assigned (Assigned).
type RepoScope struct {
	Repo                             uuid.UUID
	Pulls                            bool
	Confidential, Authored, Assigned bool
}

// IndexedIssues is an Issues whose names Postgres has resolved: Repos and
// Orgs to the scope, Authors and Assignees to these.
type IndexedIssues struct {
	Issues
	Author, Assignee *uuid.UUID
	// Viewer is who asks; nil when signed out.
	Viewer *uuid.UUID
}

// ErrIndexUnavailable is an index that can't answer in full: some of it is
// on no node that can be reached.
var ErrIndexUnavailable = errors.New("the search index is unavailable")
