package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/codeowners"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Required reviews: the pull_request rule (internal/rules) on a pull
// request's base. Each rule that applies is checked on its own, so a
// blocker names its ruleset: approvals (from those who may merge, not the
// author; with dismiss_stale only of the head as it is), no request for
// changes outstanding, a code owner's approval of each owned file
// (CODEOWNERS on the base), and every thread resolved.

// codeOwnersAt is the CODEOWNERS file on commit, or none.
func (s *Server) codeOwnersAt(ctx context.Context, sc scope, commit string) (codeowners.File, bool, error) {
	return s.codeOwnersIn(ctx, sc.repo.key(), commit)
}

// codeOwnersText is the CODEOWNERS file a commit has, if any, as read.
type codeOwnersText struct {
	Found   bool   `json:"found"`
	Content string `json:"content"`
}

// codeOwnersKind is a commit's CODEOWNERS file, which takes up to three
// reads to find; parsing it again is cheap.
var codeOwnersKind = cache.JSON[codeOwnersText]("codeowners", 1, 24*time.Hour)

// codeOwnersIn is codeOwnersAt for any repo.
func (s *Server) codeOwnersIn(ctx context.Context, key RepoKey, commit string) (codeowners.File, bool, error) {
	find := func(ctx context.Context) (codeOwnersText, error) { return s.findCodeOwners(ctx, key, commit) }
	var t codeOwnersText
	var err error
	if commitID.MatchString(commit) {
		t, err = cache.Get(ctx, s.results, codeOwnersKind, fmt.Sprintf("%d:%s", key.GitdbID, commit), find)
	} else {
		t, err = find(ctx)
	}
	if err != nil || !t.Found {
		return codeowners.File{}, false, err
	}
	return codeowners.Parse(t.Content), true, nil
}

// findCodeOwners reads the first CODEOWNERS file commit has.
func (s *Server) findCodeOwners(ctx context.Context, key RepoKey, commit string) (codeOwnersText, error) {
	for _, path := range codeowners.Files {
		b, _, err := s.git.BlobView(ctx, key, commit, path)
		var p *Problem
		if errors.As(err, &p) && p.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return codeOwnersText{}, gitError(err)
		}
		if b.File.Binary || b.File.Encoding != "utf-8" && b.File.Encoding != "" {
			continue
		}
		return codeOwnersText{Found: true, Content: b.File.Content}, nil
	}
	return codeOwnersText{}, nil
}

// ownerSet resolves owners (logins, and org/team) to principals: a team
// of the repo's org counts its members and those of the teams below it.
func (s *Server) ownerSet(ctx context.Context, sc scope, owners []string, logins map[string]uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, o := range owners {
		org, slug, isTeam := strings.Cut(o, "/")
		if !isTeam {
			if id, ok := logins[o]; ok {
				out[id] = true
			}
			continue
		}
		if !strings.EqualFold(org, sc.repo.Owner) {
			continue
		}
		tid, err := q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: sc.rid, Slug: slug})
		if err != nil {
			return nil, internalError(err)
		}
		if tid == "" {
			continue // no such team: it owns nothing
		}
		ms, err := q(ctx).RepoTeamMembers(ctx, db.RepoTeamMembersParams{RepoID: sc.rid, TeamID: uuid.MustParse(tid)})
		if err != nil {
			return nil, internalError(err)
		}
		for _, m := range ms {
			out[m] = true
		}
	}
	return out, nil
}

// mergeBlockers are what the base's pull_request rules still need.
// reviewsOf are a pull request's reviews, which of their authors may
// merge, and who they are.
func (s *Server) reviewsOf(ctx context.Context, sc scope, i db.Issue) ([]db.PullReview, map[uuid.UUID]bool, map[uuid.UUID]api.PrincipalRef, error) {
	reviews, err := q(ctx).ListPullReviews(ctx, i.ID)
	if err != nil {
		return nil, nil, nil, internalError(err)
	}
	who := idSet{}
	for _, r := range reviews {
		who.add(r.AuthorID)
	}
	ids := who.list()
	mergers := map[uuid.UUID]bool{}
	if len(ids) > 0 {
		ms, err := q(ctx).PrincipalsWithRepoPerm(ctx, db.PrincipalsWithRepoPermParams{RepoID: sc.rid, Ids: ids, Perm: "repo.pulls.merge"})
		if err != nil {
			return nil, nil, nil, internalError(err)
		}
		for _, m := range ms {
			mergers[m] = true
		}
	}
	by, err := refs(ctx, ids)
	if err != nil {
		return nil, nil, nil, internalError(err)
	}
	return reviews, mergers, by, nil
}

