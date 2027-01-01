// Package rules is the skeleton of Hagane's layered rules engine: rulesets
// at the enterprise, org and repo levels that restrict what may happen to
// matching refs. Every layer applies, so the most restrictive wins; a
// ruleset's bypass actors are exempt from it alone, and agents never are.
// A ruleset in evaluate mode blocks nothing: its would-be violations are
// reported (and audited) so a policy can be tried before it is enforced.
//
// The store selects the rulesets that may apply to a repo and works out
// whether the caller bypasses each (hagane_repo_rulesets); this package
// matches refs and repo names and decides. Hagane's API asks it before a
// branch write, and over git the AuthzProvider and policy hook ask it, so
// git pushes and API writes meet the same rules.
package rules

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Op is what is being done to a ref.
type Op int

const (
	// Create creates a ref.
	Create Op = iota
	// Update moves an existing ref (fast-forward or not).
	Update
	// ForcePush moves a ref in a way that may not fast-forward: gitdb asks
	// it for every update, and its refusal refuses only a non-fast-forward.
	ForcePush
	// Delete deletes a ref.
	Delete
	// Write creates or updates a ref, unknown which: gitdb's OP_WRITE,
	// without the policy hook to tell. Both creation and update rules
	// refuse it, so a ruleset fails closed.
	Write
	// Touch is a change to a ref decided precisely elsewhere (OP_WRITE
	// when Hagane's policy hook sees the push): only the agents rule,
	// which refuses any change, applies.
	Touch
	// Merge moves a branch by merging a pull request into it: the
	// pull_request rule lets it through (its requirements are checked by
	// the merge), the update rule doesn't.
	Merge
)

func (o Op) String() string {
	return [...]string{"create", "update", "force_push", "delete", "write", "touch", "merge"}[o]
}

// Rule types.
const (
	// Creation: nobody may create a matching ref.
	Creation = "creation"
	// UpdateRule: nobody may move a matching ref.
	UpdateRule = "update"
	// Deletion: nobody may delete a matching ref.
	Deletion = "deletion"
	// NonFastForward: nobody may force-push a matching ref.
	NonFastForward = "non_fast_forward"
	// Agents: agents may not create, update or delete a matching ref.
	Agents = "agents"
	// PullRequest: a matching branch moves only by merging a pull request,
	// which must meet the rule's parameters.
	PullRequest = "pull_request"
	// RequiredStatusChecks: a pull request into a matching branch merges
	// only once its head's required commit statuses succeed.
	RequiredStatusChecks = "required_status_checks"
	// MergeQueue: a pull request into a matching branch merges through the
	// branch's merge queue, where its required checks run on the branch's
	// tip with the entries ahead of it merged; mergePull is refused.
	MergeQueue = "merge_queue"
	// RequiredLinearHistory: no merge commits reach a matching branch, by
	// push or by merging (a pull request merges by squash or rebase).
	RequiredLinearHistory = "required_linear_history"
	// RequiredSignatures: every commit that reaches a matching branch has
	// a verified signature: its pusher's, or gitdb's for what Hagane
	// wrote.
	RequiredSignatures = "required_signatures"
	// WorkflowPolicy sets the trusted-workflow knobs for runs on a matching
	// ref (S4 A8): which agent runs wait for approval, what an agent run's
	// token and OIDC may do, and which fork pull requests need approval.
	// It refuses no write.
	WorkflowPolicy = "workflow_policy"
	// RequiredWorkflows runs workflows from other repositories, pinned, on
	// every push to a matching branch and every pull request into one; a
	// pull request merges only once they've succeeded on its head.
	RequiredWorkflows = "required_workflows"
	// ReviewTier gives a pull request into a matching branch a review
	// tier (S5, G6): its paths set a floor, the code graph can raise it,
	// and merging needs the tier's approvals. It refuses no write.
	ReviewTier = "review_tier"
	// WorkflowLockfile is GitHub's Require lockfile policy, for runs on a
	// matching ref: a workflow it targets runs only if the workflow
	// lockfile (.github/workflows/actions.lock) has it. It refuses no
	// write.
	WorkflowLockfile = "workflow_lockfile"
	// LicenceCompliance blocks merging a pull request into a matching
	// branch while it brings in a dependency whose licence the licence
	// policies deny (docs/design/licence-compliance.md). It refuses no
	// write.
	LicenceCompliance = "licence_compliance"
	// RequiredEvidence blocks merging a pull request into a matching
	// branch until each piece of evidence it names has a latest version
	// on the head, written by one of the piece's writers from the base
	// repo, and signed where it says (docs/design/evidence.md decision
	// 15). It refuses no write.
	RequiredEvidence = "required_evidence"
)

// Types are the rule types, for validation.
var Types = []string{Creation, UpdateRule, Deletion, NonFastForward, Agents, PullRequest, RequiredStatusChecks, MergeQueue,
	RequiredLinearHistory, RequiredSignatures, WorkflowPolicy, RequiredWorkflows, ReviewTier, WorkflowLockfile, LicenceCompliance,
	RequiredEvidence, MaxFileSize, FilePathRestriction, FileExtensionRestriction, MaxFilePathLength,
	CommitMessagePattern, CommitAuthorEmailPattern, CommitterEmailPattern}

