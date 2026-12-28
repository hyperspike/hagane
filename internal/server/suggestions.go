package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Suggested changes: a line comment whose body holds a ```suggestion
// block proposes the block's lines in place of the line, or the range
// start_line..line, it is on. Applying commits them to the head as the
// caller, several in one commit, and resolves their threads.

// parseSuggestion is the first ```suggestion block in body: its lines
// (each ending in a newline; none for a deletion), and whether there is
// one. A fence of more backticks closes only with as many.
func parseSuggestion(body string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for n, l := range lines {
		t := strings.TrimLeft(l, " ")
		if len(l)-len(t) > 3 {
			continue
		}
		ticks := len(t) - len(strings.TrimLeft(t, "`"))
		if ticks < 3 || strings.TrimSpace(t[ticks:]) != "suggestion" {
			continue
		}
		var out strings.Builder
		for _, x := range lines[n+1:] {
			y := strings.TrimSpace(x)
			if len(y) >= ticks && strings.Trim(y, "`") == "" {
				return out.String(), true
			}
			out.WriteString(x)
			out.WriteByte('\n')
		}
		return "", false // unclosed
	}
	return "", false
}

// patch is one suggestion applied to a file.
type patch struct {
	start, end int // 1-based, inclusive
	with       string
	comment    db.PullReviewComment
}

