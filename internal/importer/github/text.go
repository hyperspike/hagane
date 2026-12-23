package github

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/refs"
)

// MaxBody is the most characters a body has here.
const MaxBody = 65536

// login is what GitHub takes for one. What Hagane would read as a mention
// may not be: a dot, say, ends a login there.
var login = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)

type edit struct {
	start, end int
	text       string
}

func apply(src string, es []edit) string {
	var b strings.Builder
	at := 0
	for _, e := range es { // in order, and apart
		b.WriteString(src[at:e.start])
		b.WriteString(e.text)
		at = e.end
	}
	b.WriteString(src[at:])
	return b.String()
}

// merge puts two ordered lists of edits in order.
func merge(a, b []edit) []edit {
	out := make([]edit, 0, len(a)+len(b))
	for len(a) > 0 && len(b) > 0 {
		if a[0].start < b[0].start {
			out, a = append(out, a[0]), a[1:]
		} else {
			out, b = append(out, b[0]), b[1:]
		}
	}
	return append(append(out, a...), b...)
}

// Localize rewrites a body so that nothing in it names a stranger here:
// a mention becomes a link to that person on GitHub, and another repo's
// issue a link to it there. This repo's issues become #N, by whatever
// name; Link sees to those once they have all arrived. repo is owner/name.
// here gives another repo's name here, when it comes over too, or "":
// its issues keep their numbers, so they are named here and not there.
func Localize(body string, h Host, repo string, here func(string) string) string {
	body = strings.ReplaceAll(body, "\x00", "")
	f := refs.MarkdownAll(body, h.web)
	var rs, ms []edit
	for _, r := range f.Refs {
		text, short := body[r.Start:r.End], fmt.Sprintf("#%d", r.Number)
		own := r.Owner == "" || strings.EqualFold(r.Owner+"/"+r.Repo, repo)
		if !own {
			if to := here(r.Owner + "/" + r.Repo); to != "" {
				own, short = true, fmt.Sprintf("%s#%d", to, r.Number)
			}
		}
		switch {
		case strings.HasPrefix(text, h.web+"/"):
			// One that goes on, to a comment say, still leads there.
			if own && (r.End == len(body) || strings.IndexByte("#?/", body[r.End]) < 0) {
				rs = append(rs, edit{r.Start, r.End, short})
			}
		case strings.Contains(text, "!"): // no reference on GitHub, but one here
			rs = append(rs, edit{r.Start, r.End, strings.Replace(text, "!", `\!`, 1)})
		case own:
			rs = append(rs, edit{r.Start, r.End, short})
		default:
			rs = append(rs, edit{r.Start, r.End, fmt.Sprintf("[%s](%s/%s/%s/issues/%d)", text, h.web, r.Owner, r.Repo, r.Number)})
		}
	}
	for _, m := range f.Mentions {
		text := body[m.Start:m.End]
		if m.Team == "" && login.MatchString(m.Login) {
			ms = append(ms, edit{m.Start, m.End, fmt.Sprintf("[%s](%s/%s)", text, h.web, m.Login)})
		} else { // a team, which few can see, or no mention there: @babel/core
			ms = append(ms, edit{m.Start, m.End, `\` + text})
		}
	}
	return apply(body, merge(rs, ms))
}

// Named is an issue or pull request that a body names, by number. Closes
// says a closing keyword came before it.
type Named struct {
	Number int64
	Closes bool
}

// Numbers are those a localized body names in its own repo.
func Numbers(body string) []Named {
	var out []Named
	for _, r := range refs.MarkdownAll(body, "").Refs {
		if r.Owner == "" {
			out = append(out, Named{r.Number, r.Closes})
		}
	}
	return out
}

// Link makes what a localized body names that isn't here (one since
// deleted, or moved away) a link to it on GitHub. Doing it twice
// changes nothing more.
func Link(body string, h Host, repo string, here func(int64) bool) string {
	var es []edit
	for _, r := range refs.MarkdownAll(body, "").Refs {
		if r.Owner == "" && !here(r.Number) {
			es = append(es, edit{r.Start, r.End, fmt.Sprintf("[%s](%s/%s/issues/%d)", body[r.Start:r.End], h.web, repo, r.Number)})
		}
	}
	return apply(body, es)
}

// Fit cuts a body that is too long here, which links can make it, with a
// link to the whole.
func Fit(body, url string) string {
	if utf8.RuneCountInString(body) <= MaxBody {
		return body
	}
	tail := "\n\n[The rest is on GitHub](" + url + ")"
	return string([]rune(body)[:MaxBody-utf8.RuneCountInString(tail)]) + tail
}