// Ruleset is a ruleset as it applies to one caller on one repo.
type Ruleset struct {
	ID, Name, Level          string // level: enterprise, org or repo
	Target                   string // branch or tag
	Enforcement              string // active or evaluate (disabled ones aren't loaded)
	RefInclude, RefExclude   []string
	RepoInclude, RepoExclude []string
	Rules                    []string // rule types
	PullRequest              *PullRequestParams
	StatusChecks             *StatusCheckParams
	MergeQueue               *QueueParams
	Policy                   *PolicyParams
	Workflows                *WorkflowParams
	Tiers                    *TierParams
	Lockfile                 *LockfileParams
	Evidence                 *EvidenceParams
	Files                    *FileParams              // the file rules'
	Patterns                 map[string]PatternParams // the pattern rules', by type
	Bypassed                 bool                     // the caller is one of its bypass actors
}

// SetParams sets the parameters of its rules that have them.
func (rs *Ruleset) SetParams(ps Params) {
	rs.PullRequest, rs.StatusChecks, rs.MergeQueue, rs.Policy = ps.PullRequest, ps.StatusChecks, ps.MergeQueue, ps.Policy
	rs.Workflows, rs.Tiers, rs.Lockfile, rs.Evidence = ps.Workflows, ps.Tiers, ps.Lockfile, ps.Evidence
	rs.Files, rs.Patterns = ps.Files, ps.Patterns
}

// Review tiers, least to most.
const (
	TierLow    = "low"
	TierMedium = "medium"
	TierHigh   = "high"
)

// TierRank orders the tiers: low 0, medium 1, high 2.
func TierRank(t string) int {
	switch t {
	case TierMedium:
		return 1
	case TierHigh:
		return 2
	}
	return 0
}

// TierParams are the review_tier rule's.
type TierParams struct {
	Paths     []TierPaths   `json:"tier_paths"`
	Approvals TierApprovals `json:"tier_approvals"`
	// Thresholds are the graph's; what's unset is the default's.
	Thresholds TierThresholds `json:"tier_thresholds,omitzero"`
}

// TierThresholds are the graph's figures at which a pull request is at
// least medium or high.
type TierThresholds struct {
	Medium TierThreshold `json:"medium,omitzero"`
	High   TierThreshold `json:"high,omitzero"`
}

// TierThreshold is one tier's: the tier applies once any figure is at
// least its threshold. 0 is the default's.
type TierThreshold struct {
	Dependents     int `json:"dependents,omitempty"`
	DependentFiles int `json:"dependent_files,omitempty"`
	Communities    int `json:"communities,omitempty"`
}

// DefaultThresholds are the thresholds when no rule sets them: medium at
// any dependent or two communities; high at 25 dependents, 10 dependent
// files or four communities.
var DefaultThresholds = TierThresholds{
	Medium: TierThreshold{Dependents: 1, DependentFiles: 1, Communities: 2},
	High:   TierThreshold{Dependents: 25, DependentFiles: 10, Communities: 4},
}

// fields are a threshold's figures, by their JSON names.
func (t *TierThreshold) fields() []struct {
	Name string
	V    *int
} {
	return []struct {
		Name string
		V    *int
	}{{"dependents", &t.Dependents}, {"dependent_files", &t.DependentFiles}, {"communities", &t.Communities}}
}

// Defaulted fills what's unset from DefaultThresholds.
func (t TierThresholds) Defaulted() TierThresholds {
	d := DefaultThresholds
	for _, p := range []struct{ t, d *TierThreshold }{{&t.Medium, &d.Medium}, {&t.High, &d.High}} {
		df := p.d.fields()
		for i, f := range p.t.fields() {
			if *f.V == 0 {
				*f.V = *df[i].V
			}
		}
	}
	return t
}

// Check says what's wrong with thresholds, or "" when nothing is: each is
// positive, and, with the defaults filled in, medium's is at most high's.
func (t TierThresholds) Check() string {
	for _, tt := range []struct {
		tier string
		t    *TierThreshold
	}{{TierMedium, &t.Medium}, {TierHigh, &t.High}} {
		for _, f := range tt.t.fields() {
			if *f.V < 0 {
				return fmt.Sprintf("tier_thresholds' %s %s is a positive number", tt.tier, f.Name)
			}
		}
	}
	d := t.Defaulted()
	hf := d.High.fields()
	for i, f := range d.Medium.fields() {
		if *f.V > *hf[i].V {
			return fmt.Sprintf("tier_thresholds' medium %s (%d) is above high's (%d)", f.Name, *f.V, *hf[i].V)
		}
	}
	return ""
}

// Merge combines two rules' thresholds as Thresholds does, the lower of
// each with what's unset counting as the default's; what's left at the
// default's is unset.
func (t TierThresholds) Merge(o TierThresholds) TierThresholds {
	a, b, d := t.Defaulted(), o.Defaulted(), DefaultThresholds
	for _, p := range []struct{ a, b, d *TierThreshold }{{&a.Medium, &b.Medium, &d.Medium}, {&a.High, &b.High, &d.High}} {
		bf, df := p.b.fields(), p.d.fields()
		for i, f := range p.a.fields() {
			if *f.V = min(*f.V, *bf[i].V); *f.V == *df[i].V {
				*f.V = 0
			}
		}
	}
	return a
}

// AppliedThresholds are the thresholds for a merge, and the ruleset each
// came from, by tier and figure (absent: the default's).
type AppliedThresholds struct {
	TierThresholds
	From map[string]map[string]string
}

