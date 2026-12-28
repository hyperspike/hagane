package server

import (
	"context"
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

// Named approval rules (docs/design/approval-rules.md, 00280): a repo's
// rule names the people and teams whose approval counts for it and how
// many it needs, for the base branches and changed paths it lists. A pull
// request merges only once every rule that applies has its approvals, on
// top of what its base's rulesets need. A rule has no bypass actors: an
// emergency override is the only way past one.

// approvalRuleMaxPaths are the most matched paths a rule's state lists.
const approvalRuleMaxPaths = 20

// approvalRulesAPI are rows as the API has them, with their approvers.
func (s *Server) approvalRulesAPI(ctx context.Context, sc scope, rows []db.ApprovalRule) ([]api.ApprovalRule, error) {
	out := make([]api.ApprovalRule, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	who, err := s.ruleApprovers(ctx, sc, rows)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		a := who[r.ID]
		out = append(out, api.ApprovalRule{Id: r.ID, Name: r.Name, RequiredApprovals: int(r.Required), Branches: nonNil(r.Branches),
			Paths: nonNil(r.Paths), Users: a.users, Teams: a.teams, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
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
// has gone (deleted, or a team no longer of the repo's org) is left out.
func (s *Server) ruleApprovers(ctx context.Context, sc scope, rows []db.ApprovalRule) (map[uuid.UUID]*ruleWho, error) {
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
		rows, err := q(ctx).TeamRefs(ctx, db.TeamRefsParams{RepoID: sc.rid, Ids: tl})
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

// ruleApplies says whether a rule applies to a merge into baseRef of the
// changed paths, and which of them its paths match.
func ruleApplies(r db.ApprovalRule, repo rules.Repo, baseRef string, changed []string) (bool, []string) {
	inc := r.Branches
	if len(inc) == 0 {
		inc = []string{"~ALL"}
	}
	if !rules.Applies(rules.Ruleset{Level: "repo", Target: "branch", RefInclude: inc}, repo, fullRef(baseRef)) {
		return false, nil
	}
	if len(r.Paths) == 0 {
		return true, []string{}
	}
	matched := []string{}
	for _, f := range changed {
		for _, g := range r.Paths {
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

// approvalRuleStates are the repo's approval rules that apply to merging i
// into baseRef at head, and the approvals that count for each: each
// approver's latest review, from those who may still review, not the
// author's, and with dismissStale of head itself.
func (s *Server) approvalRuleStates(ctx context.Context, sc scope, i db.Issue, baseRef, head string, changes []api.FileStat,
	dismissStale bool) ([]api.PullApprovalRule, error) {
	rows, err := q(ctx).RepoApprovalRules(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	out := []api.PullApprovalRule{}
	if len(rows) == 0 {
		return out, nil
	}
	rrepo, changed := rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}, changedPaths(changes)
	var applied []db.ApprovalRule
	matched := map[uuid.UUID][]string{}
	for _, r := range rows {
		if ok, m := ruleApplies(r, rrepo, baseRef, changed); ok {
			applied = append(applied, r)
			matched[r.ID] = m[:min(len(m), approvalRuleMaxPaths)]
		}
	}
	if len(applied) == 0 {
		return out, nil
	}
	who, err := s.ruleApprovers(ctx, sc, applied)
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
	var approverIDs []uuid.UUID
	for id := range approvers {
		approverIDs = append(approverIDs, id)
	}
	by, err := refs(ctx, approverIDs)
	if err != nil {
		return nil, internalError(err)
	}
	bypassed, err := overridden(ctx, sc)
	if err != nil {
		return nil, err
	}
	members := map[uuid.UUID][]uuid.UUID{}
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
		got := []api.PrincipalRef{}
		for id := range approvers {
			if eligible[id] {
				got = append(got, refOf(by, &id))
			}
		}
		slices.SortFunc(got, func(a, b api.PrincipalRef) int {
			return strings.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
		})
		out = append(out, api.PullApprovalRule{Id: r.ID, Name: r.Name, RequiredApprovals: int(r.Required), Approvals: len(got),
			ApprovedBy: got, Satisfied: len(got) >= int(r.Required), Bypassed: bypassed, Users: w.users, Teams: w.teams,
			MatchedPaths: matched[r.ID]})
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
		msg := fmt.Sprintf("Approval rule %s: %d of %d required approvals", r.Name, r.Approvals, r.RequiredApprovals)
		if len(from) > 0 {
			if len(from) > 5 {
				from = append(from[:5], fmt.Sprintf("and %d more", len(from)-5))
			}
			msg += " from " + strings.Join(from, ", ")
		} else {
			msg += "; it names no approvers who can give one"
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
	prs := rules.PullRequests(repoRulesets(sets), rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}, fullRef(p.BaseRef))
	if out.Items, err = s.approvalRuleStates(ctx, sc, i, p.BaseRef, head, changes, dismissesStale(prs)); err != nil {
		return nil, err
	}
	return api.GetPullApprovalRules200JSONResponse(out), nil
}

// --- managing them ---

const noApprovalRule = "The repository has no such approval rule."

// approvalRuleInput is a rule's fields, checked.
type approvalRuleInput struct {
	name            string
	required        int
	branches, paths []string
}

func checkApprovalRule(in approvalRuleInput) error {
	if strings.TrimSpace(in.name) != in.name || in.name == "" {
		return invalid("name", "1 to 100 characters, not starting or ending with a space")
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

// setApprovers replaces a rule's people and teams, each resolved as a
// review request is: a person who may read the repo's pull requests, a
// team of its org.
func setApprovers(ctx context.Context, sc scope, rule uuid.UUID, users, teams []string, clear bool) error {
	var uids, tids []uuid.UUID
	for _, login := range dedupe(users) {
		id, err := q(ctx).PullReviewer(ctx, db.PullReviewerParams{RepoID: sc.rid, Login: strings.TrimPrefix(login, "@")})
		if err != nil {
			return internalError(err)
		}
		if id == "" {
			return invalid("users", login+" isn't someone who can review this repository's pull requests")
		}
		uids = append(uids, uuid.MustParse(id))
	}
	for _, slug := range dedupe(teams) {
		if _, s, ok := strings.Cut(slug, "/"); ok {
			slug = s // org/team: the org can only be the repo's
		}
		id, err := q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: sc.rid, Slug: slug})
		if err != nil {
			return internalError(err)
		}
		if id == "" {
			return invalid("teams", slug+" isn't a team of the repository's org")
		}
		tids = append(tids, uuid.MustParse(id))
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
		return invalid("users", "approvers are people of the repository's enterprise and teams of its org")
	case store.IsConstraint(err, "approval_rule_approvers_limit"):
		return invalid("users", "at most 50 people and 20 teams")
	}
	return internalError(err)
}

func approvalRuleError(err error, name string) error {
	switch {
	case store.IsUniqueViolation(err, "approval_rules_name"):
		return problem(http.StatusConflict, "approval_rule_exists", "The repository has an approval rule named "+name+" already.")
	case store.IsConstraint(err, "approval_rules_limit"):
		return problem(http.StatusConflict, "too_many_approval_rules", "A repository has at most 50 approval rules.")
	case store.IsCode(err, "23514"):
		return invalid("name", "1 to 100 characters, and at most 20 branches and 50 paths")
	}
	return internalError(err)
}

func (s *Server) oneApprovalRule(ctx context.Context, sc scope, r db.ApprovalRule) (api.ApprovalRule, error) {
	out, err := s.approvalRulesAPI(ctx, sc, []db.ApprovalRule{r})
	if err != nil {
		return api.ApprovalRule{}, err
	}
	return out[0], nil
}

func approvalRuleDetail(a api.ApprovalRule) map[string]any {
	users := make([]string, len(a.Users))
	for n, u := range a.Users {
		users[n] = u.Login
	}
	teams := make([]string, len(a.Teams))
	for n, t := range a.Teams {
		teams[n] = t.Slug
	}
	return map[string]any{"approval_rule": a.Id, "name": a.Name, "required_approvals": a.RequiredApprovals, "branches": a.Branches,
		"paths": a.Paths, "users": users, "teams": teams}
}

// ListRepoApprovalRules is the listRepoApprovalRules operation.
func (s *Server) ListRepoApprovalRules(ctx context.Context, _ api.ListRepoApprovalRulesRequestObject) (api.ListRepoApprovalRulesResponseObject, error) {
	sc := s.issueScope(ctx)
	rows, err := q(ctx).RepoApprovalRules(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	items, err := s.approvalRulesAPI(ctx, sc, rows)
	if err != nil {
		return nil, err
	}
	return api.ListRepoApprovalRules200JSONResponse(api.ApprovalRuleList{Items: items}), nil
}

// GetRepoApprovalRule is the getRepoApprovalRule operation.
func (s *Server) GetRepoApprovalRule(ctx context.Context, req api.GetRepoApprovalRuleRequestObject) (api.GetRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	r, err := q(ctx).GetApprovalRule(ctx, db.GetApprovalRuleParams{ID: req.RuleId, RepoID: sc.rid})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", noApprovalRule)
	}
	if err != nil {
		return nil, internalError(err)
	}
	a, err := s.oneApprovalRule(ctx, sc, r)
	if err != nil {
		return nil, err
	}
	return api.GetRepoApprovalRule200JSONResponse(a), nil
}

// CreateRepoApprovalRule is the createRepoApprovalRule operation.
func (s *Server) CreateRepoApprovalRule(ctx context.Context, req api.CreateRepoApprovalRuleRequestObject) (api.CreateRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	b := req.Body
	in := approvalRuleInput{name: b.Name, required: 1, branches: dedupe(b.Branches), paths: dedupe(b.Paths)}
	if b.RequiredApprovals != nil {
		in.required = *b.RequiredApprovals
	}
	if err := checkApprovalRule(in); err != nil {
		return nil, err
	}
	r, err := q(ctx).CreateApprovalRule(ctx, db.CreateApprovalRuleParams{RepoID: sc.rid, Name: in.name, Required: int32(in.required),
		Branches: in.branches, Paths: in.paths, At: s.now()})
	if err != nil {
		return nil, approvalRuleError(err, in.name)
	}
	if err := setApprovers(ctx, sc, r.ID, b.Users, b.Teams, false); err != nil {
		return nil, err
	}
	a, err := s.oneApprovalRule(ctx, sc, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, approvalRuleDetail(a)
	return api.CreateRepoApprovalRule201JSONResponse(a), nil
}

// UpdateRepoApprovalRule is the updateRepoApprovalRule operation.
func (s *Server) UpdateRepoApprovalRule(ctx context.Context, req api.UpdateRepoApprovalRuleRequestObject) (api.UpdateRepoApprovalRuleResponseObject, error) {
	sc := s.issueScope(ctx)
	r, err := q(ctx).GetApprovalRule(ctx, db.GetApprovalRuleParams{ID: req.RuleId, RepoID: sc.rid})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", noApprovalRule)
	}
	if err != nil {
		return nil, internalError(err)
	}
	before, err := s.oneApprovalRule(ctx, sc, r)
	if err != nil {
		return nil, err
	}
	b := req.Body
	in := approvalRuleInput{name: r.Name, required: int(r.Required), branches: r.Branches, paths: r.Paths}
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
	if err := checkApprovalRule(in); err != nil {
		return nil, err
	}
	r, err = q(ctx).UpdateApprovalRule(ctx, db.UpdateApprovalRuleParams{ID: r.ID, RepoID: sc.rid, Name: in.name, Required: int32(in.required),
		Branches: nonNil(in.branches), Paths: nonNil(in.paths), At: s.now()})
	if err != nil {
		return nil, approvalRuleError(err, in.name)
	}
	if b.Users != nil || b.Teams != nil {
		users, teams := loginsOf(before.Users), slugsOf(before.Teams)
		if b.Users != nil {
			users = *b.Users
		}
		if b.Teams != nil {
			teams = *b.Teams
		}
		if err := setApprovers(ctx, sc, r.ID, users, teams, true); err != nil {
			return nil, err
		}
	}
	a, err := s.oneApprovalRule(ctx, sc, r)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+sc.repo.ID, approvalRuleDetail(a)
	st.detail["before"] = approvalRuleDetail(before)
	return api.UpdateRepoApprovalRule200JSONResponse(a), nil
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
	r, err := q(ctx).GetApprovalRule(ctx, db.GetApprovalRuleParams{ID: req.RuleId, RepoID: sc.rid})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", noApprovalRule)
	}
	if err != nil {
		return nil, internalError(err)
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
