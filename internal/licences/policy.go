package licences

import (
	"fmt"
	"slices"
	"strings"
)

// Action is what a policy does with a licence.
type Action string

const (
	Allow  Action = "allow"
	Review Action = "review" // flagged for a person to look at; never blocks
	Deny   Action = "deny"
)

// Rank orders actions, least restrictive first.
func (a Action) Rank() int {
	switch a {
	case Review:
		return 1
	case Deny:
		return 2
	}
	return 0
}

// Valid says a is one of the three.
func (a Action) Valid() bool { return a == Allow || a == Review || a == Deny }

// Rule is one of a policy's: the licence it names (an id, an id WITH an
// exception, or a whole expression, matched by its Key), and what to do.
type Rule struct {
	Licence string `json:"licence"`
	Action  Action `json:"action"`
	Note    string `json:"note,omitempty"`
}

// Layer is the enterprise's or an org's policy.
type Layer struct {
	Level string // enterprise or org
	Name  string // the enterprise's slug or the org's login, for messages
	Rules []Rule
	// Unlisted is for a known licence no rule names; Unknown for a
	// dependency version whose licence isn't known.
	Unlisted, Unknown Action
	// Ignored are dependencies ("ecosystem:name") this layer exempts.
	Ignored []string
	// SkipDevelopment leaves out dependencies only for development or the
	// build.
	SkipDevelopment bool

	keys map[string]Rule
}

// Policy is the layers that apply to a repo: every one does, and the most
// restrictive wins.
type Policy []Layer

// Prepare parses the layers' rules for matching. A rule whose licence isn't
// an expression is left out (Check refuses it before it's stored).
func (p Policy) Prepare() Policy {
	out := make(Policy, len(p))
	for i, l := range p {
		l.keys = map[string]Rule{}
		for _, r := range l.Rules {
			if n, err := Parse(r.Licence); err == nil {
				l.keys[n.Key()] = r
			}
		}
		if !l.Unlisted.Valid() {
			l.Unlisted = Allow
		}
		if !l.Unknown.Valid() {
			l.Unknown = Allow
		}
		out[i] = l
	}
	return out
}

// Check validates a layer as it's set, and normalizes its rules' licences.
// It names the field at fault.
func Check(l *Layer) (field, msg string) {
	if !l.Unlisted.Valid() {
		return "unlisted", "allow, review or deny"
	}
	if !l.Unknown.Valid() {
		return "unknown", "allow, review or deny"
	}
	seen := map[string]int{}
	for i, r := range l.Rules {
		at := fmt.Sprintf("rules[%d]", i)
		n, err := Parse(r.Licence)
		if err != nil {
			return at + ".licence", "an SPDX licence id or expression: " + err.Error()
		}
		if !r.Action.Valid() {
			return at + ".action", "allow, review or deny"
		}
		if j, ok := seen[n.Key()]; ok {
			return at + ".licence", fmt.Sprintf("rules[%d] names the same licence", j)
		}
		seen[n.Key()] = i
		l.Rules[i].Licence = n.String()
		l.Rules[i].Note = strings.TrimSpace(r.Note)
	}
	for i, d := range l.Ignored {
		eco, name, ok := strings.Cut(d, ":")
		if !ok || eco == "" || name == "" || strings.TrimSpace(d) != d {
			return fmt.Sprintf("ignored[%d]", i), "a dependency as ecosystem:name, such as npm:left-pad"
		}
	}
	return "", ""
}

// Dep is a dependency version to decide.
type Dep struct {
	Key     string // ecosystem:name
	Licence string // its SPDX expression; "" when not known
	// Development: only for development or the build. Excluded: only BOMs
	// and parent POMs name it, which ship no code.
	Development, Excluded bool
}

// Kind says what decided.
type Kind string

const (
	ByNone     Kind = "none"     // no policy applies, or the dependency is exempt
	ByRule     Kind = "rule"     // a rule naming the licence
	ByUnlisted Kind = "unlisted" // the policy's default for licences it doesn't name
	ByUnknown  Kind = "unknown"  // the licence isn't known
)