// Thresholds combine the rules' thresholds: each rule's unset ones are the
// default's, and the lowest of each wins. A value comes from the first
// rule that sets it to the lowest; when none sets it, it's the default's.
// With no rules, they are all the default's.
func Thresholds(rs []TierRule) AppliedThresholds {
	out := AppliedThresholds{TierThresholds: DefaultThresholds,
		From: map[string]map[string]string{TierMedium: {}, TierHigh: {}}}
	for n, r := range rs {
		d, set := r.Params.Thresholds.Defaulted(), r.Params.Thresholds
		for _, p := range []struct {
			tier         string
			out, d, mine *TierThreshold
		}{{TierMedium, &out.Medium, &d.Medium, &set.Medium}, {TierHigh, &out.High, &d.High, &set.High}} {
			df, mf := p.d.fields(), p.mine.fields()
			for i, f := range p.out.fields() {
				v, from := *df[i].V, out.From[p.tier]
				switch {
				case n == 0 || v < *f.V:
					*f.V = v
					delete(from, f.Name)
					if *mf[i].V != 0 {
						from[f.Name] = r.Ruleset
					}
				case v == *f.V && *mf[i].V != 0 && from[f.Name] == "":
					from[f.Name] = r.Ruleset
				}
			}
		}
	}
	return out
}

// TierPaths are the globs that set a pull request's tier to Tier at
// least.
type TierPaths struct {
	Tier  string   `json:"tier"`
	Paths []string `json:"paths"`
}

// TierApprovals are the approvals merging needs at each tier.
type TierApprovals struct {
	Medium int `json:"medium,omitempty"`
	High   int `json:"high,omitempty"`
}

// For is the approvals at tier t.
func (a TierApprovals) For(t string) int {
	switch t {
	case TierMedium:
		return a.Medium
	case TierHigh:
		return a.High
	}
	return 0
}

// Floor is the highest tier whose globs match a changed path (low when
// none does), and the paths that match each tier.
func (p TierParams) Floor(changed []string) (string, map[string][]string) {
	tier, matched := TierLow, map[string][]string{}
	for _, f := range changed {
		best := ""
		for _, tp := range p.Paths {
			if TierRank(tp.Tier) <= TierRank(best) {
				continue
			}
			for _, g := range tp.Paths {
				if Match(g, f) {
					best = tp.Tier
					break
				}
			}
		}
		if best == "" {
			continue
		}
		matched[best] = append(matched[best], f)
		if TierRank(best) > TierRank(tier) {
			tier = best
		}
	}
	return tier, matched
}

// TierRule is a review_tier rule that applies to a merge.
type TierRule struct {
	Hit
	Params   TierParams
	Bypassed bool
}

// TierRules are the review_tier rules that apply to a merge into ref.
func TierRules(sets []Ruleset, repo Repo, ref string) []TierRule {
	var out []TierRule
	for _, rs := range sets {
		if rs.Tiers == nil || !Applies(rs, repo, ref) {
			continue
		}
		out = append(out, TierRule{Hit: Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: ReviewTier,
			Evaluate: rs.Enforcement == "evaluate"}, Params: *rs.Tiers, Bypassed: rs.Bypassed})
	}
	return out
}

// LicenceRule is a licence_compliance rule that applies to a merge.
type LicenceRule struct {
	Hit
	Bypassed bool
}

// LicenceRules are the licence_compliance rules that apply to a merge into
// ref.
func LicenceRules(sets []Ruleset, repo Repo, ref string) []LicenceRule {
	var out []LicenceRule
	for _, rs := range sets {
		if !slices.Contains(rs.Rules, LicenceCompliance) || !Applies(rs, repo, ref) {
			continue
		}
		out = append(out, LicenceRule{Hit: Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: LicenceCompliance,
			Evaluate: rs.Enforcement == "evaluate"}, Bypassed: rs.Bypassed})
	}
	return out
}

// EvidenceParams are the required_evidence rule's.
type EvidenceParams struct {
	Evidence []EvidenceRequirement `json:"required_evidence"`
}

// EvidenceRequirement is a piece of evidence a pull request needs: by
// name (matched without regard to case), written by one of Writers, and
// with Signed, signed and verified.
type EvidenceRequirement struct {
	Name    string           `json:"name"`
	Writers []EvidenceWriter `json:"writers"`
	Signed  bool             `json:"signed,omitempty"`
}

// Evidence writers' kinds.
const (
	WriterUser  = "user"
	WriterBot   = "bot"
	WriterAgent = "agent"
	WriterTeam  = "team"
)

// EvidenceWriter is who may write the version that counts: a user, bot or
// agent by login, or a team of the repo's org by slug.
type EvidenceWriter struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Merge combines one ruleset's required_evidence rules: a name given
// twice is one piece, which any writer of either may write, and which is
// signed if either says so.
func (p EvidenceParams) Merge(o EvidenceParams) EvidenceParams {
	for _, r := range o.Evidence {
		i := slices.IndexFunc(p.Evidence, func(x EvidenceRequirement) bool { return strings.EqualFold(x.Name, r.Name) })
		if i < 0 {
			p.Evidence = append(p.Evidence, r)
			continue
		}
		cur := &p.Evidence[i]
		cur.Signed = cur.Signed || r.Signed
		for _, w := range r.Writers {
			if !slices.ContainsFunc(cur.Writers, func(x EvidenceWriter) bool { return x.Kind == w.Kind && strings.EqualFold(x.Name, w.Name) }) {
				cur.Writers = append(cur.Writers, w)
			}
		}
	}
	return p
}

// EvidenceRule is a required_evidence rule that applies to a merge.
type EvidenceRule struct {
	Hit
	Params   EvidenceParams
	Bypassed bool
}

