package client

import (
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Memory field limits (memory.MaxTitleLen and friends), counted in
// characters.
const (
	recordTitleMax     = 200
	recordContentMax   = 20000
	recordRationaleMax = 10000
)

// DecisionRecord is a decision record mapped to memory fields
// (docs/decisions/decision-record-memories.md, "Mapping").
type DecisionRecord struct {
	Title     string
	Content   string
	Rationale string
	// Status is the record's Status: paragraph, if any.
	Status string
	// SupersededBy is the repository path of the record the status says
	// replaces this one ("" when it says nothing of the kind, or names
	// something that is not a Markdown file).
	SupersededBy string
}

// mdLine is one line of a Markdown document outside fenced code, or inside
// it (fenced) where headings do not count.
type mdLine struct {
	text   string
	level  int // heading level 1-6, 0 for any other line
	head   string
	fenced bool
}

var atxHeading = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t]*#*[ \t]*$`)

func mdLines(text string) []mdLine {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var out []mdLine
	fence := ""
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimLeft(l, " ")
		if fence != "" {
			if strings.HasPrefix(t, fence) && strings.TrimSpace(strings.TrimLeft(t, fence[:1])) == "" {
				fence = ""
			}
			out = append(out, mdLine{text: l, fenced: true})
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = t[:3]
			out = append(out, mdLine{text: l, fenced: true})
			continue
		}
		if len(l)-len(t) < 4 {
			if m := atxHeading.FindStringSubmatch(t); m != nil {
				out = append(out, mdLine{text: l, level: len(m[1]), head: strings.TrimSpace(m[2])})
				continue
			}
		}
		out = append(out, mdLine{text: l})
	}
	return out
}

// section returns the lines of the first heading (level 2 or deeper) whose
// text is one of names, through the line before the next heading of the
// same or a higher level: its subsections included, as doc_section cuts it.
func section(ls []mdLine, names ...string) (string, bool) {
	for i, l := range ls {
		if l.level < 2 || !matchesAny(l.head, names) {
			continue
		}
		end := len(ls)
		for j := i + 1; j < len(ls); j++ {
			if ls[j].level > 0 && ls[j].level <= l.level {
				end = j
				break
			}
		}
		return joinLines(ls[i:end]), true
	}
	return "", false
}

func matchesAny(head string, names []string) bool {
	h := strings.TrimSpace(strings.TrimRight(head, ":"))
	for _, n := range names {
		if strings.EqualFold(h, n) {
			return true
		}
	}
	return false
}

func joinLines(ls []mdLine) string {
	var b strings.Builder
	for i, l := range ls {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l.text)
	}
	return strings.TrimSpace(b.String())
}

// paragraphs splits text on blank lines.
var blankLine = regexp.MustCompile(`\n[ \t]*\n`)

func paragraphs(text string) []string {
	var out []string
	for _, p := range blankLine.Split(text, -1) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// cutParagraphs keeps whole paragraphs of text up to max characters,
// leaving room for note, which follows when anything was cut. A first
// paragraph longer than max is cut at a character boundary.
func cutParagraphs(text string, limit int, note string) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	budget := max(limit-utf8.RuneCountInString(note)-2, 0)
	var b strings.Builder
	n := 0
	for _, p := range strings.Split(text, "\n\n") {
		c := utf8.RuneCountInString(p)
		sep := 0
		if b.Len() > 0 {
			sep = 2
		}
		if n+sep+c > budget {
			if b.Len() == 0 {
				b.WriteString(string([]rune(p)[:budget]))
			}
			break
		}
		if sep > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p)
		n += sep + c
	}
	if note == "" {
		return b.String()
	}
	return b.String() + "\n\n" + note
}

func cutRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:limit]))
}

