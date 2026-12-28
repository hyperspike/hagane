package server

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A template repo's files go into one commit, so there is a limit to them.
const (
	templateMaxFiles = 5000
	templateMaxBytes = 100 << 20
)

// templateFiles is what a new repo takes from its template: the files of
// its default branch, as changes for the first commit.
type templateFiles struct {
	name, id, commit string
	changes          []FileChange
}

// readTemplate reads the template repo named owner/name, which the caller
// must be able to read and which must be marked as a template. One that
// doesn't exist, or that they can't read, gets the same answer.
func (s *Server) readTemplate(ctx context.Context, full string) (*templateFiles, error) {
	owner, name, _ := strings.Cut(full, "/")
	nope := invalid("template", "No template repo "+full+" that you can read.")
	a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
	switch {
	case store.NotFound(err):
		return nil, nope
	case err != nil:
		return nil, internalError(err)
	}
	if a.Deleted || !slices.Contains(a.Effective, "repo.contents.read") {
		return nil, nope
	}
	row, err := q(ctx).GetRepo(ctx, a.RepoID)
	if err != nil {
		return nil, internalError(err)
	}
	t := fromGetRepo(row)
	if !t.IsTemplate {
		return nil, invalid("template", full+" isn't a template repo: its admins can make it one in its settings.")
	}
	// An agent's new repo would hold the template's hidden files.
	if hid, err := s.hiddenFor(ctx, t.ID); err != nil {
		return nil, err
	} else if hid != nil {
		return nil, problem(http.StatusForbidden, "hidden_from_agents", full+" hides files from agents, so an agent can't make a repo from it.")
	}
	out := &templateFiles{name: t.Owner + "/" + t.Name, id: t.ID}
	if _, ok, err := s.git.Branch(ctx, t.key(), t.DefaultBranch); err != nil {
		return nil, gitError(err)
	} else if !ok {
		return out, nil // an empty template: an empty repo
	}
	rc, commit, err := s.git.Archive(ctx, t.key(), t.DefaultBranch)
	if err != nil {
		return nil, gitError(err)
	}
	defer func() { _ = rc.Close() }()
	out.commit = commit
	tooLarge := invalid("template", "The template has more than 5000 files or 100 MiB, too many for one commit.")
	total := int64(0)
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, internalError(err)
		}
		if h.Typeflag != tar.TypeReg { // directories, symlinks, git archive's pax header
			continue
		}
		if total += h.Size; total > templateMaxBytes || len(out.changes) >= templateMaxFiles {
			return nil, tooLarge
		}
		b, err := io.ReadAll(io.LimitReader(tr, h.Size))
		if err != nil {
			return nil, internalError(err)
		}
		out.changes = append(out.changes, FileChange{Kind: "create", Path: strings.TrimPrefix(h.Name, "./"), Content: b,
			Executable: h.Mode&0o111 != 0})
	}
	return out, nil
}
