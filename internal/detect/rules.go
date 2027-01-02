package detect

import (
	"time"

	"github.com/hyperspike/hagane/internal/signals"
)

// Builtins are the instance's rules (security-signals.md §4.3), in the
// order the API lists them. The thresholds are starting points: built-ins
// ship in notify for a release, to be tuned on our own instance, and
// DefaultMode is the mode each goes to after.
var Builtins = []Rule{
	{
		ID: "repo-fan-out", Name: "Repo fan-out",
		Description: "One principal or credential reads many repos (clones, fetches, archives, LFS downloads) in a short time: what a stolen token is used for first.",
		Kind:        Distinct, Field: FieldRepo, Severity: High, Response: FreezeCredential, DefaultMode: Enforce,
		Match: Match{Classes: []string{signals.GitAccess, signals.ArchiveDownload, signals.LFSDownload}, Outcome: signals.Allowed,
			ClassDetail: map[string]map[string][]string{signals.GitAccess: {"kind": {"clone", "fetch"}}}},
		Limits: []Limit{
			{Group: GroupPrincipal, Window: time.Hour, Threshold: 50},
			{Group: GroupPrincipal, Window: 24 * time.Hour, Threshold: 200},
			{Group: GroupCredential, Window: time.Hour, Threshold: 50},
			{Group: GroupCredential, Window: 24 * time.Hour, Threshold: 200},
		},
	},
	{
		ID: "bulk-publicise", Name: "Bulk publicise",
		Description: "One principal makes several repos public, or starts transferring them out of their org, in an hour.",
		Kind:        Threshold, Severity: Critical, Response: FreezePrincipal, DefaultMode: Enforce,
		Match:  Match{Classes: []string{signals.RepoExposed}},
		Limits: []Limit{{Group: GroupPrincipal, Window: time.Hour, Threshold: 3}},
	},
	{
		ID: "create-then-publicise", Name: "Create, then publicise",
		Description: "A repo is made and then made public within minutes: a way to publish what was copied into it.",
		Kind:        Sequence, Severity: High, Response: NotifyOnly, DefaultMode: Enforce,
		Match:  Match{Classes: []string{signals.RepoCreated}},
		Then:   &Match{Classes: []string{signals.RepoExposed}, Detail: map[string][]string{"how": {"visibility"}}},
		Limits: []Limit{{Group: GroupRepo, Window: 10 * time.Minute, Threshold: 1}},
	},
	{
		ID: "workflow-first-write", Name: "First workflow change",
		Description: "Someone changes a repo's workflows (.forgejo, .gitea or .github workflows) for the first time: workflows run with the repo's secrets, so a stolen credential's first move is often to add one.",
		Kind:        FirstSeen, Field: FieldRepo, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
		Match:    Match{Classes: []string{signals.WorkflowChanged}},
		Limits:   []Limit{{Group: GroupPrincipal, Window: 24 * time.Hour, Threshold: 1}},
		Evidence: []string{"path", "ref", "status", "via"},
	},
	{
		ID: "workflow-spray", Name: "Workflow spray",
		Description: "One principal pushes the same workflow file to many repos in an hour: one way to run a payload with every repo's secrets.",
		Kind:        Distinct, Field: FieldRepo, Severity: High, Response: FreezePrincipal, DefaultMode: Enforce,
		Match:    Match{Classes: []string{signals.WorkflowChanged}},
		Limits:   []Limit{{Group: GroupPrincipal, By: "blob", Window: time.Hour, Threshold: 5}},
		Evidence: []string{"blob", "path"},
	},
	{
		ID: "release-tag-moved", Name: "Release tag moved",
		Description: "A tag that existed is set to a commit the default branch doesn't have: what was released under that tag is no longer what's fetched. Rulesets block it when they're set to.",
		Kind:        Threshold, Severity: High, Response: NotifyOnly, DefaultMode: Notify,
		Match:    Match{Classes: []string{signals.TagMoved}, Detail: map[string][]string{"reachable": {"false"}}},
		Limits:   []Limit{{Group: GroupPrincipal, Window: time.Hour, Threshold: 1}},
		Evidence: []string{"ref", "before", "after", "via"},
	},
	{
		ID: "release-tag-burst", Name: "Release tags moved",
		Description: "One principal moves several tags that existed in a few minutes, wherever they point.",
		Kind:        Threshold, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
		Match:   Match{Classes: []string{signals.TagMoved}},
		Limits:  []Limit{{Group: GroupPrincipal, Window: 10 * time.Minute, Threshold: 5}},
		Collect: "ref",
	},
	{
		ID: "new-network", Name: "New network",
		Description: "A credential past its first week is used from a network (an ASN, else a /24 or /48) it has never been used from.",
		Kind:        FirstSeen, Field: FieldASN, Severity: Medium, Response: StepUp, DefaultMode: Notify,
		Match:    Match{Classes: []string{signals.CredentialUse}, PrincipalKinds: []string{"user", "agent"}},
		Limits:   []Limit{{Group: GroupCredential, Window: 24 * time.Hour, Threshold: 1}},
		Learning: 7 * 24 * time.Hour,
	},
	{
		ID: "hosting-asn", Name: "Hosting or VPN network",
		Description: "A person's token or session is used for the first time from a hosting provider, a VPN or Tor.",
		Kind:        FirstSeen, Field: FieldASN, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
		Match: Match{Classes: []string{signals.CredentialUse}, PrincipalKinds: []string{"user"},
			Detail: map[string][]string{"credential_kind": {"token", "session"}}, Tags: []string{"hosting", "vpn", "tor"}},
		Limits: []Limit{{Group: GroupCredential, Window: 24 * time.Hour, Threshold: 1}},
	},
	{
		ID: "dormant-credential", Name: "Dormant credential",
		Description: "A credential is used after 30 days or more unused.",
		Kind:        Threshold, Severity: Low, Response: NotifyOnly, DefaultMode: Notify,
		Match:  Match{Classes: []string{signals.CredentialUse}, MinDetail: map[string]float64{"dormant_days": 30}},
		Limits: []Limit{{Group: GroupCredential, Window: 24 * time.Hour, Threshold: 1}},
	},
	{
		ID: "credential-after-risk", Name: "Credential after a finding",
		Description: "Within six hours of a medium-or-higher finding about them, a principal adds a token, an SSH key, a signing key or a deploy key: persistence.",
		Kind:        Sequence, Severity: High, Response: FreezeCredential, DefaultMode: Enforce,
		AfterFinding: Medium,
		Then:         &Match{Classes: []string{signals.CredentialCreated}},
		Limits:       []Limit{{Group: GroupPrincipal, Window: 6 * time.Hour, Threshold: 1}},
	},
	{
		ID: "refusal-burst", Name: "Refusal burst",
		Description: "Many refused requests from one credential, or from one address with none.",
		Kind:        Threshold, Severity: Medium, Response: FreezeCredential, DefaultMode: Enforce,
		Match: Match{Classes: []string{signals.APIRefused, signals.GitRefused}, NotDetail: map[string][]string{"code": {"rate_limited"}}},
		Limits: []Limit{
			{Group: GroupCredential, Window: 10 * time.Minute, Threshold: 100},
			{Group: GroupAddress, Window: 10 * time.Minute, Threshold: 300, Anonymous: true, Response: Throttle},
		},
	},
	{
		ID: "enumeration", Name: "Enumeration",
		Description: "One credential, or one address with none, is refused or told \"not found\" for many different repos, orgs and users: someone mapping what there is.",
		Kind:        Distinct, Field: FieldTarget, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
		Match: Match{Classes: []string{signals.APIRefused}, Detail: map[string][]string{"code": {"not_found", "forbidden"}}},
		Limits: []Limit{
			{Group: GroupCredential, Window: time.Hour, Threshold: 100},
			{Group: GroupAddress, Window: time.Hour, Threshold: 100, Anonymous: true},
		},
	},
	{ // #nosec G101 -- a rule's ID and description, not a credential
		ID: "leaked-token-push", Name: "Token pushed",
		Description: "A push carries a live Hagane token in a file. The push is refused whatever the mode; enforcing, the token is frozen too (a Shared Signals receiver's is revoked, until an owner issues a new one): it was in someone's files, so it may be in other places as well.",
		Kind:        Threshold, Severity: High, Response: FreezeCredential, DefaultMode: Enforce,
		Match: Match{Classes: []string{signals.GitRefused}, Detail: map[string][]string{"reason": {signals.LeakedToken}}},
		// One finding for each token, whoever pushed it: a credential, or a
		// Shared Signals receiver's.
		Limits: []Limit{
			{Group: GroupPrincipal, By: "leaked_credential_id", Window: 24 * time.Hour, Threshold: 1},
			{Group: GroupPrincipal, By: signals.LeakedSSFReceiver, Window: 24 * time.Hour, Threshold: 1},
		},
		CredentialFrom: "leaked_credential_id",
		Evidence:       []string{"ref", "path", "line", "token", signals.LeakedSSFReceiver},
	},
	{
		ID: "impossible-travel", Name: "Impossible travel",
		Description: "A person's credentials are used from two cities further apart than anyone could travel in the time between: one of them isn't theirs. Needs the enterprise's geo at city.",
		Kind:        Travel, Severity: High, Response: NotifyOnly, DefaultMode: Notify,
		Match:  Match{Classes: []string{signals.CredentialUse}, PrincipalKinds: []string{"user"}},
		Limits: []Limit{{Group: GroupPrincipal, Window: 24 * time.Hour, Threshold: 1000}},
	},
	{
		ID: "agent-trust-boundary", Name: "Agent trust boundary",
		Description: "An agent's run that has read untrusted content (issues, pulls, files or runs of a repo outside its person's orgs) and someone's non-public data writes where more people would see it than could read that data: a public or internal repo, or another owner's. The call is refused; its person can approve that one call.",
		Kind:        Boundary, Severity: High, Response: Refuse, DefaultMode: Enforce,
	},
	{
		ID: "agent-fan-out", Name: "Agent fan-out",
		Description: "An agent's run calls more distinct repos than this in a day, without having named its repos when its token was minted. The call on the next repo is refused; its person can approve that one call.",
		Kind:        Boundary, Severity: Medium, Response: Refuse, DefaultMode: Enforce,
		Limits: []Limit{{Group: GroupCredential, Window: 24 * time.Hour, Threshold: 20}},
	},
	{
		ID: "grant-replay", Name: "Grant replayed",
		Description: "A workload authorization grant is sent again after it was traded for a token: someone other than the platform holds it. The outside agent is frozen.",
		Kind:        Threshold, Severity: Critical, Response: FreezePrincipal, DefaultMode: Enforce,
		Match:  Match{Classes: []string{signals.AuthGrant}, Outcome: signals.Refused, Detail: map[string][]string{"reason": {"replay"}}},
		Limits: []Limit{{Group: GroupPrincipal, Window: 24 * time.Hour, Threshold: 1}},
	},
	{
		ID: "grant-unbound", Name: "Unbound outside agents",
		Description: "A trusted issuer sends grants for several agents no principal is bound to: a platform account being used for more than it was set up for, or a binding forgotten.",
		Kind:        Distinct, Field: FieldAgentID, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
		Match: Match{Classes: []string{signals.AuthGrant}, Outcome: signals.Refused, Detail: map[string][]string{"reason": {"unbound"},
			"verified": {"true"}}},
		Limits: []Limit{{Group: GroupIssuer, Window: time.Hour, Threshold: 5}},
	},
	{
		ID: "grant-pending", Name: "Outside agent waiting",
		Description: "An agent of a platform workspace bound to the org asks to join it: its grants are refused until an owner approves it, on the org's outside agents page.",
		Kind:        Distinct, Field: FieldAgentID, Severity: Low, Response: NotifyOnly, DefaultMode: Notify,
		Match: Match{Classes: []string{signals.AuthGrant}, Outcome: signals.Refused, Detail: map[string][]string{"reason": {"pending"},
			"verified": {"true"}}},
		Limits: []Limit{{Group: GroupIssuer, Window: 24 * time.Hour, Threshold: 1}},
	},
	{
		ID: "grant-refusals", Name: "Grant refusals",
		Description: "Many grants from one issuer are refused: a misconfigured platform, or someone forging grants in its name. The issuer's token requests are throttled.",
		Kind:        Threshold, Severity: Medium, Response: Throttle, DefaultMode: Enforce,
		// A waiting or rejected agent's platform retries: that's no sign of
		// forgery, and throttling would hold its approved siblings back.
		Match: Match{Classes: []string{signals.AuthGrant}, Outcome: signals.Refused,
			NotDetail: map[string][]string{"reason": {"pending", "rejected"}}},
		Limits: []Limit{{Group: GroupIssuer, Window: 10 * time.Minute, Threshold: 50}},
	},
	{
		ID: "grant-new-workspace", Name: "Outside agent in a new workspace",
		Description: "A bound outside agent, or an issuer, is granted a token from a platform workspace it has never had one from: the platform account was reorganised, or someone else's workspace can mint for it.",
		Kind:        FirstSeen, Field: FieldWorkspace, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
		Match: Match{Classes: []string{signals.AuthGrant}, Outcome: signals.Allowed},
		Limits: []Limit{
			{Group: GroupPrincipal, Window: 24 * time.Hour, Threshold: 1},
			{Group: GroupIssuer, Window: 24 * time.Hour, Threshold: 1},
		},
	},
	{
		ID: "token-probe", Name: "Token probing",
		Description: "One address presents many different invalid tokens.",
		Kind:        Distinct, Field: FieldTokenPrefix, Severity: High, Response: Throttle, DefaultMode: Enforce,
		Match:  Match{Classes: []string{signals.APIRefused}, Detail: map[string][]string{"code": {"unauthenticated"}}},
		Limits: []Limit{{Group: GroupAddress, Window: 10 * time.Minute, Threshold: 20, Anonymous: true}},
	},
}

// Builtin is the built-in rule id, if there is one.
func Builtin(id string) (*Rule, bool) {
	for i := range Builtins {
		if Builtins[i].ID == id {
			return &Builtins[i], true
		}
	}
	return nil, false
}
