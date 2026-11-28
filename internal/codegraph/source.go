package codegraph

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"

	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres/db"
	"vouchersecurity.com/codeboard/internal/sourcepolicy"
)

// Source text limits (docs/decisions/source-on-server.md, step 4).
const (
	DefaultSourceChars = 8000
	MaxSourceChars     = 50000
	MaxSourceContext   = 50
)

// SourceText is a node's text from the stored copy of its file: the
// redacted file the client uploaded for the graph's head commit.
type SourceText struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
	File  string `json:"file"`
	// Lines are 1-based and inclusive; context lines are included.
	Start int    `json:"start_line"`
	End   int    `json:"end_line"`
	Text  string `json:"text"`
	// Truncated means Text stops early; Note says which lines remain.
	Truncated bool   `json:"truncated,omitempty"`
	Note      string `json:"note,omitempty"`
}

// ErrSourceUnavailable explains why a node's source cannot be served. Its
// message is meant for the caller.
type ErrSourceUnavailable struct{ Msg string }

func (e *ErrSourceUnavailable) Error() string { return e.Msg }

// SourceInput selects what Source returns.
type SourceInput struct {
	// Node is a key or an unambiguous name.
	Node string
	// Section, when set instead of Node, is a Markdown section key, a
	// Markdown file, or a section title (doc_section).
	Section  string
	MaxChars int
	// Context adds lines before and after (Node only).
	Context int
}

// Source returns a node's text, or a Markdown section's, from stored
// source. It needs the graph's scope in full source mode and a role on
// that scope itself: inherited reading does not reach source.
func (s *Service) Source(ctx context.Context, p memory.Principal, ref GraphRef, in SourceInput) (Graph, SourceText, error) {
	if s.Policy == nil {
		return Graph{}, SourceText{}, &ErrSourceUnavailable{Msg: "this server does not store source"}
	}
	maxChars := clamp(in.MaxChars, DefaultSourceChars, MaxSourceChars)
	ctxLines := min(max(in.Context, 0), MaxSourceContext)
	ctx, sp := span(ctx, "graph.source")
	defer sp.End()
	start, tier := time.Now(), ""
	var out SourceText
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		err := s.requireFull(ctx, q, g)
		if err != nil {
			return err
		}
		var n db.CodeNode
		whole := false
		switch {
		case in.Section != "":
			if n, whole, err = resolveSection(ctx, q, g, in.Section); err != nil {
				return err
			}
			ctxLines, tier = 0, "section"
		default:
			if n, tier, err = resolveNodeTier(ctx, q, g.ID, in.Node); err != nil {
				return err
			}
		}
		if n.Kind == "package" {
			return invalidf("%s is a package and spans files; ask for a file or a declaration", n.Key)
		}
		content, err := s.fileContent(ctx, q, g, n.FilePath)
		if err != nil {
			return err
		}
		out = cutTraced(ctx, content, n, whole, ctxLines, maxChars)
		return nil
	})
	s.observe(ctx, "source", tier, start, err)
	s.served("source", len(out.Text))
	return g, out, err
}

// cutTraced is cut under a span: splitting a whole file to return a few
// of its lines is the cost a cache of line offsets would remove.
func cutTraced(ctx context.Context, content string, n db.CodeNode, whole bool, ctxLines, maxChars int) SourceText {
	_, sp := span(ctx, "graph.blob.cut", attribute.Int("codeboard.blob.bytes", len(content)))
	defer sp.End()
	out := cut(content, n, whole, ctxLines, maxChars)
	sp.SetAttributes(attribute.Int("codeboard.source.bytes", len(out.Text)))
	return out
}

// requireFull refuses unless the graph's scope stores source in full.
func (s *Service) requireFull(ctx context.Context, q *db.Queries, g Graph) error {
	if g.reference {
		// The tier stores the source of every graph it holds, for every
		// reader (migration 00030).
		return nil
	}
	ctx, sp := span(ctx, "graph.source_mode")
	mode, err := s.Policy.ModeTx(ctx, q, g.scope)
	sp.End()
	if err != nil {
		return err
	}
	if mode != sourcepolicy.Full {
		return &ErrSourceUnavailable{Msg: fmt.Sprintf("%s does not store source (source mode %s; source_policy says why). "+
			"Read the file from a checkout, or use the client's doc_section.", g.scope.Path, mode)}
	}
	return nil
}

