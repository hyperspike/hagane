package server

import (
	"slices"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// conflictsOf lists how merging base into head conflicts, for an open
// pull request whose branches both exist.
func (s *Server) conflictsOf(ctx context.Context, sc scope, number int64) (db.Issue, db.Pull, string, string, []Conflict, error) {
	i, p, err := s.getPull(ctx, sc, number)
	if err != nil {
		return db.Issue{}, db.Pull{}, "", "", nil, err
	}
	if err := pullOpen(i, p); err != nil {
		return db.Issue{}, db.Pull{}, "", "", nil, err
	}
	head, base, err := s.tips(ctx, sc, i, p)
	if err != nil {
		return db.Issue{}, db.Pull{}, "", "", nil, err
	}
	switch {
	case head == "":
		return db.Issue{}, db.Pull{}, "", "", nil, problem(http.StatusConflict, "head_missing", "The branch "+p.HeadRef+" is gone.")
	case base == "":
		return db.Issue{}, db.Pull{}, "", "", nil, problem(http.StatusConflict, "base_missing", "The branch "+p.BaseRef+" is gone.")
	}
	cs, err := s.git.ListConflicts(ctx, sc.repo.key(), head, base)
	if err != nil {
		return db.Issue{}, db.Pull{}, "", "", nil, gitError(err)
	}
	return i, p, head, base, cs, nil
}

func (s *Server) ListPullConflicts(ctx context.Context, req api.ListPullConflictsRequestObject) (api.ListPullConflictsResponseObject, error) {
	sc := s.issueScope(ctx)
	_, p, head, base, cs, err := s.conflictsOf(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	n0 := len(cs)
	cs = slices.DeleteFunc(cs, func(c Conflict) bool { return hid.Hidden(c.Path) })
	out := api.PullConflicts{HeadSha: head, BaseSha: base, Resolvable: n0 == len(cs), Conflicts: make([]api.PullConflict, len(cs))}
	for n, c := range cs {
		pc := api.PullConflict{Path: c.Path, Type: api.PullConflictType(c.Type), Message: c.Message, TooLarge: c.TooLarge}
		pc.Content = c.Merged
		if c.TooLarge && out.Reason == "" {
			out.Resolvable, out.Reason = false, api.ConflictsTooLarge
		}
		out.Conflicts[n] = pc
	}
	if p.CrossRepo {
		out.Resolvable, out.Reason = false, api.ConflictsForkHead
	}
	return api.ListPullConflicts200JSONResponse(out), nil
}

// conflictMarker says whether a line of a resolved file is one of git's
// conflict markers, left in by mistake.
func conflictMarker(content string) bool {
	for line := range strings.Lines(content) {
		line = strings.TrimSuffix(line, "\n")
		if line == "=======" || strings.HasPrefix(line, "<<<<<<< ") || strings.HasPrefix(line, ">>>>>>> ") {
			return true
		}
	}
	return false
}

func (s *Server) ResolvePullConflicts(ctx context.Context, req api.ResolvePullConflictsRequestObject) (api.ResolvePullConflictsResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	b := req.Body
	i, p, head, base, cs, err := s.conflictsOf(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	switch {
	case p.CrossRepo:
		return nil, problem(http.StatusConflict, "fork_head", "The head is in a fork: resolve the conflicts there.")
	case b.Sha != head:
		return nil, headMoved(head)
	case len(cs) == 0:
		return nil, problem(http.StatusConflict, "no_conflicts", "The branches merge cleanly: update the branch instead.")
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	conflicted := map[string]bool{}
	for _, c := range cs {
		if hid.Hidden(c.Path) {
			return nil, hiddenWrite()
		}
		conflicted[c.Path] = true
	}
	files := map[string]*string{}
	for n, f := range b.Files {
		field := "files[" + strconv.Itoa(n) + "]"
		switch {
		case !conflicted[f.Path]:
			return nil, invalid(field, f.Path+" isn't a conflicted path")
		case files[f.Path] != nil || hasKey(files, f.Path):
			return nil, invalid(field, f.Path+" is given twice")
		case f.Delete && f.Content != nil:
			return nil, invalid(field, "give content or delete, not both")
		case !f.Delete && f.Content == nil:
			return nil, invalid(field, "give content, or delete")
		case f.Content != nil && conflictMarker(*f.Content):
			return nil, invalid(field, f.Path+" still has conflict markers")
		}
		files[f.Path] = f.Content
	}
	for _, c := range cs {
		if !hasKey(files, c.Path) {
			return nil, invalid("files", c.Path+" isn't resolved")
		}
	}
	ref := fullRef(p.HeadRef)
	if err := s.checkRules(ctx, sc.repo, ref, rules.Update, "resolvePullConflicts"); err != nil {
		return nil, err
	}
	if err := s.linearCheck(ctx, sc.repo, ref, string(api.MergeMethodMerge), "", "", "resolvePullConflicts"); err != nil {
		return nil, err
	}
	msg := "Merge branch '" + p.BaseRef + "' into " + p.HeadRef + "\n"
	if b.CommitMessage != nil && strings.TrimSpace(*b.CommitMessage) != "" {
		msg = *b.CommitMessage
	}
	sha, err := s.git.ResolveConflicts(ctx, sc.repo.key(), Resolve{Target: p.HeadRef, ExpectedTarget: head, Source: base,
		Message: msg, Author: authorOf(sc.p, s.now()), Files: files})
	var mc *MergeConflict
	switch {
	case errors.Is(err, ErrRefConflict):
		return nil, headMoved(head)
	case errors.As(err, &mc):
		return nil, problem(http.StatusConflict, "base_moved", "The conflicts changed meanwhile: list them again.")
	case err != nil:
		return nil, gitError(err)
	}
	if err := q(ctx).UpdatePull(ctx, db.UpdatePullParams{IssueID: i.ID, HeadSha: &sha, BaseSha: &base}); err != nil {
		return nil, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "head_updated", map[string]any{"method": "resolve_conflicts", "from": head, "to": sha}); err != nil {
		return nil, internalError(err)
	}
	asked, err := s.ownHeadWrite(ctx, sc, i, p, head, sha, "resolve_conflicts")
	if err != nil {
		return nil, err
	}
	out, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	pullAudited(ctx, i, map[string]any{"from": head, "to": sha, "paths": paths})
	pullEvent(ctx, "pull.synchronize", out, map[string]any{"before": head, "after": sha})
	ruleRequestEvents(ctx, out, asked)
	return api.ResolvePullConflicts200JSONResponse(out), nil
}

func hasKey(m map[string]*string, k string) bool { _, ok := m[k]; return ok }
