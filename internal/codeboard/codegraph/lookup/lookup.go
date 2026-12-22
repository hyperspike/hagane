// Package lookup holds the parts of the graph's point lookups that the
// server and the client daemon's local index must do alike
// (docs/decisions/client-graph-index.md, "One ranking"): how a name query
// matches a node and in which order matches come, and how a declaration's
// lines are cut from its file. It has no database dependency.
package lookup

import (
	"bytes"
	"fmt"
	"strings"
)

// Match ranks: how a node's name matched a query. Lower ranks first.
const (
	// RankExact: the lowercased name equals the query.
	RankExact = 0
	// RankPrefix: the lowercased name starts with the query.
	RankPrefix = 1
	// RankSubstring: the query is within the lowercased name, qualified
	// name or key.
	RankSubstring = 2
	// NoMatch: none of them contains the query.
	NoMatch = -1
)

// Rank is how a node with the given lowercased name, qualified name and
// key matches query, which is lowercased and trimmed: FindCodeNodes'
// match_rank, or NoMatch where its WHERE clause leaves the node out.
func Rank(query, name, qualified, key string) int {
	switch {
	case name == query:
		return RankExact
	case strings.HasPrefix(name, query):
		return RankPrefix
	case strings.Contains(name, query), strings.Contains(qualified, query), strings.Contains(key, query):
		return RankSubstring
	}
	return NoMatch
}

// RankBytes is Rank over byte slices, for an index read in place.
func RankBytes(query, name, qualified, key []byte) int {
	switch {
	case bytes.Equal(name, query):
		return RankExact
	case bytes.HasPrefix(name, query):
		return RankPrefix
	case bytes.Contains(name, query), bytes.Contains(qualified, query), bytes.Contains(key, query):
		return RankSubstring
	}
	return NoMatch
}

// Compare orders two matches as FindCodeNodes does: by rank, then degree
// (higher first), then key in byte order (COLLATE "C").
func Compare(rankA, degreeA int, keyA string, rankB, degreeB int, keyB string) int {
	switch {
	case rankA != rankB:
		return rankA - rankB
	case degreeA != degreeB:
		return degreeB - degreeA
	}
	return strings.Compare(keyA, keyB)
}

// Tier names a rank for lookup metrics and records.
func Tier(rank int) string {
	switch rank {
	case RankExact:
		return "exact"
	case RankPrefix:
		return "prefix"
	case NoMatch:
		return "none"
	}
	return "substring"
}

// CleanPathPrefix is the file path prefix a path_prefix argument means:
// "./internal/" and "/internal/" mean "internal/"; "" and "." mean any
// file (returned as "").
func CleanPathPrefix(prefix string) string {
	prefix = strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(prefix), "./"), "/")
	if prefix == "." {
		return ""
	}
	return prefix
}

// Lines selects what Cut returns from a file.
type Lines struct {
	// File says the whole file is wanted (a file node).
	File bool
	// Start and End are 1-based and inclusive; End 0 means Start alone.
	// Start 0 means the whole file.
	Start, End int
}

// Text is what Cut returns: lines Start to End (1-based, inclusive,
// context included), possibly truncated.
type Text struct {
	Start, End int
	Text       string
	Truncated  bool
	Note       string
}

// Cut returns l's lines from content (all of it, after any front matter,
// for a whole document), with ctx lines around, up to maxChars.
func Cut(content string, l Lines, whole bool, ctx, maxChars int) Text {
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	start, end := 1, len(lines)
	switch {
	case whole:
		start = frontMatterEnd(lines)
	case !l.File && l.Start > 0:
		start, end = l.Start, l.Start
		if l.End > 0 {
			end = l.End
		}
	}
	start, end = max(1, start-ctx), min(len(lines), end+ctx)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	out := Text{Start: start, End: end}
	var b strings.Builder
	for i := start; i <= end; i++ {
		line := lines[i-1]
		if b.Len()+len(line)+1 > maxChars {
			out.Truncated = true
			out.Note = fmt.Sprintf("truncated at %d characters; lines %d-%d remain (graph_source with a higher max_chars, "+
				"or read the file)", maxChars, i, end)
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	out.Text = b.String()
	return out
}

func frontMatterEnd(lines []string) int {
	if len(lines) == 0 {
		return 1
	}
	fence := strings.TrimSpace(lines[0])
	if fence != "---" && fence != "+++" {
		return 1
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == fence {
			return i + 2
		}
	}
	return 1
}