// countApprovals are the approvals that count for merging at head: each
// reviewer's latest, from those who may merge, not the author, and (with
// dismissStale) of head itself. asked are those whose latest requested
// changes. An imported review never counts, even once its author is mapped
// to someone who may merge: nobody gave it here.
func countApprovals(i db.Issue, reviews []db.PullReview, mergers map[uuid.UUID]bool, by map[uuid.UUID]api.PrincipalRef,
	head string, dismissStale bool) (map[uuid.UUID]bool, []string) {
	author := func(id uuid.UUID) bool {
		return (i.AuthorID != nil && *i.AuthorID == id) || (i.OnBehalfOf != nil && *i.OnBehalfOf == id)
	}
	latest := map[uuid.UUID]db.PullReview{}
	for _, r := range reviews {
		if r.AuthorID == nil || r.Imported || r.DismissedAt != nil || r.State == "commented" || author(*r.AuthorID) || !mergers[*r.AuthorID] {
			continue
		}
		latest[*r.AuthorID] = r
	}
	approvers := map[uuid.UUID]bool{}
	var asked []string
	for id, r := range latest {
		switch {
		case r.State == "changes_requested":
			asked = append(asked, by[id].Login)
		case !dismissStale || r.CommitSha == head:
			approvers[id] = true
		}
	}
	return approvers, asked
}

// approvers are the approvals that count at head (countApprovals).
func (s *Server) approvers(ctx context.Context, sc scope, i db.Issue, head string, dismissStale bool) (map[uuid.UUID]bool, []string, error) {
	reviews, mergers, by, err := s.reviewsOf(ctx, sc, i)
	if err != nil {
		return nil, nil, err
	}
	a, asked := countApprovals(i, reviews, mergers, by, head, dismissStale)
	return a, asked, nil
}

