package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Named approval rules (docs/design/approval-rules.md, 00280, 00471): a
// rule names the people and teams whose approval counts for it and how
// many it needs, for the base branches and changed paths it lists. A rule
// is a repo's own, or its org's, which the org's repos it targets inherit
// (by name pattern and custom property, as org rulesets). A pull request
// merges only once every rule that applies has its approvals, on top of
// what its base's rulesets need. A rule may bar approvals from those who
// pushed to the pull request (pusher_approvals). It has no bypass actors:
// an emergency override is the only way past one.

// approvalRuleMaxPaths are the most matched paths a rule's state lists.
const approvalRuleMaxPaths = 20

// approvalRulesAPI are rows as the API has them, with their approvers.
// org is the org whose teams the rules name: the repo's, or the rules'.
func (s *Server) approvalRulesAPI(ctx context.Context, org uuid.UUID, orgLogin string, rows []db.ApprovalRule) ([]api.ApprovalRule, error) {
	out := make([]api.ApprovalRule, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	who, err := s.ruleApprovers(ctx, org, rows)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		a := who[r.ID]
		x := api.ApprovalRule{Id: r.ID, Name: r.Name, Level: api.ApprovalRuleRepo, RequiredApprovals: int(r.Required),
			Branches: nonNil(r.Branches), Paths: nonNil(r.Paths), PusherApprovals: api.PusherApprovals(r.PusherApprovals),
			Users: a.users, Teams: a.teams, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
		if r.OrgID != nil {
			x.Level, x.Source = api.ApprovalRuleOrg, orgLogin
			if len(r.RepoInclude) > 0 {
				x.RepositoryName = api.PatternCondition{Include: r.RepoInclude, Exclude: r.RepoExclude}
			}
			var pi, pe []api.PropertyTarget
			_ = json.Unmarshal(r.PropInclude, &pi)
			_ = json.Unmarshal(r.PropExclude, &pe)
			if len(pi) > 0 || len(pe) > 0 {
				x.RepositoryProperty = api.PropertyCondition{Include: pi, Exclude: pe}
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// ruleWho are a rule's approvers: its people and teams, for the API, and
// their ids.
type ruleWho struct {
	users   []api.PrincipalRef
	teams   []api.PullTeamRef
	userIDs []uuid.UUID
	teamIDs []uuid.UUID
}

// ruleApprovers are the approvers of rows, by rule. A person or team that
// has gone (deleted, or a team no longer of the org) is left out.
func (s *Server) ruleApprovers(ctx context.Context, org uuid.UUID, rows []db.ApprovalRule) (map[uuid.UUID]*ruleWho, error) {
	ids := make([]uuid.UUID, len(rows))
	out := map[uuid.UUID]*ruleWho{}
	for n, r := range rows {
		ids[n] = r.ID
		out[r.ID] = &ruleWho{users: []api.PrincipalRef{}, teams: []api.PullTeamRef{}}
	}
	as, err := q(ctx).ApprovalRuleApprovers(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	people, teams := idSet{}, idSet{}
	for _, a := range as {
		people.add(a.PrincipalID)
		teams.add(a.TeamID)
	}
	by, err := refs(ctx, people.list())
	if err != nil {
		return nil, internalError(err)
	}
	trefs := map[uuid.UUID]api.PullTeamRef{}
	if tl := teams.list(); len(tl) > 0 {
		rows, err := q(ctx).OrgTeamRefs(ctx, db.OrgTeamRefsParams{OrgID: org, Ids: tl})
		if err != nil {
			return nil, internalError(err)
		}
		for _, t := range rows {
			trefs[t.ID] = api.PullTeamRef{Slug: t.Slug, Name: t.Name}
		}
	}
	for _, a := range as {
		w := out[a.RuleID]
		switch {
		case a.PrincipalID != nil:
			if ref, ok := by[*a.PrincipalID]; ok && ref.Login != "ghost" {
				w.users, w.userIDs = append(w.users, ref), append(w.userIDs, *a.PrincipalID)
			}
		case a.TeamID != nil:
			if ref, ok := trefs[*a.TeamID]; ok {
				w.teams, w.teamIDs = append(w.teams, ref), append(w.teamIDs, *a.TeamID)
			}
		}
	}
	for _, w := range out {
		slices.SortFunc(w.users, func(a, b api.PrincipalRef) int {
			return strings.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
		})
		slices.SortFunc(w.teams, func(a, b api.PullTeamRef) int { return strings.Compare(a.Slug, b.Slug) })
	}
	return out, nil
}

// ruleTarget is what a rule applies to: base branches and changed paths,
// and for an org's rule, the repos by name (its property condition is
// matched by the store).
type ruleTarget struct {
	org                      bool
	branches, paths          []string
	repoInclude, repoExclude []string
}

func targetOf(r db.ApprovalRule) ruleTarget {
	return ruleTarget{org: r.OrgID != nil, branches: r.Branches, paths: r.Paths, repoInclude: r.RepoInclude, repoExclude: r.RepoExclude}
}

// ruleset is the target as a ruleset's conditions, for rules.Applies.
func (t ruleTarget) ruleset() rules.Ruleset {
	inc := t.branches
	if len(inc) == 0 {
		inc = []string{"~ALL"}
	}
	rs := rules.Ruleset{Level: "repo", Target: "branch", RefInclude: inc}
	if t.org {
		rs.Level, rs.RepoInclude, rs.RepoExclude = "org", t.repoInclude, t.repoExclude
		if len(rs.RepoInclude) == 0 {
			rs.RepoInclude = []string{"~ALL"}
		}
	}
	return rs
}

// forRepo says an org's rule targets repo by name (a repo's own always
// does).
func (t ruleTarget) forRepo(repo rules.Repo) bool {
	rs := t.ruleset()
	rs.RefInclude, rs.RefExclude = []string{"~ALL"}, nil
	return rules.Applies(rs, repo, "refs/heads/x")
}

// applies says whether the rule applies to a merge into baseRef of the
// changed paths, and which of them its paths match.
func (t ruleTarget) applies(repo rules.Repo, baseRef string, changed []string) (bool, []string) {
	if !rules.Applies(t.ruleset(), repo, fullRef(baseRef)) {
		return false, nil
	}
	if len(t.paths) == 0 {
		return true, []string{}
	}
	matched := []string{}
	for _, f := range changed {
		for _, g := range t.paths {
			if rules.Match(g, f) {
				matched = append(matched, f)
				break
			}
		}
	}
	return len(matched) > 0, matched
}

// changedPaths are the paths a comparison touches, a rename's old one too.
func changedPaths(changes []api.FileStat) []string {
	var out []string
	for _, f := range changes {
		out = append(out, f.Path)
		if f.OldPath != "" && f.OldPath != f.Path {
			out = append(out, f.OldPath)
		}
	}
	return out
}

// dismissesStale says an active pull_request rule of prs counts only
// approvals of the head.
func dismissesStale(prs []rules.PRRule) bool {
	for _, r := range prs {
		if r.Checks == nil && !r.Evaluate && r.Params.DismissStale {
			return true
		}
	}
	return false
}

// barsLastPusher says an active pull_request rule on the base leaves out
// the approval of whoever pushed the head (require_last_push_approval).
// Like dismissesStale, any one is enough for what the rules count
// together, such as review tiers.
func barsLastPusher(prs []rules.PRRule) bool {
	return slices.ContainsFunc(prs, func(r rules.PRRule) bool { return r.Checks == nil && !r.Evaluate && r.Params.LastPush })
}

// lastPushersOf are who pushed head to i (pull_pushes, as pushersOf): the
// pusher, and the human an agent pusher acts for.
func lastPushersOf(ctx context.Context, i db.Issue, head string) (map[uuid.UUID]bool, error) {
	pushes, err := q(ctx).PullPushes(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	_, last := pushersOf(pushes, head)
	return last, nil
}

// withoutPushers are approvers less those barred, and the logins (from by)
// of the approvers it left out, sorted.
func withoutPushers(approvers, barred map[uuid.UUID]bool, by map[uuid.UUID]api.PrincipalRef) (map[uuid.UUID]bool, []string) {
	out := map[uuid.UUID]bool{}
	var left []string
	for id := range approvers {
		if barred[id] {
			left = append(left, by[id].Login)
			continue
		}
		out[id] = true
	}
	slices.Sort(left)
	return out, left
}

// lastPushNote says whose approval a pull_request rule didn't count.
func lastPushNote(left []string) string {
	if len(left) == 0 {
		return ""
	}
	return " Not counting @" + strings.Join(left, ", @") + "'s approval: the rule needs someone other than whoever made the most recent push."
}

// overridden says the caller holds an emergency override on the repo.
func overridden(ctx context.Context, sc scope) (bool, error) {
	if sc.p == nil || sc.p.Kind != "user" {
		return false, nil
	}
	id, err := q(ctx).MyOverride(ctx, sc.rid)
	if err != nil {
		return false, internalError(err)
	}
	return id != uuid.Nil, nil
}

func (sc scope) rulesRepo() rules.Repo {
	return rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}
}

func (sc scope) orgID() uuid.UUID { return uuid.MustParse(sc.repo.OrgID) }

// repoApprovalRules are the repo's own rules and those it inherits from
// its org (by property, which the store matches, and by name).
func repoApprovalRules(ctx context.Context, sc scope) (own, inherited []db.ApprovalRule, err error) {
	if own, err = q(ctx).RepoApprovalRules(ctx, sc.rid); err != nil {
		return nil, nil, internalError(err)
	}
	orgs, err := q(ctx).RepoOrgApprovalRules(ctx, sc.rid)
	if err != nil {
		return nil, nil, internalError(err)
	}
	for _, r := range orgs {
		if targetOf(r).forRepo(sc.rulesRepo()) {
			inherited = append(inherited, r)
		}
	}
	return own, inherited, nil
}

// applyingRules are the rules (the repo's, then its org's) that apply to
// merging into baseRef the changes, with the paths that brought each in.
func applyingRules(ctx context.Context, sc scope, baseRef string, changes []api.FileStat) ([]db.ApprovalRule, map[uuid.UUID][]string, error) {
	own, inherited, err := repoApprovalRules(ctx, sc)
	if err != nil {
		return nil, nil, err
	}
	changed := changedPaths(changes)
	var applied []db.ApprovalRule
	matched := map[uuid.UUID][]string{}
	for _, r := range append(own, inherited...) {
		if ok, m := targetOf(r).applies(sc.rulesRepo(), baseRef, changed); ok {
			applied = append(applied, r)
			matched[r.ID] = m[:min(len(m), approvalRuleMaxPaths)]
		}
	}
	return applied, matched, nil
}

// pushersOf are who pushed to a pull request (pull_pushes): everyone, and
// whoever pushed head. An agent's push counts as the human's it acts for
// too.
func pushersOf(pushes []db.PullPush, head string) (all, last map[uuid.UUID]bool) {
	all, last = map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, p := range pushes {
		for _, id := range []*uuid.UUID{p.PusherID, p.OnBehalfOf} {
			if id == nil {
				continue
			}
			all[*id] = true
			if p.AfterSha == head {
				last[*id] = true
			}
		}
	}
	return all, last
}

// approvalRuleStates are the rules that apply to merging i into baseRef
// at head, and the approvals that count for each: each approver's latest
// review, from those who may still review, not the author's, not a
// pusher's the rule bars, and with dismissStale of head itself.
func (s *Server) approvalRuleStates(ctx context.Context, sc scope, i db.Issue, baseRef, head string, changes []api.FileStat,
	dismissStale bool) ([]api.PullApprovalRule, error) {
	out := []api.PullApprovalRule{}
	applied, matched, err := applyingRules(ctx, sc, baseRef, changes)
	if err != nil || len(applied) == 0 {
		return out, err
	}
	who, err := s.ruleApprovers(ctx, sc.orgID(), applied)
	if err != nil {
		return nil, err
	}
	reviews, err := q(ctx).ListPullReviews(ctx, i.ID)
	if err != nil {
		return nil, internalError(err)
	}
	reviewers := idSet{}
	for _, r := range reviews {
		reviewers.add(r.AuthorID)
	}
	may := map[uuid.UUID]bool{}
	if ids := reviewers.list(); len(ids) > 0 {
		ms, err := q(ctx).PrincipalsWithRepoPerm(ctx, db.PrincipalsWithRepoPermParams{RepoID: sc.rid, Ids: ids, Perm: "repo.pulls.create"})
		if err != nil {
			return nil, internalError(err)
		}
		for _, m := range ms {
			may[m] = true
		}
	}
	approvers, _ := countApprovals(i, reviews, may, nil, head, dismissStale)
	var allPushers, lastPushers map[uuid.UUID]bool
	if slices.ContainsFunc(applied, func(r db.ApprovalRule) bool { return r.PusherApprovals != string(api.PushersCount) }) {
		pushes, err := q(ctx).PullPushes(ctx, i.ID)
		if err != nil {
			return nil, internalError(err)
		}
		allPushers, lastPushers = pushersOf(pushes, head)
	}
	people := idSet{}
	for id := range approvers {
		people.add(&id)
	}
	for id := range allPushers {
		people.add(&id)
	}
	by, err := refs(ctx, people.list())
	if err != nil {
		return nil, internalError(err)
	}
	bypassed, err := overridden(ctx, sc)
	if err != nil {
		return nil, err
	}
	members := map[uuid.UUID][]uuid.UUID{}
	byLogin := func(a, b api.PrincipalRef) int { return strings.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login)) }
	for _, r := range applied {
		w := who[r.ID]
		eligible := map[uuid.UUID]bool{}
		for _, id := range w.userIDs {
			eligible[id] = true
		}
		for _, tid := range w.teamIDs {
			ms, ok := members[tid]
			if !ok {
				if ms, err = q(ctx).RepoTeamMembers(ctx, db.RepoTeamMembersParams{RepoID: sc.rid, TeamID: tid}); err != nil {
					return nil, internalError(err)
				}
				members[tid] = ms
			}
			for _, m := range ms {
				eligible[m] = true
			}
		}
		var barred map[uuid.UUID]bool
		switch api.PusherApprovals(r.PusherApprovals) {
		case api.PushersExceptLast:
			barred = lastPushers
		case api.PushersExceptAll:
			barred = allPushers
		}
		excluded := []api.PrincipalRef{}
		for id := range barred {
			if eligible[id] {
				excluded = append(excluded, refOf(by, &id))
			}
		}
		got := []api.PrincipalRef{}
		for id := range approvers {
			if eligible[id] && !barred[id] {
				got = append(got, refOf(by, &id))
			}
		}
		slices.SortFunc(got, byLogin)
		slices.SortFunc(excluded, byLogin)
		level := api.ApprovalRuleRepo
		if r.OrgID != nil {
			level = api.ApprovalRuleOrg
		}
		out = append(out, api.PullApprovalRule{Id: r.ID, Name: r.Name, Level: level, RequiredApprovals: int(r.Required), Approvals: len(got),
			ApprovedBy: got, Satisfied: len(got) >= int(r.Required), Bypassed: bypassed, Users: w.users, Teams: w.teams,
			MatchedPaths: matched[r.ID], PusherApprovals: api.PusherApprovals(r.PusherApprovals), PushersExcluded: excluded})
	}
	return out, nil
}

// approvalRuleBlockers are the merge blockers of the rules not satisfied.
func approvalRuleBlockers(states []api.PullApprovalRule) []api.MergeBlocker {
	var out []api.MergeBlocker
	for _, r := range states {
		if r.Satisfied {
			continue
		}
		var from []string
		for _, u := range r.Users {
			from = append(from, "@"+u.Login)
		}
		for _, t := range r.Teams {
			from = append(from, t.Name+" (team)")
		}
		name := r.Name
		if r.Level == api.ApprovalRuleOrg {
			name += " (org)"
		}
		msg := fmt.Sprintf("Approval rule %s: %d of %d required approvals", name, r.Approvals, r.RequiredApprovals)
		if len(from) > 0 {
			if len(from) > 5 {
				from = append(from[:5], fmt.Sprintf("and %d more", len(from)-5))
			}
			msg += " from " + strings.Join(from, ", ")
		} else {
			msg += "; it names no approvers who can give one"
		}
		switch r.PusherApprovals {
		case api.PushersExceptLast:
			msg += ", not counting whoever pushed the head"
		case api.PushersExceptAll:
			msg += ", not counting anyone who pushed to it"
		}
		out = append(out, api.MergeBlocker{Kind: api.BlockerApprovalRule, Message: msg + ".", Ruleset: r.Name, RulesetId: r.Id,
			Bypassed: r.Bypassed})
	}
	return out
}

// blockerSource is what a blocker comes from, as the caller is told it.
func blockerSource(b api.MergeBlocker) string {
	if b.Kind == api.BlockerApprovalRule {
		return "approval rule " + b.Ruleset
	}
	return "ruleset " + b.Ruleset
}

// GetPullApprovalRules is the getPullApprovalRules operation.
func (s *Server) GetPullApprovalRules(ctx context.Context, req api.GetPullApprovalRulesRequestObject) (api.GetPullApprovalRulesResponseObject, error) {
	sc := s.issueScope(ctx)
	if !sc.has("repo.pulls.read") {
		return nil, noPull(req.Number)
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	out := api.PullApprovalRuleList{Items: []api.PullApprovalRule{}}
	if i.State != "open" || p.MergedAt != nil {
		return api.GetPullApprovalRules200JSONResponse(out), nil
	}
	head, base, err := s.tips(ctx, sc, i, p)
	if err != nil {
		return nil, err
	}
	var changes []api.FileStat
	if head != "" && base != "" {
		view, _, err := s.git.CompareView(ctx, sc.repo.key(), base, head, true, false)
		if err != nil {
			return nil, gitError(err)
		}
		changes = view.Files
	}
	sets, err := q(ctx).RepoRulesets(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	prs := rules.PullRequests(repoRulesets(sets), sc.rulesRepo(), fullRef(p.BaseRef))
	if out.Items, err = s.approvalRuleStates(ctx, sc, i, p.BaseRef, head, changes, dismissesStale(prs)); err != nil {
		return nil, err
	}
	return api.GetPullApprovalRules200JSONResponse(out), nil
}

// --- managing them ---

const noApprovalRule = "The repository has no such approval rule."

// approvalRuleInput is a rule's fields, checked.
type approvalRuleInput struct {
	name                     string
	required                 int
	branches, paths          []string
	pushers                  string
	repoInclude, repoExclude []string
	propInclude, propExclude []api.PropertyTarget
}

func checkApprovalRule(in approvalRuleInput) error {
	if strings.TrimSpace(in.name) != in.name || in.name == "" {
		return invalid("name", "1 to 100 characters, not starting or ending with a space")
	}
	if in.required < 0 || in.required > 20 {
		return invalid("required_approvals", "0 to 20")
	}
	for _, b := range in.branches {
		if !rules.ValidPattern(b) {
			return invalid("branches", "branch patterns: ~DEFAULT_BRANCH, ~ALL, or a name or glob without ~")
		}
	}
	for _, p := range in.paths {
		if strings.Contains(p, "~") || strings.HasPrefix(p, "/") {
			return invalid("paths", "globs relative to the repository's root, without ~")
		}
	}
	switch api.PusherApprovals(in.pushers) {
	case api.PushersCount, api.PushersExceptLast, api.PushersExceptAll:
	default:
		return invalid("pusher_approvals", "count, except_last_pusher or except_pushers")
	}
	for _, p := range append(slices.Clone(in.repoInclude), in.repoExclude...) {
		if !rules.ValidPattern(p) || p == "~DEFAULT_BRANCH" {
			return invalid("repository_name", "not a repository pattern: "+p)
		}
	}
	return nil
}

// dedupe drops repeats, ignoring case, keeping the first.
func dedupe(xs []string) []string {
	seen, out := map[string]bool{}, []string{}
	for _, x := range xs {
		if k := strings.ToLower(strings.TrimSpace(x)); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, strings.TrimSpace(x))
		}
	}
	return out
}

// approverResolver finds a rule's approvers: a person by login and a team
// by slug, nil when there is none. who says what they must be.
type approverResolver struct {
	user        func(login string) (*uuid.UUID, error)
	team        func(slug string) (*uuid.UUID, error)
	who, teamOf string
}

func idOrNil(id string, err error) (*uuid.UUID, error) {
	if err != nil {
		return nil, internalError(err)
	}
	if id == "" {
		return nil, nil
	}
	u := uuid.MustParse(id)
	return &u, nil
}

// repoResolver resolves approvers as a review request is: a person who
// may read the repo's pull requests, a team of its org.
func repoResolver(ctx context.Context, sc scope) approverResolver {
	return approverResolver{
		user: func(login string) (*uuid.UUID, error) {
			return idOrNil(q(ctx).PullReviewer(ctx, db.PullReviewerParams{RepoID: sc.rid, Login: login}))
		},
		team: func(slug string) (*uuid.UUID, error) {
			return idOrNil(q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: sc.rid, Slug: slug}))
		},
		who: "someone who can review this repository's pull requests", teamOf: "the repository's org",
	}
}

// orgResolver resolves an org rule's approvers: members of the org, and
// its teams.
func orgResolver(ctx context.Context, org uuid.UUID) approverResolver {
	return approverResolver{
		user: func(login string) (*uuid.UUID, error) {
			return idOrNil(q(ctx).OrgApprover(ctx, db.OrgApproverParams{OrgID: org, Login: login}))
		},
		team: func(slug string) (*uuid.UUID, error) {
			return idOrNil(q(ctx).OrgTeamID(ctx, db.OrgTeamIDParams{OrgID: org, Slug: slug}))
		},
		who: "a member of the org", teamOf: "the org",
	}
}

// setApprovers replaces a rule's people and teams.
func setApprovers(ctx context.Context, res approverResolver, rule uuid.UUID, users, teams []string, clear bool) error {
	var uids, tids []uuid.UUID
	for _, login := range dedupe(users) {
		id, err := res.user(strings.TrimPrefix(login, "@"))
		if err != nil {
			return err
		}
		if id == nil {
			return invalid("users", login+" isn't "+res.who)
		}
		uids = append(uids, *id)
	}
	for _, slug := range dedupe(teams) {
		if _, s, ok := strings.Cut(slug, "/"); ok {
			slug = s // org/team: the org can only be the rule's
		}
		id, err := res.team(slug)
		if err != nil {
			return err
		}
		if id == nil {
			return invalid("teams", slug+" isn't a team of "+res.teamOf)
		}
		tids = append(tids, *id)
	}
	if clear {
		if err := q(ctx).ClearApprovalRuleApprovers(ctx, rule); err != nil {
			return internalError(err)
		}
	}
	for _, id := range slices.Compact(sortedIDs(uids)) {
		if err := q(ctx).AddApprovalRuleUser(ctx, db.AddApprovalRuleUserParams{RuleID: rule, PrincipalID: &id}); err != nil {
			return approverError(err)
		}
	}
	for _, id := range slices.Compact(sortedIDs(tids)) {
		if err := q(ctx).AddApprovalRuleTeam(ctx, db.AddApprovalRuleTeamParams{RuleID: rule, TeamID: &id}); err != nil {
			return approverError(err)
		}
	}
	return nil
}

func sortedIDs(ids []uuid.UUID) []uuid.UUID {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return ids
}

func approverError(err error) error {
	switch {
	case store.IsConstraint(err, "approval_rule_approver"):
		return invalid("users", "approvers are people of the enterprise (of the org, for an org's rule) and teams of the org")
	case store.IsConstraint(err, "approval_rule_approvers_limit"):
		return invalid("users", "at most 50 people and 20 teams")
	}
	return internalError(err)
}

func approvalRuleError(err error, where, name string) error {
	switch {
	case store.IsUniqueViolation(err, "approval_rules_name"), store.IsUniqueViolation(err, "approval_rules_org_name"):
		return problem(http.StatusConflict, "approval_rule_exists", "The "+where+" has an approval rule named "+name+" already.")
	case store.IsConstraint(err, "approval_rules_limit"):
		return problem(http.StatusConflict, "too_many_approval_rules", "A "+where+" has at most 50 approval rules.")
	case store.IsCode(err, "23514"):
		return invalid("name", "1 to 100 characters, and at most 20 branches, 50 paths and 50 repository patterns")
	}
	return internalError(err)
}

func (s *Server) oneApprovalRule(ctx context.Context, org uuid.UUID, orgLogin string, r db.ApprovalRule) (api.ApprovalRule, error) {
	out, err := s.approvalRulesAPI(ctx, org, orgLogin, []db.ApprovalRule{r})
	if err != nil {
		return api.ApprovalRule{}, err
	}
	return out[0], nil
}

func approvalRuleDetail(a api.ApprovalRule) map[string]any {
	d := map[string]any{"approval_rule": a.Id, "name": a.Name, "required_approvals": a.RequiredApprovals, "branches": a.Branches,
		"paths": a.Paths, "users": loginsOf(a.Users), "teams": slugsOf(a.Teams), "pusher_approvals": a.PusherApprovals}
	if a.Level == api.ApprovalRuleOrg {
		d["repository_name"], d["repository_property"] = a.RepositoryName, a.RepositoryProperty
	}
	return d
}

func pushersOr(p *api.PusherApprovals, def string) string {
	if p == nil {
		return def
	}
	return string(*p)
}

// ListRepoApprovalRules is the listRepoApprovalRules operation: the repo's
// own, then those it inherits.
func (s *Server) ListRepoApprovalRules(ctx context.Context, _ api.ListRepoApprovalRulesRequestObject) (api.ListRepoApprovalRulesResponseObject, error) {
	sc := s.issueScope(ctx)
	own, inherited, err := repoApprovalRules(ctx, sc)
	if err != nil {
		return nil, err
	}
	items, err := s.approvalRulesAPI(ctx, sc.orgID(), sc.repo.Owner, append(own, inherited...))
	if err != nil {
		return nil, err
	}
	return api.ListRepoApprovalRules200JSONResponse(api.ApprovalRuleList{Items: items}), nil
}

// repoRule is one of the repo's rules, its own (inherited false) or its
// org's, or 404.
func repoRule(ctx context.Context, sc scope, id uuid.UUID) (db.ApprovalRule, bool, error) {
	r, err := q(ctx).GetApprovalRule(ctx, db.GetApprovalRuleParams{ID: id, RepoID: sc.rid})
	if err == nil {
		return r, false, nil
	}
	if !store.NotFound(err) {
		return db.ApprovalRule{}, false, internalError(err)
	}
	_, inherited, err := repoApprovalRules(ctx, sc)
	if err != nil {
		return db.ApprovalRule{}, false, err
	}
	for _, r := range inherited {
		if r.ID == id {
			return r, true, nil
		}
	}
	return db.ApprovalRule{}, false, problem(http.StatusNotFound, "not_found", noApprovalRule)
}

func inheritedRule(org string) error {
	return problem(http.StatusConflict, "inherited_rule", "The rule is the org's, which the repository inherits: "+org+"'s owners change it.")
}

// GetRepoApprovalRule is the getRepoApprovalRule operation.
func (s *Server) GetRepoApprovalRule(ctx context.Context, req api.GetRepoApprovalRuleRequestObject) (api.GetRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	r, _, err := repoRule(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, sc.orgID(), sc.repo.Owner, r)
	if err != nil {
		return nil, err
	}
	return api.GetRepoApprovalRule200JSONResponse(a), nil
}

// noRepoTargets refuses an org rule's conditions on a repo's own rule.
func noRepoTargets(name *api.PatternCondition, prop *api.PropertyCondition) error {
	if name != nil && (len(name.Include) > 0 || len(name.Exclude) > 0) {
		return invalid("repository_name", "a repository's own rule has no repository condition")
	}
	if prop != nil && (len(prop.Include) > 0 || len(prop.Exclude) > 0) {
		return invalid("repository_property", "a repository's own rule has no repository condition")
	}
	return nil
}

// CreateRepoApprovalRule is the createRepoApprovalRule operation.
func (s *Server) CreateRepoApprovalRule(ctx context.Context, req api.CreateRepoApprovalRuleRequestObject) (api.CreateRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	b := req.Body
	if err := noRepoTargets(b.RepositoryName, b.RepositoryProperty); err != nil {
		return nil, err
	}
	in := approvalRuleInput{name: b.Name, required: 1, branches: dedupe(b.Branches), paths: dedupe(b.Paths),
		pushers: pushersOr(b.PusherApprovals, string(api.PushersCount))}
	if b.RequiredApprovals != nil {
		in.required = *b.RequiredApprovals
	}
	if err := checkApprovalRule(in); err != nil {
		return nil, err
	}
	r, err := q(ctx).CreateApprovalRule(ctx, db.CreateApprovalRuleParams{RepoID: sc.rid, Name: in.name, Required: int32(in.required), // #nosec G115 -- required is 0 to 20, as checkApprovalRule checks
		Branches: in.branches, Paths: in.paths, PusherApprovals: in.pushers, At: s.now()})
	if err != nil {
		return nil, approvalRuleError(err, "repository", in.name)
	}
	if err := setApprovers(ctx, repoResolver(ctx, sc), r.ID, b.Users, b.Teams, false); err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, sc.orgID(), sc.repo.Owner, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, approvalRuleDetail(a)
	return api.CreateRepoApprovalRule201JSONResponse(a), nil
}

// updatedInput is in with the changes of b.
func updatedInput(r db.ApprovalRule, b *api.UpdateApprovalRule) approvalRuleInput {
	in := approvalRuleInput{name: r.Name, required: int(r.Required), branches: r.Branches, paths: r.Paths, pushers: r.PusherApprovals,
		repoInclude: r.RepoInclude, repoExclude: r.RepoExclude}
	_ = json.Unmarshal(r.PropInclude, &in.propInclude)
	_ = json.Unmarshal(r.PropExclude, &in.propExclude)
	if b.Name != nil {
		in.name = *b.Name
	}
	if b.RequiredApprovals != nil {
		in.required = *b.RequiredApprovals
	}
	if b.Branches != nil {
		in.branches = dedupe(*b.Branches)
	}
	if b.Paths != nil {
		in.paths = dedupe(*b.Paths)
	}
	in.pushers = pushersOr(b.PusherApprovals, in.pushers)
	if b.RepositoryName != nil {
		in.repoInclude, in.repoExclude = dedupe(b.RepositoryName.Include), dedupe(b.RepositoryName.Exclude)
	}
	if b.RepositoryProperty != nil {
		in.propInclude, in.propExclude = b.RepositoryProperty.Include, b.RepositoryProperty.Exclude
	}
	return in
}

// UpdateRepoApprovalRule is the updateRepoApprovalRule operation.
func (s *Server) UpdateRepoApprovalRule(ctx context.Context, req api.UpdateRepoApprovalRuleRequestObject) (api.UpdateRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	r, inherited, err := repoRule(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	if inherited {
		return nil, inheritedRule(sc.repo.Owner)
	}
	before, err := s.oneApprovalRule(ctx, sc.orgID(), sc.repo.Owner, r)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if err := noRepoTargets(b.RepositoryName, b.RepositoryProperty); err != nil {
		return nil, err
	}
	in := updatedInput(r, b)
	if err := checkApprovalRule(in); err != nil {
		return nil, err
	}
	r, err = q(ctx).UpdateApprovalRule(ctx, db.UpdateApprovalRuleParams{ID: r.ID, RepoID: sc.rid, Name: in.name, Required: int32(in.required), // #nosec G115 -- required is 0 to 20, as checkApprovalRule checks
		Branches: nonNil(in.branches), Paths: nonNil(in.paths), PusherApprovals: in.pushers, At: s.now()})
	if err != nil {
		return nil, approvalRuleError(err, "repository", in.name)
	}
	if err := updateApprovers(ctx, repoResolver(ctx, sc), r.ID, before, b); err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, sc.orgID(), sc.repo.Owner, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, approvalRuleDetail(a)
	st.detail["before"] = approvalRuleDetail(before)
	return api.UpdateRepoApprovalRule200JSONResponse(a), nil
}

// updateApprovers replaces the approver lists b gives.
func updateApprovers(ctx context.Context, res approverResolver, rule uuid.UUID, before api.ApprovalRule, b *api.UpdateApprovalRule) error {
	if b.Users == nil && b.Teams == nil {
		return nil
	}
	users, teams := loginsOf(before.Users), slugsOf(before.Teams)
	if b.Users != nil {
		users = *b.Users
	}
	if b.Teams != nil {
		teams = *b.Teams
	}
	return setApprovers(ctx, res, rule, users, teams, true)
}

func loginsOf(us []api.PrincipalRef) []string {
	out := make([]string, len(us))
	for n, u := range us {
		out[n] = u.Login
	}
	return out
}

func slugsOf(ts []api.PullTeamRef) []string {
	out := make([]string, len(ts))
	for n, t := range ts {
		out[n] = t.Slug
	}
	return out
}

// DeleteRepoApprovalRule is the deleteRepoApprovalRule operation.
func (s *Server) DeleteRepoApprovalRule(ctx context.Context, req api.DeleteRepoApprovalRuleRequestObject) (api.DeleteRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	r, inherited, err := repoRule(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	if inherited {
		return nil, inheritedRule(sc.repo.Owner)
	}
	n, err := q(ctx).DeleteApprovalRule(ctx, db.DeleteApprovalRuleParams{ID: req.RuleId, RepoID: sc.rid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", noApprovalRule)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, map[string]any{"approval_rule": r.ID, "name": r.Name}
	return api.DeleteRepoApprovalRule204Response{}, nil
}

// --- the org's ---

const noOrgApprovalRule = "The org has no such approval rule."

func orgRule(ctx context.Context, l layer, id uuid.UUID) (db.ApprovalRule, error) {
	r, err := q(ctx).GetOrgApprovalRule(ctx, db.GetOrgApprovalRuleParams{ID: id, OrgID: *l.oid})
	if store.NotFound(err) {
		return r, problem(http.StatusNotFound, "not_found", noOrgApprovalRule)
	}
	if err != nil {
		return r, internalError(err)
	}
	return r, nil
}

// orgTargets checks and encodes an org rule's repository conditions.
func orgTargets(ctx context.Context, l layer, in approvalRuleInput) (pi, pe []byte, err error) {
	if err := checkTargets(ctx, l.eid, append(slices.Clone(in.propInclude), in.propExclude...)); err != nil {
		return nil, nil, err
	}
	pi, _ = json.Marshal(orEmptyTargets(in.propInclude))
	pe, _ = json.Marshal(orEmptyTargets(in.propExclude))
	return pi, pe, nil
}

// ListOrgApprovalRules is the listOrgApprovalRules operation.
func (s *Server) ListOrgApprovalRules(ctx context.Context, req api.ListOrgApprovalRulesRequestObject) (api.ListOrgApprovalRulesResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).OrgApprovalRules(ctx, *l.oid)
	if err != nil {
		return nil, internalError(err)
	}
	items, err := s.approvalRulesAPI(ctx, *l.oid, req.Org, rows)
	if err != nil {
		return nil, err
	}
	return api.ListOrgApprovalRules200JSONResponse(api.ApprovalRuleList{Items: items}), nil
}

// GetOrgApprovalRule is the getOrgApprovalRule operation.
func (s *Server) GetOrgApprovalRule(ctx context.Context, req api.GetOrgApprovalRuleRequestObject) (api.GetOrgApprovalRuleResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := orgRule(ctx, l, req.RuleId)
	if err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, *l.oid, req.Org, r)
	if err != nil {
		return nil, err
	}
	return api.GetOrgApprovalRule200JSONResponse(a), nil
}

// CreateOrgApprovalRule is the createOrgApprovalRule operation.
func (s *Server) CreateOrgApprovalRule(ctx context.Context, req api.CreateOrgApprovalRuleRequestObject) (api.CreateOrgApprovalRuleResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	in := approvalRuleInput{name: b.Name, required: 1, branches: dedupe(b.Branches), paths: dedupe(b.Paths),
		pushers: pushersOr(b.PusherApprovals, string(api.PushersCount))}
	if b.RequiredApprovals != nil {
		in.required = *b.RequiredApprovals
	}
	if b.RepositoryName != nil {
		in.repoInclude, in.repoExclude = dedupe(b.RepositoryName.Include), dedupe(b.RepositoryName.Exclude)
	}
	if b.RepositoryProperty != nil {
		in.propInclude, in.propExclude = b.RepositoryProperty.Include, b.RepositoryProperty.Exclude
	}
	if err := checkApprovalRule(in); err != nil {
		return nil, err
	}
	pi, pe, err := orgTargets(ctx, l, in)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).CreateOrgApprovalRule(ctx, db.CreateOrgApprovalRuleParams{OrgID: *l.oid, Name: in.name, Required: int32(in.required), // #nosec G115 -- required is 0 to 20, as checkApprovalRule checks
		Branches: in.branches, Paths: in.paths, RepoInclude: nonNil(in.repoInclude), RepoExclude: nonNil(in.repoExclude),
		PropInclude: pi, PropExclude: pe, PusherApprovals: in.pushers, At: s.now()})
	if err != nil {
		return nil, approvalRuleError(err, "org", in.name)
	}
	if err := setApprovers(ctx, orgResolver(ctx, *l.oid), r.ID, b.Users, b.Teams, false); err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, *l.oid, req.Org, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "org:"+l.oid.String(), approvalRuleDetail(a)
	return api.CreateOrgApprovalRule201JSONResponse(a), nil
}

// UpdateOrgApprovalRule is the updateOrgApprovalRule operation.
func (s *Server) UpdateOrgApprovalRule(ctx context.Context, req api.UpdateOrgApprovalRuleRequestObject) (api.UpdateOrgApprovalRuleResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := orgRule(ctx, l, req.RuleId)
	if err != nil {
		return nil, err
	}
	before, err := s.oneApprovalRule(ctx, *l.oid, req.Org, r)
	if err != nil {
		return nil, err
	}
	b := req.Body
	in := updatedInput(r, b)
	if err := checkApprovalRule(in); err != nil {
		return nil, err
	}
	pi, pe, err := orgTargets(ctx, l, in)
	if err != nil {
		return nil, err
	}
	r, err = q(ctx).UpdateOrgApprovalRule(ctx, db.UpdateOrgApprovalRuleParams{ID: r.ID, OrgID: *l.oid, Name: in.name,
		Required: int32(in.required), Branches: nonNil(in.branches), Paths: nonNil(in.paths), RepoInclude: nonNil(in.repoInclude), // #nosec G115 -- required is 0 to 20, as checkApprovalRule checks
		RepoExclude: nonNil(in.repoExclude), PropInclude: pi, PropExclude: pe, PusherApprovals: in.pushers, At: s.now()})
	if err != nil {
		return nil, approvalRuleError(err, "org", in.name)
	}
	if err := updateApprovers(ctx, orgResolver(ctx, *l.oid), r.ID, before, b); err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, *l.oid, req.Org, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "org:"+l.oid.String(), approvalRuleDetail(a)
	st.detail["before"] = approvalRuleDetail(before)
	return api.UpdateOrgApprovalRule200JSONResponse(a), nil
}

// DeleteOrgApprovalRule is the deleteOrgApprovalRule operation.
func (s *Server) DeleteOrgApprovalRule(ctx context.Context, req api.DeleteOrgApprovalRuleRequestObject) (api.DeleteOrgApprovalRuleResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := orgRule(ctx, l, req.RuleId)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteOrgApprovalRule(ctx, db.DeleteOrgApprovalRuleParams{ID: r.ID, OrgID: *l.oid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", noOrgApprovalRule)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "org:"+l.oid.String(), map[string]any{"approval_rule": r.ID, "name": r.Name}
	return api.DeleteOrgApprovalRule204Response{}, nil
}
