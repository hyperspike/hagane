package web

import (
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// SCSS stylesheets (.scss) and Vue <style lang="scss"> blocks, read by a
// scanner rather than the CSS grammar, which does not parse nesting.
//
//   - Rule headers are resolved against their parents: & is replaced by
//     the parent selector (.block { &__elem {} } is .block__elem), and a
//     header without & is a descendant. Class and id selectors become
//     selector nodes, as in CSS.
//   - $variables and @mixins are nodes (`x.scss::$gap`,
//     `x.scss::mixin:card`); $x in values and @include x are uses,
//     resolved like CSS variables: the file and the sheets it loads, then
//     a unique name in the corpus.
//   - @use, @forward and @import are imports, resolved as Sass does:
//     the path, a partial (_x.scss), then an index (x/_index.scss).
//     Built-in modules (sass:math) and load paths are not followed.
//   - var(--x) and url() in values resolve as in CSS.

var (
	sassVar     = regexp.MustCompile(`\$[A-Za-z_][\w-]*`)
	sassClassID = regexp.MustCompile(`([.#])(-?[_a-zA-Z\x{80}-\x{10FFFF}][_a-zA-Z0-9\x{80}-\x{10FFFF}-]*)`)
	sassName    = regexp.MustCompile(`^[A-Za-z_][\w-]*`)
	cssVarUse   = regexp.MustCompile(`var\(\s*(--[\w-]+)`)
	sassString  = regexp.MustCompile(`'([^']*)'|"([^"]*)"`)
)

// scss scans SCSS source whose lines start after off.
func (d *doc) scss(src string, off int) {
	src = blankSassComments(src)
	lineAt := func(i int) int { return 1 + off + strings.Count(src[:i], "\n") }
	type frame struct {
		sels []string // resolved selectors; nil at the top and in mixins
		src  string   // key uses inside come from
	}
	stack := []frame{{src: d.rel}}
	start := 0
	for i := 0; i < len(src); i++ {
		switch c := src[i]; c {
		case '"', '\'':
			if e := strings.IndexByte(src[i+1:], c); e >= 0 {
				i += e + 1
			}
		case '#':
			if i+1 < len(src) && src[i+1] == '{' { // #{...} interpolation
				if e := strings.IndexByte(src[i:], '}'); e >= 0 {
					i += e
				}
			}
		case '(':
			// url(...) and arguments may hold ; and :, never blocks.
			depth := 0
			for j := i; j < len(src); j++ {
				if src[j] == '(' {
					depth++
				} else if src[j] == ')' {
					if depth--; depth == 0 {
						i = j
						break
					}
				}
			}
		case '{':
			head := strings.TrimSpace(src[start:i])
			top := stack[len(stack)-1]
			f := frame{sels: top.sels, src: top.src}
			line := lineAt(start + strings.Index(src[start:i], strings.TrimLeft(src[start:i], " \t\n\r")))
			switch {
			case strings.HasPrefix(head, "@mixin "):
				name := sassName.FindString(strings.TrimSpace(strings.TrimPrefix(head, "@mixin ")))
				if name != "" {
					key := d.rel + "::mixin:" + name
					if d.node(codegraph.Node{Key: key, Kind: "mixin", Name: name, Signature: flatten(head), StartLine: line, EndLine: line}) {
						d.contains(key, line)
					}
					d.defs["+"+name] = key
					f = frame{src: key}
					for _, v := range sassVar.FindAllString(head, -1) {
						d.uses = append(d.uses, use{src: key, kind: "$", name: v, line: line})
					}
				}
			case strings.HasPrefix(head, "@include "):
				d.sassInclude(head, top.src, line)
			case strings.HasPrefix(head, "@"):
				// @media, @supports, @each, @if, @at-root: same selectors.
			default:
				f.sels = resolveSelectors(top.sels, head)
				// Uses inside come from the rule's subject: the last
				// class or id of its first selector (.card in
				// "#main > .card:hover").
				subject := ""
				for i, sel := range f.sels {
					for _, m := range sassClassID.FindAllStringSubmatch(sel, -1) {
						name := m[1] + m[2]
						key := d.rel + "::" + name
						if d.node(codegraph.Node{Key: key, Kind: "selector", Name: name, Signature: flatten(strings.Join(f.sels, ", ")),
							StartLine: line, EndLine: line}) {
							d.contains(key, line)
						}
						if name[0] == '.' {
							d.defs[name] = key
							d.markScope(name)
						}
						if i == 0 {
							subject = key
						}
					}
				}
				if subject != "" {
					f.src = subject
				}
			}
			stack = append(stack, f)
			start = i + 1
		case '}':
			d.sassStatement(src[start:i], stack[len(stack)-1].src, lineAt(start))
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			start = i + 1
		case ';':
			d.sassStatement(src[start:i], stack[len(stack)-1].src, lineAt(start))
			start = i + 1
		}
	}
	d.sassStatement(src[start:], stack[len(stack)-1].src, lineAt(start))
}

// sassStatement handles a statement that is not a block: an @use,
// @forward or @import, an @include, a $variable or a declaration.
func (d *doc) sassStatement(st, src string, line int) {
	lead := len(st) - len(strings.TrimLeft(st, " \t\r\n"))
	line += strings.Count(st[:lead], "\n")
	st = strings.TrimSpace(st)
	if st == "" {
		return
	}
	switch {
	case strings.HasPrefix(st, "@use "), strings.HasPrefix(st, "@forward "), strings.HasPrefix(st, "@import "):
		for _, m := range sassString.FindAllStringSubmatch(st, -1) {
			spec := m[1] + m[2]
			if strings.HasPrefix(spec, "sass:") || strings.Contains(spec, "://") {
				continue
			}
			if d.sassFile != nil {
				if t := d.sassFile(spec); t != "" {
					d.refs = append(d.refs, extract.Ref{Src: src, Kind: "imports", Line: line, Path: t})
					d.sheets = append(d.sheets, t)
					continue
				}
			}
			if target, ok := d.ref(src, "imports", spec, line); ok {
				d.sheets = append(d.sheets, target)
			}
		}
		return
	case strings.HasPrefix(st, "@include "):
		d.sassInclude(st, src, line)
		return
	case strings.HasPrefix(st, "$"):
		name, value, ok := strings.Cut(st, ":")
		name = strings.TrimSpace(name)
		if ok && sassVar.MatchString(name) && sassVar.FindString(name) == name {
			key := d.rel + "::" + name
			if d.node(codegraph.Node{Key: key, Kind: "variable", Name: name, Signature: flatten(st), StartLine: line, EndLine: line}) {
				d.contains(key, line)
			}
			d.defs[name] = key
			st = value
		}
	case strings.HasPrefix(st, "--"):
		// A custom property, as in CSS.
		if name, _, ok := strings.Cut(st, ":"); ok {
			name = strings.TrimSpace(name)
			key := d.rel + "::" + name
			if d.node(codegraph.Node{Key: key, Kind: "variable", Name: name, Signature: flatten(st), StartLine: line, EndLine: line}) {
				d.contains(key, line)
			}
			d.defs[name] = key
		}
	}
	for _, v := range sassVar.FindAllString(st, -1) {
		d.uses = append(d.uses, use{src: src, kind: "$", name: v, line: line})
	}
	for _, m := range cssVarUse.FindAllStringSubmatch(st, -1) {
		d.uses = append(d.uses, use{src: src, kind: "--", name: m[1], line: line})
	}
	for _, m := range cssURL.FindAllStringSubmatch(st, -1) {
		if u := m[1] + m[2] + m[3]; u != "" {
			d.ref(src, "references", u, line)
		}
	}
}

func (d *doc) sassInclude(st, src string, line int) {
	rest := strings.TrimSpace(strings.TrimPrefix(st, "@include "))
	name := sassName.FindString(rest)
	// A namespaced mixin (theme.card) is its last segment.
	if len(name) < len(rest) && rest[len(name)] == '.' {
		name = sassName.FindString(rest[len(name)+1:])
	}
	if name != "" {
		d.uses = append(d.uses, use{src: src, kind: "+", name: name, line: line})
	}
}

// resolveSelectors joins a rule header's selectors to its parents': &
// is replaced by each parent, and a selector without & descends from it.
func resolveSelectors(parents []string, head string) []string {
	var out []string
	for _, s := range splitSelectors(head) {
		if len(parents) == 0 {
			out = append(out, strings.ReplaceAll(s, "&", ""))
			continue
		}
		for _, p := range parents {
			if strings.Contains(s, "&") {
				out = append(out, strings.ReplaceAll(s, "&", p))
			} else {
				out = append(out, p+" "+s)
			}
		}
	}
	return out
}

// splitSelectors splits a selector list on commas outside parentheses.
func splitSelectors(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if t := strings.TrimSpace(s[start:]); t != "" {
		out = append(out, t)
	}
	return out
}

// blankSassComments replaces // and /* */ comments with spaces, keeping
// newlines, outside strings and url().
func blankSassComments(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"', '\'':
			if e := strings.IndexByte(s[i+1:], s[i]); e >= 0 {
				i += e + 1
			}
		case '(':
			if i >= 3 && strings.EqualFold(s[i-3:i], "url") {
				if e := strings.IndexByte(s[i:], ')'); e >= 0 {
					i += e
				}
			}
		case '/':
			if i+1 >= len(b) {
				continue
			}
			switch b[i+1] {
			case '/':
				for ; i < len(b) && b[i] != '\n'; i++ {
					b[i] = ' '
				}
			case '*':
				stop := len(b)
				if e := strings.Index(s[i+2:], "*/"); e >= 0 {
					stop = i + 2 + e + 2
				}
				for ; i < stop; i++ {
					if b[i] != '\n' {
						b[i] = ' '
					}
				}
				i--
			}
		}
	}
	return string(b)
}

// sassResolver resolves @use/@forward/@import specifiers from a file, as
// Sass does: the path itself (with .scss, .sass or .css), its partial
// (_name.scss), then its index (name/_index.scss, name/index.scss).
func sassResolver(fsys fs.FS, rel string) func(spec string) string {
	dir := path.Dir(rel)
	exists := func(p string) bool {
		st, err := fs.Stat(fsys, p)
		return err == nil && st.Mode().IsRegular()
	}
	return func(spec string) string {
		if strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "~") {
			return ""
		}
		p := path.Join(dir, spec)
		if p == ".." || strings.HasPrefix(p, "../") {
			return ""
		}
		base, d := path.Base(p), path.Dir(p)
		var cands []string
		if ext := path.Ext(p); ext == ".scss" || ext == ".sass" || ext == ".css" {
			cands = []string{p, path.Join(d, "_"+base)}
		} else {
			for _, e := range []string{".scss", ".sass", ".css"} {
				cands = append(cands, p+e, path.Join(d, "_"+base+e))
			}
			cands = append(cands, path.Join(p, "_index.scss"), path.Join(p, "index.scss"))
		}
		for _, c := range cands {
			if exists(c) {
				return c
			}
		}
		return ""
	}
}
