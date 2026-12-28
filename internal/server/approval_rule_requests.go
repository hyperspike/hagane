package server

import (
	"context"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Review requests from approval rules, and push records (00471,
// docs/design/approval-rules.md). When a rule first applies to a pull
// request (as it opens, or a push or a new base brings it in) its people
// are asked for a review and its teams get a team request, never the
// author. pull_rule_requests remembers that a rule asked, so a rule asks
// once: someone who removes a request isn't asked again on the next push.
//
// Who pushed each head is recorded as it happens: the ref stream records
// git and API pushes (handlePush), a request records Hagane's own writes
// of the head for its principal (ownHeadWrite), and opening a pull request
// records whoever last pushed its head branch (branch_last_pushes).

// requestRuleReviews asks the approvers of the rules that apply to merging
// head into baseRef (at base) and haven't asked yet. What it asked.
func (s *Server) requestRuleReviews(ctx context.Context, sc scope, i db.Issue, baseRef, base, head string,
	changes []api.FileStat) ([]db.RequestRuleReviewsRow, error) {
	own, inherited, err := repoApprovalRules(ctx, sc)
	if err != nil || len(own)+len(inherited) == 0 {
		return nil, err
	}
	asked, err := q(ctx).PullRuleRequests(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	var fresh []db.ApprovalRule
	for _, r := range append(own, inherited...) {
		if !slices.Contains(asked, r.ID) {
			fresh = append(fresh, r)
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	if changes == nil && base != "" && head != "" {
		view, _, err := s.git.CompareView(ctx, sc.repo.key(), base, head, true, false)
		if err != nil {
			return nil, gitError(err)
		}
		changes = view.Files
	}
	changed := changedPaths(changes)
	var ids []uuid.UUID
	for _, r := range fresh {
		if ok, _ := targetOf(r).applies(sc.rulesRepo(), baseRef, changed); ok {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	actor, _ := sc.actor()
	rows, err := q(ctx).RequestRuleReviews(ctx, db.RequestRuleReviewsParams{IssueID: i.ID, RuleIds: ids, Actor: actor, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	return rows, nil
}

// ruleRequestsLater asks for the reviews of the rules that now apply to an
// open pull request after a request moved its head or base, best effort:
// the move is made, and a failure here (in a savepoint) is logged, not
// the request's. The events go out once the pull request is reread.
func (s *Server) ruleRequestsLater(ctx context.Context, sc scope, i db.Issue, baseRef, head string) []db.RequestRuleReviewsRow {
	var rows []db.RequestRuleReviewsRow
	err := savepoint(ctx, func(ctx context.Context) error {
		base, _, err := s.git.Branch(ctx, sc.repo.key(), baseRef)
		if err != nil {
			return gitError(err)
		}
		rows, err = s.requestRuleReviews(ctx, sc, i, baseRef, base, head, nil)
		return err
	})
	if err != nil {
		slog.Warn("approval rules: asking for reviews", "repo", sc.repo.ID, "pull", i.Number, "err", err)
		return nil
	}
	return rows
}

// ruleRequestEvents sends pull.review_requested for each review asked, by
// an approval rule or (no rule name) CODEOWNERS.
func ruleRequestEvents(ctx context.Context, out api.Pull, rows []db.RequestRuleReviewsRow) {
	for _, r := range rows {
		extra := map[string]any{"approval_rule": r.RuleName}
		if r.RuleName == "" {
			extra = map[string]any{"code_owner": true}
		}
		if r.Login != "" {
			extra["reviewer"] = r.Login
		} else {
			extra["team"] = r.Team
		}
		pullEvent(ctx, "pull.review_requested", out, extra)
	}
}

// ownHeadWrite records a request's own write of i's head, from to to, as
// the request's principal's push (via: update_branch, suggestions,
// resolve_conflicts), and asks for the reviews of the rules the new head
// brings in.
func (s *Server) ownHeadWrite(ctx context.Context, sc scope, i db.Issue, p db.Pull, from, to, via string) ([]db.RequestRuleReviewsRow, error) {
	if err := q(ctx).RecordPullPush(ctx, db.RecordPullPushParams{IssueID: i.ID, Before: from, After: to, Via: via, At: s.now()}); err != nil {
		return nil, internalError(err)
	}
	return s.ruleRequestsLater(ctx, sc, i, p.BaseRef, to), nil
}

// workerRuleRequests is requestRuleReviews for the ref stream, which runs
// as no one: pull request issue's head moved to head (in base repo key)
// by actor.
func (s *Server) workerRuleRequests(ctx context.Context, qs *db.Queries, key RepoKey, issue uuid.UUID, baseRef, base, head string,
	actor *uuid.UUID) ([]db.RequestRuleReviewsRow, error) {
	cands, err := qs.WorkerPullRules(ctx, issue)
	if err != nil || len(cands) == 0 {
		return nil, err
	}
	var changed []string
	if base != "" && head != "" {
		view, _, err := s.git.CompareView(AsService(ctx), key, base, head, true, false)
		if err != nil {
			return nil, nil // can't read it: the next push tries again
		}
		changed = changedPaths(view.Files)
	}
	var ids []uuid.UUID
	for _, c := range cands {
		t := ruleTarget{org: c.OrgLevel, branches: c.Branches, paths: c.Paths, repoInclude: c.RepoInclude, repoExclude: c.RepoExclude}
		if ok, _ := t.applies(rules.Repo{Name: c.RepoName, DefaultBranch: c.DefaultBranch}, baseRef, changed); ok {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return qs.RequestRuleReviews(ctx, db.RequestRuleReviewsParams{IssueID: issue, RuleIds: ids, Actor: actor, At: s.now()})
}

// readyRequests asks for the reviews a draft held back, once it is marked
// ready: its code owners' and its approval rules', as they stand now.
func (s *Server) readyRequests(ctx context.Context, sc scope, i db.Issue, p db.Pull, baseRef string) ([]db.RequestRuleReviewsRow, error) {
	head, err := s.headTip(ctx, sc, i.Number, p)
	if err != nil {
		return nil, err
	}
	base, _, err := s.git.Branch(ctx, sc.repo.key(), baseRef)
	if err != nil {
		return nil, gitError(err)
	}
	if head == "" || base == "" {
		return nil, nil
	}
	view, _, err := s.git.CompareView(ctx, sc.repo.key(), base, head, true, false)
	if err != nil {
		return nil, gitError(err)
	}
	files := make([]string, len(view.Files))
	for n, f := range view.Files {
		files[n] = f.Path
	}
	asked, err := s.requestOwners(ctx, sc, i, base, files)
	if err != nil {
		return nil, err
	}
	rules, err := s.requestRuleReviews(ctx, sc, i, baseRef, base, head, view.Files)
	if err != nil {
		return nil, err
	}
	return append(asked, rules...), nil
}
