package detect

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// Custom rules (security-signals.md §4.4) are rules as data: a Definition,
// the API's SecurityRuleDefinition, checked by Compile before it's kept.

// Definition is a custom rule, as stored and as the API carries it.
type Definition struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Kind        Kind       `json:"kind"`
	Severity    string     `json:"severity"`
	Response    Response   `json:"response"`
	Match       MatchDef   `json:"match"`
	Field       string     `json:"field,omitempty"`
	Then        *MatchDef  `json:"then,omitempty"`
	Limits      []LimitDef `json:"limits"`
	// LearningSeconds: a first_seen rule says nothing of a credential younger.
	LearningSeconds int64 `json:"learning_seconds,omitempty"`
}

// MatchDef is a Match as data.
type MatchDef struct {
	Classes        []string                       `json:"classes"`
	Outcome        string                         `json:"outcome,omitempty"`
	Detail         map[string][]string            `json:"detail,omitempty"`
	ClassDetail    map[string]map[string][]string `json:"class_detail,omitempty"`
	NotDetail      map[string][]string            `json:"not_detail,omitempty"`
	MinDetail      map[string]float64             `json:"min_detail,omitempty"`
	PrincipalKinds []string                       `json:"principal_kinds,omitempty"`
	Tags           []string                       `json:"tags,omitempty"`
}

// LimitDef is a Limit as data.
type LimitDef struct {
	Group         Group    `json:"group"`
	WindowSeconds int64    `json:"window_seconds"`
	Threshold     int      `json:"threshold"`
	Anonymous     bool     `json:"anonymous,omitempty"`
	Response      Response `json:"response,omitempty"`
}

// Classes are the signal classes a rule can read.
var Classes = []string{signals.GitAccess, signals.GitRefused, signals.LFSDownload, signals.RegistryPull, signals.ArchiveDownload,
	signals.APIRefused, signals.CredentialUse, signals.RepoCreated, signals.RepoExposed, signals.CredentialCreated,
	signals.WorkflowChanged, signals.TagMoved, signals.BreakGlass}

