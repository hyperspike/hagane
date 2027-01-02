package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/actions"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Rulesets: the rules engine's skeleton. The same handlers serve the three
// layers, enterprise, org and repo; RLS lets only the layer's write
// permission change one (hagane_ruleset_writable). Branch writes through
// the API check the rules here (checkRules), and gitdb's AuthzProvider
// checks them on every git write, so the two agree.

// layer is the level a ruleset request is at.
type layer struct {
	level    string // enterprise, org or repo
	eid      uuid.UUID
	oid, rid *uuid.UUID
	source   string
	repoOrg  uuid.UUID // a repo's org, for team bypass actors
}

func enterpriseLayer(ctx context.Context, slug string) (layer, error) {
	eid, err := enterpriseID(ctx, slug)
	return layer{level: "enterprise", eid: eid, source: slug}, err
}

func orgLayer(ctx context.Context, org string) (layer, error) {
	oid, err := orgID(ctx, org)
	if err != nil {
		return layer{}, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return layer{}, internalError(err)
	}
	return layer{level: "org", eid: eid, oid: &oid, source: org, repoOrg: oid}, nil
}

func (s *Server) repoLayer(ctx context.Context) layer {
	r := s.repoFrom(ctx)
	rid := uuid.MustParse(r.ID)
	return layer{level: "repo", eid: uuid.MustParse(r.Enterprise), rid: &rid, source: r.Owner + "/" + r.Name,
		repoOrg: uuid.MustParse(r.OrgID)}
}

type bypassActor struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func prParamsAPI(p rules.PullRequestParams) *api.PullRequestRuleParameters {
	return &api.PullRequestRuleParameters{RequiredApprovingReviewCount: p.RequiredApprovals, DismissStaleReviewsOnPush: p.DismissStale,
		RequireCodeOwnerReview: p.CodeOwners, RequiredReviewThreadResolution: p.Threads, RequireLastPushApproval: p.LastPush}
}

func checkParamsAPI(p rules.StatusCheckParams) *api.PullRequestRuleParameters {
	out := &api.PullRequestRuleParameters{StrictRequiredStatusChecksPolicy: p.Strict}
	for _, c := range p.Contexts {
		out.RequiredStatusChecks = append(out.RequiredStatusChecks, api.RequiredStatusCheck{Context: c,
			Source: api.RequiredStatusCheckSource(p.Source(c))})
	}
	return out
}

func checkParams(p api.PullRequestRuleParameters) rules.StatusCheckParams {
	out := rules.StatusCheckParams{Strict: p.StrictRequiredStatusChecksPolicy, Contexts: []string{}}
	for _, c := range p.RequiredStatusChecks {
		if !slices.Contains(out.Contexts, c.Context) {
			out.Contexts = append(out.Contexts, c.Context)
		}
		if c.Source != "" && (string(c.Source) == rules.SourceActions || out.Sources[c.Context] == "") {
			if out.Sources == nil {
				out.Sources = map[string]string{}
			}
			out.Sources[c.Context] = string(c.Source) // named twice: actions if either is
		}
	}
	return out
}

// onlyParams refuses another rule's parameters on rule.
func onlyParams(p api.PullRequestRuleParameters, rule string) error {
	set := map[string]bool{
		rules.PullRequest: p.RequiredApprovingReviewCount != 0 || p.DismissStaleReviewsOnPush || p.RequireCodeOwnerReview ||
			p.RequiredReviewThreadResolution || p.RequireLastPushApproval,
		rules.RequiredStatusChecks:     len(p.RequiredStatusChecks) > 0 || p.StrictRequiredStatusChecksPolicy,
		rules.MergeQueue:               p.MergeMethod != nil || p.MaxEntriesToBuild != 0 || p.CheckResponseTimeoutMinutes != 0,
		rules.WorkflowPolicy:           p.AgentApproval != nil || len(p.AgentApprovalPaths) > 0,
		rules.RequiredWorkflows:        len(p.Workflows) > 0,
		rules.ReviewTier:               len(p.TierPaths) > 0 || p.TierApprovals != nil || p.TierThresholds != nil,
		rules.WorkflowLockfile:         len(p.LockfileWorkflows) > 0,
		rules.RequiredEvidence:         len(p.RequiredEvidence) > 0,
		rules.MaxFileSize:              p.MaxFileSize != 0,
		rules.FilePathRestriction:      len(p.RestrictedFilePaths) > 0,
		rules.FileExtensionRestriction: len(p.RestrictedFileExtensions) > 0,
		rules.MaxFilePathLength:        p.MaxFilePathLength != 0,
		"pattern":                      p.Operator != nil || p.Pattern != "" || p.Negate || p.Name != "",
	}
	if slices.Contains(rules.PatternRules, rule) {
		rule = "pattern"
	}
	for r, on := range set {
		if on && r != rule {
			return invalid("rules", "a pull_request rule takes the review parameters, required_status_checks the check ones, "+
				"merge_queue the queue ones, workflow_policy the agent_approval ones, required_workflows workflows, review_tier "+
				"tier_paths, tier_approvals and tier_thresholds, workflow_lockfile lockfile_workflows, required_evidence required_evidence, each file rule its own field (max_file_size, restricted_file_paths, "+
				"restricted_file_extensions, max_file_path_length) and the commit pattern rules operator, pattern, negate and name")
		}
	}
	return nil
}

func queueParamsAPI(p rules.QueueParams) *api.PullRequestRuleParameters {
	p = p.Defaulted()
	m := api.MergeMethod(p.Method)
	return &api.PullRequestRuleParameters{MergeMethod: &m, MaxEntriesToBuild: p.MaxEntries, CheckResponseTimeoutMinutes: p.TimeoutMinutes}
}

func queueParams(p api.PullRequestRuleParameters) (rules.QueueParams, error) {
	out := rules.QueueParams{MaxEntries: p.MaxEntriesToBuild, TimeoutMinutes: p.CheckResponseTimeoutMinutes}
	if p.MergeMethod != nil {
		if *p.MergeMethod == api.MergeMethodFastForward {
			return out, invalid("rules", "a merge queue merges by merge, squash or rebase")
		}
		out.Method = string(*p.MergeMethod)
	}
	return out.Defaulted(), nil
}

