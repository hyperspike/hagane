// Package detect is the security signals' rule engine
// (docs/design/security-signals.md §4): rules are data, and an Engine
// reads signals in order and says when one crosses a rule, as a Hit the
// caller raises as a finding. It keeps its counts in memory, in one-minute
// buckets that slide with the signals' own times, so it runs in one place:
// the server's detector, which one replica holds at a time.
package detect

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// Kind is how a rule counts.
type Kind string

const (
	Threshold Kind = "threshold"  // matching signals
	Distinct  Kind = "distinct"   // distinct values of Field among them
	FirstSeen Kind = "first_seen" // a value of Field the group never had
	Sequence  Kind = "sequence"   // Match (or a finding), then Then, in the window
	// Travel: two located signals of a group further apart than a
	// threshold in km/h could go, within the window.
	Travel Kind = "travel"
	// Boundary: the agents' trust boundary (security-signals.md §6),
	// checked by the server as each agent's call is made; the engine
	// reads no signals for it.
	Boundary Kind = "boundary"
)

// Mode is what a rule does when it fires.
type Mode string

const (
	Off     Mode = "off"
	Notify  Mode = "notify"  // raise the finding, do nothing else
	Enforce Mode = "enforce" // raise it, and respond
)

// Response is what an enforcing rule does.
type Response string

const (
	NotifyOnly Response = "notify"
	// StepUp: the session must sign in again at its IdP before its next
	// write, or, for a token's finding, the person (step-up-ssf-dbsc.md §1).
	StepUp           Response = "step_up"
	Throttle         Response = "throttle"
	FreezeCredential Response = "freeze_credential" // #nosec G101 -- a response's name, not a credential
	FreezePrincipal  Response = "freeze_principal"
	Refuse           Response = "refuse" // the call, as it's made (Boundary)
)

// Severity levels.
const (
	Low      = "low"
	Medium   = "medium"
	High     = "high"
	Critical = "critical"
)

// SeverityRank orders severities: low 1 to critical 4, 0 for none.
func SeverityRank(s string) int { return slices.Index([]string{Low, Medium, High, Critical}, s) + 1 }

// Group is what a limit counts by.
type Group string

const (
	GroupPrincipal  Group = "principal"
	GroupCredential Group = "credential"
	GroupAddress    Group = "address"
	GroupRepo       Group = "repo"
	// GroupIssuer: a workload authorization grant's issuer (detail.issuer),
	// for auth.grant signals (wag.md §4).
	GroupIssuer Group = "issuer"
)

// Fields a rule counts or compares.
const (
	FieldRepo        = "repo"
	FieldTokenPrefix = "token_prefix"
	FieldASN         = "asn" // the ASN, else the network
	FieldOrg         = "org"
	FieldPrincipal   = "principal"
	FieldCountry     = "country"
	FieldAgentID     = "agent_id"  // an outside agent's, of its issuer (detail.agent_id)
	FieldWorkspace   = "workspace" // an outside agent's platform workspace (detail.workspace)
	// FieldTarget: what a refusal was for (detail.target): repo:<owner/name>,
	// org:<login> or user:<login>.
	FieldTarget = "target"
)

// Match says which signals a rule reads.
type Match struct {
	Classes []string
	// Outcome, if set, is the only one matched.
	Outcome string
	// Detail: each key's value must be one of these.
	Detail map[string][]string
	// ClassDetail: the same, for signals of one class only.
	ClassDetail map[string]map[string][]string
	// NotDetail: no key's value may be one of these.
	NotDetail map[string][]string
	// MinDetail: each key's value, a number, must be at least this.
	MinDetail map[string]float64
	// PrincipalKinds, if set, are the only ones matched (user, bot, agent).
	PrincipalKinds []string
	// Tags: the network must have one of these (detail.network_tags).
	Tags []string
}

// Limit is one window of a rule, for one group.
type Limit struct {
	Group     Group
	Window    time.Duration
	Threshold int
	// Anonymous: only signals with no principal.
	Anonymous bool
	// Response, if set, is this limit's in place of the rule's.
	Response Response
	// By, if set, is a detail key the limit also counts by: a group is a
	// principal and a workflow's blob, say. A signal without it isn't
	// counted.
	By string
}

