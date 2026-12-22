package export

import (
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// DiffMermaid writes a module diff (codegraph.DiffModuleGraphs) as a
// Mermaid flowchart, for Markdown that renders Mermaid such as GitHub and
// GitLab comments. Modules are boxes coloured by status (added, removed
// with a dashed border, changed, unchanged) and dependencies stadiums;
// added dependencies are thick arrows, removed ones dashed, and those on
// a rule violation the change introduces or fixes are labelled with the
// rule. The text depends only on the diff, which is sorted, so the same
// change always gives the same diagram.
//
// Every string from the graph is written as Mermaid entity codes outside
// a small safe set, so a module or rule name cannot close a label, start
// a directive or inject HTML.
func DiffMermaid(w io.Writer, d codegraph.ModuleDiff) error {
	o := newOut(w)
	o.str("%% codeboard module diff: ")
	o.str(commentText(d.Head.Repo + " " + d.Base.Ref + "..." + d.Head.Ref + " (" + short(d.Base.HeadCommit) + ".." + short(d.Head.HeadCommit) + ")"))
	o.str("\nflowchart LR\n")
	for _, c := range [][2]string{
		{"added", "fill:#d9f2e6,stroke:#009E73,stroke-width:2px,color:#0b3d2a"},
		{"removed", "fill:#fbe3d6,stroke:#D55E00,stroke-width:2px,stroke-dasharray:5 3,color:#4d1f00"},
		{"changed", "fill:#fdf0d5,stroke:#E69F00,stroke-width:2px,color:#3d2a00"},
		{"unchanged", "fill:#f3f4f6,stroke:#8c959f,color:#24292f"},
	} {
		o.str("  classDef " + c[0] + " " + c[1] + "\n")
	}
	if len(d.Modules) == 0 {
		o.str("  empty[\"no module-level changes\"]:::unchanged\n")
		return o.flush()
	}
	id := make(map[string]string, len(d.Modules))
	for i, m := range d.Modules {
		n := "m" + strconv.Itoa(i)
		id[m.Key] = n
		label := mermaidText(shorten(strings.TrimPrefix(m.Key, "dep:"), 60))
		if c := counts(m); c != "" {
			label += "<br/>" + c
		}
		open, closing := "[\"", "\"]"
		if m.External {
			open, closing = "([\"", "\"])"
		}
		o.str("  " + n + open + label + closing + ":::" + m.Status + "\n")
	}
	var styles []string
	for _, x := range d.Dependencies {
		from, to := id[x.From], id[x.To]
		if from == "" || to == "" {
			continue
		}
		arrow, style := "-->", "stroke:#8c959f"
		switch x.Status {
		case codegraph.DiffAdded:
			arrow, style = "==>", "stroke:#009E73,stroke-width:2px"
		case codegraph.DiffRemoved:
			arrow, style = "-.->", "stroke:#D55E00,stroke-width:2px"
		}
		var labels []string
		for _, r := range x.Breaks {
			labels = append(labels, "breaks: "+shorten(r, 48))
		}
		for _, r := range x.Fixes {
			labels = append(labels, "fixes: "+shorten(r, 48))
		}
		if len(x.Breaks) > 0 {
			style = "stroke:#CC0000,stroke-width:3px"
		}
		o.str("  " + from + " " + arrow)
		if len(labels) > 0 {
			o.str("|\"" + mermaidText(strings.Join(labels, "; ")) + "\"|")
		}
		o.str(" " + to + "\n")
		styles = append(styles, "  linkStyle "+strconv.Itoa(len(styles))+" "+style+"\n")
	}
	for _, s := range styles {
		o.str(s)
	}
	if d.Truncated {
		o.str("  %% truncated: some modules or dependencies were left out\n")
	}
	return o.flush()
}

// counts is a module's declaration changes, as +added ~changed -removed.
func counts(m codegraph.DiffModule) string {
	var parts []string
	if m.Added > 0 {
		parts = append(parts, "+"+strconv.FormatInt(m.Added, 10))
	}
	if m.Changed > 0 {
		parts = append(parts, "~"+strconv.FormatInt(m.Changed, 10))
	}
	if m.Removed > 0 {
		parts = append(parts, "-"+strconv.FormatInt(m.Removed, 10))
	}
	return strings.Join(parts, " ")
}

// mermaidText escapes s for a quoted Mermaid label: letters, digits and a
// few punctuation marks stay, and everything else, quotes, brackets, #, ;
// and < included, becomes an entity code (#34;).
func mermaidText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" ./_-:@+~,=*", r) {
			b.WriteRune(r)
			continue
		}
		b.WriteString("#" + strconv.Itoa(int(r)) + ";")
	}
	return b.String()
}

// commentText keeps s safe in a %% comment: one line of ASCII letters,
// digits and a few punctuation marks, so no directive or markup survives.
func commentText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" ./_-:@+~=()", r)) {
			return r
		}
		return '?'
	}, s)
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
