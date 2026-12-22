package cfamily

import (
	"bytes"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Node kinds of grammar declarations.
const (
	ruleKind      = "rule"            // a Bison nonterminal
	tokenKind     = "token"           // a Bison terminal
	conditionKind = "start_condition" // a Flex %s or %x
	patternKind   = "pattern"         // a Flex named definition
)

// grammarDef records a declaration the grammar makes, unless the file
// already has one by that key.
func (f *file) grammarDef(kind, name, sig, summary string, line, endLine int) *resolve.Def {
	key := f.rel + "::" + name
	if f.byKey[key] != nil || !identRe.MatchString(name) {
		return nil
	}
	g := f.gram
	start, end := 0, 0
	if line >= 1 && line <= len(g.lines) {
		start = g.lines[line-1]
	}
	if endLine < len(g.lines) {
		end = g.lines[endLine] - 1
	} else {
		end = len(g.view)
	}
	d := &resolve.Def{Key: key, Kind: kind, Name: name, Qualified: name, StartLine: line, EndLine: max(endLine, line),
		Signature: sig, Summary: summary, SpanStart: start, SpanEnd: max(end, start)}
	f.byKey[key] = d
	f.r.mod.Defs = append(f.r.mod.Defs, d)
	return d
}

// grammarDefs records a grammar's declarations before its C is read:
// Bison's parser function, tokens and rules; Flex's scanner function,
// start conditions and named definitions.
func (f *file) grammarDefs(g *grammar) {
	f.gram = g
	if g.flex {
		lex := f.grammarDef("function", g.prefix+"lex", "int "+g.prefix+"lex(void)",
			"The scanner Flex generates from this file's rules.", g.rulesFrom, g.rulesTo)
		f.owners = []*resolve.Def{lex}
		for _, c := range g.conds {
			f.grammarDef(conditionKind, c.name, c.sig, c.summary, c.line, c.line)
		}
		for _, p := range g.pats {
			f.grammarDef(patternKind, p.name, p.sig, p.summary, p.line, p.line)
		}
		return
	}
	f.grammarDef("function", g.prefix+"parse", "int "+g.prefix+"parse(void)",
		"The parser Bison generates from this file's rules.", g.rulesFrom, g.rulesTo)
	rules := map[string]bool{}
	for _, r := range g.rules {
		rules[r.name] = true
	}
	for _, t := range g.tokens {
		if t.prec && rules[t.name] {
			continue // %left on a nonterminal: not a token
		}
		f.grammarDef(tokenKind, t.name, t.sig, t.summary, t.line, t.line)
	}
	f.owners = make([]*resolve.Def, len(g.rules))
	for i, r := range g.rules {
		f.owners[i] = f.grammarDef(ruleKind, r.name, r.sig, r.summary, r.line, r.endLine)
	}
}

// grammarUses records what rules name: the symbols on their right-hand
// sides (tokens also by their "alias"), and the start symbol, which the
// parser function references. Flex's scanner references the start
// conditions and named definitions its rules use.
func (f *file) grammarUses() {
	g := f.gram
	strict := func(d *resolve.Def, name string, line int) {
		if d != nil {
			d.AddUse(resolve.Use{Path: []string{name}, Line: line, Strict: true})
		}
	}
	if g.flex {
		for _, u := range g.lexUses {
			strict(f.owners[0], u.name, u.line)
		}
		for _, p := range g.pats {
			d := f.byKey[f.rel+"::"+p.name]
			if d == nil || d.Kind != patternKind {
				continue
			}
			for _, u := range p.uses {
				if u.name != p.name {
					strict(d, u.name, u.line)
				}
			}
		}
		return
	}
	alias := map[string]string{}
	for _, t := range g.tokens {
		if t.alias != "" {
			alias[t.alias] = t.name
		}
	}
	for i, r := range g.rules {
		d := f.owners[i]
		for _, u := range r.uses {
			if u.name != r.name {
				strict(d, u.name, u.line)
			}
		}
		for _, a := range r.aliases {
			if t, ok := alias[a.name]; ok {
				strict(d, t, a.line)
			}
		}
	}
	parse := f.byKey[f.rel+"::"+g.prefix+"parse"]
	if parse == nil || parse.Kind != "function" {
		return
	}
	switch {
	case len(g.start) > 0:
		for _, u := range g.start {
			strict(parse, u.name, u.line)
		}
	case len(g.rules) > 0:
		strict(parse, g.rules[0].name, g.rules[0].line)
	}
}

// actionOwner finds the action a top-level node of a grammar's C view
// sits in, and the declaration it belongs to (nil for the file).
func (f *file) actionOwner(n ts.Node) (*resolve.Def, bool) {
	if f.gram == nil {
		return nil, false
	}
	acts := f.gram.actions
	at := n.StartByte()
	i := sort.Search(len(acts), func(i int) bool { return acts[i].end > at })
	if i == len(acts) || acts[i].start > at || n.EndByte() > acts[i].end {
		return nil, false
	}
	if o := acts[i].owner; o >= 0 && o < len(f.owners) {
		return f.owners[o], true
	}
	return nil, true
}

// headerIndex maps the header names a Bison grammar's header is written
// under (parser.tab.h, parser.hh, y.tab.h, %defines "x.h") to the grammar,
// for includes of a header the corpus does not hold. A build may name it
// otherwise (bison --defines=expr-bison.h), so a header in the grammar's
// directory named after it with a suffix such as -bison or .yacc counts too.
type headerIndex struct {
	names map[string][]string
	byDir map[string][]string // directory -> Bison grammars
}

// headerSuffixes are the words after a grammar's name in header names
// builds choose: expr-bison.h, bpf_exp.yacc.h, gram_parser.h.
var headerSuffixes = map[string]bool{"bison": true, "yacc": true, "parser": true, "parse": true, "tab": true,
	"gram": true, "grammar": true, "y": true}

func grammarHeaders(grammars map[string]*grammar, parsed []string) headerIndex {
	x := headerIndex{names: map[string][]string{}, byDir: map[string][]string{}}
	for _, p := range parsed {
		g := grammars[p]
		if g == nil || g.flex {
			continue
		}
		x.byDir[path.Dir(p)] = append(x.byDir[path.Dir(p)], p)
		stem := strings.TrimSuffix(path.Base(p), path.Ext(p))
		names := []string{"y.tab.h"}
		for _, e := range []string{".tab.h", ".tab.hh", ".tab.hpp", ".tab.hxx", ".h", ".hh", ".hpp"} {
			names = append(names, stem+e)
		}
		for _, h := range g.headers {
			names = append(names, path.Base(h))
		}
		seen := map[string]bool{}
		for _, n := range names {
			if !seen[n] {
				seen[n] = true
				x.names[n] = append(x.names[n], p)
			}
		}
	}
	return x
}

// resolve finds the grammar an unresolved include names: one in the
// including file's directory, else the only one (inferred), or two or
// three (ambiguous).
func (x headerIndex) resolve(from string, inc include) ([]string, string, int) {
	base := path.Base(path.Clean(inc.path))
	cands := x.names[base]
	if len(cands) == 0 {
		cands = x.suffixed(path.Join(path.Dir(from), path.Dir(path.Clean(inc.path))), base)
	}
	var near []string
	for _, c := range cands {
		if path.Dir(c) == path.Dir(from) {
			near = append(near, c)
		}
	}
	if len(near) > 0 {
		cands = near
	}
	switch {
	case len(cands) == 1:
		return cands, codegraph.ProvenanceInferred, suffixOne
	case len(cands) > 1 && len(cands) <= maxFew:
		return cands, codegraph.ProvenanceAmbiguous, suffixFew
	}
	return nil, "", 0
}

// suffixed finds the grammars in dir that header base is named after.
func (x headerIndex) suffixed(dir, base string) []string {
	switch path.Ext(base) {
	case ".h", ".hh", ".hpp", ".hxx":
	default:
		return nil
	}
	hstem := strings.TrimSuffix(base, path.Ext(base))
	var out []string
	for _, g := range x.byDir[dir] {
		stem := strings.TrimSuffix(path.Base(g), path.Ext(g))
		rest, ok := strings.CutPrefix(hstem, stem)
		if ok && len(rest) > 1 && strings.ContainsRune("-_.", rune(rest[0])) && headerSuffixes[rest[1:]] {
			out = append(out, g)
		}
	}
	return out
}

var (
	lineDirective = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*line[ \t]+\d+[ \t]+"([^"\n]+)"`)
	bisonMarks    = [][]byte{[]byte("A Bison parser, made by"), []byte("Bison interface for Yacc-like parsers"),
		[]byte("Bison implementation for Yacc-like parsers"), []byte("#define YYBYACC")}
	flexMarks = [][]byte{[]byte("A lexical scanner generated by flex")}
)

