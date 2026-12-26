package detect

import (
	"time"

	"github.com/hyperspike/hagane/internal/signals"
)

// Builtins are the instance's rules (security-signals.md §4.3), in the
// order the API lists them. The thresholds are starting points: built-ins
// ship in notify for a release, to be tuned on our own instance, and
// DefaultMode is the mode each goes to after.
//
// Not here yet, as their signals aren't recorded: workflow-first-write,
// workflow-spray, release-tag-moved and leaked-token-push (push contents),
// enumeration (api.read), and agent-trust-boundary and agent-fan-out
// (slice 5).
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
		ID: "new-network", Name: "New network",
		Description: "A credential past its first week is used from a network (an ASN, else a /24 or /48) it has never been used from.",
		Kind:        FirstSeen, Field: FieldASN, Severity: Medium, Response: NotifyOnly, DefaultMode: Notify,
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
