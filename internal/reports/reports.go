// Package reports reads test and coverage reports uploaded to a check
// run: JUnit XML into counts and failures, and Cobertura, LCOV and Go's
// coverage profiles into each file's covered and missed lines.
package reports

import (
	"errors"
	"slices"
	"strings"
)

// Formats a report may be in.
const (
	JUnit     = "junit"
	Cobertura = "cobertura"
	LCOV      = "lcov"
	Go        = "go"
)

// Limits on what one report yields.
const (
	MaxFailures = 200
	MaxFiles    = 20000
	maxLine     = 1 << 22
)

// ErrFormat is a report that isn't in the format it was said to be in.
var ErrFormat = errors.New("not a report in that format")

// Tests is what a JUnit report says.
type Tests struct {
	Total, Failed, Errored, Skipped int
	// Seconds, summed over the cases.
	Time     float64
	Failures []Failure
	// More failures than MaxFailures: the rest are counted, not kept.
	MoreFailures bool
}

// Failure is a test case that failed or errored.
type Failure struct {
	Name, Class, File string
	Line              int
	Error             bool
	Message, Details  string
}

// Coverage is a coverage report: each file's lines.
type Coverage struct {
	Files map[string]*File
	// More files than MaxFiles: the rest are left out.
	MoreFiles bool
}

// File is one file's lines, sorted and distinct, none in both.
type File struct {
	Covered, Missed []int32
}

// Totals counts the lines of every file.
func (c *Coverage) Totals() (covered, lines int) {
	for _, f := range c.Files {
		covered += len(f.Covered)
		lines += len(f.Covered) + len(f.Missed)
	}
	return covered, lines
}

// hits collects a file's lines as they're read: a line is covered when
// anything on it ran.
type hits map[string]map[int32]bool

func (h hits) add(path string, line int, ran bool) {
	path = cleanPath(path)
	if path == "" || line < 1 || line > maxLine {
		return
	}
	m := h[path]
	if m == nil {
		m = map[int32]bool{}
		h[path] = m
	}
	m[int32(line)] = m[int32(line)] || ran
}

func (h hits) coverage() *Coverage {
	c := &Coverage{Files: map[string]*File{}}
	paths := make([]string, 0, len(h))
	for p := range h {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for i, p := range paths {
		if i == MaxFiles {
			c.MoreFiles = true
			break
		}
		f := &File{}
		for l, ran := range h[p] {
			if ran {
				f.Covered = append(f.Covered, l)
			} else {
				f.Missed = append(f.Missed, l)
			}
		}
		slices.Sort(f.Covered)
		slices.Sort(f.Missed)
		c.Files[p] = f
	}
	return c
}

func cleanPath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	return p
}

// Match finds the report's path for a path of the repo: the same, or one
// that ends in it after a slash (an absolute path, or a Go import path).
// The shortest such wins, being the least likely to be another file.
func Match(paths []string, path string) (string, bool) {
	best, ok := "", false
	for _, p := range paths {
		if p == path {
			return p, true
		}
		if strings.HasSuffix(p, "/"+path) && (!ok || len(p) < len(best)) {
			best, ok = p, true
		}
	}
	return best, ok
}
