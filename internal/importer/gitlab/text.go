// Package gitlab reads a GitLab server for the importer
// (docs/design/importers.md §4 and §8): GitLab.com or a self-managed one.
package gitlab

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/refs"
)

// Place is where text was written: GitLab reads "#12" as its project's, and
// "other#12" as a project beside it.
type Place struct {
	Web     string // the server's address, without a trailing slash
	Project string // the project's full path
}

// Target is an issue or a merge request that a text names.
type Target struct {
	Project string // the full path, as it was written
	Key
}

// URL is the page of a target there.
func (p Place) URL(t Target) string {
	if t.Epic {
		group := t.Project[:max(strings.LastIndex(t.Project, "/"), 0)]
		return fmt.Sprintf("%s/groups/%s/-/epics/%d", p.Web, group, t.IID)
	}
	kind := "issues"
	if t.Merge {
		kind = "merge_requests"
	}
	return fmt.Sprintf("%s/%s/-/%s/%d", p.Web, t.Project, kind, t.IID)
}

// Here says how text here names a target: "#31", or "tools#31" for one in
// another repo of the import. "" when it isn't here.
type Here func(Target) string

const (
	word = `[A-Za-z0-9_](?:[A-Za-z0-9_.-]*[A-Za-z0-9_-])?`
	path = word + `(?:/` + word + `)*`
)

var (
	// Anchored, or it would look ahead from every byte.
	// 1, 2, 3: path, sigil and number; 4: GL-N; 5, 6: [issue:path/N]; 7: @who.
	refRE = regexp.MustCompile(`^(?:(?:(` + path + `)?([#!])([0-9]{1,18})|GL-([0-9]{1,18}))(?:\+s?)?` +
		`|\[(?:issue|work_item):(?:(` + path + `)/)?([0-9]{1,18})(?:\+s?)?\]|@(` + path + `))`)
	urlRE = regexp.MustCompile(`^/(` + path + `)/(?:-/)?(issues|work_items|merge_requests)/([0-9]{1,18})`)
	// GitLab's default. An admin can change it, and the API doesn't say.
	closeRE  = regexp.MustCompile(`(?i)(?:clos(?:e[sd]?|ing)|fix(?:e[sd]|ing)?|resolv(?:e[sd]?|ing)|implement(?:s|ed|ing)?):?[ \t]+$`)
	andRE    = regexp.MustCompile(`^(?:[ \t]*,[ \t]*(?:and[ \t]+)?|[ \t]+and[ \t]+)$`)
	uploadRE = regexp.MustCompile(`(\]\(|\]:[ \t]*|(?:src|href)=["'])(/uploads/[0-9a-f]{32}/)`)
)

// found is one thing a text names.
type found struct {
	start, end int
	Target
	who    string // a mention, instead
	url    bool
	closes bool
}

// scan finds what plain names. Hidden bytes are 0.
func scan(plain string, at Place) []found {
	var out []found
	number := func(s string) int64 {
		n, _ := strconv.ParseInt(s, 10, 64)
		return n
	}
	project := func(p string) string {
		if p == "" {
			return at.Project
		}
		if !strings.Contains(p, "/") { // one in the same namespace
			if i := strings.LastIndexByte(at.Project, '/'); i >= 0 {
				return at.Project[:i+1] + p
			}
		}
		return p
	}
	for i := 0; i < len(plain); {
		if at.Web != "" && strings.HasPrefix(plain[i:], at.Web+"/") && opens(plain, i) {
			from := i + len(at.Web)
			if m := urlRE.FindStringSubmatch(token(plain, from)); m != nil {
				end := from + len(m[0])
				// One that goes on, to a comment say, leads there still.
				if wordEnds(plain, end) && (end == len(plain) || strings.IndexByte("#?/", plain[end]) < 0) {
					out = append(out, found{start: i, end: end, url: true, Target: Target{m[1], Key{Merge: m[2] == "merge_requests", IID: number(m[3])}}})
				}
			}
			i += len(token(plain, i))
			continue
		}
		if plain[i] == 0 || !opens(plain, i) {
			i++
			continue
		}
		m := refRE.FindStringSubmatchIndex(token(plain, i))
		if m == nil || !wordEnds(plain, i+m[1]) {
			i++
			continue
		}
		get := func(k int) string {
			if m[2*k] < 0 {
				return ""
			}
			return plain[i+m[2*k] : i+m[2*k+1]]
		}
		f := found{start: i, end: i + m[1]}
		switch {
		case get(7) != "":
			f.who = get(7)
		case get(4) != "":
			f.Target = Target{at.Project, Key{Merge: false, IID: number(get(4))}}
		case get(6) != "":
			f.Target = Target{project(get(5)), Key{Merge: false, IID: number(get(6))}}
		default:
			f.Target = Target{project(get(1)), Key{Merge: get(2) == "!", IID: number(get(3))}}
		}
		out = append(out, f)
		i = f.end
	}
	// "Closes #4, #6 and #7" closes all three.
	for i := range out {
		f := &out[i]
		if f.who != "" || f.Merge {
			continue
		}
		before := plain[max(0, f.start-24):f.start]
		if k := closeRE.FindStringIndex(before); k != nil {
			f.closes = k[0] == 0 && f.start <= 24 || k[0] > 0 && !isWord(before[k[0]-1])
		} else if i > 0 && out[i-1].closes {
			f.closes = andRE.MatchString(plain[out[i-1].end:f.start])
		}
	}
	return out
}

