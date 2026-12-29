package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Detection rules (security-signals.md §4.3, §4.4): the built-ins, with
// the enterprise's settings for each, and custom rules, an enterprise's or
// an org's, kept as definitions (00182) and compiled as built-ins are.

// reservedRuleIDs are paths beside {rule_id}.
var reservedRuleIDs = []string{"test", "sigma"}

// ruleScope is whose rules a request reads: the enterprise's (org nil)
// or an org's.
type ruleScope struct {
	eid uuid.UUID
	org *uuid.UUID
}

// scopedRule is a rule as a scope sees it.
type scopedRule struct {
	rule    detect.Rule
	custom  bool
	org     string // the org whose rule it is
	mode    detect.Mode
	set     detect.Settings
	exclude []string
	updated time.Time
}

func (s *Server) enterpriseRuleScope(ctx context.Context, slug string) (ruleScope, error) {
	eid, err := enterpriseID(ctx, slug)
	return ruleScope{eid: eid}, err
}

func (s *Server) orgRuleScope(ctx context.Context, login string) (ruleScope, error) {
	oid, err := orgID(ctx, login)
	if err != nil {
		return ruleScope{}, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return ruleScope{}, internalError(err)
	}
	return ruleScope{eid: eid, org: &oid}, nil
}

// scopeRules are the rules sc sees: the built-ins with the enterprise's
// settings, then the custom ones (the enterprise's, then orgs').
func (s *Server) scopeRules(ctx context.Context, sc ruleScope) ([]scopedRule, error) {
	var rows []db.SecurityRuleSettingsRow
	var err error
	if sc.org == nil {
		rows, err = q(ctx).SecurityRuleSettings(ctx)
	} else {
		var rs []db.SecurityRuleSettingsForRow
		rs, err = q(ctx).SecurityRuleSettingsFor(ctx, *sc.org)
		for _, r := range rs {
			rows = append(rows, db.SecurityRuleSettingsRow(r))
		}
	}
	if err != nil {
		return nil, internalError(err)
	}
	set := map[string]db.SecurityRuleSettingsRow{}
	for _, r := range rows {
		set[r.RuleID] = r
	}
	var out []scopedRule
	for i := range detect.Builtins {
		r := detect.Builtins[i]
		row := set[r.ID]
		ds := detect.Settings{Mode: detect.Mode(row.Mode)}
		for _, t := range row.Thresholds {
			ds.Thresholds = append(ds.Thresholds, int(t))
		}
		out = append(out, scopedRule{rule: r, mode: r.ModeOf(ds), set: ds, exclude: row.Exclusions, updated: row.UpdatedAt})
	}
	customs, err := q(ctx).SecurityCustomRules(ctx, sc.org)
	if err != nil {
		return nil, internalError(err)
	}
	for _, c := range customs {
		var d detect.Definition
		if err := json.Unmarshal(c.Definition, &d); err != nil {
			return nil, internalError(err)
		}
		var oid *uuid.UUID
		if c.OrgLogin != "" {
			oid = sc.org // only an org's own come with a login to an org reader; an enterprise reader's are any org's
			if sc.org == nil {
				id := uuid.Nil
				oid = &id
			}
		}
		r, err := detect.Compile(c.ID, d, sc.eid, oid)
		if err != nil {
			// Kept before a check changed: shown, but as it was stored.
			r = detect.Rule{ID: c.ID, Name: d.Name, Description: d.Description, Kind: d.Kind, Severity: d.Severity, Response: d.Response}
		}
		out = append(out, scopedRule{rule: r, custom: true, org: c.OrgLogin, mode: detect.Mode(c.Mode), exclude: c.Exclusions,
			updated: c.UpdatedAt})
	}
	return out, nil
}