// applyPatches replaces each patch's lines in content, bottom up. They
// mustn't overlap, and must be within the file.
func applyPatches(content string, ps []patch) (string, error) {
	lines := strings.SplitAfter(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	slices.SortFunc(ps, func(a, b patch) int { return b.start - a.start })
	for n, p := range ps {
		if p.end > len(lines) {
			return "", problem(http.StatusConflict, "suggestion_outside", "A suggestion is on lines the file doesn't have.")
		}
		if n > 0 && p.end >= ps[n-1].start {
			return "", problem(http.StatusConflict, "suggestions_overlap", "Two suggestions change the same lines; apply one.")
		}
		with := strings.SplitAfter(p.with, "\n")
		if with[len(with)-1] == "" {
			with = with[:len(with)-1]
		}
		// The last line keeps the file's own ending: no newline added
		// where the file had none.
		if p.end == len(lines) && !strings.HasSuffix(lines[len(lines)-1], "\n") && len(with) > 0 {
			with[len(with)-1] = strings.TrimSuffix(with[len(with)-1], "\n")
		}
		lines = slices.Replace(lines, p.start-1, p.end, with...)
	}
	return strings.Join(lines, ""), nil
}

func (s *Server) ApplyPullSuggestions(ctx context.Context, req api.ApplyPullSuggestionsRequestObject) (api.ApplyPullSuggestionsResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if err := pullOpen(i, p); err != nil {
		return nil, err
	}
	if i.LockedAt != nil && !sc.triage() {
		return nil, issueLocked()
	}
	// The head is written where it is (a fork, for a fork's), as the caller.
	hr, err := s.headForWrite(ctx, sc, p)
	if err != nil {
		return nil, err
	}
	if ok, err := s.canPush(ctx, sc, hr); err != nil {
		return nil, err
	} else if !ok {
		return nil, &Problem{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden",
			Detail: "Applying a suggestion pushes to the head branch, which needs repo.branches.write in " + hr.Owner + "/" + hr.Name + "."}
	}
	head, err := s.headTip(ctx, sc, i.Number, p)
	if err != nil {
		return nil, err
	}
	if head == "" {
		return nil, problem(http.StatusConflict, "head_missing", "The branch "+p.HeadRef+" is gone.")
	}
	byFile := map[string][]patch{}
	var applied []db.PullReviewComment
	seen := map[uuid.UUID]bool{}
	for _, id := range req.Body.CommentIds {
		if seen[id] {
			continue
		}
		seen[id] = true
		c, err := s.reviewComment(ctx, sc, i, id)
		if err != nil {
			return nil, err
		}
		repl, ok := parseSuggestion(c.Body)
		switch {
		case !ok:
			return nil, problem(http.StatusBadRequest, "no_suggestion", "A comment has no suggestion.")
		case c.Pending:
			return nil, problem(http.StatusConflict, "pending", "A suggestion is in a pending review.")
		case c.AppliedSha != nil:
			return nil, problem(http.StatusConflict, "applied", "A suggestion is applied already.")
		case c.Side != "right":
			return nil, problem(http.StatusConflict, "suggestion_left", "A suggestion on a removed line can't be applied.")
		case c.CommitSha != head:
			return nil, problem(http.StatusConflict, "outdated", "A suggestion is on an older commit than the head's; the code has moved since.")
		}
		start := int(c.Line)
		if c.StartLine != nil {
			start = int(*c.StartLine)
		}
		byFile[c.Path] = append(byFile[c.Path], patch{start: start, end: int(c.Line), with: repl, comment: c})
		applied = append(applied, c)
	}
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	var files []FileChange
	for path, ps := range byFile {
		if hid.Hidden(path) {
			return nil, hiddenWrite()
		}
		b, _, err := s.git.BlobView(ctx, sc.repo.key(), head, path)
		var pr *Problem
		if errors.As(err, &pr) && pr.Status == http.StatusNotFound {
			return nil, problem(http.StatusConflict, "suggestion_outside", path+" isn't on the head.")
		}
		if err != nil {
			return nil, gitError(err)
		}
		if b.File.Binary || b.File.Truncated || (b.File.Encoding != "" && b.File.Encoding != "utf-8") {
			return nil, problem(http.StatusConflict, "not_text", path+" can't be changed here.")
		}
		text, err := applyPatches(b.File.Content, ps)
		if err != nil {
			return nil, err
		}
		files = append(files, FileChange{Kind: "update", Path: path, Content: []byte(text), Executable: b.Mode == api.BlobViewModeN100755})
	}
	if err := s.checkRules(ctx, hr, fullRef(p.HeadRef), rules.Update, "applyPullSuggestions"); err != nil {
		return nil, err
	}
	msg := req.Body.Message
	if msg == "" {
		msg = "Apply suggestions from code review"
	}
	who := idSet{}
	for _, c := range applied {
		who.add(c.AuthorID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	var credit []string
	for _, c := range applied {
		if r := refOf(by, c.AuthorID); r.Login != "" && !slices.Contains(credit, r.Login) {
			credit = append(credit, r.Login)
		}
	}
	msg = strings.TrimRight(msg, "\n") + "\n"
	if len(credit) > 0 {
		msg += "\nSuggested by @" + strings.Join(credit, ", @") + " in #" + strconv.FormatInt(i.Number, 10) + ".\n"
	}
	// The commit is in gitdb now, as the caller, outside this transaction.
	sha, err := s.git.CommitFiles(ctx, hr.key(), Commit{Branch: p.HeadRef, ExpectedTarget: head, Message: msg,
		Author: authorOf(sc.p, s.now()), Changes: files})
	if errors.Is(err, ErrRefConflict) {
		return nil, headMoved(head)
	}
	if err != nil {
		return nil, gitError(err)
	}
	actor, _ := sc.actor()
	now := s.now()
	for _, c := range applied {
		if err := q(ctx).ApplySuggestion(ctx, db.ApplySuggestionParams{ID: c.ID, Sha: &sha, By: actor, At: now}); err != nil {
			return nil, internalError(err)
		}
		root := c.ID
		if c.InReplyTo != nil {
			root = *c.InReplyTo
		}
		if _, err := q(ctx).ResolveReviewThread(ctx, db.ResolveReviewThreadParams{ID: root, At: &now, By: actor}); err != nil {
			return nil, internalError(err)
		}
	}
	if p.CrossRepo {
		if err := s.mirror(ctx, sc, i.Number, headRepo{key: hr.key(), cross: true}, p.BaseSha, sha); err != nil {
			return nil, err
		}
	}
	if err := q(ctx).UpdatePull(ctx, db.UpdatePullParams{IssueID: i.ID, HeadSha: &sha}); err != nil {
		return nil, internalError(err)
	}
	if err := s.timeline(ctx, sc, i.ID, "head_updated", map[string]any{"method": "suggestions", "from": head, "to": sha}); err != nil {
		return nil, internalError(err)
	}
	asked, err := s.ownHeadWrite(ctx, sc, i, p, head, sha, "suggestions")
	if err != nil {
		return nil, err
	}
	out := api.AppliedSuggestions{CommitSha: sha}
	for _, c := range applied {
		c, err := s.reviewComment(ctx, sc, i, c.ID)
		if err != nil {
			return nil, err
		}
		a, err := s.oneComment(ctx, sc, i, p, c)
		if err != nil {
			return nil, err
		}
		out.Comments = append(out.Comments, a)
	}
	pull, err := s.reread(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(applied))
	for n, c := range applied {
		ids[n] = c.ID
	}
	pullAudited(ctx, i, map[string]any{"comments": ids, "from": head, "to": sha})
	pullEvent(ctx, "pull.synchronize", pull, map[string]any{"before": head, "after": sha})
	ruleRequestEvents(ctx, pull, asked)
	return api.ApplyPullSuggestions201JSONResponse(out), nil
}
