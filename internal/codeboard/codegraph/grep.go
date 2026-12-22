package codegraph

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// graph_grep limits (docs/decisions/source-on-server.md, step 5).
const (
	DefaultGrepMatches = 50
	MaxGrepMatches     = 500
	maxGrepFiles       = 200
	maxGrepPattern     = 200
	maxGrepLine        = 240
)

// GrepInput is a graph_grep request.
type GrepInput struct {
	// Pattern is a literal, or with Regex an RE2 regular expression.
	Pattern       string
	Regex         bool
	CaseSensitive bool
	// PathPrefix limits the search to files under it.
	PathPrefix string
	Limit      int
}

// GrepMatch is one matching line and the declaration it falls in.
type GrepMatch struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
	// Node is the smallest declaration whose lines include the match ("" at
	// file level).
	Node     string `json:"node,omitempty"`
	NodeKind string `json:"node_kind,omitempty"`
}

// GrepResult is graph_grep's answer.
type GrepResult struct {
	Matches []GrepMatch `json:"matches"`
	Files   int         `json:"files"`
	// Capped means more lines (or files) matched than were returned.
	Capped bool `json:"capped,omitempty"`
}

// Grep searches the text of the graph's stored source, as of its head:
// lines matching a literal or a regular expression, each with the
// declaration it falls in. It needs what Source needs: the scope in full
// mode and a role on the scope itself.
func (s *Service) Grep(ctx context.Context, p memory.Principal, ref GraphRef, in GrepInput) (Graph, GrepResult, error) {
	out := GrepResult{Matches: []GrepMatch{}}
	pat := in.Pattern
	switch {
	case s.Policy == nil:
		return Graph{}, out, &ErrSourceUnavailable{Msg: "this server does not store source"}
	case len(pat) > maxGrepPattern:
		return Graph{}, out, invalidf("pattern is longer than %d characters", maxGrepPattern)
	case len(strings.TrimSpace(pat)) < 2:
		return Graph{}, out, invalidf("pattern needs at least two characters")
	}
	expr := regexp.QuoteMeta(pat)
	if in.Regex {
		expr = pat
	}
	if !in.CaseSensitive {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return Graph{}, out, invalidf("pattern is not a valid regular expression: %v", err)
	}
	limit := clamp(in.Limit, DefaultGrepMatches, MaxGrepMatches)
	ctx, sp := span(ctx, "graph.grep", attribute.Bool("codeboard.grep.regex", in.Regex))
	defer sp.End()
	start := time.Now()
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		mode, err := s.Policy.ModeTx(ctx, q, g.scope)
		if err != nil {
			return err
		}
		if mode != sourcepolicy.Full {
			return &ErrSourceUnavailable{Msg: fmt.Sprintf("%s does not store source (source mode %s; source_policy says why). "+
				"Search a checkout instead.", g.scope.Path, mode)}
		}
		// A pathological regular expression stops here rather than holding
		// a connection.
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '5s'"); err != nil {
			return err
		}
		sctx, ssp := span(ctx, "graph.grep.scan")
		files, err := q.GrepGraphSource(sctx, db.GrepGraphSourceParams{GraphID: g.ID, Pattern: pat, IsRegex: in.Regex,
			CaseSensitive: in.CaseSensitive, PathPrefix: in.PathPrefix, MaxFiles: maxGrepFiles + 1})
		ssp.SetAttributes(attribute.Int("codeboard.grep.files", len(files)))
		ssp.End()
		if s.Observer != nil {
			for _, f := range files {
				s.Observer.BlobFetched(len(f.Content))
			}
		}
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == "42501":
			return &ErrSourceUnavailable{Msg: fmt.Sprintf("searching stored source needs a role on %s itself "+
				"(inherited access does not reach it)", g.scope.Path)}
		case errors.As(err, &pgErr) && pgErr.Code == "57014":
			return invalidf("the search took too long; use a more specific pattern or path_prefix")
		case errors.As(err, &pgErr) && pgErr.Code == "2201B":
			return invalidf("pattern is not a valid regular expression")
		case err != nil:
			return err
		}
		if len(files) > maxGrepFiles {
			files, out.Capped = files[:maxGrepFiles], true
		}
		out.Files = len(files)
		paths := make([]string, len(files))
		for i, f := range files {
			paths[i] = f.FilePath
		}
		nodes, err := q.CodeNodesInFiles(ctx, db.CodeNodesInFilesParams{GraphID: g.ID, Paths: paths})
		if err != nil {
			return err
		}
		byFile := map[string][]db.CodeNode{}
		for _, n := range nodes {
			if n.Kind != "file" && n.Kind != "package" && n.StartLine != nil && n.EndLine != nil {
				byFile[n.FilePath] = append(byFile[n.FilePath], n)
			}
		}
		for _, f := range files {
			for i, line := range strings.Split(f.Content, "\n") {
				if !re.MatchString(line) {
					continue
				}
				if len(out.Matches) == limit {
					out.Capped = true
					return nil
				}
				m := GrepMatch{File: f.FilePath, Line: i + 1, Text: clipLine(strings.TrimSpace(line))}
				best := -1
				for _, n := range byFile[f.FilePath] {
					s, e := int(*n.StartLine), int(*n.EndLine)
					if s <= m.Line && m.Line <= e && (best < 0 || e-s < best) {
						best, m.Node, m.NodeKind = e-s, n.Key, n.Kind
					}
				}
				out.Matches = append(out.Matches, m)
			}
		}
		return nil
	})
	tier := "none"
	if len(out.Matches) > 0 {
		tier = "substring"
	}
	s.observe(ctx, "grep", tier, start, err)
	sp.SetAttributes(attribute.Int("codeboard.grep.matches", len(out.Matches)))
	return g, out, err
}

func clipLine(s string) string {
	if r := []rune(s); len(r) > maxGrepLine {
		return string(r[:maxGrepLine]) + "…"
	}
	return s
}
