package codegraph

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// snippet is one node's source in a graph_query result: a header line,
// the text, and a trailer naming the lines a cut left out.
type snippet struct {
	key  string
	text string
}

// snippetsAvailable says why the graph's source cannot be quoted, or ""
// when it can be (as far as the scope's mode goes; reading each file is
// checked as it is read).
func (s *Service) snippetsAvailable(ctx context.Context, q *db.Queries, g Graph) (string, error) {
	if s.Policy == nil {
		return "this server does not store source", nil
	}
	err := s.requireFull(ctx, q, g)
	var un *ErrSourceUnavailable
	if errors.As(err, &un) {
		return un.Msg, nil
	}
	return "", err
}

// querySnippets quotes the stored source of the result's declarations, in
// result order, until room bytes are spent. Files and packages are not
// quoted, nor a node whose lines overlap one already quoted (a method in
// a quoted class, or the class of a quoted method). One node gets at most
// half the room, and a longer one is cut with a pointer to graph_source.
// load returns a file's stored text (fileContent, in the query's
// transaction, so each text agrees with the lines listed above it).
func querySnippets(nodes []queryNode, room int, load func(path string) (string, error)) ([]snippet, string, error) {
	perNode := max(int(float64(room)*maxSnippetShare), minSnippetBytes)
	files := map[string]string{}
	unreadable := map[string]bool{}
	shown := map[string][][2]int{}
	var out []snippet
	missing := 0
	var firstMissing string
	for _, x := range nodes {
		if room < minSnippetBytes {
			break
		}
		n := x.n
		if container(n) || n.StartLine == nil || unreadable[n.FilePath] {
			if unreadable[n.FilePath] && !container(n) {
				missing++
			}
			continue
		}
		start, end := int(*n.StartLine), int(*n.StartLine)
		if n.EndLine != nil {
			end = int(*n.EndLine)
		}
		if overlaps(shown[n.FilePath], start, end) {
			continue
		}
		content, ok := files[n.FilePath]
		if !ok {
			c, err := load(n.FilePath)
			var un *ErrSourceUnavailable
			if errors.As(err, &un) {
				unreadable[n.FilePath] = true
				missing++
				if firstMissing == "" {
					firstMissing = un.Msg
				}
				continue
			}
			if err != nil {
				return nil, "", err
			}
			content, files[n.FilePath] = c, c
		}
		// Room for the header and a trailer, then the text.
		frame := 2*len(n.Key) + len(n.FilePath) + 64
		limit := min(room, perNode) - frame
		if limit < minSnippetBytes/2 {
			continue
		}
		st := cut(content, n, false, 0, limit)
		if st.Text == "" {
			continue
		}
		shownEnd := st.Start + strings.Count(st.Text, "\n") - 1
		var b strings.Builder
		fmt.Fprintf(&b, "--- %s  %s:%d-%d\n", n.Key, n.FilePath, st.Start, shownEnd)
		b.WriteString(st.Text)
		if st.Truncated {
			fmt.Fprintf(&b, "[lines %d-%d left out: graph_source %s]\n", shownEnd+1, st.End, n.Key)
		}
		room -= b.Len()
		shown[n.FilePath] = append(shown[n.FilePath], [2]int{start, end})
		out = append(out, snippet{key: n.Key, text: b.String()})
	}
	var note string
	if missing > 0 {
		note = fmt.Sprintf("no source for %d node(s): %s", missing, firstMissing)
	}
	return out, note, nil
}

func overlaps(spans [][2]int, start, end int) bool {
	for _, s := range spans {
		if start <= s[1] && s[0] <= end {
			return true
		}
	}
	return false
}
