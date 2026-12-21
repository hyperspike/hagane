package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
)

// linearCheck applies required_linear_history to a write Hagane makes to
// ref (which the policy hook doesn't see): method merge makes a merge
// commit, and fast_forward brings the source's commits as they are
// (from..to, which must have no merge among them). squash and rebase
// write one parent each. Evaluate-mode rulesets are audited, not enforced.
func (s *Server) linearCheck(ctx context.Context, r *repoRow, ref, method, from, to, operation string) error {
	return s.linearCheckIn(ctx, r, r.key(), ref, method, from, to, operation)
}

// linearPlace applies required_linear_history to pointing ref at to, a
// commit the repo has (creating, restoring or renaming a branch): what it
// brings is what the default branch lacks.
func (s *Server) linearPlace(ctx context.Context, r *repoRow, ref, to, operation string) error {
	from := ""
	if fullRef(r.DefaultBranch) != ref {
		tip, ok, err := s.git.Branch(ctx, r.key(), r.DefaultBranch)
		if err != nil {
			return gitError(err)
		}
		if ok {
			from = tip
		}
	}
	if from == "" {
		from = emptyTree // nothing to measure against: every commit counts
	}
	return s.linearCheck(ctx, r, ref, string(api.MergeMethodFastForward), from, to, operation)
}

// emptyTree stands for "no commit" as a compare's base.
const emptyTree = ""

// linearCheckIn is linearCheck with from..to read in another repo of the
// fork network (a fork syncing from its upstream).
func (s *Server) linearCheckIn(ctx context.Context, r *repoRow, in RepoKey, ref, method, from, to, operation string) error {
	if method == string(api.MergeMethodSquash) || method == string(api.MergeMethodRebase) {
		return nil
	}
	rows, err := q(ctx).RepoRulesets(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return internalError(err)
	}
	p := principalFrom(ctx)
	blocking, evaluated := rules.CommitHitsFor(repoRulesets(rows), rules.Repo{Name: r.Name, DefaultBranch: r.DefaultBranch}, ref,
		p != nil && p.Kind == "agent", rules.RequiredLinearHistory)
	if len(blocking) == 0 && len(evaluated) == 0 {
		return nil
	}
	why := ""
	switch method {
	case string(api.MergeMethodMerge):
		why = "a merge commit"
	case string(api.MergeMethodFastForward):
		if from == to {
			return nil
		}
		if from == emptyTree {
			why = "a history nothing is measured against"
			break
		}
		view, _, err := s.git.CompareView(ctx, in, from, to, false, false)
		if err != nil {
			return gitError(err)
		}
		for _, c := range view.Commits {
			if len(c.ParentIds) > 1 {
				why = "merge commit " + c.Id[:min(12, len(c.Id))]
				break
			}
		}
		if why == "" && view.CommitsTruncated {
			why = "more commits than can be checked"
		}
	}
	if why == "" {
		return nil
	}
	for _, h := range evaluated {
		if err := s.record(ctx, AuditRecord{Event: "ruleset.evaluated", Operation: operation, Resource: "repo:" + r.ID,
			Detail: map[string]any{"ruleset": h.RulesetID, "op": "merge", "ref": ref, "rule": h.Rule, "method": method}}, ""); err != nil {
			return internalError(err)
		}
	}
	if len(blocking) == 0 {
		return nil
	}
	msgs := make([]string, len(blocking))
	for i, h := range blocking {
		msgs[i] = h.Message()
	}
	return problem(http.StatusForbidden, "ruleset_violation", strings.Join(msgs, "; ")+": this would bring "+why+
		"; merge by squash or rebase.")
}
