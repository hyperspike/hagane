package detect

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/hyperspike/hagane/internal/signals"
)

// In-line rules (security-signals.md §4.2): a threshold or distinct rule
// whose limits count by principal, credential or address is also checked
// in the request that makes its signal, before the answer, so an
// enforcing one refuses the request that crosses it, not only the next.
// Its counts are a Counter's (Valkey's, shared by every replica, or a
// process's own), apart from the detector's, which still reads every
// signal and raises what in-line didn't; a finding is raised once either
// way (hagane_raise_finding adds to the open one).
//
// Only rules in enforce run in-line: one in notify only raises a finding,
// which the detector does a few seconds later without costing the request
// anything.

// InLine says whether r can be checked in the request. A rule that
// matches git.access on what's known only once the exchange is over
// (its bytes and duration) can't be: in-line, its counts would miss.
func (r *Rule) InLine() bool {
	if (r.Kind != Threshold && r.Kind != Distinct) || len(r.Limits) == 0 || r.Match.readsAfter() {
		return false
	}
	for _, l := range r.Limits {
		switch l.Group {
		case GroupPrincipal, GroupCredential, GroupAddress:
		default:
			return false
		}
	}
	return true
}

// afterFields are git.access's detail known only once the exchange is
// over: an in-line check, before it, has none of them.
var afterFields = []string{"bytes_in", "bytes_out", "duration_ms", "gitdb_id"}

// readsAfter says whether m matches git.access on an afterField.
func (m *Match) readsAfter() bool {
	if !slices.Contains(m.Classes, signals.GitAccess) {
		return false
	}
	for _, f := range afterFields {
		_, d := m.Detail[f]
		_, c := m.ClassDetail[signals.GitAccess][f]
		_, n := m.NotDetail[f]
		_, x := m.MinDetail[f]
		if d || c || n || x {
			return true
		}
	}
	return false
}

// ActsAtOnce says whether response does something to the caller when it
// is made, so that in-line it refuses the request: a freeze, a throttle,
// or a refusal. notify and step_up are left to the detector.
func ActsAtOnce(response Response) bool {
	switch response {
	case FreezeCredential, FreezePrincipal, Throttle, Refuse:
		return true
	}
	return false
}

// InLineBuckets is how an in-line window of w is counted: in n buckets of
// width each, a thirtieth of the window and at least a minute, so even a
// week's window is about thirty keys to read. The window ending at a
// signal is the bucket it falls in and the n-1 before it.
func InLineBuckets(w time.Duration) (width time.Duration, n int) {
	width = max(time.Minute, (w/30).Truncate(time.Minute))
	n = int((w + width - 1) / width)
	return width, max(n, 1)
}

// Count is one limit's count to add a signal to.
type Count struct {
	// Key is the group's in the limit: rule, limit, kind, enterprise and
	// group key. A Counter adds its own prefix and buckets.
	Key       string
	Distinct  bool
	Value     string // what Distinct counts
	Window    time.Duration
	Threshold int
}

// Counted is what a Counter says of a Count.
type Counted struct {
	// N is the window's count with the signal: of signals, or of distinct
	// values.
	N int
	// First: the window reached its threshold with this signal, the first
	// time it has in a window's length, so a finding is to be raised.
	First bool
}

// Counter keeps in-line counts. Add adds a signal at at to each of cs, in
// one round trip, and returns their counts in order.
type Counter interface {
	Add(ctx context.Context, at time.Time, cs []Count) ([]Counted, error)
}

// InLineHit is an in-line limit at or over its threshold: the request is
// refused, and when First, the finding raised and responded to.
type InLineHit struct {
	Hit
	First bool
}

type inlineRef struct {
	rule  *Rule
	limit int
	gk    string
}

// CheckInLine counts g, a request's signal, for the in-line rules among
// rules that enforce for g's enterprise, and returns the limits it takes
// to or over their thresholds. A signal no such limit counts costs no
// call to c and no allocation; one that some do costs one call.
func CheckInLine(ctx context.Context, env Env, c Counter, rules []Rule, g signals.Signal) ([]InLineHit, error) {
	var counts []Count
	var refs []inlineRef
	for i := range rules {
		r := &rules[i]
		if !r.InLine() || !r.reads(g) || !r.Match.matches(g) {
			continue
		}
		set := env.Settings(g.EnterpriseID, r.ID)
		if r.ModeOf(set) != Enforce || (g.PrincipalID != nil && set.Exclusions[*g.PrincipalID]) {
			continue
		}
		value := ""
		if r.Kind == Distinct {
			if value = fieldValue(r.Field, g); value == "" {
				continue
			}
		}
		for li, l := range r.Limits {
			resp := l.Response
			if resp == "" {
				resp = r.Response
			}
			if !ActsAtOnce(resp) {
				continue
			}
			gk := groupKey(l, g)
			if gk == "" {
				continue
			}
			counts = append(counts, Count{Key: r.ID + "/" + strconv.Itoa(li) + "/" + string(r.Kind) + "/" + g.EnterpriseID.String() + "/" + gk,
				Distinct: r.Kind == Distinct, Value: value, Window: l.Window, Threshold: r.ThresholdOf(li, set)})
			refs = append(refs, inlineRef{rule: r, limit: li, gk: gk})
		}
	}
	if len(counts) == 0 {
		return nil, nil
	}
	// As Observe: Hagane's own workers and jobs' tokens are exempt.
	if g.PrincipalID != nil && env.Exempt(g.EnterpriseID, *g.PrincipalID) {
		return nil, nil
	}
	if g.CredentialID != nil {
		cr, err := env.Credential(ctx, *g.CredentialID)
		if err != nil {
			return nil, err
		}
		if cr.Job {
			return nil, nil
		}
	}
	got, err := c.Add(ctx, g.At, counts)
	if err != nil {
		return nil, err
	}
	var hits []InLineHit
	for i, n := range got {
		if i >= len(refs) || n.N < counts[i].Threshold {
			continue
		}
		ref, l := refs[i], refs[i].rule.Limits[refs[i].limit]
		h := Hit{Rule: ref.rule, Limit: ref.limit, Mode: Enforce, Response: l.Response, EnterpriseID: g.EnterpriseID,
			GroupKey: ref.gk, PrincipalID: g.PrincipalID, CredentialID: g.CredentialID, Run: g.Run, SourceIP: g.SourceIP, At: g.At,
			Count: n.N, Threshold: counts[i].Threshold, Window: l.Window, Signals: idsOf(g)}
		if h.Response == "" {
			h.Response = ref.rule.Response
		}
		// The window may span orgs, which a request's signal can't tell:
		// the finding is the enterprise's, or the rule's org's.
		h.OrgID = ref.rule.Org
		h.Summary = map[string]any{"window": l.Window.String(), "threshold": h.Threshold, "count": n.N, "in_line": true}
		if ref.rule.Kind == Distinct {
			h.Summary["field"] = ref.rule.Field
		}
		hits = append(hits, InLineHit{Hit: h, First: n.First})
	}
	return hits, nil
}