func (sr *scopedRule) view() api.SecurityRule {
	r := &sr.rule
	a := api.SecurityRule{Id: r.ID, Name: r.Name, Description: r.Description, Kind: api.SecurityRuleKind(r.Kind),
		Severity: api.SecurityRuleSeverity(r.Severity), Response: api.SecurityRuleResponse(r.Response),
		Mode: api.SecurityRuleMode(sr.mode), RecommendedMode: api.SecurityRuleMode(r.DefaultMode),
		Limits: []api.SecurityRuleLimit{}, Exclusions: sr.exclude, Custom: sr.custom, Org: sr.org, Field: r.Field,
		Match: matchView(r.Match)}
	if sr.custom {
		a.RecommendedMode = api.SecurityRuleMode(sr.mode)
	}
	if r.Then != nil {
		a.Then = matchView(*r.Then)
	}
	if a.Exclusions == nil {
		a.Exclusions = []string{}
	}
	if !sr.updated.IsZero() {
		a.UpdatedAt = sr.updated.UTC()
	}
	for j, l := range r.Limits {
		a.Limits = append(a.Limits, api.SecurityRuleLimit{Group: api.SecurityRuleLimitGroup(l.Group), WindowSeconds: int64(l.Window / time.Second),
			Threshold: r.ThresholdOf(j, sr.set), DefaultThreshold: l.Threshold, Anonymous: l.Anonymous, Response: string(l.Response), By: l.By})
	}
	return a
}

func matchView(m detect.Match) api.SecurityRuleMatch {
	var a api.SecurityRuleMatch
	b, _ := json.Marshal(detect.DefinitionOf(&detect.Rule{Match: m}).Match)
	_ = json.Unmarshal(b, &a)
	if a.Classes == nil {
		a.Classes = []api.SecurityRuleMatchClasses{}
	}
	return a
}

// findRule is sc's rule id, or 404.
func (s *Server) findRule(ctx context.Context, sc ruleScope, id string) (*scopedRule, error) {
	rules, err := s.scopeRules(ctx, sc)
	if err != nil {
		return nil, err
	}
	for i := range rules {
		if rules[i].rule.ID == id {
			return &rules[i], nil
		}
	}
	return nil, problem(http.StatusNotFound, "not_found", "No such rule.")
}

// ours: sc may change r's definition, mode and exclusions as its own.
func (sc ruleScope) ours(r *scopedRule, orgLogin string) bool {
	if !r.custom {
		return false
	}
	if sc.org == nil {
		return r.org == ""
	}
	return r.org == orgLogin
}

// definition is a body's definition as detect reads it.
func ruleDefinition(b api.SecurityRuleBody) (detect.Definition, error) {
	var d detect.Definition
	raw, err := json.Marshal(b)
	if err != nil {
		return d, err
	}
	return d, json.Unmarshal(raw, &d)
}

func ruleProblem(err error) error {
	var inv *detect.Invalid
	if errors.As(err, &inv) {
		return problem(http.StatusBadRequest, "invalid_rule", inv.Reason)
	}
	return internalError(err)
}

func putProblem(r, who string) error {
	switch {
	case r == "":
		return nil
	case r == "forbidden":
		return problem(http.StatusForbidden, "forbidden", "Only "+who+" security writers change its rules.")
	case r == "exists":
		return problem(http.StatusConflict, "exists", "The enterprise has a rule with that id.")
	case r == "not_found":
		return problem(http.StatusNotFound, "not_found", "No such rule.")
	case strings.HasPrefix(r, "unknown:"):
		return problem(http.StatusBadRequest, "invalid_exclusions", "The enterprise has no principal "+strings.TrimPrefix(r, "unknown:")+".")
	}
	return internalError(errors.New("put security rule: " + r))
}

func (sc ruleScope) who() string {
	if sc.org == nil {
		return "the enterprise's"
	}
	return "the org's"
}

// create makes rule id of sc from d.
func (s *Server) createRule(ctx context.Context, sc ruleScope, id string, d detect.Definition, mode *api.SecurityRuleMode,
	exclusions *[]string) (*scopedRule, error) {
	defer s.forgetInLine(ctx)
	if slices.Contains(reservedRuleIDs, id) {
		return nil, problem(http.StatusBadRequest, "invalid_rule", id+" can't be a rule's id.")
	}
	r, err := detect.Compile(id, d, sc.eid, sc.org)
	if err != nil {
		return nil, ruleProblem(err)
	}
	raw, err := json.Marshal(detect.DefinitionOf(&r))
	if err != nil {
		return nil, internalError(err)
	}
	p := db.PutSecurityRuleParams{OrgID: sc.org, RuleID: id, Definition: raw, CreateRule: true, At: s.now()}
	if mode != nil {
		m := string(*mode)
		p.Mode = &m
	}
	if exclusions != nil {
		if len(*exclusions) > 100 {
			return nil, problem(http.StatusBadRequest, "invalid_exclusions", "A rule excludes at most 100 principals.")
		}
		p.Exclusions = append([]string{}, *exclusions...)
	}
	res, err := q(ctx).PutSecurityRule(ctx, p)
	if err != nil {
		return nil, internalError(err)
	}
	if err := putProblem(res, sc.who()); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "security_rule:" + id
	st.detail = map[string]any{"rule": id, "kind": string(r.Kind), "mode": p.Mode}
	return s.findRule(ctx, sc, id)
}