// fileContent is the stored text of a graph file, or ErrSourceUnavailable
// saying why there is none the caller may read. Each call reads the whole
// file from the database; it is measured as a blob fetch.
func (s *Service) fileContent(ctx context.Context, q *db.Queries, g Graph, path string) (string, error) {
	ctx, sp := span(ctx, "graph.blob.fetch")
	defer sp.End()
	content, err := fileContent(ctx, q, g, path)
	if err == nil {
		sp.SetAttributes(attribute.Int("codeboard.blob.bytes", len(content)))
		if s.Observer != nil {
			s.Observer.BlobFetched(len(content))
		}
	}
	return content, err
}

func fileContent(ctx context.Context, q *db.Queries, g Graph, path string) (string, error) {
	sha, err := q.FileBlobOf(ctx, db.FileBlobOfParams{GraphID: g.ID, FilePath: path})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	raw, _ := hex.DecodeString(sha)
	if len(raw) != 32 {
		return "", &ErrSourceUnavailable{Msg: fmt.Sprintf("no stored source for %s: it is not text, is excluded by the client, "+
			"or was last synced before %s stored source", path, g.scope.Path)}
	}
	content, err := q.GetCodeBlob(ctx, db.GetCodeBlobParams{ScopeID: g.scope.ID, Sha256: raw})
	if errors.Is(err, pgx.ErrNoRows) {
		// RLS hides the row from inherited readers; a missing upload
		// looks the same, so say both.
		return "", &ErrSourceUnavailable{Msg: fmt.Sprintf("the source of %s is not available to you: reading stored source "+
			"needs a role on %s itself (inherited access does not reach it), or the file has not been uploaded yet",
			path, g.scope.Path)}
	}
	return string(content), err
}

// resolveSection finds a Markdown section by key, a Markdown file (whole
// is set), or a section title.
func resolveSection(ctx context.Context, q *db.Queries, g Graph, sel string) (db.CodeNode, bool, error) {
	sel = strings.TrimSpace(sel)
	lower := strings.ToLower(sel)
	isMD := strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".markdown")
	if strings.Contains(sel, "::") || isMD {
		n, err := q.GetCodeNodeByKey(ctx, db.GetCodeNodeByKeyParams{GraphID: g.ID, Key: sel})
		if errors.Is(err, pgx.ErrNoRows) {
			return n, false, memory.ErrNotFound
		}
		return n, isMD && n.Kind == "file", err
	}
	keys, err := q.SectionsByTitle(ctx, db.SectionsByTitleParams{GraphID: g.ID, Title: sel})
	if err != nil {
		return db.CodeNode{}, false, err
	}
	switch len(keys) {
	case 0:
		return db.CodeNode{}, false, memory.ErrNotFound
	case 1:
		n, err := q.GetCodeNodeByKey(ctx, db.GetCodeNodeByKeyParams{GraphID: g.ID, Key: keys[0]})
		return n, false, err
	}
	return db.CodeNode{}, false, invalidf("several sections are titled %q; pass one of these keys: %s", sel, strings.Join(keys, ", "))
}

// cut returns n's lines from content (all of it, after any front matter,
// for a whole document), with ctx lines around, up to maxChars.
func cut(content string, n db.CodeNode, whole bool, ctx, maxChars int) SourceText {
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	start, end := 1, len(lines)
	switch {
	case whole:
		start = frontMatterEnd(lines)
	case n.Kind != "file" && n.StartLine != nil:
		start = int(*n.StartLine)
		end = start
		if n.EndLine != nil {
			end = int(*n.EndLine)
		}
	}
	start, end = max(1, start-ctx), min(len(lines), end+ctx)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	out := SourceText{Key: n.Key, Kind: n.Kind, Title: deref(n.QualifiedName), File: n.FilePath, Start: start, End: end}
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