// Rule is a detection.
type Rule struct {
	ID, Name, Description string
	Kind                  Kind
	Severity              string
	Response              Response
	// DefaultMode is the rule's mode once built-ins leave notify (§9).
	DefaultMode Mode
	Match       Match
	// Field is what Distinct counts and FirstSeen compares.
	Field  string
	Limits []Limit
	// Then is a Sequence's second step; its first is Match, or, with
	// AfterFinding, a finding of at least that severity about the group's
	// principal.
	Then         *Match
	AfterFinding string
	// Learning: a FirstSeen rule says nothing of a credential younger.
	Learning time.Duration
	// CredentialFrom, if set, is a detail key naming the credential a hit
	// is about, in place of the signal's own: the token a push leaked, not
	// the pusher's.
	CredentialFrom string
	// Evidence are detail keys copied from the signal that made a hit into
	// its summary, for a finding's reader.
	Evidence []string
	// Collect, for a threshold rule, is a detail key whose values in the
	// window a hit lists: the first maxCollected distinct ones, in the order
	// they came, as summary[Collect+"s"], and how many distinct there were
	// as summary[Collect+"s_total"] (release-tag-burst's tags).
	Collect string
	// Enterprise and Org scope a custom rule: it reads only that
	// enterprise's signals, and an org's rule only the org's. Built-ins
	// have neither.
	Enterprise uuid.UUID
	Org        *uuid.UUID
}

// reads says whether r is for g's enterprise and org.
func (r *Rule) reads(g signals.Signal) bool {
	if r.Enterprise != uuid.Nil && r.Enterprise != g.EnterpriseID {
		return false
	}
	return r.Org == nil || (g.OrgID != nil && *g.OrgID == *r.Org)
}

// Settings are an enterprise's for a rule.
type Settings struct {
	// Mode: "" for the release's default, notify.
	Mode Mode
	// Thresholds, one per limit; missing or 0 keeps the rule's.
	Thresholds []int
	// Exclusions are principals the rule never fires for.
	Exclusions map[uuid.UUID]bool
}

// ModeOf is the mode a rule runs in under s. Built-ins ship in notify for
// a release (§9), whatever their DefaultMode; the trust boundary's
// refuse from the start (§6).
func (r *Rule) ModeOf(s Settings) Mode {
	if s.Mode != "" {
		return s.Mode
	}
	if r.Kind == Boundary {
		return r.DefaultMode
	}
	return Notify
}

// ThresholdOf is limit i's threshold under s.
func (r *Rule) ThresholdOf(i int, s Settings) int {
	if i < len(s.Thresholds) && s.Thresholds[i] > 0 {
		return s.Thresholds[i]
	}
	return r.Limits[i].Threshold
}

// Credential is what the engine needs of a credential.
type Credential struct {
	Found   bool
	Kind    string
	Job     bool // a job's token: bounded by its run, exempt
	Created time.Time
}

// Env is the engine's view of the world.
type Env interface {
	// Settings are eid's for rule (zero: the defaults).
	Settings(eid uuid.UUID, rule string) Settings
	// Exempt says whether principal p of eid is one no rule fires for
	// (Hagane's own workers).
	Exempt(eid, p uuid.UUID) bool
	// Credential is credential id's.
	Credential(ctx context.Context, id uuid.UUID) (Credential, error)
	// Known says whether value was seen for credential before at (its
	// sightings), or is in the rule's baseline for group.
	Known(ctx context.Context, eid uuid.UUID, rule, group string, credential uuid.UUID, field, value string, before time.Time) (bool, error)
}

// Hit is a rule crossed, for the caller to raise as a finding.
type Hit struct {
	Rule         *Rule
	Limit        int
	Mode         Mode
	Response     Response
	EnterpriseID uuid.UUID
	OrgID        *uuid.UUID
	GroupKey     string
	PrincipalID  *uuid.UUID
	CredentialID *uuid.UUID
	Run          string
	SourceIP     string
	At           time.Time
	Count        int
	Threshold    int
	Window       time.Duration
	Signals      []int64
	Summary      map[string]any
}