// updateRule changes rule id: a built-in's settings (the enterprise
// only), or a custom rule of sc's own.
func (s *Server) updateRule(ctx context.Context, sc ruleScope, orgLogin, id string, b *api.UpdateSecurityRule) (*scopedRule, error) {
	defer s.forgetInLine(ctx)
	cur, err := s.findRule(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	if b == nil {
		b = &api.UpdateSecurityRule{}
	}
	detail := map[string]any{"rule": id}
	if !cur.custom {
		if sc.org != nil {
			return nil, problem(http.StatusConflict, "not_ours", "The built-in rules are the enterprise's to change.")
		}
		if b.Definition != nil {
			return nil, problem(http.StatusBadRequest, "invalid_rule", "A built-in's definition can't change: tune its mode, thresholds and exclusions.")
		}
		return s.updateBuiltin(ctx, sc, &cur.rule, b, detail)
	}
	if !sc.ours(cur, orgLogin) {
		return nil, problem(http.StatusConflict, "not_ours", "That rule is "+map[bool]string{true: "the enterprise's", false: "its org's"}[cur.org == ""]+" to change.")
	}
	rule := cur.rule
	if b.Definition != nil {
		d, err := ruleDefinition(*b.Definition)
		if err != nil {
			return nil, internalError(err)
		}
		if rule, err = detect.Compile(id, d, sc.eid, sc.org); err != nil {
			return nil, ruleProblem(err)
		}
		detail["definition"] = true
	}
	if b.Thresholds != nil {
		if len(*b.Thresholds) > len(rule.Limits) {
			return nil, problem(http.StatusBadRequest, "invalid_thresholds", "The rule has "+strconv.Itoa(len(rule.Limits))+" limits.")
		}
		for i, t := range *b.Thresholds {
			if t < 0 || t > 1_000_000 {
				return nil, problem(http.StatusBadRequest, "invalid_thresholds", "A threshold is from 0 (as it is) to 1000000.")
			}
			if t > 0 {
				rule.Limits[i].Threshold = t
			}
		}
		detail["thresholds"] = *b.Thresholds
	}
	p := db.PutSecurityRuleParams{OrgID: sc.org, RuleID: id, At: s.now()}
	if b.Definition != nil || b.Thresholds != nil {
		if p.Definition, err = json.Marshal(detect.DefinitionOf(&rule)); err != nil {
			return nil, internalError(err)
		}
	}
	if b.Mode != nil {
		m := string(*b.Mode)
		p.Mode, detail["mode"] = &m, m
	}
	if b.Exclusions != nil {
		if len(*b.Exclusions) > 100 {
			return nil, problem(http.StatusBadRequest, "invalid_exclusions", "A rule excludes at most 100 principals.")
		}
		p.Exclusions, detail["exclusions"] = append([]string{}, *b.Exclusions...), *b.Exclusions
	}
	res, err := q(ctx).PutSecurityRule(ctx, p)
	if err != nil {
		return nil, internalError(err)
	}
	if err := putProblem(res, sc.who()); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "security_rule:"+id, detail
	return s.findRule(ctx, sc, id)
}

func (s *Server) updateBuiltin(ctx context.Context, sc ruleScope, rule *detect.Rule, b *api.UpdateSecurityRule, detail map[string]any) (*scopedRule, error) {
	defer s.forgetInLine(ctx)
	if rule.Kind == detect.Boundary {
		defer s.forgetBoundarySettings()
	}
	p := db.SetSecurityRuleParams{Rule: rule.ID, At: s.now()}
	if b.Mode != nil {
		m := string(*b.Mode)
		p.Mode, detail["mode"] = &m, m
	}
	if b.Thresholds != nil {
		if len(*b.Thresholds) == 0 {
			p.ClearThresholds = true
		} else if len(*b.Thresholds) > len(rule.Limits) {
			return nil, problem(http.StatusBadRequest, "invalid_thresholds", "The rule has "+strconv.Itoa(len(rule.Limits))+" limits.")
		}
		p.Thresholds = []int32{}
		for _, t := range *b.Thresholds {
			if t < 0 || t > 1_000_000 {
				return nil, problem(http.StatusBadRequest, "invalid_thresholds", "A threshold is from 0 (the default) to 1000000.")
			}
			p.Thresholds = append(p.Thresholds, int32(t))
		}
		detail["thresholds"] = *b.Thresholds
	}
	if b.Exclusions != nil {
		if len(*b.Exclusions) > 100 {
			return nil, problem(http.StatusBadRequest, "invalid_exclusions", "A rule excludes at most 100 principals.")
		}
		p.Exclusions, detail["exclusions"] = append([]string{}, *b.Exclusions...), *b.Exclusions
	}
	r, err := q(ctx).SetSecurityRule(ctx, p)
	if err != nil {
		return nil, internalError(err)
	}
	switch {
	case r == "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's security writers change its rules.")
	case strings.HasPrefix(r, "unknown:"):
		return nil, problem(http.StatusBadRequest, "invalid_exclusions", "The enterprise has no principal "+strings.TrimPrefix(r, "unknown:")+".")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "enterprise:"+sc.eid.String(), detail
	return s.findRule(ctx, sc, rule.ID)
}

func (s *Server) deleteRule(ctx context.Context, sc ruleScope, orgLogin, id string) error {
	defer s.forgetInLine(ctx)
	cur, err := s.findRule(ctx, sc, id)
	if err != nil {
		return err
	}
	if !cur.custom {
		return problem(http.StatusConflict, "builtin", "A built-in rule can't be deleted: set its mode to off.")
	}
	if !sc.ours(cur, orgLogin) {
		return problem(http.StatusConflict, "not_ours", "That rule is another scope's to delete.")
	}
	res, err := q(ctx).DeleteSecurityRule(ctx, db.DeleteSecurityRuleParams{OrgID: sc.org, RuleID: id})
	if err != nil {
		return internalError(err)
	}
	if err := putProblem(res, sc.who()); err != nil {
		return err
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "security_rule:"+id, map[string]any{"rule": id, "kind": string(cur.rule.Kind)}
	return nil
}

func (s *Server) exportSigma(ctx context.Context, sc ruleScope, id string) (api.SigmaRule, error) {
	cur, err := s.findRule(ctx, sc, id)
	if err != nil {
		return api.SigmaRule{}, err
	}
	r := cur.rule
	for i := range r.Limits {
		r.Limits[i].Threshold = r.ThresholdOf(i, cur.set)
	}
	out, err := detect.ExportSigma(&r)
	var inv *detect.Invalid
	if errors.As(err, &inv) {
		return api.SigmaRule{}, problem(http.StatusConflict, "no_sigma", inv.Reason)
	}
	if err != nil {
		return api.SigmaRule{}, internalError(err)
	}
	return api.SigmaRule{Sigma: out}, nil
}

func (s *Server) importSigma(ctx context.Context, sc ruleScope, b *api.ImportSigmaRule) (*scopedRule, error) {
	if b == nil {
		return nil, problem(http.StatusBadRequest, "invalid_sigma", "No Sigma.")
	}
	id, d, err := detect.ImportSigma(b.Sigma)
	var inv *detect.Invalid
	if errors.As(err, &inv) {
		return nil, problem(http.StatusBadRequest, "invalid_sigma", inv.Reason)
	}
	if err != nil {
		return nil, internalError(err)
	}
	r, err := s.createRule(ctx, sc, id, d, optMode(b.Mode), nil)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).detail["from"] = "sigma"
	return r, nil
}

// --- the test runner ---

const (
	ruleTestSignals  = 200_000
	ruleTestFindings = 50
)

// testRule runs a rule over sc's last days of signals with an engine of
// its own, and says what it would have raised; nothing is.
func (s *Server) testRule(ctx context.Context, sc ruleScope, b *api.TestSecurityRule) (api.SecurityRuleTestResult, error) {
	var out api.SecurityRuleTestResult
	if s.sigStore == nil {
		return out, s.noSignals()
	}
	if b == nil {
		b = &api.TestSecurityRule{}
	}
	var rule detect.Rule
	set := detect.Settings{Mode: detect.Notify}
	switch {
	case b.Definition != nil && b.RuleId != "":
		return out, problem(http.StatusBadRequest, "invalid_rule", "Test a rule_id or a definition, not both.")
	case b.Definition != nil:
		d, err := ruleDefinition(*b.Definition)
		if err != nil {
			return out, internalError(err)
		}
		if rule, err = detect.Compile("draft", d, sc.eid, sc.org); err != nil {
			return out, ruleProblem(err)
		}
	case b.RuleId != "":
		cur, err := s.findRule(ctx, sc, b.RuleId)
		if err != nil {
			return out, err
		}
		rule, set.Thresholds = cur.rule, cur.set.Thresholds
		rule.Limits = slices.Clone(rule.Limits)
		if sc.org != nil {
			rule.Org = sc.org // an org sees what its signals would raise
		}
		rule.Enterprise = sc.eid
	default:
		return out, problem(http.StatusBadRequest, "invalid_rule", "Name a rule_id, or give a definition.")
	}
	if b.Thresholds != nil {
		if len(b.Thresholds) > len(rule.Limits) {
			return out, problem(http.StatusBadRequest, "invalid_thresholds", "The rule has "+strconv.Itoa(len(rule.Limits))+" limits.")
		}
		set.Thresholds = slices.Clone(set.Thresholds)
		for len(set.Thresholds) < len(b.Thresholds) {
			set.Thresholds = append(set.Thresholds, 0)
		}
		for i, t := range b.Thresholds {
			if t > 0 {
				set.Thresholds[i] = t
			}
		}
	}
	days := 7
	if b.Days > 0 {
		days = b.Days
	}
	// Signals are read by when they were recorded, the database's clock,
	// as the detector reads them.
	until := time.Now().UTC()
	from := until.Add(-time.Duration(days) * 24 * time.Hour)
	out.From, out.Until, out.Findings = from, until, []api.SecurityRuleTestFinding{}

	classes := slices.Clone(rule.Match.Classes)
	if rule.Then != nil {
		for _, c := range rule.Then.Classes {
			if !slices.Contains(classes, c) {
				classes = append(classes, c)
			}
		}
	}
	d := s.newDetector()
	if err := d.refresh(ctx); err != nil {
		return out, internalError(err)
	}
	env := &trialEnv{detector: d, rule: rule.ID, set: set}
	engine := detect.New([]detect.Rule{rule})
	type found struct {
		f      api.SecurityRuleTestFinding
		window time.Duration
		pid    *uuid.UUID
	}
	var fs []*found
	open := map[string]*found{}
	at, id := from, int64(0)
	for out.SignalsRead < ruleTestSignals {
		gs, err := s.sigStore.Recorded(ctx, sc.eid, classes, at, id, until, 5000)
		if err != nil {
			return out, internalError(err)
		}
		for _, g := range gs {
			out.SignalsRead++
			hits, err := engine.Observe(ctx, env, g, false)
			if err != nil {
				return out, internalError(err)
			}
			for _, h := range hits {
				out.Hits++
				k := h.GroupKey
				if f := open[k]; f != nil && h.At.Sub(f.f.LastAt) <= f.window {
					f.f.LastAt, f.f.Count = h.At, max(f.f.Count, h.Count)
					for _, sid := range h.Signals {
						if len(f.f.Signals) < 100 && !slices.Contains(f.f.Signals, sid) {
							f.f.Signals = append(f.f.Signals, sid)
						}
					}
					continue
				}
				f := &found{f: api.SecurityRuleTestFinding{Group: k, FirstAt: h.At, LastAt: h.At, Count: h.Count, Threshold: h.Threshold,
					Summary: h.Summary, Signals: slices.Clone(h.Signals)}, window: h.Window, pid: h.PrincipalID}
				if f.f.Summary == nil {
					f.f.Summary = map[string]any{}
				}
				if f.f.Signals == nil {
					f.f.Signals = []int64{}
				}
				open[k] = f
				fs = append(fs, f)
			}
		}
		if len(gs) < 5000 {
			break
		}
		last := gs[len(gs)-1]
		at, id = last.RecordedAt, last.ID
	}
	out.Truncated = out.SignalsRead >= ruleTestSignals
	slices.Reverse(fs)
	if len(fs) > ruleTestFindings {
		fs = fs[:ruleTestFindings]
	}
	var ps []uuid.UUID
	for _, f := range fs {
		if f.pid != nil {
			ps = append(ps, *f.pid)
		}
	}
	logins, kinds := map[uuid.UUID]string{}, map[uuid.UUID]string{}
	if len(ps) > 0 {
		pr, err := q(ctx).SignalPrincipals(ctx, ps)
		if err != nil {
			return out, internalError(err)
		}
		for _, p := range pr {
			logins[p.ID], kinds[p.ID] = p.Login, p.Kind
		}
	}
	for _, f := range fs {
		if f.pid != nil {
			f.f.Actor, f.f.ActorKind = logins[*f.pid], kinds[*f.pid]
		}
		out.Findings = append(out.Findings, f.f)
	}
	stateFrom(ctx).detail = map[string]any{"rule": rule.ID, "days": days, "signals": out.SignalsRead, "hits": out.Hits}
	return out, nil
}

// trialEnv is the detector's view, but with the tried rule's settings.
type trialEnv struct {
	*detector
	rule string
	set  detect.Settings
}

func (e *trialEnv) Settings(eid uuid.UUID, rule string) detect.Settings {
	if rule == e.rule {
		s := e.set
		s.Exclusions = e.detector.Settings(eid, rule).Exclusions
		return s
	}
	return e.detector.Settings(eid, rule)
}

func optMode(m api.SecurityRuleMode) *api.SecurityRuleMode {
	if m == "" {
		return nil
	}
	return &m
}

func optStrings(v []string) *[]string {
	if v == nil {
		return nil
	}
	return &v
}

// --- enterprise ---

func (s *Server) ListEnterpriseSecurityRules(ctx context.Context, req api.ListEnterpriseSecurityRulesRequestObject) (api.ListEnterpriseSecurityRulesResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rules, err := s.scopeRules(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := api.ListEnterpriseSecurityRules200JSONResponse{Items: []api.SecurityRule{}}
	for i := range rules {
		out.Items = append(out.Items, rules[i].view())
	}
	return out, nil
}

func (s *Server) GetEnterpriseSecurityRule(ctx context.Context, req api.GetEnterpriseSecurityRuleRequestObject) (api.GetEnterpriseSecurityRuleResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := s.findRule(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseSecurityRule200JSONResponse(r.view()), nil
}

func (s *Server) CreateEnterpriseSecurityRule(ctx context.Context, req api.CreateEnterpriseSecurityRuleRequestObject) (api.CreateEnterpriseSecurityRuleResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	d, err := ruleDefinition(req.Body.Definition)
	if err != nil {
		return nil, internalError(err)
	}
	r, err := s.createRule(ctx, sc, req.Body.Id, d, optMode(req.Body.Mode), optStrings(req.Body.Exclusions))
	if err != nil {
		return nil, err
	}
	return api.CreateEnterpriseSecurityRule201JSONResponse(r.view()), nil
}

func (s *Server) UpdateEnterpriseSecurityRule(ctx context.Context, req api.UpdateEnterpriseSecurityRuleRequestObject) (api.UpdateEnterpriseSecurityRuleResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := s.updateRule(ctx, sc, "", req.RuleId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateEnterpriseSecurityRule200JSONResponse(r.view()), nil
}

func (s *Server) DeleteEnterpriseSecurityRule(ctx context.Context, req api.DeleteEnterpriseSecurityRuleRequestObject) (api.DeleteEnterpriseSecurityRuleResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := s.deleteRule(ctx, sc, "", req.RuleId); err != nil {
		return nil, err
	}
	return api.DeleteEnterpriseSecurityRule204Response{}, nil
}

func (s *Server) TestEnterpriseSecurityRule(ctx context.Context, req api.TestEnterpriseSecurityRuleRequestObject) (api.TestEnterpriseSecurityRuleResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.testRule(ctx, sc, req.Body)
	if err != nil {
		return nil, err
	}
	return api.TestEnterpriseSecurityRule200JSONResponse(out), nil
}

func (s *Server) ExportEnterpriseSecurityRuleSigma(ctx context.Context, req api.ExportEnterpriseSecurityRuleSigmaRequestObject) (api.ExportEnterpriseSecurityRuleSigmaResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.exportSigma(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	return api.ExportEnterpriseSecurityRuleSigma200JSONResponse(out), nil
}

func (s *Server) ImportEnterpriseSecurityRuleSigma(ctx context.Context, req api.ImportEnterpriseSecurityRuleSigmaRequestObject) (api.ImportEnterpriseSecurityRuleSigmaResponseObject, error) {
	sc, err := s.enterpriseRuleScope(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := s.importSigma(ctx, sc, req.Body)
	if err != nil {
		return nil, err
	}
	return api.ImportEnterpriseSecurityRuleSigma201JSONResponse(r.view()), nil
}

// --- org ---

func (s *Server) ListOrgSecurityRules(ctx context.Context, req api.ListOrgSecurityRulesRequestObject) (api.ListOrgSecurityRulesResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rules, err := s.scopeRules(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := api.ListOrgSecurityRules200JSONResponse{Items: []api.SecurityRule{}}
	for i := range rules {
		out.Items = append(out.Items, rules[i].view())
	}
	return out, nil
}

func (s *Server) GetOrgSecurityRule(ctx context.Context, req api.GetOrgSecurityRuleRequestObject) (api.GetOrgSecurityRuleResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := s.findRule(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	return api.GetOrgSecurityRule200JSONResponse(r.view()), nil
}

func (s *Server) CreateOrgSecurityRule(ctx context.Context, req api.CreateOrgSecurityRuleRequestObject) (api.CreateOrgSecurityRuleResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	d, err := ruleDefinition(req.Body.Definition)
	if err != nil {
		return nil, internalError(err)
	}
	r, err := s.createRule(ctx, sc, req.Body.Id, d, optMode(req.Body.Mode), optStrings(req.Body.Exclusions))
	if err != nil {
		return nil, err
	}
	return api.CreateOrgSecurityRule201JSONResponse(r.view()), nil
}

func (s *Server) UpdateOrgSecurityRule(ctx context.Context, req api.UpdateOrgSecurityRuleRequestObject) (api.UpdateOrgSecurityRuleResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := s.updateRule(ctx, sc, req.Org, req.RuleId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateOrgSecurityRule200JSONResponse(r.view()), nil
}

func (s *Server) DeleteOrgSecurityRule(ctx context.Context, req api.DeleteOrgSecurityRuleRequestObject) (api.DeleteOrgSecurityRuleResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteRule(ctx, sc, req.Org, req.RuleId); err != nil {
		return nil, err
	}
	return api.DeleteOrgSecurityRule204Response{}, nil
}

func (s *Server) TestOrgSecurityRule(ctx context.Context, req api.TestOrgSecurityRuleRequestObject) (api.TestOrgSecurityRuleResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.testRule(ctx, sc, req.Body)
	if err != nil {
		return nil, err
	}
	return api.TestOrgSecurityRule200JSONResponse(out), nil
}

func (s *Server) ExportOrgSecurityRuleSigma(ctx context.Context, req api.ExportOrgSecurityRuleSigmaRequestObject) (api.ExportOrgSecurityRuleSigmaResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.exportSigma(ctx, sc, req.RuleId)
	if err != nil {
		return nil, err
	}
	return api.ExportOrgSecurityRuleSigma200JSONResponse(out), nil
}

func (s *Server) ImportOrgSecurityRuleSigma(ctx context.Context, req api.ImportOrgSecurityRuleSigmaRequestObject) (api.ImportOrgSecurityRuleSigmaResponseObject, error) {
	sc, err := s.orgRuleScope(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := s.importSigma(ctx, sc, req.Body)
	if err != nil {
		return nil, err
	}
	return api.ImportOrgSecurityRuleSigma201JSONResponse(r.view()), nil
}