// EvidenceRules are the required_evidence rules that apply to a merge into
// ref: evaluate-mode ones too (they only report).
func EvidenceRules(sets []Ruleset, repo Repo, ref string) []EvidenceRule {
	var out []EvidenceRule
	for _, rs := range sets {
		if rs.Evidence == nil || len(rs.Evidence.Evidence) == 0 || !Applies(rs, repo, ref) {
			continue
		}
		out = append(out, EvidenceRule{Hit: Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: RequiredEvidence,
			Evaluate: rs.Enforcement == "evaluate"}, Params: *rs.Evidence, Bypassed: rs.Bypassed})
	}
	return out
}

// WorkflowParams are the required_workflows rule's.
type WorkflowParams struct {
	Workflows []RequiredWorkflow `json:"workflows"`
}

// RequiredWorkflow is a workflow file of another repository at a pinned
// ref: a commit's full sha, or a tag (refs/tags/NAME).
type RequiredWorkflow struct {
	Repository string `json:"repository"` // OWNER/REPO
	Path       string `json:"path"`
	Ref        string `json:"ref"`
}

// Key is its runs' workflow: OWNER/REPO/PATH@REF, which no file of the
// target repo can be.
func (w RequiredWorkflow) Key() string { return w.Repository + "/" + w.Path + "@" + w.Ref }

// Merge combines params: every workflow.
func (p WorkflowParams) Merge(o WorkflowParams) WorkflowParams {
	for _, w := range o.Workflows {
		if !slices.Contains(p.Workflows, w) {
			p.Workflows = append(p.Workflows, w)
		}
	}
	return p
}

// Required is a required workflow for a ref, and the rule that requires
// it.
type Required struct {
	Hit
	RequiredWorkflow
	Bypassed bool
}

// RequiredFor are the required workflows for runs on, and merges into,
// ref: evaluate-mode ones too (they run, and only report).
func RequiredFor(sets []Ruleset, repo Repo, ref string) []Required {
	var out []Required
	for _, rs := range sets {
		if rs.Workflows == nil || !Applies(rs, repo, ref) {
			continue
		}
		for _, w := range rs.Workflows.Workflows {
			out = append(out, Required{Hit: Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: RequiredWorkflows,
				Evaluate: rs.Enforcement == "evaluate"}, RequiredWorkflow: w, Bypassed: rs.Bypassed})
		}
	}
	return out
}

// LockfileParams are the workflow_lockfile rule's.
type LockfileParams struct {
	// Workflows are globs of the workflow paths it requires the lockfile
	// for, such as .github/workflows/release.yml; none is every workflow.
	Workflows []string `json:"lockfile_workflows,omitempty"`
}

// Merge combines params: every glob, and every workflow when either has
// none.
func (p LockfileParams) Merge(o LockfileParams) LockfileParams {
	if len(p.Workflows) == 0 || len(o.Workflows) == 0 {
		return LockfileParams{}
	}
	for _, g := range o.Workflows {
		if !slices.Contains(p.Workflows, g) {
			p.Workflows = append(p.Workflows, g)
		}
	}
	return p
}

// Targets says the rule requires the lockfile for the workflow at path.
func (p LockfileParams) Targets(path string) bool {
	if len(p.Workflows) == 0 {
		return true
	}
	return slices.ContainsFunc(p.Workflows, func(g string) bool { return Match(g, path) })
}

// LockfileRule is a workflow_lockfile rule that applies to a run.
type LockfileRule struct {
	Hit
	Params LockfileParams
}

// Lockfiles are the workflow_lockfile rules for runs on ref, evaluate-mode
// ones too (they only report). Bypass actors don't exempt a run from one,
// as with workflow_policy: a run isn't its actor's write.
func Lockfiles(sets []Ruleset, repo Repo, ref string) []LockfileRule {
	var out []LockfileRule
	for _, rs := range sets {
		if rs.Lockfile == nil || !Applies(rs, repo, ref) {
			continue
		}
		out = append(out, LockfileRule{Hit: Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: WorkflowLockfile,
			Evaluate: rs.Enforcement == "evaluate"}, Params: *rs.Lockfile})
	}
	return out
}

// PolicyParams are the workflow_policy rule's.
type PolicyParams struct {
	// AgentApproval is which agent runs wait for approval: never (the
	// default), paths (those whose change touches AgentApprovalPaths) or
	// tier (all but runs of a low-tier pull request) or always.
	AgentApproval      string   `json:"agent_approval,omitempty"`
	AgentApprovalPaths []string `json:"agent_approval_paths,omitempty"`
	// AgentOIDC lets an agent run's jobs ask for OIDC tokens (subject
	// repo:o/r:agent:...).
	AgentOIDC bool `json:"agent_oidc,omitempty"`
	// AgentPermissions are what an agent run's token may write, by
	// GitHub permissions: key (contents, pull-requests, ...): write or
	// read. What isn't listed, it reads at most.
	AgentPermissions map[string]string `json:"agent_token_permissions,omitempty"`
	// ForkApproval is which fork pull requests' runs wait: all_untrusted
	// (the default: from anyone without write or a trust grant) or
	// first_time (only from those with no merged pull request here).
	ForkApproval string `json:"fork_approval,omitempty"`
	// AgentInputs are the secrets and variables agent runs get (only the
	// policy file grants them; agentinputs.go).
	AgentInputs []AgentInput `json:"-"`
}

// Approval levels, least to most.
var approvalLevel = map[string]int{"": 0, "never": 0, "paths": 1, "tier": 2, "always": 3}