func policyParamsAPI(p rules.PolicyParams) *api.PullRequestRuleParameters {
	a := api.PullRequestRuleParametersAgentApproval(cmp.Or(p.AgentApproval, "never"))
	return &api.PullRequestRuleParameters{AgentApproval: &a, AgentApprovalPaths: p.AgentApprovalPaths}
}

// policyParams are a workflow_policy rule's: only what tightens. What
// loosens is the org's policy repo's (getOrgActionsPolicy).
func policyParams(p api.PullRequestRuleParameters) (rules.PolicyParams, error) {
	out := rules.PolicyParams{AgentApprovalPaths: p.AgentApprovalPaths}
	if p.AgentApproval != nil {
		out.AgentApproval = string(*p.AgentApproval)
	}
	if out.AgentApproval == "paths" && len(out.AgentApprovalPaths) == 0 {
		return out, invalid("rules", "agent_approval paths names its paths: parameters.agent_approval_paths")
	}
	if out.AgentApproval != "paths" && len(out.AgentApprovalPaths) > 0 {
		return out, invalid("rules", "agent_approval_paths is for agent_approval paths")
	}
	for _, g := range out.AgentApprovalPaths {
		if !rules.ValidPattern(g) {
			return out, invalid("rules", "not a path pattern: "+g)
		}
	}
	return out, nil
}

func tierParamsAPI(p rules.TierParams) *api.PullRequestRuleParameters {
	out := &api.PullRequestRuleParameters{TierPaths: []api.TierPaths{},
		TierApprovals: &api.TierApprovals{Medium: p.Approvals.Medium, High: p.Approvals.High}}
	for _, tp := range p.Paths {
		out.TierPaths = append(out.TierPaths, api.TierPaths{Tier: api.TierPathsTier(tp.Tier), Paths: tp.Paths})
	}
	if t := p.Thresholds; t != (rules.TierThresholds{}) {
		out.TierThresholds = &api.TierThresholds{}
		if t.Medium != (rules.TierThreshold{}) {
			out.TierThresholds.Medium = &api.TierThreshold{Dependents: t.Medium.Dependents, DependentFiles: t.Medium.DependentFiles,
				Communities: t.Medium.Communities}
		}
		if t.High != (rules.TierThreshold{}) {
			out.TierThresholds.High = &api.TierThreshold{Dependents: t.High.Dependents, DependentFiles: t.High.DependentFiles,
				Communities: t.High.Communities}
		}
	}
	return out
}

func evidenceParamsAPI(p rules.EvidenceParams) *api.PullRequestRuleParameters {
	out := &api.PullRequestRuleParameters{RequiredEvidence: []api.RequiredEvidence{}}
	for _, e := range p.Evidence {
		r := api.RequiredEvidence{Name: e.Name, Signed: e.Signed, Writers: []api.EvidenceWriter{}}
		for _, w := range e.Writers {
			r.Writers = append(r.Writers, api.EvidenceWriter{Kind: api.EvidenceWriterKind(w.Kind), Name: w.Name})
		}
		out.RequiredEvidence = append(out.RequiredEvidence, r)
	}
	return out
}

// evidenceParams are a required_evidence rule's: each piece named once, by
// a name evidence can have, with writers that exist: a user, bot or
// agent of the enterprise, and on an org's or repo's ruleset a team of
// the org (an enterprise's names a team of whichever org the repo is in).
func evidenceParams(ctx context.Context, l layer, es []api.RequiredEvidence) (rules.EvidenceParams, error) {
	out := rules.EvidenceParams{Evidence: []rules.EvidenceRequirement{}}
	bad := func(msg string) error { return invalid("rules", "required_evidence: "+msg) }
	for _, e := range es {
		if err := checkEvidenceName(e.Name); err != nil {
			return out, bad(strconv.Quote(e.Name) + " isn't a name evidence can have")
		}
		if slices.ContainsFunc(out.Evidence, func(x rules.EvidenceRequirement) bool { return strings.EqualFold(x.Name, e.Name) }) {
			return out, bad(strconv.Quote(e.Name) + " is named twice")
		}
		if len(e.Writers) == 0 {
			return out, bad(strconv.Quote(e.Name) + " names who may write it: writers")
		}
		r := rules.EvidenceRequirement{Name: e.Name, Signed: e.Signed}
		for _, w := range e.Writers {
			if !w.Kind.Valid() {
				return out, bad("a writer is a user, bot, agent or team")
			}
			if err := checkWriter(ctx, l, string(w.Kind), w.Name); err != nil {
				return out, err
			}
			if !slices.ContainsFunc(r.Writers, func(x rules.EvidenceWriter) bool {
				return x.Kind == string(w.Kind) && strings.EqualFold(x.Name, w.Name)
			}) {
				r.Writers = append(r.Writers, rules.EvidenceWriter{Kind: string(w.Kind), Name: w.Name})
			}
		}
		out.Evidence = append(out.Evidence, r)
	}
	return out, nil
}

// checkWriter checks a required_evidence writer names something that
// exists.
func checkWriter(ctx context.Context, l layer, kind, name string) error {
	if kind != rules.WriterTeam {
		_, err := q(ctx).FindWriterIn(ctx, db.FindWriterInParams{EnterpriseID: l.eid, Login: name, Kind: kind})
		if store.NotFound(err) {
			return invalid("rules", "required_evidence: no "+kind+" is named "+name)
		}
		return dbErr(err)
	}
	if l.level == "enterprise" {
		return nil
	}
	rows, err := q(ctx).ListTeams(ctx, db.ListTeamsParams{OrgID: l.repoOrg, Slug: name, Lim: 1})
	if err != nil {
		return internalError(err)
	}
	if len(rows) == 0 {
		return invalid("rules", "required_evidence: the org has no team "+name)
	}
	return nil
}

