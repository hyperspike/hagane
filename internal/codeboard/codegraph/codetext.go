package codegraph

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// A branch graph's text (migration 00062): what code search across repos
// reads, one query for every repo the caller can read rather than a
// graph_grep each.

const (
	// MaxTextFile is the largest file indexed; larger ones are left out,
	// as are files that aren't UTF-8 text.
	MaxTextFile = 1 << 20
	// textBatch bounds the bytes of one cb_code_text_add call.
	textBatch = 8 << 20
)

// TextRef is a branch whose text to search, and, from TextRefs, the commit
// its text is at.
type TextRef struct {
	RepoID uuid.UUID
	Ref    string
	Commit string
}

// TextFile is a file whose text may match a search. Ord is the index in
// the refs searched of the branch it's on.
type TextFile struct {
	Ord     int
	Ref     TextRef
	Path    string
	Content string
}

// IsText says whether a file's content is indexed: UTF-8 with no NUL, at
// most MaxTextFile bytes.
func IsText(data []byte) bool {
	return len(data) <= MaxTextFile && bytes.IndexByte(data, 0) < 0 && utf8.Valid(data)
}

// IndexText replaces a branch's text with the text files of fsys, as of
// commit. p needs write access to the repo, as a graph build has. It
// returns how many files were indexed.
func (s *Service) IndexText(ctx context.Context, p access.Caller, repo uuid.UUID, ref, commit string, fsys fs.FS) (int, error) {
	if !p.CanWrite(repo) {
		return 0, access.ErrForbidden
	}
	var paths []string
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("codegraph: text: %w", err)
	}
	slices.Sort(paths)
	ctx, sp := span(ctx, "graph.index_text")
	defer sp.End()
	n := 0
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		if err := tx.Q.BeginCodeText(ctx, db.BeginCodeTextParams{RepoID: repo, Ref: ref, Commit: commit}); err != nil {
			return err
		}
		var batch db.AddCodeTextParams
		size := 0
		flush := func() error {
			if len(batch.Paths) == 0 {
				return nil
			}
			added, err := tx.Q.AddCodeText(ctx, batch)
			n += int(added)
			batch.Paths, batch.Contents, size = nil, nil, 0
			return err
		}
		batch = db.AddCodeTextParams{RepoID: repo, Ref: ref}
		for _, path := range paths {
			data, err := fs.ReadFile(fsys, path)
			if err != nil {
				return err
			}
			if !IsText(data) {
				continue
			}
			if size+len(data) > textBatch {
				if err := flush(); err != nil {
					return err
				}
			}
			batch.Paths = append(batch.Paths, path)
			batch.Contents = append(batch.Contents, string(data))
			size += len(data)
		}
		return flush()
	})
	sp.SetAttributes(attribute.Int("codeboard.text.files", n))
	if err != nil {
		return 0, fmt.Errorf("codegraph: index text: %w", err)
	}
	return n, nil
}

// DropText removes a branch's text, as dropping its graph does.
func (s *Service) DropText(ctx context.Context, p access.Caller, repo uuid.UUID, ref string) error {
	if !p.CanWrite(repo) {
		return access.ErrForbidden
	}
	return postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		return tx.Q.DropCodeText(ctx, db.DropCodeTextParams{RepoID: repo, Ref: ref})
	})
}

// TextRefs are those of refs whose text is indexed, with its commit; refs
// p can't read are left out.
func (s *Service) TextRefs(ctx context.Context, p access.Caller, refs []TextRef) ([]TextRef, error) {
	arg := db.CodeTextRefsParams{Repos: make([]uuid.UUID, len(refs)), Refs: make([]string, len(refs))}
	for i, r := range refs {
		arg.Repos[i], arg.Refs[i] = r.RepoID, r.Ref
	}
	var out []TextRef
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Q.CodeTextRefs(ctx, arg)
		for _, r := range rows {
			out = append(out, TextRef{RepoID: r.RepoID, Ref: r.Ref, Commit: r.Commit})
		}
		return err
	})
	return out, err
}

// SearchText finds the files on refs whose text matches in (a literal, or
// with Regex a regular expression, under PathPrefix), at most maxFiles, by
// the order of refs and then path. Only refs p can read are searched. The
// caller matches each file's lines itself: Postgres's regular expressions
// aren't Go's, and a file holds lines that don't match.
func (s *Service) SearchText(ctx context.Context, p access.Caller, refs []TextRef, in GrepInput, maxFiles int) ([]TextFile, error) {
	pat := in.Pattern
	switch {
	case len(pat) > maxGrepPattern:
		return nil, invalidf("pattern is longer than %d characters", maxGrepPattern)
	case len(strings.TrimSpace(pat)) < 2:
		return nil, invalidf("pattern needs at least two characters")
	}
	if in.Regex {
		if _, err := regexp.Compile(pat); err != nil {
			return nil, invalidf("pattern is not a valid regular expression: %v", err)
		}
	}
	arg := db.SearchCodeTextParams{Repos: make([]uuid.UUID, len(refs)), Refs: make([]string, len(refs)), Pattern: pat,
		IsRegex: in.Regex, CaseSensitive: in.CaseSensitive, PathPrefix: in.PathPrefix, MaxFiles: maxRows(maxFiles)}
	for i, r := range refs {
		arg.Repos[i], arg.Refs[i] = r.RepoID, r.Ref
	}
	ctx, sp := span(ctx, "graph.search_text", attribute.Bool("codeboard.grep.regex", in.Regex),
		attribute.Int("codeboard.text.refs", len(refs)))
	defer sp.End()
	var out []TextFile
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		// As graph_grep: a pathological regular expression stops here.
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '5s'"); err != nil {
			return err
		}
		rows, err := tx.Q.SearchCodeText(ctx, arg)
		for _, r := range rows {
			out = append(out, TextFile{Ord: int(r.Ord) - 1, Ref: TextRef{RepoID: r.RepoID, Ref: r.Ref, Commit: r.Commit},
				Path: r.FilePath, Content: r.Content})
		}
		return err
	})
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "57014":
		return nil, invalidf("the search took too long; use a more specific pattern or path")
	case errors.As(err, &pgErr) && pgErr.Code == "2201B":
		return nil, invalidf("pattern is not a valid regular expression")
	case err != nil:
		return nil, err
	}
	sp.SetAttributes(attribute.Int("codeboard.text.files", len(out)))
	return out, nil
}
