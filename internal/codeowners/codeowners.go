// Package codeowners reads a CODEOWNERS file: lines of a path pattern and
// its owners (@user, @org/team, or an email, which Hagane ignores), the
// last matching line deciding a path's owners, as GitHub and GitLab read
// it. A line with a pattern and no owners leaves its paths unowned.
//
// Patterns are gitignore's, as CODEOWNERS uses them: a pattern with a
// slash in it (other than at its end) is anchored at the root, one
// without matches at any depth; a trailing slash matches a directory's
// contents; * matches within a path segment, ** across them, ? one
// character. A pattern matching a directory owns everything under it.
package codeowners

import (
	"bufio"
	"strings"
)

// Files are where Hagane looks for CODEOWNERS on a branch, in order.
var Files = []string{".hagane/CODEOWNERS", ".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

// Rule is one line.
type Rule struct {
	Pattern string
	Owners  []string // "alice", or "acme/core" for a team
	Line    int
}

// File is a parsed CODEOWNERS.
type File struct{ Rules []Rule }

// Parse reads text, skipping blank lines, comments and what it can't read
// (an owner that isn't @something is dropped, as is a section header).
func Parse(text string) File {
	var f File
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if i := strings.Index(line, " #"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") || strings.HasPrefix(line, "^[") {
			continue
		}
		fields := strings.Fields(line)
		r := Rule{Pattern: fields[0], Line: n}
		for _, o := range fields[1:] {
			if l, ok := strings.CutPrefix(o, "@"); ok && l != "" {
				r.Owners = append(r.Owners, strings.ToLower(l))
			}
		}
		f.Rules = append(f.Rules, r)
	}
	return f
}

// Owners are path's owners: the last matching rule's (nil when none
// matches, or it names none).
func (f File) Owners(path string) []string {
	path = strings.TrimPrefix(path, "/")
	for i := len(f.Rules) - 1; i >= 0; i-- {
		if Match(f.Rules[i].Pattern, path) {
			return f.Rules[i].Owners
		}
	}
	return nil
}

// Match says pattern matches path (a file's, without a leading slash) or
// a directory above it.
func Match(pattern, path string) bool {
	dirOnly := strings.HasSuffix(pattern, "/")
	pattern = strings.TrimSuffix(pattern, "/")
	anchored := strings.HasPrefix(pattern, "/") || strings.Contains(pattern, "/")
	pattern = strings.TrimPrefix(pattern, "/")
	if pattern == "" {
		return false
	}
	if pattern == "*" && !dirOnly {
		return true
	}
	segs := strings.Split(path, "/")
	// Each prefix of the path: a match on a directory owns what is under it.
	for end := 1; end <= len(segs); end++ {
		if dirOnly && end == len(segs) {
			break // a trailing slash matches directories only
		}
		if anchored {
			if glob(pattern, strings.Join(segs[:end], "/")) {
				return true
			}
			continue
		}
		if glob(pattern, segs[end-1]) {
			return true
		}
	}
	return false
}

// glob: * any run but /, ** any run at all, ? one character but /.
func glob(pattern, name string) bool {
	if pattern == "" {
		return name == ""
	}
	switch {
	case strings.HasPrefix(pattern, "**"):
		rest := strings.TrimPrefix(strings.TrimLeft(pattern, "*"), "/")
		for i := 0; i <= len(name); i++ {
			if (i == 0 || name[i-1] == '/') && glob(rest, name[i:]) {
				return true
			}
		}
		return rest == ""
	case pattern[0] == '*':
		for i := 0; i <= len(name); i++ {
			if glob(pattern[1:], name[i:]) {
				return true
			}
			if i < len(name) && name[i] == '/' {
				return false
			}
		}
		return false
	case name == "":
		return false
	case pattern[0] == '?':
		return name[0] != '/' && glob(pattern[1:], name[1:])
	default:
		return pattern[0] == name[0] && glob(pattern[1:], name[1:])
	}
}
