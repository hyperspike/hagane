package client

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func TestStdPatternWarnings(t *testing.T) {
	rules := codegraph.ParseRules(strings.Join([]string{
		"allow std:go:os/exec <- internal/shim",     // fine
		"forbid internal/** -> std:go:os/exce",      // misspelt
		"forbid internal/** -> std:go:net/**",       // a glob that matches
		"forbid internal/** -> std:go:nett/*",       // a glob that matches nothing
		"forbid tools/** -> std:python:subprocess",  // fine
		"forbid tools/** -> std:python:subprocesss", // misspelt
		"forbid tools/** -> std:python:os/whatever", // only the module is checked
		"forbid app/** -> std:rust:std/process",     // fine
		"forbid app/** -> std:rust:stdd/process",    // no such crate
		"forbid app/** -> std:rust:std/proces",      // no such module
		"forbid app/** -> std:java:java/lang",       // not recorded
		"forbid app/** -> std:*:**",                 // anything
		"forbid app/** -> std:go:**",                // anything in Go
		"forbid app/** -> std:os/exec",              // no ecosystem
	}, "\n"))
	got := StdPatternWarnings(rules)
	want := []string{
		`.codeboard/rules:2: pattern "std:go:os/exce" matches no Go standard library package; is it misspelt?`,
		`.codeboard/rules:4: pattern "std:go:nett/*" matches no Go standard library package; is it misspelt?`,
		`.codeboard/rules:6: pattern "std:python:subprocesss" matches no Python standard library module; is it misspelt?`,
		`.codeboard/rules:9: pattern "std:rust:stdd/process" matches no Rust standard library module; is it misspelt?`,
		`.codeboard/rules:10: pattern "std:rust:std/proces" matches no Rust standard library module; is it misspelt?`,
		`.codeboard/rules:11: pattern "std:java:java/lang": standard library imports are recorded only for go, python and rust`,
		`.codeboard/rules:14: pattern "std:os/exec" names no ecosystem (std:go:, std:python:, std:rust:)`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
