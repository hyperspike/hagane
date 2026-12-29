package reviewer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Comment is a line comment the model asked for.
type Comment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

// Review is the model's reply, as read.
type Review struct {
	Summary  string    `json:"summary"`
	Comments []Comment `json:"comments"`
}

const (
	maxComments    = 30
	maxCommentBody = 8_000
	maxSummary     = 30_000
)

// Parse reads the model's reply: one JSON object, perhaps in a code fence
// or with text around it. A reply that isn't one is false.
func Parse(text string) (Review, bool) {
	var r Review
	s := strings.TrimSpace(text)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	if err := json.Unmarshal([]byte(s), &r); err != nil || (r.Summary == "" && len(r.Comments) == 0) {
		return Review{}, false
	}
	return r, true
}

// Place keeps the comments that fall on lines of the diff shown, cleaned
// and capped, and returns the others, for the summary: a line comment
// elsewhere would be refused, or land on the wrong code.
func Place(r Review, shown []File) (keep, off []Comment) {
	lines := map[string]map[string]map[int]bool{}
	for _, f := range shown {
		lines[f.Path] = Lines(f.Patch)
	}
	for _, c := range r.Comments {
		c.Body = strings.TrimSpace(c.Body)
		if c.Body == "" {
			continue
		}
		c.Side = strings.ToLower(c.Side)
		if c.Side != "left" {
			c.Side = "right"
		}
		c.Body = Defuse(cut(c.Body, maxCommentBody))
		if l, ok := lines[c.Path]; ok && l[c.Side][c.Line] && len(keep) < maxComments {
			keep = append(keep, c)
			continue
		}
		off = append(off, c)
	}
	return keep, off
}

var mention = regexp.MustCompile(`(^|[^\w@` + "`" + `])@([A-Za-z0-9][A-Za-z0-9-]*)`)

// Defuse keeps a model's text from mentioning anyone, outside code: a
// word joiner after @ means no one is notified and no agent is started,
// whatever the pull request talked the model into writing.
func Defuse(s string) string {
	var b strings.Builder
	fenced := false
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			b.WriteString(line)
			continue
		}
		if fenced {
			b.WriteString(line)
			continue
		}
		// Outside code spans only.
		parts := strings.Split(line, "`")
		for j := range parts {
			if j%2 == 0 {
				parts[j] = mention.ReplaceAllString(parts[j], "$1@\u2060$2")
			}
		}
		b.WriteString(strings.Join(parts, "`"))
	}
	return b.String()
}

// Body is the review's text: the summary, what the reviewer couldn't
// place on a line, what it didn't read, and who it was.
func Body(summary string, off []Comment, in Input, note string) string {
	var b strings.Builder
	b.WriteString(Defuse(cut(strings.TrimSpace(summary), maxSummary)))
	if len(off) > 0 {
		b.WriteString("\n\n**Comments not on a line of the diff:**\n")
		for _, c := range off {
			fmt.Fprintf(&b, "\n- `%s:%d`: %s", strings.ReplaceAll(c.Path, "`", "'"), c.Line, Defuse(cut(oneLine(c.Body), 1_000)))
		}
	}
	if len(in.Skipped) > 0 || in.Hidden > 0 {
		b.WriteString("\n\n<details><summary>Not reviewed</summary>\n\n")
		for i, s := range in.Skipped {
			if i == 50 {
				fmt.Fprintf(&b, "- and %d more\n", len(in.Skipped)-50)
				break
			}
			fmt.Fprintf(&b, "- `%s`: %s\n", strings.ReplaceAll(s.Path, "`", "'"), s.Why)
		}
		if in.Hidden > 0 {
			fmt.Fprintf(&b, "- %d files left out: hidden from agents, or past the comparison's limit\n", in.Hidden)
		}
		b.WriteString("\n</details>")
	}
	fmt.Fprintf(&b, "\n\n<sub>%s</sub>", note)
	return b.String()
}

// Findings is the review as evidence: what it is about (head), the
// review's text, and its line comments, which the evidence keeps whether
// or not they could be posted on their lines.
func Findings(review string, comments []Comment, head string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Of `%s`.\n\n%s", strings.ReplaceAll(head, "`", "'"), review)
	if len(comments) > 0 {
		b.WriteString("\n\n**Line comments:**\n")
		for _, c := range comments {
			fmt.Fprintf(&b, "\n- `%s:%d` (%s): %s", strings.ReplaceAll(c.Path, "`", "'"), c.Line, c.Side, Defuse(cut(oneLine(c.Body), 1_000)))
		}
	}
	return b.String()
}