// Merge combines two policies, most restrictive: the stricter approval
// (paths combined), OIDC, write permissions, secrets and variables only if
// both grant them, first_time only if both say so.
func (p PolicyParams) Merge(o PolicyParams) PolicyParams {
	out := PolicyParams{AgentOIDC: p.AgentOIDC && o.AgentOIDC, AgentPermissions: map[string]string{}}
	out.AgentApproval = p.AgentApproval
	if approvalLevel[o.AgentApproval] > approvalLevel[p.AgentApproval] {
		out.AgentApproval = o.AgentApproval
	}
	for _, g := range append(slices.Clone(p.AgentApprovalPaths), o.AgentApprovalPaths...) {
		if !slices.Contains(out.AgentApprovalPaths, g) {
			out.AgentApprovalPaths = append(out.AgentApprovalPaths, g)
		}
	}
	for k, v := range p.AgentPermissions {
		if v == "write" && o.AgentPermissions[k] == "write" {
			out.AgentPermissions[k] = "write"
		}
	}
	if p.ForkApproval == "first_time" && o.ForkApproval == "first_time" {
		out.ForkApproval = "first_time"
	}
	out.AgentInputs = mergeAgentInputs(p.AgentInputs, o.AgentInputs)
	return out
}

// NeedsApproval says an agent run whose change touches changed (all
// unknown when !known), of a pull request at review tier tier ("" for a
// run of no pull request, or one whose tier isn't known), waits for
// approval under p.
func (p PolicyParams) NeedsApproval(changed []string, known bool, tier string) bool {
	switch p.AgentApproval {
	case "always":
		return true
	case "tier":
		return tier != TierLow
	case "paths":
		if !known {
			return true
		}
		for _, f := range changed {
			for _, g := range p.AgentApprovalPaths {
				if Match(g, f) {
					return true
				}
			}
		}
	}
	return false
}

// Policy is the workflow_policy for runs on ref: the active ones that
// apply, merged (evaluate-mode ones change nothing); ok is false when none
// does.
func Policy(sets []Ruleset, repo Repo, ref string) (p PolicyParams, ok bool) {
	for _, rs := range sets {
		if rs.Policy == nil || rs.Enforcement == "evaluate" || !Applies(rs, repo, ref) {
			continue
		}
		if !ok {
			p, ok = *rs.Policy, true
			continue
		}
		p = p.Merge(*rs.Policy)
	}
	return p, ok
}

// QueueParams are the merge_queue rule's.
type QueueParams struct {
	// Method is how entries merge: merge, squash or rebase.
	Method string `json:"merge_method"`
	// MaxEntries is how many entries a batch builds at once: 1-100.
	MaxEntries int `json:"max_entries_to_build"`
	// TimeoutMinutes is how long a batch's checks have to report, after
	// which those still pending fail: 1-360.
	TimeoutMinutes int `json:"check_response_timeout_minutes"`
}

// Defaulted fills what's unset: merge, 5 entries, 60 minutes.
func (p QueueParams) Defaulted() QueueParams {
	if p.Method == "" {
		p.Method = "merge"
	}
	if p.MaxEntries <= 0 {
		p.MaxEntries = 5
	}
	if p.TimeoutMinutes <= 0 {
		p.TimeoutMinutes = 60
	}
	return p
}

// QueueRule is the merge_queue rule a branch's merges go through.
type QueueRule struct {
	Hit
	Params   QueueParams
	Bypassed bool
}

// Queue is the merge_queue rule for merges into ref: the first active one
// that applies (evaluate-mode ones queue nothing). Nil: no queue.
func Queue(sets []Ruleset, repo Repo, ref string) *QueueRule {
	for _, rs := range sets {
		if rs.MergeQueue == nil || rs.Enforcement == "evaluate" || !Applies(rs, repo, ref) {
			continue
		}
		return &QueueRule{Hit: Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: MergeQueue},
			Params: rs.MergeQueue.Defaulted(), Bypassed: rs.Bypassed}
	}
	return nil
}

// PullRequestParams are the pull_request rule's: what a pull request needs
// before it merges.
type PullRequestParams struct {
	// RequiredApprovals is how many approvals, from those who may merge
	// (not the author), it needs: 0-10.
	RequiredApprovals int `json:"required_approving_review_count"`
	// DismissStale counts only approvals of the head as it is now.
	DismissStale bool `json:"dismiss_stale_reviews_on_push"`
	// CodeOwners needs an approval from an owner (CODEOWNERS) of each
	// changed file that has one.
	CodeOwners bool `json:"require_code_owner_review"`
	// Threads needs every line-comment thread resolved.
	Threads bool `json:"required_review_thread_resolution"`
	// LastPush leaves out the approval of whoever pushed the head as it is
	// now (and of the human an agent pusher acts for), as GitHub's
	// require_last_push_approval: someone else must approve.
	LastPush bool `json:"require_last_push_approval"`
}

// StatusCheckParams are the required_status_checks rule's.
type StatusCheckParams struct {
	// Contexts are the statuses that must succeed on the head.
	Contexts []string `json:"required_status_checks"`
	// Sources are the sources set for contexts (SourceActions, SourceAny);
	// one not here takes DefaultSource's.
	Sources map[string]string `json:"required_status_check_sources,omitempty"`
	// Strict needs the head up to date with the base (none of its commits
	// missing), so the checks ran on what will merge.
	Strict bool `json:"strict_required_status_checks_policy"`
}

// A required status check's sources: which statuses satisfy it.
const (
	// SourceActions: only those Hagane Actions wrote for a job.
	SourceActions = "actions"
	// SourceAny: any status in the context.
	SourceAny = "any"
)

// actionsContext is the shape of an Actions job's status context,
// "<workflow> / <job> (<event>)" (hagane_actions_status).
var actionsContext = regexp.MustCompile(`^.+ / .+ \([a-z_]+\)$`)