var (
	ruleID    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	detailKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// Invalid is a definition Compile refuses, and why.
type Invalid struct{ Reason string }

func (e *Invalid) Error() string { return e.Reason }

func invalid(format string, a ...any) error { return &Invalid{Reason: fmt.Sprintf(format, a...)} }

// Compile checks d and makes it rule id of enterprise eid (and org oid,
// for an org's).
func Compile(id string, d Definition, eid uuid.UUID, oid *uuid.UUID) (Rule, error) {
	r := Rule{ID: id, Name: strings.TrimSpace(d.Name), Description: strings.TrimSpace(d.Description), Kind: d.Kind,
		Severity: d.Severity, Response: d.Response, DefaultMode: Notify, Field: d.Field, Enterprise: eid, Org: oid,
		Learning: time.Duration(d.LearningSeconds) * time.Second}
	if !ruleID.MatchString(id) {
		return r, invalid("A rule's id is 2 to 63 lowercase letters, digits and hyphens, starting with a letter or digit.")
	}
	if _, ok := Builtin(id); ok {
		return r, invalid("%s is a built-in rule's id.", id)
	}
	if r.Name == "" || len(r.Name) > 100 {
		return r, invalid("A rule needs a name of at most 100 characters.")
	}
	if len(r.Description) > 1000 {
		return r, invalid("A rule's description is at most 1000 characters.")
	}
	if SeverityRank(r.Severity) == 0 {
		return r, invalid("severity is low, medium, high or critical.")
	}
	responses := []Response{NotifyOnly, StepUp, Throttle, FreezeCredential, FreezePrincipal}
	if !slices.Contains(responses, r.Response) {
		return r, invalid("response is notify, step_up, throttle, freeze_credential or freeze_principal.")
	}
	m, err := compileMatch("match", d.Match)
	if err != nil {
		return r, err
	}
	r.Match = m
	switch r.Kind {
	case Threshold, Travel:
		if r.Field != "" {
			return r, invalid("A %s rule has no field.", r.Kind)
		}
		if r.Kind == Travel && !slices.Equal(r.Match.Classes, []string{signals.CredentialUse}) {
			return r, invalid("A travel rule reads credential.use only: the signals with a location.")
		}
	case Distinct:
		if !slices.Contains([]string{FieldRepo, FieldTokenPrefix, FieldASN, FieldOrg, FieldPrincipal, FieldCountry, FieldTarget}, r.Field) {
			return r, invalid("A distinct rule counts repo, token_prefix, asn, org, principal, country or target.")
		}
	case FirstSeen:
		if r.Field != FieldASN {
			return r, invalid("A first_seen rule compares asn: the only field with a history (sightings) to compare with.")
		}
		if !slices.Equal(r.Match.Classes, []string{signals.CredentialUse}) {
			return r, invalid("A first_seen rule reads credential.use only.")
		}
	case Sequence:
		if r.Field != "" {
			return r, invalid("A sequence rule has no field.")
		}
		if d.Then == nil {
			return r, invalid("A sequence rule needs then: the second step.")
		}
		t, err := compileMatch("then", *d.Then)
		if err != nil {
			return r, err
		}
		r.Then = &t
	default:
		return r, invalid("kind is threshold, distinct, first_seen, sequence or travel.")
	}
	if r.Kind != Sequence && d.Then != nil {
		return r, invalid("Only a sequence rule has then.")
	}
	if r.Kind != FirstSeen && d.LearningSeconds != 0 {
		return r, invalid("Only a first_seen rule has learning_seconds.")
	}
	if d.LearningSeconds < 0 || d.LearningSeconds > 90*86400 {
		return r, invalid("learning_seconds is at most 90 days.")
	}
	if len(d.Limits) == 0 || len(d.Limits) > 8 {
		return r, invalid("A rule has 1 to 8 limits.")
	}
	for i, l := range d.Limits {
		if !slices.Contains([]Group{GroupPrincipal, GroupCredential, GroupAddress, GroupRepo}, l.Group) {
			return r, invalid("Limit %d's group is principal, credential, address or repo.", i+1)
		}
		if l.WindowSeconds < 60 || l.WindowSeconds > 7*86400 {
			return r, invalid("Limit %d's window is from a minute to 7 days.", i+1)
		}
		if l.Threshold < 1 || l.Threshold > 1_000_000 {
			return r, invalid("Limit %d's threshold is from 1 to 1000000.", i+1)
		}
		if l.Response != "" && !slices.Contains(responses, l.Response) {
			return r, invalid("Limit %d's response is notify, step_up, throttle, freeze_credential or freeze_principal.", i+1)
		}
		if l.Anonymous && l.Group != GroupAddress {
			return r, invalid("Limit %d: only an address limit can be for anonymous callers.", i+1)
		}
		if r.Kind == Sequence && l.Threshold != 1 {
			return r, invalid("A sequence's limits have threshold 1: the window is what matters.")
		}
		r.Limits = append(r.Limits, Limit{Group: l.Group, Window: time.Duration(l.WindowSeconds) * time.Second, Threshold: l.Threshold,
			Anonymous: l.Anonymous, Response: l.Response})
	}
	return r, nil
}

func compileMatch(what string, d MatchDef) (Match, error) {
	m := Match{Classes: d.Classes, Outcome: d.Outcome, Detail: d.Detail, ClassDetail: d.ClassDetail, NotDetail: d.NotDetail,
		MinDetail: d.MinDetail, PrincipalKinds: d.PrincipalKinds, Tags: d.Tags}
	if len(m.Classes) == 0 || len(m.Classes) > len(Classes) {
		return m, invalid("%s needs classes: some of %s.", what, strings.Join(Classes, ", "))
	}
	for _, c := range m.Classes {
		if !slices.Contains(Classes, c) {
			return m, invalid("%s: %s isn't a signal class (%s).", what, c, strings.Join(Classes, ", "))
		}
	}
	if m.Outcome != "" && !slices.Contains([]string{signals.Allowed, signals.Refused, signals.Error}, m.Outcome) {
		return m, invalid("%s: outcome is allowed, refused or error.", what)
	}
	for _, k := range m.PrincipalKinds {
		if !slices.Contains([]string{"user", "bot", "agent"}, k) {
			return m, invalid("%s: principal_kinds are user, bot and agent.", what)
		}
	}
	for _, t := range m.Tags {
		if !slices.Contains([]string{"hosting", "vpn", "tor"}, t) {
			return m, invalid("%s: tags are hosting, vpn and tor.", what)
		}
	}
	n := 0
	check := func(set map[string][]string) error {
		for k, vs := range set {
			if !detailKey.MatchString(k) {
				return invalid("%s: %q isn't a detail key.", what, k)
			}
			if len(vs) == 0 || len(vs) > 50 {
				return invalid("%s: detail %s needs 1 to 50 values.", what, k)
			}
			for _, v := range vs {
				if len(v) > 200 {
					return invalid("%s: detail %s's values are at most 200 characters.", what, k)
				}
			}
			n++
		}
		return nil
	}
	if err := check(m.Detail); err != nil {
		return m, err
	}
	if err := check(m.NotDetail); err != nil {
		return m, err
	}
	for c, set := range m.ClassDetail {
		if !slices.Contains(m.Classes, c) {
			return m, invalid("%s: class_detail's %s isn't one of its classes.", what, c)
		}
		if err := check(set); err != nil {
			return m, err
		}
	}
	for k := range m.MinDetail {
		if !detailKey.MatchString(k) {
			return m, invalid("%s: %q isn't a detail key.", what, k)
		}
		n++
	}
	if n > 20 {
		return m, invalid("%s has at most 20 detail conditions.", what)
	}
	return m, nil
}

// DefinitionOf is r as a Definition, for the API and Sigma.
func DefinitionOf(r *Rule) Definition {
	d := Definition{Name: r.Name, Description: r.Description, Kind: r.Kind, Severity: r.Severity, Response: r.Response,
		Match: matchDef(r.Match), Field: r.Field, LearningSeconds: int64(r.Learning / time.Second)}
	if r.Then != nil {
		t := matchDef(*r.Then)
		d.Then = &t
	}
	for _, l := range r.Limits {
		d.Limits = append(d.Limits, LimitDef{Group: l.Group, WindowSeconds: int64(l.Window / time.Second), Threshold: l.Threshold,
			Anonymous: l.Anonymous, Response: l.Response})
	}
	return d
}

func matchDef(m Match) MatchDef {
	return MatchDef{Classes: m.Classes, Outcome: m.Outcome, Detail: m.Detail, ClassDetail: m.ClassDetail, NotDetail: m.NotDetail,
		MinDetail: m.MinDetail, PrincipalKinds: m.PrincipalKinds, Tags: m.Tags}
}
