package client

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
)

// stdCatalog is what each ecosystem's std: keys can name, as the
// extractors record them: Go's whole package paths, and the first path
// element for Python (a top-level module) and Rust (a crate).
var stdCatalog = sync.OnceValue(func() map[string]stdNames {
	return map[string]stdNames{
		"go":     {names: golang.StdlibPackages(), whole: true, what: "Go standard library package"},
		"python": {names: python.StdlibModules(), what: "Python standard library module"},
		"rust":   {names: rustStd(), whole: true, what: "Rust standard library module"},
	}
})

// rustModules are the top-level modules of Rust's std, core and alloc
// (stable and unstable, Rust 1.90), as std:rust: keys name them
// (crate/module). A module missing here only causes a warning.
var rustModules = strings.Fields(`alloc any arch array ascii assert_matches async_iter autodiff backtrace borrow boxed bstr
	cell char clone cmp collections convert default env error f16 f32 f64 f128 ffi fmt fs future hash hint
	i8 i16 i32 i64 i128 intrinsics io isize iter marker mem net num ops option os panic panicking pat path pin
	prelude primitive process ptr random range rc result simd slice str string sync task thread time
	u8 u16 u32 u64 u128 unsafe_binder usize vec`)

// rustStd is every crate and crate/module std:rust: keys can name.
func rustStd() []string {
	var out []string
	for _, c := range []string{"alloc", "core", "std"} {
		out = append(out, c)
		for _, m := range rustModules {
			out = append(out, c+"/"+m)
		}
	}
	return out
}

type stdNames struct {
	names []string
	whole bool // names are whole paths, else first elements
	what  string
}

// StdPatternWarnings names the std: patterns of rules that match nothing
// the standard library has: most likely misspelt, since such a pattern
// never makes its rule invalid (docs/decisions/code-graph-rules.md,
// "Standard library imports"). The server cannot tell, so these are the
// client's warnings, not rule results.
func StdPatternWarnings(rules []codegraph.Rule) []string {
	var out []string
	for _, r := range rules {
		for _, p := range slices.Concat(r.From, r.To, r.Except) {
			if w := stdPatternWarning(p); w != "" {
				out = append(out, fmt.Sprintf("%s:%d: %s", codegraph.RulesPath, r.Line, w))
			}
		}
	}
	return slices.Compact(out)
}

func stdPatternWarning(p string) string {
	rest, ok := strings.CutPrefix(p, codegraph.StdPrefix)
	if !ok {
		return ""
	}
	eco, mod, ok := strings.Cut(rest, ":")
	if !ok {
		return fmt.Sprintf("pattern %q names no ecosystem (std:go:, std:python:, std:rust:)", p)
	}
	if strings.ContainsAny(eco, "*?[") {
		return ""
	}
	c, known := stdCatalog()[eco]
	switch {
	case !known:
		return fmt.Sprintf("pattern %q: standard library imports are recorded only for go, python and rust", p)
	case len(c.names) == 0:
		return "" // the catalog could not be read; say nothing
	}
	first, _, _ := strings.Cut(mod, "/")
	if first == "**" {
		return ""
	}
	for _, n := range c.names {
		if c.whole && codegraph.MatchModule(p, codegraph.StdKey(eco, n)) {
			return ""
		}
		if m, _ := path.Match(first, n); !c.whole && m {
			return ""
		}
	}
	return fmt.Sprintf("pattern %q matches no %s; is it misspelt?", p, c.what)
}