// ActionsShaped: context could be an Actions job's. Actions cuts one to
// 255 characters, losing the event, so a cut one with a " / " is too.
func ActionsShaped(context string) bool {
	return actionsContext.MatchString(context) || (utf8.RuneCountInString(context) >= 255 && strings.Contains(context, " / "))
}

// DefaultSource is a context's source when its rule doesn't set one:
// Actions' for one in the shape of an Actions job's, so a token that may
// post statuses can't pass a job's check by posting its context; any for
// others, as outside CI's.
func DefaultSource(context string) string {
	if ActionsShaped(context) {
		return SourceActions
	}
	return SourceAny
}

// Source is the source that satisfies context.
func (p StatusCheckParams) Source(context string) string {
	if s := p.Sources[context]; s != "" {
		return s
	}
	return DefaultSource(context)
}

// Merge combines params: every context, Actions' source if either's is,
// strict if either is.
func (p StatusCheckParams) Merge(o StatusCheckParams) StatusCheckParams {
	p.Sources = maps.Clone(p.Sources)
	set := func(c, src string) {
		if p.Sources == nil {
			p.Sources = map[string]string{}
		}
		p.Sources[c] = src
	}
	for _, c := range o.Contexts {
		if !slices.Contains(p.Contexts, c) {
			p.Contexts = append(p.Contexts, c)
			if src, ok := o.Sources[c]; ok {
				set(c, src)
			}
		} else if o.Source(c) == SourceActions && p.Source(c) != SourceActions {
			set(c, SourceActions)
		}
	}
	p.Strict = p.Strict || o.Strict
	return p
}

// Merge combines params, most restrictive.
func (p PullRequestParams) Merge(o PullRequestParams) PullRequestParams {
	p.RequiredApprovals = max(p.RequiredApprovals, o.RequiredApprovals)
	p.DismissStale = p.DismissStale || o.DismissStale
	p.CodeOwners = p.CodeOwners || o.CodeOwners
	p.Threads = p.Threads || o.Threads
	p.LastPush = p.LastPush || o.LastPush
	return p
}

// storedRule is one element of a ruleset's stored rules: a type alone, or
// (pull_request, required_status_checks) a type with parameters.
type storedRule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters,omitempty"`
}

// Params are the parameters of a ruleset's rules that have them.
type Params struct {
	PullRequest  *PullRequestParams
	StatusChecks *StatusCheckParams
	MergeQueue   *QueueParams
	Policy       *PolicyParams
	Workflows    *WorkflowParams
	Tiers        *TierParams
	Lockfile     *LockfileParams
	Evidence     *EvidenceParams
	Files        *FileParams
	Patterns     map[string]PatternParams
}

// ParseRules reads a ruleset's stored rules: their types, and the
// parameters of those that have them.
func ParseRules(raw []byte) (types []string, ps Params) {
	var elems []json.RawMessage
	_ = json.Unmarshal(raw, &elems)
	for _, e := range elems {
		var t string
		if json.Unmarshal(e, &t) == nil {
			types = append(types, t)
			continue
		}
		var r storedRule
		if json.Unmarshal(e, &r) != nil || r.Type == "" {
			continue
		}
		types = append(types, r.Type)
		switch r.Type {
		case PullRequest:
			p := PullRequestParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.PullRequest = &p
		case RequiredStatusChecks:
			p := StatusCheckParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.StatusChecks = &p
		case MergeQueue:
			p := QueueParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.MergeQueue = &p
		case WorkflowPolicy:
			p := PolicyParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.Policy = &p
		case RequiredWorkflows:
			p := WorkflowParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.Workflows = &p
		case ReviewTier:
			p := TierParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.Tiers = &p
		case WorkflowLockfile:
			p := LockfileParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.Lockfile = &p
		case RequiredEvidence:
			p := EvidenceParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			ps.Evidence = &p
		case MaxFileSize, FilePathRestriction, FileExtensionRestriction, MaxFilePathLength:
			p := FileParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			if ps.Files == nil {
				ps.Files = &FileParams{}
			}
			*ps.Files = ps.Files.With(r.Type, p)
		case CommitMessagePattern, CommitAuthorEmailPattern, CommitterEmailPattern:
			p := PatternParams{}
			_ = json.Unmarshal(r.Parameters, &p)
			if ps.Patterns == nil {
				ps.Patterns = map[string]PatternParams{}
			}
			ps.Patterns[r.Type] = p
		}
	}
	return types, ps
}

// EncodeRules is ParseRules' inverse: types as strings, those with
// parameters as objects.
func EncodeRules(types []string, ps Params) []byte {
	out := make([]any, 0, len(types))
	for _, t := range types {
		var params any
		switch t {
		case PullRequest:
			params = PullRequestParams{}
			if ps.PullRequest != nil {
				params = *ps.PullRequest
			}
		case RequiredStatusChecks:
			p := StatusCheckParams{Contexts: []string{}}
			if ps.StatusChecks != nil {
				p = *ps.StatusChecks
			}
			params = p
		case MergeQueue:
			p := QueueParams{}
			if ps.MergeQueue != nil {
				p = *ps.MergeQueue
			}
			params = p.Defaulted()
		case WorkflowPolicy:
			p := PolicyParams{}
			if ps.Policy != nil {
				p = *ps.Policy
			}
			params = p
		case RequiredWorkflows:
			p := WorkflowParams{Workflows: []RequiredWorkflow{}}
			if ps.Workflows != nil {
				p = *ps.Workflows
			}
			params = p
		case ReviewTier:
			p := TierParams{Paths: []TierPaths{}}
			if ps.Tiers != nil {
				p = *ps.Tiers
			}
			params = p
		case WorkflowLockfile:
			p := LockfileParams{}
			if ps.Lockfile != nil {
				p = *ps.Lockfile
			}
			params = p
		case RequiredEvidence:
			p := EvidenceParams{Evidence: []EvidenceRequirement{}}
			if ps.Evidence != nil {
				p = *ps.Evidence
			}
			params = p
		case MaxFileSize, FilePathRestriction, FileExtensionRestriction, MaxFilePathLength:
			p := FileParams{}
			if ps.Files != nil {
				p = ps.Files.Only(t)
			}
			params = p
		case CommitMessagePattern, CommitAuthorEmailPattern, CommitterEmailPattern:
			params = ps.Patterns[t]
		default:
			out = append(out, t)
			continue
		}
		b, _ := json.Marshal(params)
		out = append(out, storedRule{Type: t, Parameters: b})
	}
	b, _ := json.Marshal(out)
	return b
}