const outputHead = 4096

// grammarOutput recognises a parser or scanner that Bison, byacc or Flex
// wrote ("bison" or "flex"), and the grammar files its #line directives
// name.
func grammarOutput(src []byte) ([]include, string) {
	head := src[:min(len(src), outputHead)]
	output := ""
	for _, m := range bisonMarks {
		if bytes.Contains(head, m) {
			output = "bison"
		}
	}
	for _, m := range flexMarks {
		if bytes.Contains(head, m) {
			output = "flex"
		}
	}
	if output == "" {
		return nil, ""
	}
	var out []include
	seen := map[string]bool{}
	for _, m := range lineDirective.FindAllSubmatchIndex(src, -1) {
		p := string(src[m[2]:m[3]])
		if !grammarExt[path.Ext(p)] || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, include{line: bytes.Count(src[:m[0]], []byte("\n")) + 1, path: p})
	}
	return out, output
}

// outputSuffixes are what output file names add to the grammar's name,
// after the extension is dropped: parser.tab.c, lexer.lex.c, scan.yy.c.
var outputSuffixes = []string{".tab", ".lex", ".yy", "-bison", ".bison", ".yacc", "-flex", ".flex", "-lexer", "-parser"}

// generatedFrom links a parser or scanner to the grammar it was generated
// from: the one its #line directives name, else, by its name, the grammar
// beside it (parser.tab.c from parser.y; lex.yy.c from the only Flex file
// in its directory), inferred.
func generatedFrom(r *raw, idx *index, grammars map[string]*grammar) []codegraph.Edge {
	var out []codegraph.Edge
	for _, inc := range r.genFrom {
		targets, prov, conf := idx.resolve(r.mod.Path, inc)
		if len(targets) == 1 && targets[0] != r.mod.Path {
			out = append(out, codegraph.Edge{Src: r.mod.Path, Dst: targets[0], Kind: extract.GeneratedFrom, Provenance: prov,
				Confidence: conf, Line: inc.line})
		}
	}
	if len(out) > 0 || r.output == "" {
		return out
	}
	dir, base := path.Dir(r.mod.Path), path.Base(r.mod.Path)
	stem := strings.TrimSuffix(base, path.Ext(base))
	for _, sfx := range outputSuffixes {
		if s, ok := strings.CutSuffix(stem, sfx); ok && s != "" {
			stem = s
			break
		}
	}
	var cands []string
	for p, g := range grammars {
		if path.Dir(p) != dir || g.flex != (r.output == "flex") {
			continue
		}
		if s := strings.TrimSuffix(path.Base(p), path.Ext(p)); s == stem || (base == "lex.yy.c" || stem == "y") {
			cands = append(cands, p)
		}
	}
	if len(cands) != 1 {
		return out
	}
	return append(out, codegraph.Edge{Src: r.mod.Path, Dst: cands[0], Kind: extract.GeneratedFrom,
		Provenance: codegraph.ProvenanceInferred, Confidence: suffixOne, Line: 1})
}

// lexerEdges links each Bison parser function to the Flex scanner it
// calls: the one with the same prefix, in its directory if there are
// several (inferred).
func lexerEdges(files []*raw, grammars map[string]*grammar) {
	lexers := map[string][]string{} // prefix -> Flex files
	for _, r := range files {
		if g := grammars[r.mod.Path]; g != nil && g.flex {
			lexers[g.prefix] = append(lexers[g.prefix], r.mod.Path)
		}
	}
	for _, r := range files {
		g := grammars[r.mod.Path]
		if g == nil || g.flex {
			continue
		}
		cands := lexers[g.prefix]
		var near []string
		for _, c := range cands {
			if path.Dir(c) == path.Dir(r.mod.Path) {
				near = append(near, c)
			}
		}
		if len(near) > 0 {
			cands = near
		}
		if len(cands) != 1 {
			continue
		}
		r.edges = append(r.edges, codegraph.Edge{Src: r.mod.Path + "::" + g.prefix + "parse", Dst: cands[0] + "::" + g.prefix + "lex",
			Kind: "calls", Provenance: codegraph.ProvenanceInferred, Confidence: suffixOne, Line: g.rulesFrom})
	}
}