// Engine holds the counts.
type Engine struct {
	rules  []Rule
	states map[stateKey]*state
	// steps are sequences' first steps: when each group last had one.
	steps map[stateKey]step
	// fired: FirstSeen values already raised, so a value isn't raised
	// twice before its sighting is written.
	fired map[string]time.Time
	// places are Travel rules' last located signal of each group.
	places map[stateKey]place
}

type place struct {
	at       time.Time
	lat, lon float64
	city     string
	sig      int64
}

type stateKey struct {
	rule  string
	limit int
	group string
}

type step struct {
	at  time.Time
	sig int64
}

// minute buckets
type bucket struct {
	n      int
	values map[string]struct{}
	ids    []int64
	// collected are the bucket's distinct values of the rule's Collect
	// key, in the order they came, at most maxEvidence.
	collected []string
}

type state struct {
	buckets  map[int64]*bucket
	newest   time.Time
	emitted  time.Time
	count    int // when last emitted; 0: below the threshold since
	org      uuid.UUID
	orgMixed bool
}

// maxEvidence is how many signal ids a hit carries.
const maxEvidence = 100

// maxCollected is how many of a Collect key's values a hit lists.
const maxCollected = 20

// New is an engine for rules.
func New(rules []Rule) *Engine {
	return &Engine{rules: rules, states: map[stateKey]*state{}, steps: map[stateKey]step{}, fired: map[string]time.Time{},
		places: map[stateKey]place{}}
}

// Rules are the engine's.
func (e *Engine) Rules() []Rule { return e.rules }

// SetRules replaces the engine's rules. Counts are kept for a rule whose
// version is the same; a changed or removed rule's are forgotten.
func (e *Engine) SetRules(rules []Rule, versions map[string]string, was map[string]string) {
	for id, v := range was {
		if versions[id] == v {
			continue
		}
		for k := range e.states {
			if k.rule == id {
				delete(e.states, k)
			}
		}
		for k := range e.steps {
			if k.rule == id {
				delete(e.steps, k)
			}
		}
		for k := range e.places {
			if k.rule == id {
				delete(e.places, k)
			}
		}
	}
	e.rules = rules
}

// Observe reads one signal and returns the hits it makes. With replay, it
// only counts: the signal was read before, and its hits raised then.
func (e *Engine) Observe(ctx context.Context, env Env, g signals.Signal, replay bool) ([]Hit, error) {
	if g.PrincipalID != nil && env.Exempt(g.EnterpriseID, *g.PrincipalID) {
		return nil, nil
	}
	if g.CredentialID != nil {
		c, err := env.Credential(ctx, *g.CredentialID)
		if err != nil {
			return nil, err
		}
		if c.Job {
			return nil, nil
		}
	}
	var hits []Hit
	for i := range e.rules {
		r := &e.rules[i]
		if !r.reads(g) {
			continue
		}
		set := env.Settings(g.EnterpriseID, r.ID)
		mode := r.ModeOf(set)
		if mode == Off || (g.PrincipalID != nil && set.Exclusions[*g.PrincipalID]) {
			continue
		}
		var hs []Hit
		var err error
		switch r.Kind {
		case Threshold, Distinct:
			hs = e.count(r, set, g)
		case FirstSeen:
			hs, err = e.firstSeen(ctx, env, r, set, g, replay)
		case Sequence:
			hs = e.sequence(r, set, g)
		case Travel:
			hs = e.travel(r, set, g)
		}
		if err != nil {
			return nil, err
		}
		if replay {
			continue
		}
		for _, h := range hs {
			h.Rule, h.Mode = r, mode
			if h.Response == "" {
				h.Response = r.Response
			}
			hits = append(hits, h)
		}
	}
	return hits, nil
}

// Finding tells the engine of a finding raised about principal p, for the
// sequences that start with one.
func (e *Engine) Finding(eid, p uuid.UUID, severity string, at time.Time) {
	for i := range e.rules {
		r := &e.rules[i]
		if r.Kind != Sequence || r.AfterFinding == "" || SeverityRank(severity) < SeverityRank(r.AfterFinding) {
			continue
		}
		k := stateKey{rule: r.ID, group: eid.String() + "/principal:" + p.String()}
		if at.After(e.steps[k].at) {
			e.steps[k] = step{at: at}
		}
	}
}