// Hit is a rule that refuses (or, evaluated, would refuse) an operation.
type Hit struct {
	RulesetID, Ruleset, Level, Rule string
	Evaluate                        bool
}

// Message is a hit as the caller is told it.
func (h Hit) Message() string {
	return "ruleset " + h.Ruleset + " (" + h.Level + "): " + describe[h.Rule]
}

var describe = map[string]string{
	Creation:       "the ref can't be created",
	UpdateRule:     "the ref can't be updated",
	Deletion:       "the ref can't be deleted",
	NonFastForward: "the ref can't be force-pushed",
	Agents:         "agents can't change the ref",
	PullRequest:    "the ref changes only through a pull request",
	// What commit rules say of a commit.
	RequiredLinearHistory: "the branch takes no merge commits",
	RequiredSignatures:    "the branch takes only commits with verified signatures",
	// Push rules.
	MaxFileSize:              "the ref takes no files over its size limit",
	FilePathRestriction:      "the ref takes no changes to its restricted paths",
	FileExtensionRestriction: "the ref takes no files with its restricted extensions",
	MaxFilePathLength:        "the ref takes no paths over its length limit",
	CommitMessagePattern:     "the ref's commit messages follow its pattern",
	CommitAuthorEmailPattern: "the ref's commit authors' emails follow its pattern",
	CommitterEmailPattern:    "the ref's committers' emails follow its pattern",
}

// CommitRules are the rules that read what a write adds, not just the
// ref: required_linear_history, required_signatures and the push rules.
var CommitRules = append([]string{RequiredLinearHistory, RequiredSignatures}, PushRules...)

// CommitHits are the commit rules that apply to a write of ref, split as
// Check splits them: those that block, and evaluate-mode ones that only
// report. The caller reads the commits only if there are any.
func CommitHits(sets []Ruleset, repo Repo, ref string, agent bool) (blocking, evaluated []Hit) {
	for _, rs := range sets {
		if !Applies(rs, repo, ref) {
			continue
		}
		for _, rule := range rs.Rules {
			if !slices.Contains(CommitRules, rule) {
				continue
			}
			h := Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: rule, Evaluate: rs.Enforcement == "evaluate"}
			switch {
			case h.Evaluate:
				if !rs.Bypassed || agent {
					evaluated = append(evaluated, h)
				}
			case rs.Bypassed && !agent:
			default:
				blocking = append(blocking, h)
			}
		}
	}
	return blocking, evaluated
}

// CommitHitsFor is CommitHits for one commit rule.
func CommitHitsFor(sets []Ruleset, repo Repo, ref string, agent bool, rule string) (blocking, evaluated []Hit) {
	b, e := CommitHits(sets, repo, ref, agent)
	for _, h := range b {
		if h.Rule == rule {
			blocking = append(blocking, h)
		}
	}
	for _, h := range e {
		if h.Rule == rule {
			evaluated = append(evaluated, h)
		}
	}
	return blocking, evaluated
}

// LinearHistory says whether the rules that block a merge into ref need
// it linear: a merge-method merge is refused, squash and rebase aren't.
func LinearHistory(sets []Ruleset, repo Repo, ref string, agent bool) (Hit, bool) {
	blocking, _ := CommitHits(sets, repo, ref, agent)
	for _, h := range blocking {
		if h.Rule == RequiredLinearHistory {
			return h, true
		}
	}
	return Hit{}, false
}

// Repo is what a ruleset's conditions see of the repo.
type Repo struct {
	Name, DefaultBranch string
}

// Check returns the rules that refuse op on ref (blocking) and those in
// evaluate mode that would (evaluated). agent says the caller is an agent.
// ref is a full ref name; one outside refs/heads/ and refs/tags/ matches
// no ruleset.
func Check(sets []Ruleset, repo Repo, ref string, op Op, agent bool) (blocking, evaluated []Hit) {
	for _, rs := range sets {
		if !Applies(rs, repo, ref) {
			continue
		}
		for _, rule := range rs.Rules {
			if !refuses(rule, op, agent) {
				continue
			}
			h := Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: rule, Evaluate: rs.Enforcement == "evaluate"}
			switch {
			case h.Evaluate:
				// Reported even for a bypass actor: evaluate shows what
				// enforcing it would do, and bypass would still apply.
				if !rs.Bypassed || agent {
					evaluated = append(evaluated, h)
				}
			case rs.Bypassed && !agent:
			default:
				blocking = append(blocking, h)
			}
		}
	}
	return blocking, evaluated
}