// tierNothing refuses a review_tier rule with no parameters.
const tierNothing = "review_tier sets one or more of parameters.tier_paths, parameters.tier_approvals and parameters.tier_thresholds"

// tierParams are a review_tier rule's: globs per tier, approvals, and
// the graph's thresholds.
func tierParams(p api.PullRequestRuleParameters) (rules.TierParams, error) {
	out := rules.TierParams{Paths: []rules.TierPaths{}}
	if p.TierApprovals != nil {
		out.Approvals = rules.TierApprovals{Medium: p.TierApprovals.Medium, High: p.TierApprovals.High}
	}
	if t := p.TierThresholds; t != nil {
		if t.Medium != nil {
			out.Thresholds.Medium = rules.TierThreshold{Dependents: t.Medium.Dependents, DependentFiles: t.Medium.DependentFiles,
				Communities: t.Medium.Communities}
		}
		if t.High != nil {
			out.Thresholds.High = rules.TierThreshold{Dependents: t.High.Dependents, DependentFiles: t.High.DependentFiles,
				Communities: t.High.Communities}
		}
		if msg := out.Thresholds.Check(); msg != "" {
			return out, invalid("rules", msg)
		}
	}
	for _, tp := range p.TierPaths {
		if !tp.Tier.Valid() {
			return out, invalid("rules", "tier_paths' tier is medium or high")
		}
		for _, g := range tp.Paths {
			if !rules.ValidPattern(g) {
				return out, invalid("rules", "not a path pattern: "+g)
			}
		}
		out.Paths = append(out.Paths, rules.TierPaths{Tier: string(tp.Tier), Paths: tp.Paths})
	}
	if len(out.Paths) == 0 && out.Approvals == (rules.TierApprovals{}) && out.Thresholds == (rules.TierThresholds{}) {
		return out, invalid("rules", tierNothing)
	}
	return out, nil
}

func prParams(p api.PullRequestRuleParameters) rules.PullRequestParams {
	return rules.PullRequestParams{RequiredApprovals: p.RequiredApprovingReviewCount, DismissStale: p.DismissStaleReviewsOnPush,
		CodeOwners: p.RequireCodeOwnerReview, Threads: p.RequiredReviewThreadResolution, LastPush: p.RequireLastPushApproval}
}