// Sweep forgets what has left every window by now.
func (e *Engine) Sweep(now time.Time) {
	longest := map[string]time.Duration{}
	for _, r := range e.rules {
		for _, l := range r.Limits {
			longest[r.ID] = max(longest[r.ID], l.Window)
		}
	}
	for k, st := range e.states {
		if now.Sub(st.newest) > longest[k.rule]+time.Minute {
			delete(e.states, k)
		}
	}
	for k, s := range e.steps {
		if now.Sub(s.at) > longest[k.rule]+time.Minute {
			delete(e.steps, k)
		}
	}
	for k, p := range e.places {
		if now.Sub(p.at) > longest[k.rule]+time.Minute {
			delete(e.places, k)
		}
	}
	for k, at := range e.fired {
		if now.Sub(at) > 25*time.Hour {
			delete(e.fired, k)
		}
	}
}

// Size is how many groups the engine is counting, for its metrics.
func (e *Engine) Size() int { return len(e.states) + len(e.steps) + len(e.places) }

// matches says whether m reads g.
func (m *Match) matches(g signals.Signal) bool {
	if !slices.Contains(m.Classes, g.Class) {
		return false
	}
	if m.Outcome != "" && g.Outcome != m.Outcome {
		return false
	}
	if len(m.PrincipalKinds) > 0 && !slices.Contains(m.PrincipalKinds, g.PrincipalKind) {
		return false
	}
	for k, vs := range m.Detail {
		if !slices.Contains(vs, detailString(g, k)) {
			return false
		}
	}
	for k, vs := range m.ClassDetail[g.Class] {
		if !slices.Contains(vs, detailString(g, k)) {
			return false
		}
	}
	for k, vs := range m.NotDetail {
		if v := detailString(g, k); v != "" && slices.Contains(vs, v) {
			return false
		}
	}
	for k, min := range m.MinDetail {
		n, ok := detailNumber(g, k)
		if !ok || n < min {
			return false
		}
	}
	if len(m.Tags) > 0 {
		tags := detailStrings(g, "network_tags")
		if !slices.ContainsFunc(m.Tags, func(t string) bool { return slices.Contains(tags, t) }) {
			return false
		}
	}
	return true
}

// groupKey is what limit l counts g by; "" when g has none of it.
func groupKey(l Limit, g signals.Signal) string {
	if l.Anonymous && g.PrincipalID != nil {
		return ""
	}
	k := baseGroupKey(l, g)
	if k == "" || l.By == "" {
		return k
	}
	v := detailString(g, l.By)
	if v == "" {
		return ""
	}
	return k + "|" + l.By + ":" + v
}

func baseGroupKey(l Limit, g signals.Signal) string {
	switch l.Group {
	case GroupPrincipal:
		if g.PrincipalID != nil {
			return "principal:" + g.PrincipalID.String()
		}
	case GroupCredential:
		if g.CredentialID != nil {
			return "credential:" + g.CredentialID.String()
		}
	case GroupAddress:
		if g.SourceIP != "" {
			return "address:" + g.SourceIP
		}
	case GroupRepo:
		if g.RepoID != nil {
			return "repo:" + g.RepoID.String()
		}
	case GroupIssuer:
		if v := detailString(g, "issuer"); v != "" {
			return "issuer:" + v
		}
	}
	return ""
}

// fieldValue is g's value of a rule's field; "" for none.
func fieldValue(field string, g signals.Signal) string {
	switch field {
	case FieldRepo:
		if g.RepoID != nil {
			return g.RepoID.String()
		}
		return detailString(g, "repo")
	case FieldTokenPrefix:
		return detailString(g, "token_sha256_prefix")
	case FieldASN:
		if g.ASN != 0 {
			return "AS" + strconv.FormatInt(g.ASN, 10)
		}
		return detailString(g, "network")
	case FieldOrg:
		if g.OrgID != nil {
			return g.OrgID.String()
		}
	case FieldPrincipal:
		if g.PrincipalID != nil {
			return g.PrincipalID.String()
		}
	case FieldCountry:
		return g.Country
	case FieldAgentID:
		return detailString(g, "agent_id")
	case FieldWorkspace:
		return detailString(g, "workspace")
	case FieldTarget:
		return detailString(g, "target")
	}
	return ""
}

