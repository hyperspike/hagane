package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Editing files without a clone (docs/design/daily-use.md §2): commitFiles
// makes one commit of changes on a branch, a new one if asked.

// maxEditFile is the largest file a commit writes this way.
const maxEditFile = 25 << 20

// fileChanges are the request's changes as gitdb's, a move with new content
// being a move and an update.
func fileChanges(in []api.CommitChange) ([]FileChange, error) {
	var out []FileChange
	seen := map[string]bool{}
	for i, c := range in {
		bad := func(f, msg string) error { return invalid("changes["+strconv.Itoa(i)+"]."+f, msg) }
		if why := badPath(c.Path); why != "" {
			return nil, bad("path", why)
		}
		if seen[c.Path] {
			return nil, bad("path", "changed twice")
		}
		seen[c.Path] = true
		var body []byte
		if c.Content != nil {
			body = []byte(*c.Content)
			if c.Encoding == api.ChangeBase64 {
				var err error
				if body, err = base64.StdEncoding.DecodeString(*c.Content); err != nil {
					return nil, bad("content", "not base64")
				}
			}
			if len(body) > maxEditFile {
				return nil, bad("content", "over 25 MiB")
			}
		}
		switch c.Action {
		case api.ChangeMove:
			if why := badPath(c.FromPath); why != "" {
				return nil, bad("from_path", why)
			}
			if c.FromPath == c.Path {
				return nil, bad("from_path", "the same as path")
			}
			out = append(out, FileChange{Kind: "move", Path: c.Path, From: c.FromPath})
			if c.Content != nil {
				out = append(out, FileChange{Kind: "update", Path: c.Path, From: c.FromPath, Content: body})
			}
			continue
		case api.ChangeCreate, api.ChangeUpdate:
			if c.Content == nil {
				return nil, bad("content", "required")
			}
		case api.ChangeDelete:
			if c.Content != nil {
				return nil, bad("content", "a deleted file has none")
			}
		}
		if c.FromPath != "" {
			return nil, bad("from_path", "only for a move")
		}
		out = append(out, FileChange{Kind: string(c.Action), Path: c.Path, Content: body})
	}
	return out, nil
}

// badPath says why p can't be a file's path in a commit, or "".
func badPath(p string) string {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
		return "a file's path has no empty parts, and no / at its ends"
	}
	if strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "has a control character"
	}
	for _, part := range strings.Split(p, "/") {
		if part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return "has a part named " + part
		}
	}
	return ""
}

func (s *Server) CommitFiles(ctx context.Context, req api.CommitFilesRequestObject) (api.CommitFilesResponseObject, error) {
	b, r := req.Body, s.repoFrom(ctx)
	if !validBranch(b.Branch) {
		return nil, invalid("branch", "not a valid git branch name")
	}
	if strings.TrimSpace(b.Message) == "" {
		return nil, invalid("message", "required")
	}
	changes, err := fileChanges(b.Changes)
	if err != nil {
		return nil, err
	}
	// An agent can't change what it can't see (the policy hook refuses
	// such a commit too; this says why first).
	if hid, err := s.hidden(ctx); err != nil {
		return nil, err
	} else if hid != nil {
		for _, ch := range changes {
			if hid.Any(ch.Path, ch.From) {
				return nil, hiddenWrite()
			}
		}
	}
	tip, exists, err := s.git.Branch(ctx, r.key(), b.Branch)
	if err != nil {
		return nil, gitError(err)
	}
	ref := fullRef(b.Branch)
	c := Commit{Branch: b.Branch, Message: strings.TrimRight(b.Message, "\n") + "\n", Author: authorOf(principalFrom(ctx), s.now())}
	base := tip // what the changes are made on
	switch {
	case b.From != "" && exists:
		return nil, problem(http.StatusConflict, "exists", "The branch "+b.Branch+" exists.")
	case b.From != "":
		at, ok, err := s.git.Branch(ctx, r.key(), b.From)
		if err != nil {
			return nil, gitError(err)
		}
		if !ok {
			if !commitID.MatchString(b.From) {
				return nil, problem(http.StatusBadRequest, "no_such_ref", "from must be a branch or a full commit id.")
			}
			at = b.From
		}
		if err := s.linearPlace(ctx, r, ref, at, "commitFiles"); err != nil {
			return nil, err
		}
		c.StartPoint, base = at, at
	case exists:
		c.ExpectedTarget = tip
	default:
		// Only an empty repo's first branch starts from nothing.
		some, _, err := s.git.ListBranches(ctx, r.key(), "", 1)
		if err != nil {
			return nil, gitError(err)
		}
		if len(some) > 0 {
			return nil, problem(http.StatusBadRequest, "no_such_ref", "There's no branch "+b.Branch+"; say in from where to start it.")
		}
	}
	op := rules.Update
	if !exists {
		op = rules.Create
	}
	if err := s.checkRules(ctx, r, ref, op, "commitFiles"); err != nil {
		return nil, err
	}
	if base != "" {
		if err := s.settleChanges(ctx, r, base, b.ExpectedHead, changes); err != nil {
			return nil, err
		}
	}
	c.Changes = changes
	// The commit is in gitdb now, as the caller, outside this transaction.
	sha, err := s.git.CommitFiles(ctx, r.key(), c)
	if err != nil {
		return nil, gitError(err)
	}
	if !exists {
		if err := q(ctx).DropDeletedBranch(ctx, db.DropDeletedBranchParams{RepoID: uuid.MustParse(r.ID), Name: b.Branch}); err != nil {
			return nil, internalError(err)
		}
	}
	paths := make([]string, len(b.Changes))
	for i, ch := range b.Changes {
		paths[i] = ch.Path
	}
	stateFrom(ctx).detail = map[string]any{"branch": b.Branch, "commit": sha, "before": tip, "paths": paths}
	return api.CommitFiles201JSONResponse{CommitId: sha, Branch: b.Branch}, nil
}

// settleChanges checks changes against base, the commit they go on: that
// nothing they touch changed since expected, and that what they update is
// a file; each update keeps its file's mode.
func (s *Server) settleChanges(ctx context.Context, r *repoRow, base, expected string, changes []FileChange) error {
	file := func(at, p string) (id string, mode api.BlobViewMode, err error) {
		v, _, err := s.git.BlobView(ctx, r.key(), at, p)
		if isNotFound(err) {
			return "", "", nil
		}
		if err != nil {
			return "", "", gitError(err)
		}
		return v.File.Id, v.Mode, nil
	}
	var made []string // by an earlier change of these
	for i := range changes {
		c := &changes[i]
		of := c.Path
		if c.Kind == "update" && c.From != "" {
			of = c.From // moved just before
		}
		touched := []string{of}
		if c.Kind == "move" {
			touched = append(touched, c.From)
		}
		for _, p := range touched {
			if slices.Contains(made, p) {
				continue
			}
			id, mode, err := file(base, p)
			if err != nil {
				return err
			}
			if expected != "" && expected != base {
				was, _, err := file(expected, p)
				if err != nil {
					return err
				}
				if was != id {
					return problem(http.StatusConflict, "file_changed", p+" changed on the branch meanwhile; look at it again before committing over it.")
				}
			}
			if c.Kind == "update" {
				if id == "" {
					return problem(http.StatusConflict, "no_file", "There's no file "+p+" on the branch.")
				}
				if mode == api.BlobViewModeN120000 {
					return problem(http.StatusConflict, "symlink", p+" is a symbolic link, which can't be edited here.")
				}
				c.Executable = mode == api.BlobViewModeN100755
			}
		}
		made = append(made, c.Path)
	}
	return nil
}