func rulesetAPI(l layer, r db.Ruleset) api.Ruleset {
	out := api.Ruleset{Id: r.ID, Name: r.Name, Level: api.RulesetLevel(l.level), Source: l.source,
		Target: api.RulesetTarget(r.Target), Enforcement: api.RulesetEnforcement(r.Enforcement),
		Conditions: api.RulesetConditions{RefName: api.PatternCondition{Include: r.RefInclude, Exclude: r.RefExclude}},
		Rules:      []api.RulesetRule{}, BypassActors: []api.BypassActor{}, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	var pi, pe []api.PropertyTarget
	_ = json.Unmarshal(r.PropInclude, &pi)
	_ = json.Unmarshal(r.PropExclude, &pe)
	if len(pi) > 0 || len(pe) > 0 {
		out.Conditions.RepositoryProperty = api.PropertyCondition{Include: pi, Exclude: pe}
	}
	// A ruleset that selects by property alone is stored as every repo by
	// name; it reads back as it was given.
	byPropOnly := (len(pi) > 0 || len(pe) > 0) && slices.Equal(r.RepoInclude, []string{"~ALL"}) && len(r.RepoExclude) == 0
	if len(r.RepoInclude) > 0 && !byPropOnly {
		out.Conditions.RepositoryName = api.PatternCondition{Include: r.RepoInclude, Exclude: r.RepoExclude}
	}
	types, ps := rules.ParseRules(r.Rules)
	for _, t := range types {
		rule := api.RulesetRule{Type: api.RulesetRuleType(t)}
		switch {
		case t == rules.PullRequest && ps.PullRequest != nil:
			rule.Parameters = prParamsAPI(*ps.PullRequest)
		case t == rules.RequiredStatusChecks && ps.StatusChecks != nil:
			rule.Parameters = checkParamsAPI(*ps.StatusChecks)
		case t == rules.MergeQueue && ps.MergeQueue != nil:
			rule.Parameters = queueParamsAPI(*ps.MergeQueue)
		case t == rules.WorkflowPolicy && ps.Policy != nil:
			rule.Parameters = policyParamsAPI(*ps.Policy)
		case t == rules.ReviewTier && ps.Tiers != nil:
			rule.Parameters = tierParamsAPI(*ps.Tiers)
		case t == rules.RequiredEvidence && ps.Evidence != nil:
			rule.Parameters = evidenceParamsAPI(*ps.Evidence)
		case t == rules.WorkflowLockfile && ps.Lockfile != nil && len(ps.Lockfile.Workflows) > 0:
			rule.Parameters = &api.PullRequestRuleParameters{LockfileWorkflows: ps.Lockfile.Workflows}
		case slices.Contains(rules.FileRules, t) && ps.Files != nil:
			f := ps.Files.Only(t)
			rule.Parameters = &api.PullRequestRuleParameters{MaxFileSize: f.MaxFileSize, RestrictedFilePaths: f.Paths,
				RestrictedFileExtensions: f.Extensions, MaxFilePathLength: f.MaxPathLength}
		case slices.Contains(rules.PatternRules, t):
			p := ps.Patterns[t]
			op := api.PullRequestRuleParametersOperator(p.Operator)
			rule.Parameters = &api.PullRequestRuleParameters{Operator: &op, Pattern: p.Pattern, Negate: p.Negate, Name: p.Name}
		case t == rules.RequiredWorkflows && ps.Workflows != nil:
			out := &api.PullRequestRuleParameters{Workflows: []api.RequiredWorkflow{}}
			for _, w := range ps.Workflows.Workflows {
				out.Workflows = append(out.Workflows, api.RequiredWorkflow{Repository: w.Repository, Path: w.Path, Ref: w.Ref})
			}
			rule.Parameters = out
		}
		out.Rules = append(out.Rules, rule)
	}
	var actors []bypassActor
	_ = json.Unmarshal(r.Bypass, &actors)
	for _, a := range actors {
		out.BypassActors = append(out.BypassActors, api.BypassActor{Kind: api.BypassActorKind(a.Kind), Name: a.Name})
	}
	return out
}

func (l layer) params(id *uuid.UUID) db.ListRulesetsParams {
	return db.ListRulesetsParams{EnterpriseID: l.eid, Level: l.level, OrgID: l.oid, RepoID: l.rid, ID: id}
}

func listRulesets(ctx context.Context, l layer, cursor api.CursorParam, lim api.LimitParam) (api.RulesetPage, error) {
	after, err := cursorOr(cursor)
	if err != nil {
		return api.RulesetPage{}, err
	}
	arg := l.params(nil)
	if after != "" {
		at, id, _ := strings.Cut(after, "\x00")
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if terr != nil || uerr != nil {
			return api.RulesetPage{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.AfterAt, arg.AfterID = t, u
	}
	limit := limitOr(lim)
	arg.Lim = int32(limit + 1) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	rows, err := q(ctx).ListRulesets(ctx, arg)
	if err != nil {
		return api.RulesetPage{}, internalError(err)
	}
	page := api.RulesetPage{Items: []api.Ruleset{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = encodeCursor(last.CreatedAt.Format(time.RFC3339Nano) + "\x00" + last.ID.String())
			break
		}
		page.Items = append(page.Items, rulesetAPI(l, r))
	}
	return page, nil
}

func getRuleset(ctx context.Context, l layer, id uuid.UUID) (db.Ruleset, error) {
	arg := l.params(&id)
	arg.Lim = 1
	rows, err := q(ctx).ListRulesets(ctx, arg)
	if err != nil {
		return db.Ruleset{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.Ruleset{}, problem(http.StatusNotFound, "not_found", "No such ruleset here.")
	}
	return rows[0], nil
}

// rulesetFields is a ruleset's settable fields, checked.
type rulesetFields struct {
	name, target, enforcement string
	refInclude, refExclude    []string
	repoInclude, repoExclude  []string
	propInclude, propExclude  []byte
	rules, bypass             []byte
}

func invalid(field, msg string) *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: msg,
		Errors: []FieldError{{Field: field, Message: msg}}}
}

func (f *rulesetFields) set(ctx context.Context, l layer, cond *api.RulesetConditions, rs *[]api.RulesetRule, actors *[]api.BypassActor) error {
	if cond != nil {
		for _, p := range append(slices.Clone(cond.RefName.Include), cond.RefName.Exclude...) {
			if !rules.ValidPattern(p) {
				return invalid("conditions.ref_name", "not a pattern: "+p)
			}
		}
		rn := cond.RepositoryName
		if l.level == "repo" && (len(rn.Include) > 0 || len(rn.Exclude) > 0) {
			return invalid("conditions.repository_name", "a repo's own ruleset has no repository condition")
		}
		rp := cond.RepositoryProperty
		byProp := len(rp.Include) > 0 || len(rp.Exclude) > 0
		if l.level == "repo" && byProp {
			return invalid("conditions.repository_property", "a repo's own ruleset has no repository condition")
		}
		if l.level != "repo" && len(rn.Include) == 0 && len(rp.Include) == 0 {
			return invalid("conditions.repository_name",
				"an org's or enterprise's ruleset names its repos (~ALL for every one) or selects them by property")
		}
		if err := checkTargets(ctx, l.eid, append(slices.Clone(rp.Include), rp.Exclude...)); err != nil {
			return err
		}
		for _, p := range append(slices.Clone(rn.Include), rn.Exclude...) {
			if !rules.ValidPattern(p) || p == "~DEFAULT_BRANCH" {
				return invalid("conditions.repository_name", "not a repository pattern: "+p)
			}
		}
		f.refInclude, f.refExclude = cond.RefName.Include, orEmpty(cond.RefName.Exclude)
		f.repoInclude, f.repoExclude = orEmpty(rn.Include), orEmpty(rn.Exclude)
		if l.level != "repo" && len(f.repoInclude) == 0 {
			f.repoInclude = []string{"~ALL"}
		}
		f.propInclude, _ = json.Marshal(orEmptyTargets(rp.Include))
		f.propExclude, _ = json.Marshal(orEmptyTargets(rp.Exclude))
	}
	if rs != nil {
		var types []string
		var ps rules.Params
		for _, r := range *rs {
			switch r.Type {
			case rules.PullRequest:
				p := rules.PullRequestParams{}
				if r.Parameters != nil {
					if err := onlyParams(*r.Parameters, rules.PullRequest); err != nil {
						return err
					}
					p = prParams(*r.Parameters)
				}
				if ps.PullRequest != nil {
					p = ps.PullRequest.Merge(p)
				}
				ps.PullRequest = &p
			case rules.RequiredStatusChecks:
				if r.Parameters == nil || len(r.Parameters.RequiredStatusChecks) == 0 {
					return invalid("rules", "required_status_checks names its checks: parameters.required_status_checks")
				}
				if err := onlyParams(*r.Parameters, rules.RequiredStatusChecks); err != nil {
					return err
				}
				p := checkParams(*r.Parameters)
				if ps.StatusChecks != nil {
					p = ps.StatusChecks.Merge(p)
				}
				ps.StatusChecks = &p
			case rules.MergeQueue:
				p := rules.QueueParams{}.Defaulted()
				if r.Parameters != nil {
					if err := onlyParams(*r.Parameters, rules.MergeQueue); err != nil {
						return err
					}
					var err error
					if p, err = queueParams(*r.Parameters); err != nil {
						return err
					}
				}
				if ps.MergeQueue == nil { // the first one's settings
					ps.MergeQueue = &p
				}
			case rules.RequiredWorkflows:
				if r.Parameters == nil || len(r.Parameters.Workflows) == 0 {
					return invalid("rules", "required_workflows names its workflows: parameters.workflows")
				}
				if err := onlyParams(*r.Parameters, rules.RequiredWorkflows); err != nil {
					return err
				}
				p := rules.WorkflowParams{}
				for _, w := range r.Parameters.Workflows {
					p.Workflows = append(p.Workflows, rules.RequiredWorkflow{Repository: w.Repository, Path: w.Path, Ref: w.Ref})
				}
				if ps.Workflows != nil {
					p = ps.Workflows.Merge(p)
				}
				ps.Workflows = &p
			case rules.WorkflowPolicy:
				p := rules.PolicyParams{}
				if r.Parameters != nil {
					if err := onlyParams(*r.Parameters, rules.WorkflowPolicy); err != nil {
						return err
					}
					var err error
					if p, err = policyParams(*r.Parameters); err != nil {
						return err
					}
				}
				if ps.Policy != nil {
					p = ps.Policy.Merge(p)
				}
				ps.Policy = &p
			case rules.ReviewTier:
				if r.Parameters == nil {
					return invalid("rules", tierNothing)
				}
				if err := onlyParams(*r.Parameters, rules.ReviewTier); err != nil {
					return err
				}
				p, err := tierParams(*r.Parameters)
				if err != nil {
					return err
				}
				if ps.Tiers != nil { // one ruleset's rules: combined
					p.Paths = append(ps.Tiers.Paths, p.Paths...)
					p.Approvals = rules.TierApprovals{Medium: max(p.Approvals.Medium, ps.Tiers.Approvals.Medium),
						High: max(p.Approvals.High, ps.Tiers.Approvals.High)}
					p.Thresholds = p.Thresholds.Merge(ps.Tiers.Thresholds)
				}
				ps.Tiers = &p
			case rules.WorkflowLockfile:
				p := rules.LockfileParams{}
				if r.Parameters != nil {
					if err := onlyParams(*r.Parameters, rules.WorkflowLockfile); err != nil {
						return err
					}
					p.Workflows = r.Parameters.LockfileWorkflows
				}
				if ps.Lockfile != nil {
					p = ps.Lockfile.Merge(p)
				}
				ps.Lockfile = &p
			case rules.RequiredEvidence:
				if r.Parameters == nil || len(r.Parameters.RequiredEvidence) == 0 {
					return invalid("rules", "required_evidence names its evidence: parameters.required_evidence")
				}
				if err := onlyParams(*r.Parameters, rules.RequiredEvidence); err != nil {
					return err
				}
				p, err := evidenceParams(ctx, l, r.Parameters.RequiredEvidence)
				if err != nil {
					return err
				}
				if ps.Evidence != nil {
					p = ps.Evidence.Merge(p)
				}
				ps.Evidence = &p
			case rules.MaxFileSize, rules.FilePathRestriction, rules.FileExtensionRestriction, rules.MaxFilePathLength,
				rules.CommitMessagePattern, rules.CommitAuthorEmailPattern, rules.CommitterEmailPattern:
				if err := pushParams(string(r.Type), r.Parameters, types, &ps); err != nil {
					return err
				}
			default:
				if r.Parameters != nil {
					return invalid("rules", "only pull_request, required_status_checks, merge_queue, workflow_policy, required_workflows, "+
						"review_tier, workflow_lockfile, required_evidence and the push rules have parameters")
				}
			}
			if !slices.Contains(types, string(r.Type)) {
				types = append(types, string(r.Type))
			}
		}
		f.rules = rules.EncodeRules(types, ps)
	}
	if actors != nil {
		out := []bypassActor{}
		for _, a := range *actors {
			if err := checkActor(ctx, l, a); err != nil {
				return err
			}
			out = append(out, bypassActor{Kind: string(a.Kind), Name: a.Name})
		}
		f.bypass, _ = json.Marshal(out)
	}
	return nil
}

func orEmptyTargets(t []api.PropertyTarget) []api.PropertyTarget {
	if t == nil {
		return []api.PropertyTarget{}
	}
	return t
}

// checkTargets checks a property condition names properties the
// enterprise defines, and for the selects and booleans, their values.
func checkTargets(ctx context.Context, eid uuid.UUID, ts []api.PropertyTarget) error {
	if len(ts) == 0 {
		return nil
	}
	defs, err := definitions(ctx, eid, nil)
	if err != nil {
		return err
	}
	for _, t := range ts {
		i := slices.IndexFunc(defs, func(d db.PropertyDefinition) bool { return d.Name == t.Name })
		if i < 0 {
			return invalid("conditions.repository_property", "the enterprise defines no property "+t.Name)
		}
		allowed := defs[i].AllowedValues
		if defs[i].Type == "true_false" {
			allowed = []string{"true", "false"}
		}
		if defs[i].Type == "string" {
			continue
		}
		for _, v := range t.Values {
			if !slices.Contains(allowed, v) {
				return invalid("conditions.repository_property", t.Name+" has no value "+v)
			}
		}
	}
	return nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// checkActor checks a bypass actor names something that exists: a repo
// role of the enterprise, a user or bot of it, and at the org and repo
// levels a team of the org.
func checkActor(ctx context.Context, l layer, a api.BypassActor) error {
	switch a.Kind {
	case api.BypassActorKindRole:
		_, err := q(ctx).FindRole(ctx, db.FindRoleParams{Level: "repo", Name: a.Name, EnterpriseID: l.eid})
		if store.NotFound(err) {
			return invalid("bypass_actors", "no repo role is named "+a.Name)
		}
		return dbErr(err)
	case api.BypassActorKindUser:
		_, err := q(ctx).FindPrincipalIn(ctx, db.FindPrincipalInParams{EnterpriseID: l.eid, Login: a.Name})
		if store.NotFound(err) {
			return invalid("bypass_actors", "no user or bot is named "+a.Name)
		}
		return dbErr(err)
	case api.BypassActorKindTeam:
		if l.level == "enterprise" {
			return nil // a team of whichever org the repo is in
		}
		rows, err := q(ctx).ListTeams(ctx, db.ListTeamsParams{OrgID: l.repoOrg, Slug: a.Name, Lim: 1})
		if err != nil {
			return internalError(err)
		}
		if len(rows) == 0 {
			return invalid("bypass_actors", "the org has no team "+a.Name)
		}
	}
	return nil
}

func dbErr(err error) error {
	if err != nil {
		return internalError(err)
	}
	return nil
}

func (s *Server) createRuleset(ctx context.Context, l layer, b *api.CreateRuleset) (api.Ruleset, error) {
	f := rulesetFields{name: b.Name, target: string(b.Target), enforcement: string(b.Enforcement)}
	actors := b.BypassActors
	if err := f.set(ctx, l, &b.Conditions, &b.Rules, &actors); err != nil {
		return api.Ruleset{}, err
	}
	if err := s.checkRequired(ctx, l, f.rules); err != nil {
		return api.Ruleset{}, err
	}
	id, err := q(ctx).CreateRuleset(ctx, db.CreateRulesetParams{EnterpriseID: l.eid, OrgID: l.oid, RepoID: l.rid,
		Name: f.name, Target: f.target, Enforcement: f.enforcement, RefInclude: f.refInclude, RefExclude: f.refExclude,
		RepoInclude: f.repoInclude, RepoExclude: f.repoExclude, PropInclude: f.propInclude, PropExclude: f.propExclude,
		Rules: f.rules, Bypass: f.bypass, Now: s.now()})
	if err != nil {
		return api.Ruleset{}, internalError(err)
	}
	r, err := getRuleset(ctx, l, id)
	if err != nil {
		return api.Ruleset{}, err
	}
	out := rulesetAPI(l, r)
	audited := stateFrom(ctx)
	audited.resource, audited.detail = "ruleset:"+id.String(), map[string]any{"ruleset": out}
	return out, nil
}

func (s *Server) updateRuleset(ctx context.Context, l layer, id uuid.UUID, b *api.UpdateRuleset) (api.Ruleset, error) {
	r, err := getRuleset(ctx, l, id)
	if err != nil {
		return api.Ruleset{}, err
	}
	was := rulesetAPI(l, r)
	f := rulesetFields{name: r.Name, target: r.Target, enforcement: r.Enforcement, refInclude: r.RefInclude,
		refExclude: r.RefExclude, repoInclude: r.RepoInclude, repoExclude: r.RepoExclude, propInclude: r.PropInclude,
		propExclude: r.PropExclude, rules: r.Rules, bypass: r.Bypass}
	if b.Name != nil {
		f.name = *b.Name
	}
	if b.Target != nil {
		f.target = string(*b.Target)
	}
	if b.Enforcement != nil {
		f.enforcement = string(*b.Enforcement)
	}
	if err := f.set(ctx, l, b.Conditions, b.Rules, b.BypassActors); err != nil {
		return api.Ruleset{}, err
	}
	if b.Rules != nil {
		if err := s.checkRequired(ctx, l, f.rules); err != nil {
			return api.Ruleset{}, err
		}
	}
	if err := q(ctx).UpdateRuleset(ctx, db.UpdateRulesetParams{ID: id, Name: f.name, Target: f.target, Enforcement: f.enforcement,
		RefInclude: f.refInclude, RefExclude: f.refExclude, RepoInclude: f.repoInclude, RepoExclude: f.repoExclude,
		PropInclude: f.propInclude, PropExclude: f.propExclude, Rules: f.rules, Bypass: f.bypass, Now: s.now()}); err != nil {
		return api.Ruleset{}, internalError(err)
	}
	r, err = getRuleset(ctx, l, id)
	if err != nil {
		return api.Ruleset{}, err
	}
	out := rulesetAPI(l, r)
	audited := stateFrom(ctx)
	audited.resource, audited.detail = "ruleset:"+id.String(), map[string]any{"ruleset": out, "was": was}
	return out, nil
}

func (s *Server) deleteRuleset(ctx context.Context, l layer, id uuid.UUID) error {
	r, err := getRuleset(ctx, l, id)
	if err != nil {
		return err
	}
	if err := q(ctx).DeleteRuleset(ctx, db.DeleteRulesetParams{ID: id, Now: s.now()}); err != nil {
		return internalError(err)
	}
	audited := stateFrom(ctx)
	audited.resource, audited.detail = "ruleset:"+id.String(), map[string]any{"ruleset": rulesetAPI(l, r)}
	return nil
}

// --- the generated handlers, per layer ---

func (s *Server) ListEnterpriseRulesets(ctx context.Context, req api.ListEnterpriseRulesetsRequestObject) (api.ListEnterpriseRulesetsResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p, err := listRulesets(ctx, l, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseRulesets200JSONResponse(p), nil
}

func (s *Server) CreateEnterpriseRuleset(ctx context.Context, req api.CreateEnterpriseRulesetRequestObject) (api.CreateEnterpriseRulesetResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.createRuleset(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateEnterpriseRuleset201JSONResponse(out), nil
}

func (s *Server) GetEnterpriseRuleset(ctx context.Context, req api.GetEnterpriseRulesetRequestObject) (api.GetEnterpriseRulesetResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := getRuleset(ctx, l, req.RulesetId)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseRuleset200JSONResponse(rulesetAPI(l, r)), nil
}

func (s *Server) UpdateEnterpriseRuleset(ctx context.Context, req api.UpdateEnterpriseRulesetRequestObject) (api.UpdateEnterpriseRulesetResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.updateRuleset(ctx, l, req.RulesetId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateEnterpriseRuleset200JSONResponse(out), nil
}

func (s *Server) DeleteEnterpriseRuleset(ctx context.Context, req api.DeleteEnterpriseRulesetRequestObject) (api.DeleteEnterpriseRulesetResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := s.deleteRuleset(ctx, l, req.RulesetId); err != nil {
		return nil, err
	}
	return api.DeleteEnterpriseRuleset204Response{}, nil
}

func (s *Server) ListOrgRulesets(ctx context.Context, req api.ListOrgRulesetsRequestObject) (api.ListOrgRulesetsResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := listRulesets(ctx, l, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgRulesets200JSONResponse(p), nil
}

func (s *Server) CreateOrgRuleset(ctx context.Context, req api.CreateOrgRulesetRequestObject) (api.CreateOrgRulesetResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.createRuleset(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgRuleset201JSONResponse(out), nil
}

func (s *Server) GetOrgRuleset(ctx context.Context, req api.GetOrgRulesetRequestObject) (api.GetOrgRulesetResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := getRuleset(ctx, l, req.RulesetId)
	if err != nil {
		return nil, err
	}
	return api.GetOrgRuleset200JSONResponse(rulesetAPI(l, r)), nil
}

func (s *Server) UpdateOrgRuleset(ctx context.Context, req api.UpdateOrgRulesetRequestObject) (api.UpdateOrgRulesetResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.updateRuleset(ctx, l, req.RulesetId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateOrgRuleset200JSONResponse(out), nil
}

func (s *Server) DeleteOrgRuleset(ctx context.Context, req api.DeleteOrgRulesetRequestObject) (api.DeleteOrgRulesetResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteRuleset(ctx, l, req.RulesetId); err != nil {
		return nil, err
	}
	return api.DeleteOrgRuleset204Response{}, nil
}

func (s *Server) ListRepoRulesets(ctx context.Context, req api.ListRepoRulesetsRequestObject) (api.ListRepoRulesetsResponseObject, error) {
	p, err := listRulesets(ctx, s.repoLayer(ctx), req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListRepoRulesets200JSONResponse(p), nil
}

func (s *Server) CreateRepoRuleset(ctx context.Context, req api.CreateRepoRulesetRequestObject) (api.CreateRepoRulesetResponseObject, error) {
	out, err := s.createRuleset(ctx, s.repoLayer(ctx), req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateRepoRuleset201JSONResponse(out), nil
}

func (s *Server) GetRepoRuleset(ctx context.Context, req api.GetRepoRulesetRequestObject) (api.GetRepoRulesetResponseObject, error) {
	l := s.repoLayer(ctx)
	r, err := getRuleset(ctx, l, req.RulesetId)
	if err != nil {
		return nil, err
	}
	return api.GetRepoRuleset200JSONResponse(rulesetAPI(l, r)), nil
}

func (s *Server) UpdateRepoRuleset(ctx context.Context, req api.UpdateRepoRulesetRequestObject) (api.UpdateRepoRulesetResponseObject, error) {
	out, err := s.updateRuleset(ctx, s.repoLayer(ctx), req.RulesetId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateRepoRuleset200JSONResponse(out), nil
}

func (s *Server) DeleteRepoRuleset(ctx context.Context, req api.DeleteRepoRulesetRequestObject) (api.DeleteRepoRulesetResponseObject, error) {
	if err := s.deleteRuleset(ctx, s.repoLayer(ctx), req.RulesetId); err != nil {
		return nil, err
	}
	return api.DeleteRepoRuleset204Response{}, nil
}

// --- applying them ---

// repoRulesets turns the store's candidate rulesets into the engine's.
func repoRulesets(rows []db.RepoRulesetsRow) []rules.Ruleset {
	out := make([]rules.Ruleset, 0, len(rows))
	for _, r := range rows {
		rs := rules.Ruleset{ID: r.ID.String(), Name: r.Name, Level: r.Level, Target: r.Target, Enforcement: r.Enforcement,
			RefInclude: r.RefInclude, RefExclude: r.RefExclude, RepoInclude: r.RepoInclude, RepoExclude: r.RepoExclude,
			Bypassed: r.Bypassed}
		var ps rules.Params
		rs.Rules, ps = rules.ParseRules(r.Rules)
		rs.SetParams(ps)
		out = append(out, rs)
	}
	return out
}

// fullRef is a branch's ref name; a full ref name stays as it is.
func fullRef(name string) string {
	if strings.HasPrefix(name, "refs/") {
		return name
	}
	return "refs/heads/" + name
}

// checkRules applies the repo's rulesets to an API write of a ref: 403
// ruleset_violation when one refuses it. Evaluate-mode hits are audited
// (in the request's transaction, so a refused request leaves none).
func (s *Server) checkRules(ctx context.Context, r *repoRow, ref string, op rules.Op, operation string) error {
	rows, err := q(ctx).RepoRulesets(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return internalError(err)
	}
	p := principalFrom(ctx)
	agent := p != nil && p.Kind == "agent"
	var kind, login string
	if p != nil {
		kind, login = p.Kind, p.Login
	}
	task := false
	if strings.HasPrefix(ref, rules.AgentBranches) {
		if task, err = q(ctx).IsAgentTaskBranch(ctx, db.IsAgentTaskBranchParams{Repo: uuid.MustParse(r.ID), Ref: ref}); err != nil {
			return internalError(err)
		}
	}
	if why := rules.AgentBranch(ref, op, kind, login, task); why != "" {
		return problem(http.StatusForbidden, "ruleset_violation", "Agent tasks' branches: "+why+".")
	}
	blocking, evaluated := rules.Check(repoRulesets(rows), rules.Repo{Name: r.Name, DefaultBranch: r.DefaultBranch}, ref, op, agent)
	for _, h := range evaluated {
		if err := s.record(ctx, AuditRecord{Event: "ruleset.evaluated", Operation: operation, Resource: "repo:" + r.ID,
			Detail: map[string]any{"ruleset": h.RulesetID, "op": op.String(), "ref": ref, "rule": h.Rule}}, ""); err != nil {
			return internalError(err)
		}
	}
	if len(blocking) > 0 {
		msgs := make([]string, len(blocking))
		for i, h := range blocking {
			msgs[i] = h.Message()
		}
		return problem(http.StatusForbidden, "ruleset_violation", strings.Join(msgs, "; ")+".")
	}
	return nil
}

func (s *Server) GetRulesForRef(ctx context.Context, req api.GetRulesForRefRequestObject) (api.GetRulesForRefResponseObject, error) {
	r := s.repoFrom(ctx)
	ref := fullRef(req.Params.Ref)
	rows, err := q(ctx).RepoRulesets(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return nil, internalError(err)
	}
	out := api.RefRules{Ref: ref, Rules: []api.AppliedRule{}}
	repo := rules.Repo{Name: r.Name, DefaultBranch: r.DefaultBranch}
	for _, rs := range repoRulesets(rows) {
		if !rules.Applies(rs, repo, ref) {
			continue
		}
		for _, t := range rs.Rules {
			ar := api.AppliedRule{Type: t, RulesetId: uuid.MustParse(rs.ID), Ruleset: rs.Name,
				Level: api.AppliedRuleLevel(rs.Level), Enforcement: api.AppliedRuleEnforcement(rs.Enforcement), Bypassed: rs.Bypassed}
			// What a pull request into the ref needs: its reviews and its
			// required checks (hags pr checks --required).
			switch {
			case t == rules.PullRequest && rs.PullRequest != nil:
				ar.Parameters = prParamsAPI(*rs.PullRequest)
			case t == rules.RequiredStatusChecks && rs.StatusChecks != nil:
				ar.Parameters = checkParamsAPI(*rs.StatusChecks)
			}
			out.Rules = append(out.Rules, ar)
		}
	}
	return api.GetRulesForRef200JSONResponse(out), nil
}

// checkRequired checks a ruleset's required workflows: each in a repo of
// the ruleset's enterprise that the caller can read, at a ref that has
// it. The rule runs it in every repo it applies to, so whoever sets it
// must be able to see it.
func (s *Server) checkRequired(ctx context.Context, l layer, raw []byte) error {
	_, ps := rules.ParseRules(raw)
	if ps.Workflows == nil {
		return nil
	}
	for _, w := range ps.Workflows.Workflows {
		owner, name, _ := strings.Cut(w.Repository, "/")
		bad := func(why string) error {
			return invalid("rules", "required workflow "+w.Key()+": "+why)
		}
		a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: owner, Name: name})
		if store.NotFound(err) || err == nil && (a.Deleted || !slices.Contains(a.Effective, "repo.contents.read")) {
			return bad("no repository you can read")
		}
		if err != nil {
			return internalError(err)
		}
		row, err := q(ctx).GetRepo(ctx, a.RepoID)
		if err != nil {
			return internalError(err)
		}
		src := fromGetRepo(row)
		if src.Enterprise != l.eid.String() {
			return bad("the repository is in another enterprise")
		}
		body, _, _, err := s.git.RawBlob(ctx, src.key(), w.Ref, w.Path)
		if isNotFound(err) {
			return bad("no such file at that ref")
		}
		if err != nil {
			return gitError(err)
		}
		if _, err := io.Copy(io.Discard, io.LimitReader(body, actions.MaxWorkflowSize+1)); err != nil {
			return gitError(err)
		}
	}
	return nil
}

// pushParams reads a push rule's parameters into ps: each push rule once
// a ruleset, with what it needs.
func pushParams(rule string, p *api.PullRequestRuleParameters, types []string, ps *rules.Params) error {
	if slices.Contains(types, rule) {
		return invalid("rules", rule+" appears once in a ruleset")
	}
	need := map[string]string{
		rules.MaxFileSize:              "max_file_size names its limit: parameters.max_file_size, in MiB",
		rules.FilePathRestriction:      "file_path_restriction names its paths: parameters.restricted_file_paths",
		rules.FileExtensionRestriction: "file_extension_restriction names its extensions: parameters.restricted_file_extensions",
		rules.MaxFilePathLength:        "max_file_path_length names its limit: parameters.max_file_path_length",
	}
	if p == nil {
		if msg, ok := need[rule]; ok {
			return invalid("rules", msg)
		}
		return invalid("rules", rule+" names its pattern: parameters.operator and parameters.pattern")
	}
	if err := onlyParams(*p, rule); err != nil {
		return err
	}
	if slices.Contains(rules.PatternRules, rule) {
		pp := rules.PatternParams{Name: p.Name, Pattern: p.Pattern, Negate: p.Negate}
		if p.Operator != nil {
			pp.Operator = string(*p.Operator)
		}
		if msg := pp.Check(); msg != "" {
			return invalid("rules", rule+": "+msg)
		}
		if ps.Patterns == nil {
			ps.Patterns = map[string]rules.PatternParams{}
		}
		ps.Patterns[rule] = pp
		return nil
	}
	f := rules.FileParams{MaxFileSize: p.MaxFileSize, MaxPathLength: p.MaxFilePathLength}
	switch rule {
	case rules.MaxFileSize:
		if f.MaxFileSize < 1 || f.MaxFileSize > rules.MaxFileSizeMiB {
			return invalid("rules", fmt.Sprintf("max_file_size is 1 to %d MiB", rules.MaxFileSizeMiB))
		}
	case rules.MaxFilePathLength:
		if f.MaxPathLength < 1 || f.MaxPathLength > rules.MaxPathLength {
			return invalid("rules", fmt.Sprintf("max_file_path_length is 1 to %d bytes", rules.MaxPathLength))
		}
	case rules.FilePathRestriction:
		if len(p.RestrictedFilePaths) == 0 || len(p.RestrictedFilePaths) > rules.MaxRestricted {
			return invalid("rules", need[rule])
		}
		for _, g := range p.RestrictedFilePaths {
			if !rules.ValidPattern(g) || strings.HasPrefix(g, "~") {
				return invalid("rules", "not a path pattern: "+g)
			}
			if !slices.Contains(f.Paths, g) {
				f.Paths = append(f.Paths, g)
			}
		}
	case rules.FileExtensionRestriction:
		if len(p.RestrictedFileExtensions) == 0 || len(p.RestrictedFileExtensions) > rules.MaxRestricted {
			return invalid("rules", need[rule])
		}
		for _, x := range p.RestrictedFileExtensions {
			e, ok := rules.Extension(x)
			if !ok {
				return invalid("rules", "not an extension: "+x)
			}
			if !slices.Contains(f.Extensions, e) {
				f.Extensions = append(f.Extensions, e)
			}
		}
	}
	if ps.Files == nil {
		ps.Files = &rules.FileParams{}
	}
	*ps.Files = ps.Files.With(rule, f)
	return nil
}