// evidence copies r's Evidence keys of g into a hit's summary, and points
// the hit at the credential r's CredentialFrom names.
func (r *Rule) evidence(h *Hit, g signals.Signal) {
	for _, k := range r.Evidence {
		if v, ok := g.Detail[k]; ok && v != nil && v != "" {
			h.Summary[k] = v
		}
	}
	if r.CredentialFrom != "" {
		if id, err := uuid.Parse(detailString(g, r.CredentialFrom)); err == nil {
			h.CredentialID = &id
		}
	}
}

func (e *Engine) count(r *Rule, set Settings, g signals.Signal) []Hit {
	if !r.Match.matches(g) {
		return nil
	}
	value := ""
	if r.Kind == Distinct {
		if value = fieldValue(r.Field, g); value == "" {
			return nil
		}
	}
	var hits []Hit
	for i, l := range r.Limits {
		gk := groupKey(l, g)
		if gk == "" {
			continue
		}
		threshold := r.ThresholdOf(i, set)
		k := stateKey{rule: r.ID, limit: i, group: g.EnterpriseID.String() + "/" + gk}
		st := e.states[k]
		if st == nil {
			st = &state{buckets: map[int64]*bucket{}}
			e.states[k] = st
		}
		st.add(g, value, threshold)
		if r.Collect != "" {
			st.collect(g, detailString(g, r.Collect))
		}
		n, ids, values := st.window(g.At, l.Window, r.Kind == Distinct)
		if n < threshold {
			st.count = 0
			continue
		}
		// Raised once on crossing; then again as it grows, at most a minute
		// apart, so the finding's count follows.
		if st.count > 0 && (n <= st.count || g.At.Sub(st.emitted) < time.Minute) {
			continue
		}
		st.count, st.emitted = n, g.At
		h := e.hit(g, gk, l, i, n, threshold, ids)
		if l.Response != "" {
			h.Response = l.Response
		}
		h.Summary = map[string]any{"window": l.Window.String(), "threshold": threshold, "count": n}
		if r.Kind == Distinct {
			h.Summary["field"] = r.Field
			h.Summary["values"] = values
		}
		r.evidence(&h, g)
		if r.Collect != "" {
			list, total := st.collected()
			h.Summary[r.Collect+"s"], h.Summary[r.Collect+"s_total"] = list, total
		}
		if st.orgMixed || st.org == uuid.Nil {
			h.OrgID = nil
		} else {
			org := st.org
			h.OrgID = &org
		}
		hits = append(hits, h)
	}
	return hits
}

func (e *Engine) hit(g signals.Signal, gk string, l Limit, i, n, threshold int, ids []int64) Hit {
	h := Hit{Limit: i, EnterpriseID: g.EnterpriseID, OrgID: g.OrgID, GroupKey: gk, PrincipalID: g.PrincipalID,
		CredentialID: g.CredentialID, Run: g.Run, SourceIP: g.SourceIP, At: g.At, Count: n, Threshold: threshold,
		Window: l.Window, Signals: ids}
	return h
}

func (e *Engine) firstSeen(ctx context.Context, env Env, r *Rule, set Settings, g signals.Signal, replay bool) ([]Hit, error) {
	// A network or a learning period is a credential's; a repo isn't (a
	// push from gitdb's ref stream has no credential).
	if !r.Match.matches(g) || (g.CredentialID == nil && (r.Field != FieldRepo || r.Learning > 0)) {
		return nil, nil
	}
	value := fieldValue(r.Field, g)
	if value == "" {
		return nil, nil
	}
	var hits []Hit
	for i, l := range r.Limits {
		gk := groupKey(l, g)
		if gk == "" {
			continue
		}
		key := r.ID + "|" + g.EnterpriseID.String() + "|" + gk + "|" + value
		if _, ok := e.fired[key]; ok {
			continue
		}
		if replay {
			e.fired[key] = g.At
			continue
		}
		if r.Learning > 0 {
			c, err := env.Credential(ctx, *g.CredentialID)
			if err != nil {
				return nil, err
			}
			if !c.Found || g.At.Sub(c.Created) < r.Learning {
				continue
			}
		}
		var cred uuid.UUID
		if g.CredentialID != nil {
			cred = *g.CredentialID
		}
		known, err := env.Known(ctx, g.EnterpriseID, r.ID, gk, cred, r.Field, value, g.At)
		if err != nil {
			return nil, err
		}
		e.fired[key] = g.At
		if known {
			continue
		}
		h := e.hit(g, gk, l, i, 1, 1, idsOf(g))
		if r.Field != FieldRepo {
			h.OrgID = nil // a credential's use is the enterprise's
		}
		h.Summary = map[string]any{"field": r.Field, "value": value, "baseline": value}
		r.evidence(&h, g)
		if v := detailString(g, "network"); v != "" {
			h.Summary["network"] = v
		}
		if v := detailString(g, "asn_name"); v != "" {
			h.Summary["asn_name"] = v
		}
		if tags := detailStrings(g, "network_tags"); len(tags) > 0 {
			h.Summary["network_tags"] = tags
		}
		hits = append(hits, h)
	}
	return hits, nil
}