// Decision is what the policy does with a dependency, and what decided:
// the most restrictive layer's rule.
type Decision struct {
	Action Action
	Kind   Kind
	Level  string // the deciding layer's
	Layer  string // its name
	Rule   string // the rule's licence, for ByRule
	Note   string
	// Exempt says no layer that applies checks it (ignored, development
	// or excluded); then it's allowed.
	Exempt bool
}

// Reason is d in words.
func (d Decision) Reason() string {
	whose := "the " + d.Level + "'s policy"
	if d.Layer != "" {
		whose = d.Layer + "'s policy"
	}
	verb := map[Action]string{Allow: "allows", Review: "flags for review", Deny: "denies"}[d.Action]
	switch d.Kind {
	case ByRule:
		s := fmt.Sprintf("%s %s %s", whose, verb, d.Rule)
		if d.Note != "" {
			s += ": " + d.Note
		}
		return s
	case ByUnlisted:
		return fmt.Sprintf("%s %s licences it doesn't list", whose, verb)
	case ByUnknown:
		return fmt.Sprintf("%s %s dependencies whose licence isn't known", whose, verb)
	}
	if d.Exempt {
		return "No policy that applies checks this dependency."
	}
	return "No licence policy applies."
}

// Decide decides d against the policy (prepared).
func (p Policy) Decide(d Dep) Decision {
	var layers []*Layer
	for i := range p {
		l := &p[i]
		if d.Excluded || slices.Contains(l.Ignored, d.Key) || (d.Development && l.SkipDevelopment) {
			continue
		}
		layers = append(layers, l)
	}
	if len(layers) == 0 {
		return Decision{Action: Allow, Kind: ByNone, Exempt: len(p) > 0}
	}
	if d.Licence == "" {
		return worst(layers, func(l *Layer) Decision {
			return Decision{Action: l.Unknown, Kind: ByUnknown, Level: l.Level, Layer: l.Name}
		})
	}
	n, err := Parse(d.Licence)
	if err != nil {
		return worst(layers, func(l *Layer) Decision {
			return Decision{Action: l.Unknown, Kind: ByUnknown, Level: l.Level, Layer: l.Name}
		})
	}
	return decide(n, layers)
}

// worst is the most restrictive of each layer's decision; the first on a
// tie (the enterprise's comes first).
func worst(layers []*Layer, each func(*Layer) Decision) Decision {
	var out Decision
	for i, l := range layers {
		d := each(l)
		if i == 0 || d.Action.Rank() > out.Action.Rank() {
			out = d
		}
	}
	return out
}

// decide is a node's decision by the layers: those with a rule for the
// node itself judge it by that rule; the rest by its parts, together, so
// an OR is satisfied only by a choice every one of them allows.
func decide(n *Node, layers []*Layer) Decision {
	var ruled []Decision
	var rest []*Layer
	key := n.Key()
	for _, l := range layers {
		if r, ok := l.keys[key]; ok {
			ruled = append(ruled, Decision{Action: r.Action, Kind: ByRule, Level: l.Level, Layer: l.Name, Rule: r.Licence, Note: r.Note})
		} else {
			rest = append(rest, l)
		}
	}
	var out Decision
	have := false
	take := func(d Decision) {
		if !have || d.Action.Rank() > out.Action.Rank() {
			out, have = d, true
		}
	}
	for _, d := range ruled {
		take(d)
	}
	if len(rest) == 0 {
		return out
	}
	switch n.Op {
	case "":
		take(worst(rest, func(l *Layer) Decision {
			return Decision{Action: l.Unlisted, Kind: ByUnlisted, Level: l.Level, Layer: l.Name}
		}))
	case "WITH":
		// An exception only loosens: without a rule for the pair, the
		// licence's own decides.
		take(decide(&Node{ID: n.ID}, rest))
	case "AND":
		var all Decision
		for i, a := range n.Args {
			if d := decide(a, rest); i == 0 || d.Action.Rank() > all.Action.Rank() {
				all = d
			}
		}
		take(all)
	case "OR":
		var best Decision
		for i, a := range n.Args {
			if d := decide(a, rest); i == 0 || d.Action.Rank() < best.Action.Rank() {
				best = d
			}
		}
		take(best)
	}
	return out
}
