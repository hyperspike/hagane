package typescript

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract/resolve"
	"vouchersecurity.com/codeboard/internal/extract/sfc"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// Vue single-file components (.vue). A component is split into its
// top-level blocks (package sfc). The <script> and
// <script setup> blocks are parsed by this extractor's TypeScript rules in
// place: everything else in the file is blanked to spaces before parsing,
// so lines and byte offsets match the .vue file. The <template> block is
// scanned for the components it uses. The web extractor reads the template's
// HTML and the <style> blocks of the same file; extract.Extract merges the
// two, since both give the file the language "vue".

func isVue(name string) bool { return path.Ext(name) == ".vue" }

// sfc is a component's blocks, as this extractor reads them.
type sfcFile struct {
	scripts  []sfc.Block
	template *sfc.Block
	// ts: some script block has lang="ts" (the TypeScript grammar);
	// otherwise the TSX grammar, which also parses JavaScript and JSX.
	ts bool
}

// parseSFC finds a component's script blocks and its HTML template: the
// first without a lang, or with lang="html" (a Pug template is skipped).
func parseSFC(src []byte) sfcFile {
	var c sfcFile
	for _, b := range sfc.Parse(src) {
		switch b.Tag {
		case "script":
			c.scripts = append(c.scripts, b)
			c.ts = c.ts || b.Lang() == "ts"
		case "template":
			if c.template == nil && (b.Lang() == "" || b.Lang() == "html") {
				c.template = &b
			}
		}
	}
	return c
}

// scriptOnly blanks everything but the script blocks' contents, keeping
// newlines, so the result parses as one program at the file's positions.
func (c sfcFile) scriptOnly(src []byte) []byte {
	keep := make([][2]int, len(c.scripts))
	for i, s := range c.scripts {
		keep[i] = [2]int{s.Start, s.End}
	}
	return sfc.Blank(src, keep)
}

// componentName is the name a component file registers under by
// convention: its base name, with kebab-case turned into PascalCase.
func componentName(rel string) string {
	return pascal(strings.TrimSuffix(path.Base(rel), ".vue"))
}

func pascal(s string) string {
	if !strings.ContainsAny(s, "-_") {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
	var b strings.Builder
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

// templateTag matches start tags in a template.
var templateTag = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9]*(?:[-.][A-Za-z0-9]+)*)`)

// builtinComponents are Vue's and vue-router's globally registered
// components, which are never local bindings.
var builtinComponents = map[string]bool{
	"Component": true, "Transition": true, "TransitionGroup": true, "KeepAlive": true,
	"Teleport": true, "Suspense": true, "Slot": true, "Template": true,
	"RouterView": true, "RouterLink": true,
}

// templateUses adds a use for each component a template uses: a
// PascalCase tag (<CartItem>), a kebab-case one (<cart-item>, as
// CartItem), or a dotted namespace tag (<Form.Input>). Plain HTML elements
// are lowercase without a dash, so they never match.
func (c sfcFile) templateUses(src []byte, d *resolve.Def) {
	t := c.template
	if t == nil {
		return
	}
	body := sfc.BlankComments(src[t.Start:t.End])
	line := 1 + bytes.Count(src[:t.Start], []byte("\n"))
	last := 0
	for _, m := range templateTag.FindAllSubmatchIndex(body, -1) {
		name := string(body[m[2]:m[3]])
		var p []string
		switch {
		case strings.Contains(name, "."):
			p = strings.Split(name, ".")
		case strings.Contains(name, "-"):
			p = []string{pascal(name)}
		case isUpper(name[0]):
			p = []string{name}
		default:
			continue
		}
		if builtinComponents[p[0]] {
			continue
		}
		line += bytes.Count(body[last:m[0]], []byte("\n"))
		last = m[0]
		d.AddUse(resolve.Use{Path: p, Line: line})
	}
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

// vueGrammar picks the grammar for a component's scripts.
func (c sfcFile) grammar() *ts.Language {
	if c.ts {
		return ts.TypeScript
	}
	return ts.TSX
}