func (e *Engine) sequence(r *Rule, set Settings, g signals.Signal) []Hit {
	var hits []Hit
	for i, l := range r.Limits {
		gk := groupKey(l, g)
		if gk == "" {
			continue
		}
		k := stateKey{rule: r.ID, group: g.EnterpriseID.String() + "/" + gk}
		if r.AfterFinding == "" && r.Match.matches(g) {
			e.steps[k] = step{at: g.At, sig: g.ID}
			continue
		}
		if r.Then == nil || !r.Then.matches(g) {
			continue
		}
		first, ok := e.steps[k]
		if !ok || g.At.Before(first.at) || g.At.Sub(first.at) > l.Window {
			continue
		}
		delete(e.steps, k) // one hit per first step
		ids := idsOf(g)
		if first.sig != 0 {
			ids = append([]int64{first.sig}, ids...)
		}
		h := e.hit(g, gk, l, i, 1, 1, ids)
		h.Summary = map[string]any{"window": l.Window.String(), "after": g.At.Sub(first.at).Round(time.Second).String()}
		if id, err := uuid.Parse(detailString(g, "created_id")); err == nil && g.Class == signals.CredentialCreated {
			h.CredentialID = &id // the new one
			h.Summary["created"] = detailString(g, "kind")
		}
		if v := detailString(g, "repo"); v != "" {
			h.Summary["repo"] = v
		}
		hits = append(hits, h)
	}
	return hits
}

// minTravelKm: closer places are the same metro area, or the geo
// database's error, however fast.
const minTravelKm = 500

// travel compares a located signal (detail lat and lon) with its group's
// last one: further than the limit's threshold, in km/h, could go is a hit.
func (e *Engine) travel(r *Rule, set Settings, g signals.Signal) []Hit {
	if !r.Match.matches(g) {
		return nil
	}
	lat, ok1 := detailNumber(g, "lat")
	lon, ok2 := detailNumber(g, "lon")
	if !ok1 || !ok2 {
		return nil
	}
	var hits []Hit
	for i, l := range r.Limits {
		gk := groupKey(l, g)
		if gk == "" {
			continue
		}
		k := stateKey{rule: r.ID, limit: i, group: g.EnterpriseID.String() + "/" + gk}
		last, seen := e.places[k]
		here := place{at: g.At, lat: lat, lon: lon, city: g.City, sig: g.ID}
		if !seen || !g.At.After(last.at) {
			if !seen || g.At.After(last.at) {
				e.places[k] = here
			}
			continue
		}
		e.places[k] = here
		if g.At.Sub(last.at) > l.Window {
			continue
		}
		km := distanceKm(last.lat, last.lon, lat, lon)
		hours := max(g.At.Sub(last.at).Hours(), 1.0/60)
		speed := r.ThresholdOf(i, set)
		if km < minTravelKm || km/hours <= float64(speed) {
			continue
		}
		ids := idsOf(g)
		if last.sig != 0 {
			ids = append([]int64{last.sig}, ids...)
		}
		// The count is the signals', as every finding's is (the SPA shows
		// it as "n signals"); the speed is the summary's km_per_hour.
		h := e.hit(g, gk, l, i, len(ids), speed, ids)
		h.Summary = map[string]any{"from": last.city, "to": g.City, "km": int(km), "after": g.At.Sub(last.at).Round(time.Minute).String(),
			"km_per_hour": int(km / hours)}
		hits = append(hits, h)
	}
	return hits
}

