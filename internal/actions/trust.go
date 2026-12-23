package actions

// The trust table (docs/design/s4-actions.md §4). Every run gets one trust
// level when it's made, and everything after reads the level, not the
// event: which secrets (hagane_task_inputs), what its token may hold
// (JobPermissions, hagane_actions_add_job), which runners (Class).

// Where a run's workflows are read from.
const (
	FromHead    = "head"    // the pushed commit, or the pull request's head
	FromBase    = "base"    // the pull request's base
	FromDefault = "default" // the default branch's tip
)

// Actor is who caused an event, as the trust table sees them.
type Actor struct {
	// Kind is the principal's: user, bot or agent.
	Kind string
	// Writes says they may push to the repo.
	Writes bool
	// Trusted says the repo trusts them with fork runs (actions_trust).
	Trusted bool
}

// Decision is a run's trust level and what follows from it.
type Decision struct {
	Trust string // trusted, fork, untrusted, default or agent
	Class string // the runners: standard or agent
	From  string // FromHead, FromBase or FromDefault
	// Approval says the run waits for someone with
	// repo.actions.approve (Trust is then untrusted).
	Approval bool
}

// Trust is the trust table: event is push, pull_request,
// pull_request_target, merge_group or one of OnDefault's; fork says a pull request's head is in another repo.
//
// A bot's or agent's run always reads the default branch's workflows,
// never what it pushed, gets no secrets and only reads, and runs only on
// agent runners: the trusted-workflow policy. Its approval threshold, and
// OIDC for it, are workflow_policy's (A8); until then it needs none.
func Trust(event string, fork bool, a Actor) Decision {
	switch {
	case a.Kind == "bot" || a.Kind == "agent":
		return Decision{Trust: "agent", Class: "agent", From: FromDefault}
	case event == "pull_request_target" || OnDefault(event):
		return Decision{Trust: "default", Class: "standard", From: FromDefault}
	case event == "pull_request" && fork && (a.Writes || a.Trusted):
		return Decision{Trust: "fork", Class: "standard", From: FromHead}
	case event == "pull_request" && fork:
		return Decision{Trust: "untrusted", Class: "standard", From: FromBase, Approval: true}
	default:
		// A push, or a pull request within the repo: whoever pushed its
		// head could write. Or a merge group: whoever queued it may merge
		// it, and its landing is their push.
		return Decision{Trust: "trusted", Class: "standard", From: FromHead}
	}
}

// Writes says a run of trust may hold write permissions, as its
// workflow asks.
func Writes(trust string) bool { return trust == "trusted" || trust == "default" }