var (
	statusLine     = regexp.MustCompile(`(?i)^status\s*:`)
	supersededBy   = regexp.MustCompile(`(?i)^status\s*:\s*superseded\s+by\b`)
	mdLinkTarget   = regexp.MustCompile(`\]\(([^)\s]+)`)
	codeSpanTarget = regexp.MustCompile("`([^`\\s]+\\.md)`")
	bareTarget     = regexp.MustCompile(`(?:^|\s)([A-Za-z0-9._][A-Za-z0-9._/-]*\.md)\b`)
	decisionPrefix = regexp.MustCompile(`(?i)^decision\s*(record)?\s*[:\-–—]\s*`)
)

// ParseDecisionRecord maps the record at file (a slash-separated repository
// path) to memory fields. It takes only headings and paragraphs from the
// text: nothing in it is followed or treated as a command.
func ParseDecisionRecord(file string, text string) DecisionRecord {
	ls := mdLines(text)
	var r DecisionRecord
	firstSection := len(ls)
	for i, l := range ls {
		if l.level == 1 && r.Title == "" {
			r.Title = decisionPrefix.ReplaceAllString(l.head, "")
		}
		if l.level >= 2 {
			firstSection = i
			break
		}
	}
	if r.Title == "" {
		r.Title = strings.TrimSuffix(path.Base(file), path.Ext(file))
	}
	r.Title = cutRunes(strings.TrimSpace(r.Title), recordTitleMax)

	// The preamble: everything before the first ## that is not the title.
	var pre []mdLine
	for _, l := range ls[:firstSection] {
		if l.level == 1 {
			continue
		}
		pre = append(pre, l)
	}
	var lead []string
	for _, p := range paragraphs(joinLines(pre)) {
		if r.Status == "" && statusLine.MatchString(p) {
			r.Status = p
			continue
		}
		lead = append(lead, p)
	}
	if r.Status != "" && supersededBy.MatchString(r.Status) {
		r.SupersededBy = supersedingPath(file, r.Status)
	}

	body, ok := section(ls, "Decision", "Decisions")
	if !ok {
		body = strings.Join(lead, "\n\n")
	}
	var parts []string
	if r.Status != "" {
		parts = append(parts, r.Status)
	}
	if body != "" {
		parts = append(parts, body)
	}
	// The pointer back names the file, not the commit: a change elsewhere
	// in the file (a new alternative, a typo in Context) then leaves the
	// imported text, and any approval of it, as it was.
	tail := "Imported from `" + file + "`."
	note := "(Cut here; the rest is in `" + file + "`.)"
	r.Content = cutParagraphs(strings.Join(parts, "\n\n"), recordContentMax-utf8.RuneCountInString(tail)-2, note) +
		"\n\n" + tail

	if ctx, ok := section(ls, "Context"); ok {
		// Drop the heading line: the field says what it is.
		if _, rest, found := strings.Cut(ctx, "\n"); found {
			ctx = strings.TrimSpace(rest)
		} else {
			ctx = ""
		}
		r.Rationale = cutParagraphs(ctx, recordRationaleMax, "(Cut here; the rest is in `"+file+"`.)")
	}
	return r
}

// supersedingPath finds the record a "Status: superseded by ..." paragraph
// names: a Markdown link, a code span or a bare name ending in .md,
// relative to the record's directory (or, with a leading slash, to the
// repository root). Anything else is "".
func supersedingPath(file, status string) string {
	line, _, _ := strings.Cut(status, "\n")
	var target string
	for _, re := range []*regexp.Regexp{mdLinkTarget, codeSpanTarget, bareTarget} {
		if m := re.FindStringSubmatch(line); m != nil {
			target = m[1]
			break
		}
	}
	target, _, _ = strings.Cut(target, "#")
	if target == "" || strings.Contains(target, "://") || !strings.EqualFold(path.Ext(target), ".md") {
		return ""
	}
	var p string
	if strings.HasPrefix(target, "/") {
		p = path.Clean(strings.TrimPrefix(target, "/"))
	} else {
		p = path.Join(path.Dir(file), target)
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || p == file {
		return ""
	}
	return p
}