func (s *Server) mergeBlockers(ctx context.Context, sc scope, i db.Issue, p db.Pull, head, base string, behind int, changes []api.FileStat) ([]api.MergeBlocker, error) {
	files := make([]string, len(changes))
	for n, f := range changes {
		files[n] = f.Path
	}
	rows, err := q(ctx).RepoRulesets(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	sets, rrepo := repoRulesets(rows), rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}
	prs := rules.PullRequests(sets, rrepo, fullRef(p.BaseRef))
	required := rules.RequiredFor(sets, rrepo, fullRef(p.BaseRef))
	tierRules := rules.TierRules(sets, rrepo, fullRef(p.BaseRef))
	// The repo's approval rules (approval_rules.go), on top of the rulesets.
	states, err := s.approvalRuleStates(ctx, sc, i, p.BaseRef, head, changes, dismissesStale(prs))
	if err != nil {
		return nil, err
	}
	named := approvalRuleBlockers(states)
	licenceRules := rules.LicenceRules(sets, rrepo, fullRef(p.BaseRef))
	evidenceRules := rules.EvidenceRules(sets, rrepo, fullRef(p.BaseRef))
	if len(prs) == 0 && len(required) == 0 && len(tierRules) == 0 && len(licenceRules) == 0 && len(evidenceRules) == 0 {
		return append([]api.MergeBlocker{}, named...), nil
	}
	wbs, err := requiredBlockers(ctx, sc, head, required)
	if err != nil {
		return nil, err
	}
	reviews, mergers, by, err := s.reviewsOf(ctx, sc, i)
	if err != nil {
		return nil, err
	}
	logins := map[string]uuid.UUID{}
	for id, r := range by {
		logins[strings.ToLower(r.Login)] = id
	}
	// Who pushed the head, for require_last_push_approval.
	var lastPushers map[uuid.UUID]bool
	if slices.ContainsFunc(prs, func(r rules.PRRule) bool { return r.Checks == nil && r.Params.LastPush }) ||
		(len(tierRules) > 0 && barsLastPusher(prs)) {
		if lastPushers, err = lastPushersOf(ctx, i, head); err != nil {
			return nil, err
		}
	}
	var owners *codeowners.File
	var statuses *checkStates // the head's
	out := []api.MergeBlocker{}
	for _, pr := range prs {
		add := func(kind api.MergeBlockerKind, msg string) {
			out = append(out, api.MergeBlocker{Kind: kind, Message: msg, Ruleset: pr.Ruleset, RulesetId: uuid.MustParse(pr.RulesetID),
				Evaluate: pr.Evaluate, Bypassed: pr.Bypassed})
		}
		if pr.Checks != nil {
			if statuses == nil {
				rows, err := q(ctx).LatestCommitStatusesBySource(ctx, db.LatestCommitStatusesBySourceParams{RepoID: sc.rid, Sha: head})
				if err != nil {
					return nil, internalError(err)
				}
				statuses = newCheckStates()
				for _, r := range rows {
					statuses.add(r.Context, r.Source, r.State, r.Seq)
				}
			}
			if missing := missingChecks(pr.Checks, statuses); len(missing) > 0 {
				add(api.BlockerStatusChecks, "Required checks: "+strings.Join(missing, "; ")+".")
			}
			if pr.Checks.Strict && behind > 0 {
				add(api.BlockerBehind, fmt.Sprintf("The head is %d commit(s) behind the base: update the branch.", behind))
			}
			continue
		}
		approvers, asked := countApprovals(i, reviews, mergers, by, head, pr.Params.DismissStale)
		var note string // whose approval require_last_push_approval left out
		if pr.Params.LastPush {
			var left []string
			approvers, left = withoutPushers(approvers, lastPushers, by)
			note = lastPushNote(left)
		}
		if n := len(approvers); n < pr.Params.RequiredApprovals {
			add(api.BlockerApprovals, fmt.Sprintf("%d of %d required approvals.", n, pr.Params.RequiredApprovals)+note)
		}
		if len(asked) > 0 {
			slices.Sort(asked)
			add(api.BlockerChangesRequested, strings.Join(asked, ", ")+" requested changes.")
		}
		if pr.Params.CodeOwners {
			if owners == nil {
				f, _, err := s.codeOwnersAt(ctx, sc, base)
				if err != nil {
					return nil, err
				}
				owners = &f
			}
			var pending []string
			for _, path := range files {
				o := owners.Owners(path)
				if len(o) == 0 {
					continue
				}
				set, err := s.ownerSet(ctx, sc, o, logins)
				if err != nil {
					return nil, err
				}
				ok := false
				for id := range approvers {
					if set[id] {
						ok = true
						break
					}
				}
				if !ok {
					pending = append(pending, path+" (@"+strings.Join(o, ", @")+")")
				}
			}
			if len(pending) > 0 {
				if len(pending) > 5 {
					pending = append(pending[:5], fmt.Sprintf("and %d more", len(pending)-5))
				}
				add(api.BlockerCodeOwners, "Needs a code owner's approval: "+strings.Join(pending, "; ")+"."+note)
			}
		}
		if pr.Params.Threads {
			n, err := q(ctx).UnresolvedThreads(ctx, i.ID)
			if err != nil {
				return nil, internalError(err)
			}
			if n > 0 {
				add(api.BlockerThreads, fmt.Sprintf("%d unresolved conversation(s).", n))
			}
		}
	}
	if len(tierRules) > 0 {
		t := tierTarget{graph: graphRepo(ctx, sc.repo), sets: sets, repo: rrepo, baseRef: p.BaseRef, baseSha: base, headSha: head,
			files: changes}
		if !p.CrossRepo {
			t.headRef = p.HeadRef
		}
		tier, err := s.reviewTier(ctx, t)
		if err != nil {
			return nil, err
		}
		approvers, _ := countApprovals(i, reviews, mergers, by, head, dismissesStale(prs))
		note := ""
		if barsLastPusher(prs) {
			var left []string
			approvers, left = withoutPushers(approvers, lastPushers, by)
			note = lastPushNote(left)
		}
		for _, r := range tierRules {
			if need := r.Params.Approvals.For(string(tier.Tier)); len(approvers) < need {
				out = append(out, api.MergeBlocker{Kind: api.BlockerReviewTier, Ruleset: r.Ruleset, RulesetId: uuid.MustParse(r.RulesetID),
					Evaluate: r.Evaluate, Bypassed: r.Bypassed,
					Message: fmt.Sprintf("Review tier %s: %d of %d required approvals.", tier.Tier, len(approvers), need) + note})
			}
		}
	}
	if len(licenceRules) > 0 {
		lbs, err := s.licenceBlockers(ctx, sc, p, head, sets, licenceRules)
		if err != nil {
			return nil, err
		}
		out = append(out, lbs...)
	}
	if len(evidenceRules) > 0 {
		ebs, err := s.evidenceBlockers(ctx, sc, i, head, evidenceRules)
		if err != nil {
			return nil, err
		}
		out = append(out, ebs...)
	}
	return append(append(out, wbs...), named...), nil
}