// distanceKm is the great-circle distance between two points.
func distanceKm(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371.0
	rad := math.Pi / 180
	dlat, dlon := (lat2-lat1)*rad, (lon2-lon1)*rad
	a := math.Sin(dlat/2)*math.Sin(dlat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dlon/2)*math.Sin(dlon/2)
	return 2 * r * math.Asin(math.Sqrt(min(1, a)))
}

func idsOf(g signals.Signal) []int64 {
	if g.ID == 0 {
		return nil
	}
	return []int64{g.ID}
}

// add counts g in its minute. A distinct bucket keeps at most cap values:
// a window over the threshold is so whatever more there were.
func (st *state) add(g signals.Signal, value string, threshold int) {
	m := g.At.Unix() / 60
	b := st.buckets[m]
	if b == nil {
		b = &bucket{}
		st.buckets[m] = b
	}
	b.n++
	if value != "" {
		if b.values == nil {
			b.values = map[string]struct{}{}
		}
		if len(b.values) < 2*threshold+1 {
			b.values[value] = struct{}{}
		}
	}
	if len(b.ids) < maxEvidence && g.ID != 0 {
		b.ids = append(b.ids, g.ID)
	}
	if g.At.After(st.newest) {
		st.newest = g.At
	}
	switch {
	case g.OrgID == nil:
		st.orgMixed = true
	case st.org == uuid.Nil:
		st.org = *g.OrgID
	case st.org != *g.OrgID:
		st.orgMixed = true
	}
}

// collect notes v, a value of the rule's Collect key, in g's bucket.
func (st *state) collect(g signals.Signal, v string) {
	b := st.buckets[g.At.Unix()/60]
	if v == "" || b == nil || len(b.collected) >= maxEvidence || slices.Contains(b.collected, v) {
		return
	}
	b.collected = append(b.collected, v)
}

// collected are the distinct collected values of the buckets left (call
// it after window, which drops those older than the window), in the order
// they came: the first maxCollected, and how many there are.
func (st *state) collected() ([]string, int) {
	minutes := slices.Sorted(maps.Keys(st.buckets))
	out := []string{}
	seen := map[string]struct{}{}
	for _, m := range minutes {
		for _, v := range st.buckets[m].collected {
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			if len(out) < maxCollected {
				out = append(out, v)
			}
		}
	}
	return out, len(seen)
}

// window is the count (of signals, or of distinct values) in the window
// ending at the group's newest signal (signals can come a little out of
// order), the first ids in it, and the first 20 values; buckets older than
// the window go.
func (st *state) window(at time.Time, w time.Duration, distinct bool) (int, []int64, []string) {
	end := at
	if st.newest.After(end) {
		end = st.newest
	}
	now := end.Unix() / 60
	from := end.Add(-w).Unix() / 60
	var minutes []int64
	for m := range st.buckets {
		if m <= from {
			delete(st.buckets, m)
			continue
		}
		if m <= now {
			minutes = append(minutes, m)
		}
	}
	slices.Sort(minutes)
	n := 0
	var ids []int64
	seen := map[string]struct{}{}
	for _, m := range minutes {
		b := st.buckets[m]
		n += b.n
		for _, id := range b.ids {
			if len(ids) < maxEvidence {
				ids = append(ids, id)
			}
		}
		for v := range b.values {
			seen[v] = struct{}{}
		}
	}
	if distinct {
		n = len(seen)
	}
	values := slices.Sorted(maps.Keys(seen))
	return n, ids, values[:min(len(values), 20)]
}

func detailString(g signals.Signal, k string) string {
	switch v := g.Detail[k].(type) {
	case string:
		return v
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func detailNumber(g signals.Signal, k string) (float64, bool) {
	switch v := g.Detail[k].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case string:
		n, err := strconv.ParseFloat(v, 64)
		return n, err == nil
	}
	return 0, false
}

func detailStrings(g signals.Signal, k string) []string {
	switch v := g.Detail[k].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
