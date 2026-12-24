package importer

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/refs"
)

// MaxBody is the most characters a body may have here.
const MaxBody = 65536

// Named is an issue or pull request that a body names, by number. Closes
// says a closing keyword came before it.
type Named struct {
	Number int64
	Closes bool
}

// Numbers are those a body names in its own repo, once it says things as
// they are said here.
func Numbers(body string) []Named {
	var out []Named
	for _, r := range refs.MarkdownAll(body, "").Refs {
		if r.Owner == "" {
			out = append(out, Named{r.Number, r.Closes})
		}
	}
	return out
}

// Link makes what such a body names that isn't here (one since deleted, or
// moved away) a link to it at the source. Doing it twice changes nothing
// more.
func Link(body string, url func(int64) string, here func(int64) bool) string {
	var b strings.Builder
	done := 0
	for _, r := range refs.MarkdownAll(body, "").Refs {
		if r.Owner == "" && !here(r.Number) {
			b.WriteString(body[done:r.Start])
			fmt.Fprintf(&b, "[%s](%s)", body[r.Start:r.End], url(r.Number))
			done = r.End
		}
	}
	return b.String() + body[done:]
}

// Fit cuts a body that is too long here, which links can make it, with a
// link to the whole at the source.
func Fit(body, forge, url string) string {
	if utf8.RuneCountInString(body) <= MaxBody {
		return body
	}
	tail := "\n\n[The rest is on " + forge + "](" + url + ")"
	return string([]rune(body)[:MaxBody-utf8.RuneCountInString(tail)]) + tail
}
