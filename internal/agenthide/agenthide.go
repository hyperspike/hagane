// Package agenthide decides which of a repo's paths are hidden from agents
// (docs/design/agent-hidden-files.md). Patterns are in gitignore syntax: an
// org's apply to all its repos, and a repo's are added to them. The two
// are matched apart, so a repo's "!" pattern can't bring back a path its
// org hides.
package agenthide

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

// Limits on one scope's patterns.
const (
	MaxPatterns  = 200
	MaxPatternLn = 512
)

// Matcher says whether a path is hidden. A nil Matcher hides nothing:
// what a caller who isn't an agent, or a repo without patterns, gets.
type Matcher struct {
	sets []gitignore.Matcher
	key  string
}

// New is the matcher for an org's patterns and a repo's; nil when there
// are none. Blank lines and comments are skipped, as in a .gitignore.
func New(org, repo []string) *Matcher {
	m := &Matcher{}
	h := sha256.New()
	for _, ps := range [][]string{org, repo} {
		var set []gitignore.Pattern
		for _, p := range ps {
			if skip(p) {
				continue
			}
			set = append(set, gitignore.ParsePattern(p, nil))
			fmt.Fprintf(h, "%s\x00", p)
		}
		h.Write([]byte{1})
		if len(set) > 0 {
			m.sets = append(m.sets, gitignore.NewMatcher(set))
		}
	}
	if len(m.sets) == 0 {
		return nil
	}
	m.key = hex.EncodeToString(h.Sum(nil))[:16]
	return m
}

func skip(p string) bool {
	t := strings.TrimSpace(p)
	return t == "" || strings.HasPrefix(t, "#")
}

// Key names the patterns, for ETags: an answer filtered by one set of
// patterns isn't another's.
func (m *Matcher) Key() string {
	if m == nil {
		return ""
	}
	return "hidden:" + m.key
}

// Hidden says whether path (a file's, relative to the repo's root, with
// "/" between its parts) is hidden: matched by a pattern, or under a
// directory that is. "" (the root) never is.
func (m *Matcher) Hidden(path string) bool { return m.match(path, false) }

// HiddenDir is Hidden for a directory, which a pattern ending in "/"
// matches too.
func (m *Matcher) HiddenDir(path string) bool { return m.match(path, true) }

func (m *Matcher) match(path string, dir bool) bool {
	if m == nil {
		return false
	}
	path = strings.Trim(path, "/")
	if path == "" {
		return false
	}
	parts := strings.Split(path, "/")
	for _, set := range m.sets {
		// A directory's exclusion covers what is under it, whatever a
		// later "!" says, as in git.
		for i := 1; i < len(parts); i++ {
			if set.Match(parts[:i], true) {
				return true
			}
		}
		if set.Match(parts, dir) {
			return true
		}
	}
	return false
}

// Any says whether any of paths is hidden.
func (m *Matcher) Any(paths ...string) bool {
	for _, p := range paths {
		if p != "" && m.Hidden(p) {
			return true
		}
	}
	return false
}

// Clean checks one scope's patterns and returns them without blank lines
// and comments, so that a scope stored with patterns hides something.
func Clean(ps []string) ([]string, error) {
	if len(ps) > MaxPatterns {
		return nil, fmt.Errorf("at most %d patterns", MaxPatterns)
	}
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		p = strings.TrimRight(p, "\r\n")
		switch {
		case skip(p):
			continue
		case len(p) > MaxPatternLn:
			return nil, fmt.Errorf("a pattern is at most %d bytes", MaxPatternLn)
		case !utf8.ValidString(p) || strings.ContainsAny(p, "\x00\n\r"):
			return nil, errors.New("a pattern is one line of text")
		}
		out = append(out, p)
	}
	return out, nil
}