// Rewrite makes a body mean here what it meant on GitLab. What it names is
// named as here says; what isn't here becomes a link to it there, since its
// number would be another's. A mention becomes a link to that person there.
// The body must be GitLab's own: a second time would number it again.
func Rewrite(body string, at Place, here Here) string {
	body = strings.ReplaceAll(body, "\x00", "")
	plain, code := refs.Plain(body)
	var b strings.Builder
	done := 0
	put := func(start, end int, s string) {
		b.WriteString(uploads(body[done:start], code[done:start], at))
		b.WriteString(s)
		done = end
	}
	for _, f := range scan(plain, at) {
		was := body[f.start:f.end]
		if f.who != "" {
			// "@all" is no page, and "@babel/core" seldom a group.
			if f.who == "all" || strings.Contains(f.who, "/") {
				put(f.start, f.end, `\`+was)
			} else {
				put(f.start, f.end, fmt.Sprintf("[%s](%s/%s)", was, at.Web, f.who))
			}
			continue
		}
		to := here(f.Target)
		switch {
		case to != "":
			put(f.start, f.end, to)
		case f.url: // it leads there as it is
		case f.Project != at.Project && !strings.Contains(strings.TrimLeft(was, "["), "/"):
			// "C#12" is most often no project, and names nothing here.
		default:
			put(f.start, f.end, fmt.Sprintf("[%s](%s)", strings.Trim(was, "[]"), at.URL(f.Target)))
		}
	}
	put(len(body), len(body), "")
	return b.String()
}

// uploads makes links to GitLab's uploads lead there, outside code.
func uploads(s, code string, at Place) string {
	if !strings.Contains(s, "/uploads/") {
		return s
	}
	var b strings.Builder
	done := 0
	for _, m := range uploadRE.FindAllStringSubmatchIndex(s, -1) {
		if strings.IndexByte(code[m[4]:m[5]], 0) >= 0 {
			continue
		}
		b.WriteString(s[done:m[4]])
		b.WriteString(at.Web + "/" + at.Project)
		done = m[4]
	}
	return b.String() + s[done:]
}

// Named is what a text names, and whether it says to close it.
type Named struct {
	Target
	Closes bool
}

// Names reads what a body names, as GitLab wrote it.
func Names(body string, at Place) []Named {
	plain, _ := refs.Plain(body)
	return names(plain, at)
}

// MessageNames is Names for a commit message, which is no Markdown.
func MessageNames(message string, at Place) []Named { return names(message, at) }

func names(plain string, at Place) (out []Named) {
	for _, f := range scan(plain, at) {
		if f.who == "" {
			out = append(out, Named{f.Target, f.closes})
		}
	}
	return out
}

// token is s from at to the next space or hidden byte, so that a long text
// is read once.
func token(s string, at int) string {
	s = s[at:]
	if i := strings.IndexAny(s[:min(len(s), 512)], " \t\r\n\x00"); i >= 0 {
		return s[:i]
	}
	return s[:min(len(s), 512)]
}

func isWord(c byte) bool {
	return c >= 0x80 || c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func opens(s string, at int) bool {
	return at == 0 || strings.IndexByte(" \t\r\n\x00([{,;:\"'", s[at-1]) >= 0
}

func wordEnds(s string, at int) bool {
	return at >= len(s) || !isWord(s[at]) && s[at] != '@'
}