// requiredBlockers are the required workflows whose runs at head haven't
// succeeded. Their runs, not statuses, decide: a workflow of the repo's
// own could post the same status context.
func requiredBlockers(ctx context.Context, sc scope, head string, required []rules.Required) ([]api.MergeBlocker, error) {
	if len(required) == 0 {
		return nil, nil
	}
	var keys []string
	for _, r := range required {
		keys = append(keys, r.Key())
	}
	rows, err := q(ctx).ActionsRequiredState(ctx, db.ActionsRequiredStateParams{Repo: sc.rid, Sha: head, Workflows: keys})
	if err != nil {
		return nil, internalError(err)
	}
	state := map[string]string{}
	for _, r := range rows {
		state[r.Workflow] = r.Status
	}
	var out []api.MergeBlocker
	for _, r := range required {
		st, ok := state[r.Key()]
		if st == "success" || st == "skipped" {
			continue
		}
		msg := "Required workflow " + r.Key() + ": "
		switch {
		case !ok:
			msg += "hasn't run on the head."
		case st == "waiting":
			msg += "waiting for approval."
		case st == "queued" || st == "running":
			msg += st + "."
		default:
			msg += "it ended " + st + "."
		}
		out = append(out, api.MergeBlocker{Kind: api.BlockerStatusChecks, Message: msg, Ruleset: r.Ruleset,
			RulesetId: uuid.MustParse(r.RulesetID), Evaluate: r.Evaluate, Bypassed: r.Bypassed})
	}
	return out, nil
}

// blocking are the blockers that stop the caller.
func blocking(bs []api.MergeBlocker) []api.MergeBlocker {
	var out []api.MergeBlocker
	for _, b := range bs {
		if !b.Evaluate && !b.Bypassed {
			out = append(out, b)
		}
	}
	return out
}

// requestOwners asks the code owners of a pull request's files for their
// reviews: users who can read it and didn't write it, and teams of the
// repo's org. Each CODEOWNERS entry is asked once a pull request
// (pull_owner_requests), so marking it ready again doesn't ask someone who
// withdrew. A draft asks nobody; marking it ready does. What it asked.
func (s *Server) requestOwners(ctx context.Context, sc scope, i db.Issue, base string, files []string) ([]db.RequestRuleReviewsRow, error) {
	f, ok, err := s.codeOwnersAt(ctx, sc, base)
	if err != nil || !ok {
		return nil, err
	}
	var asked []db.RequestRuleReviewsRow
	seen := map[string]bool{}
	once := func(o string) (bool, error) {
		n, err := q(ctx).AskOwnerOnce(ctx, db.AskOwnerOnceParams{IssueID: i.ID, Owner: strings.ToLower(o), At: s.now()})
		if err != nil {
			return false, internalError(err)
		}
		return n > 0, nil
	}
	for _, path := range files {
		for _, o := range f.Owners(path) {
			if seen[o] {
				continue
			}
			seen[o] = true
			if org, slug, isTeam := strings.Cut(o, "/"); isTeam {
				if !strings.EqualFold(org, sc.repo.Owner) {
					continue
				}
				if tid, err := q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: sc.rid, Slug: slug}); err != nil {
					return nil, internalError(err)
				} else if tid == "" {
					continue
				}
				if first, err := once(o); err != nil || !first {
					if err != nil {
						return nil, err
					}
					continue
				}
				made, err := s.requestTeam(ctx, sc, i, slug, map[string]any{"code_owner": true})
				if err != nil {
					return nil, err
				}
				if made {
					asked = append(asked, db.RequestRuleReviewsRow{Team: slug})
				}
				continue
			}
			id, err := q(ctx).PullReviewer(ctx, db.PullReviewerParams{RepoID: sc.rid, Login: o})
			if err != nil {
				return nil, internalError(err)
			}
			if id == "" {
				continue
			}
			pid := uuid.MustParse(id)
			if (i.AuthorID != nil && *i.AuthorID == pid) || (i.OnBehalfOf != nil && *i.OnBehalfOf == pid) {
				continue
			}
			if first, err := once(o); err != nil || !first {
				if err != nil {
					return nil, err
				}
				continue
			}
			actor, _ := sc.actor()
			n, err := q(ctx).RequestReview(ctx, db.RequestReviewParams{IssueID: i.ID, PrincipalID: pid, RequestedBy: actor, At: s.now()})
			if err != nil {
				return nil, internalError(err)
			}
			if n > 0 {
				if err := s.timeline(ctx, sc, i.ID, "review_requested", map[string]any{"reviewer": o, "code_owner": true}); err != nil {
					return nil, internalError(err)
				}
				asked = append(asked, db.RequestRuleReviewsRow{Login: o})
			}
		}
	}
	return asked, nil
}