// PRRule is a pull_request or required_status_checks rule that applies to
// a merge: one of Params and Checks is set.
type PRRule struct {
	Hit
	Params   PullRequestParams
	Checks   *StatusCheckParams
	Bypassed bool
}

// PullRequests are the pull_request and required_status_checks rules that
// apply to a merge into ref: those the caller bypasses are marked (they
// don't block, and evaluate-mode ones only report).
func PullRequests(sets []Ruleset, repo Repo, ref string) []PRRule {
	var out []PRRule
	for _, rs := range sets {
		if (rs.PullRequest == nil && rs.StatusChecks == nil) || !Applies(rs, repo, ref) {
			continue
		}
		hit := func(rule string) Hit {
			return Hit{RulesetID: rs.ID, Ruleset: rs.Name, Level: rs.Level, Rule: rule, Evaluate: rs.Enforcement == "evaluate"}
		}
		if rs.PullRequest != nil {
			out = append(out, PRRule{Hit: hit(PullRequest), Params: *rs.PullRequest, Bypassed: rs.Bypassed})
		}
		if rs.StatusChecks != nil {
			out = append(out, PRRule{Hit: hit(RequiredStatusChecks), Checks: rs.StatusChecks, Bypassed: rs.Bypassed})
		}
	}
	return out
}

func refuses(rule string, op Op, agent bool) bool {
	switch rule {
	case Creation:
		return op == Create || op == Write
	case UpdateRule:
		return op == Update || op == Write || op == Merge
	case PullRequest:
		return op == Update || op == Write || op == ForcePush
	case Deletion:
		return op == Delete
	case NonFastForward:
		return op == ForcePush
	case Agents:
		return agent
	}
	return false
}

// Applies says whether the ruleset's conditions match the repo and ref.
func Applies(rs Ruleset, repo Repo, ref string) bool {
	var prefix string
	switch rs.Target {
	case "branch":
		prefix = "refs/heads/"
	case "tag":
		prefix = "refs/tags/"
	default:
		return false
	}
	name, ok := strings.CutPrefix(ref, prefix)
	if !ok || name == "" {
		return false
	}
	if rs.Level != "repo" && !matchAny(rs.RepoInclude, repo.Name, "", true) {
		return false
	}
	if matchAny(rs.RepoExclude, repo.Name, "", true) {
		return false
	}
	def := ""
	if rs.Target == "branch" {
		def = repo.DefaultBranch
	}
	return matchAny(rs.RefInclude, name, def, false) && !matchAny(rs.RefExclude, name, def, false)
}

// matchAny matches name against patterns: ~ALL matches everything, and
// ~DEFAULT_BRANCH the default branch. Repo names match case-insensitively.
func matchAny(patterns []string, name, def string, fold bool) bool {
	for _, p := range patterns {
		switch {
		case p == "~ALL":
			return true
		case p == "~DEFAULT_BRANCH":
			if def != "" && name == def {
				return true
			}
		case fold && Match(strings.ToLower(p), strings.ToLower(name)):
			return true
		case !fold && Match(p, name):
			return true
		}
	}
	return false
}

// Match is a glob: * matches any run of characters but /, ** any run at
// all, ? one character but /. Everything else matches itself.
func Match(pattern, name string) bool {
	if pattern == "" {
		return name == ""
	}
	switch {
	case strings.HasPrefix(pattern, "**"):
		rest := strings.TrimLeft(pattern, "*")
		for i := 0; i <= len(name); i++ {
			if Match(rest, name[i:]) {
				return true
			}
		}
		return false
	case pattern[0] == '*':
		for i := 0; i <= len(name); i++ {
			if Match(pattern[1:], name[i:]) {
				return true
			}
			if i < len(name) && name[i] == '/' {
				return false
			}
		}
		return false
	case name == "":
		return false
	case pattern[0] == '?':
		return name[0] != '/' && Match(pattern[1:], name[1:])
	default:
		return pattern[0] == name[0] && Match(pattern[1:], name[1:])
	}
}

// ValidPattern says p is a pattern Match can use: non-empty, and either a
// special (~ALL, ~DEFAULT_BRANCH) or free of ~.
func ValidPattern(p string) bool {
	if p == "~ALL" || p == "~DEFAULT_BRANCH" {
		return true
	}
	return p != "" && !strings.Contains(p, "~") && len(p) <= 255
}

// AgentBranches is where agent tasks push: refs/heads/agent/<login>/...
const AgentBranches = "refs/heads/agent/"

// AgentBranch says why op on ref may not go ahead, if it can't. An agent
// task's branch (task: ref is agent/<login>/<n> of a task of the repo's)
// is written only by agent login (kind agent), so another agent can't
// touch it and nobody else can push there. Other branches named agent/...
// are anyone's, as before. Deleting one is left to the usual permissions
// and rules. "" when op may go ahead.
func AgentBranch(ref string, op Op, kind, login string, task bool) string {
	rest, ok := strings.CutPrefix(ref, AgentBranches)
	if !ok || !task || op == Delete {
		return ""
	}
	owner, _, _ := strings.Cut(rest, "/")
	if kind == "agent" && strings.EqualFold(owner, login) {
		return ""
	}
	return "only the agent " + owner + " writes branches under agent/" + owner + "/"
}

// AgentOwnBranch says whether ref is under agent/<login>/, the only refs
// an agent writes over git.
func AgentOwnBranch(ref, login string) bool {
	rest, ok := strings.CutPrefix(ref, AgentBranches)
	owner, _, _ := strings.Cut(rest, "/")
	return ok && login != "" && strings.EqualFold(owner, login)
}
