package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// In-line rules (security-signals.md §4.2): the rules that can be
// checked in the request (detect.Rule.InLine), and enforce for some
// enterprise, count each request's signal before it's answered, in
// Valkey's counters (or this process's, without Valkey). One that
// crosses a limit refuses the request: 429 security_throttled for a
// throttle, else 403 security_refused; the window's first crossing raises
// the finding and responds (a freeze, a throttle) apart from the request.
// The detector still reads every signal, and adds to that finding rather
// than raising another.
//
// Where they're checked: downloads Hagane serves (archives, release
// files, LFS), the API's refusals (api.refused), and reads over git, as
// gitdb asks the AuthzProvider (GitRead).
//
// Without its counts (Valkey failing), a request an enforcing rule would
// count is refused with 503 security_rules_unavailable, as the trust
// boundary does; a refusal goes on refused, as it was, with
// hagane_cache_errors_total{use="inline_rules"}, and the detector reads
// its signal.

// ruleSet is every rule the detector and in-line rules read: the
// built-ins and the enterprises' own, with their settings.
type ruleSet struct {
	rules []detect.Rule
	// versions are the custom rules' by id and enterprise, so a changed
	// one's counts start again.
	versions map[string]string
	settings map[uuid.UUID]map[string]detect.Settings
	exempt   map[uuid.UUID]bool
}

// loadRules reads the rules, their settings and the exempt principals.
func loadRules(ctx context.Context, qs *db.Queries) (ruleSet, error) {
	rows, err := qs.SecurityRuleSettingsAll(ctx)
	if err != nil {
		return ruleSet{}, err
	}
	ex, err := qs.SecurityExempt(ctx)
	if err != nil {
		return ruleSet{}, err
	}
	settings := map[uuid.UUID]map[string]detect.Settings{}
	for _, r := range rows {
		set := detect.Settings{Mode: detect.Mode(r.Mode), Exclusions: map[uuid.UUID]bool{}}
		for _, t := range r.Thresholds {
			set.Thresholds = append(set.Thresholds, int(t))
		}
		for _, p := range r.Exclusions {
			set.Exclusions[p] = true
		}
		if settings[r.EnterpriseID] == nil {
			settings[r.EnterpriseID] = map[string]detect.Settings{}
		}
		settings[r.EnterpriseID][r.RuleID] = set
	}
	exempt := map[uuid.UUID]bool{}
	for _, e := range ex {
		exempt[e.PrincipalID] = true
	}
	// Custom rules (00182): compiled as the API checked them, each read
	// only for its enterprise (and org), with its own mode and exclusions.
	customs, err := qs.SecurityRulesAll(ctx)
	if err != nil {
		return ruleSet{}, err
	}
	rules := slices.Clone(detect.Builtins)
	versions := map[string]string{}
	for _, c := range customs {
		var def detect.Definition
		if err := json.Unmarshal(c.Definition, &def); err != nil {
			slog.Warn("detect: a custom rule doesn't read", "rule", c.ID, "enterprise", c.EnterpriseID, "err", err)
			continue
		}
		var oid *uuid.UUID
		if c.OrgID != uuid.Nil {
			o := c.OrgID
			oid = &o
		}
		r, err := detect.Compile(c.ID, def, c.EnterpriseID, oid)
		if err != nil {
			slog.Warn("detect: a custom rule doesn't compile", "rule", c.ID, "enterprise", c.EnterpriseID, "err", err)
			continue
		}
		rules = append(rules, r)
		versions[c.ID] += c.EnterpriseID.String() + "@" + c.UpdatedAt.String() + ";"
		set := detect.Settings{Mode: detect.Mode(c.Mode), Exclusions: map[uuid.UUID]bool{}}
		for _, p := range c.Exclusions {
			set.Exclusions[p] = true
		}
		if settings[c.EnterpriseID] == nil {
			settings[c.EnterpriseID] = map[string]detect.Settings{}
		}
		settings[c.EnterpriseID][c.ID] = set
	}
	return ruleSet{rules: rules, versions: versions, settings: settings, exempt: exempt}, nil
}

// inlineSet is the in-line rules as last read: never changed once made.
type inlineSet struct {
	rules    []detect.Rule // in-line, enforcing for some enterprise
	settings map[uuid.UUID]map[string]detect.Settings
	exempt   map[uuid.UUID]bool
	classes  map[string]bool // the signal classes they read
}

// inlineRules caches the set a minute at a time; a change of rules
// through this process drops it.
type inlineRules struct {
	mu    sync.Mutex
	at    time.Time
	set   *inlineSet
	creds map[uuid.UUID]cachedCred
	// raising are the findings being raised apart from their requests.
	raising sync.WaitGroup
}

func (ir *inlineRules) get(ctx context.Context, s *Server) *inlineSet {
	ir.mu.Lock()
	defer ir.mu.Unlock()
	if ir.set != nil && time.Since(ir.at) < time.Minute {
		return ir.set
	}
	rs, err := loadRules(context.WithoutCancel(ctx), s.store.Queries())
	if err != nil {
		slog.WarnContext(ctx, "in-line rules: read the rules", "err", err)
		ir.at = time.Now().Add(-50 * time.Second) // again in 10s, with what there was
		return ir.set
	}
	set := &inlineSet{settings: rs.settings, exempt: rs.exempt, classes: map[string]bool{}}
	for _, r := range rs.rules {
		if !r.InLine() || !enforcedSomewhere(&r, rs.settings) {
			continue
		}
		set.rules = append(set.rules, r)
		for _, c := range r.Match.Classes {
			set.classes[c] = true
		}
	}
	ir.set, ir.at = set, time.Now()
	return set
}

// enforcedSomewhere says whether r enforces for an enterprise: a custom
// rule for its own, a built-in for any that set it to.
func enforcedSomewhere(r *detect.Rule, settings map[uuid.UUID]map[string]detect.Settings) bool {
	if r.Enterprise != uuid.Nil {
		return r.ModeOf(settings[r.Enterprise][r.ID]) == detect.Enforce
	}
	for _, sets := range settings {
		if r.ModeOf(sets[r.ID]) == detect.Enforce {
			return true
		}
	}
	return false
}

// forgetInLine drops this process's copy of the rules, now and once the
// request's transaction commits.
func (s *Server) forgetInLine(ctx context.Context) {
	drop := func() {
		s.inline.mu.Lock()
		s.inline.set = nil
		s.inline.mu.Unlock()
	}
	drop()
	afterCommit(ctx, drop)
}

// SetInLineCounter sets where in-line rules count, for tests: before the
// server serves.
func (s *Server) SetInLineCounter(c detect.Counter) { s.counter = c }

// FlushInLine waits for the findings in-line rules are raising, for tests.
func (s *Server) FlushInLine() { s.inline.raising.Wait() }

// inlineEnv is detect.Env over a set.
type inlineEnv struct {
	s   *Server
	set *inlineSet
}

func (e inlineEnv) Settings(eid uuid.UUID, rule string) detect.Settings { return e.set.settings[eid][rule] }
func (e inlineEnv) Exempt(_, p uuid.UUID) bool                         { return e.set.exempt[p] }

func (e inlineEnv) Credential(ctx context.Context, id uuid.UUID) (detect.Credential, error) {
	ir := &e.s.inline
	ir.mu.Lock()
	c, ok := ir.creds[id]
	ir.mu.Unlock()
	if ok && time.Since(c.at) < 10*time.Minute {
		return c.c, nil
	}
	row, err := e.s.store.Queries().SecurityCredential(context.WithoutCancel(ctx), id)
	if err != nil {
		return detect.Credential{}, err
	}
	c = cachedCred{c: detect.Credential{Found: row.Found, Kind: row.Kind, Job: row.Job, Created: row.CreatedAt}, at: time.Now()}
	ir.mu.Lock()
	if ir.creds == nil || len(ir.creds) > 100_000 {
		ir.creds = map[uuid.UUID]cachedCred{}
	}
	ir.creds[id] = c
	ir.mu.Unlock()
	return c.c, nil
}

// Known isn't asked: no first_seen rule runs in-line.
func (inlineEnv) Known(context.Context, uuid.UUID, string, string, uuid.UUID, string, string, time.Time) (bool, error) {
	return false, nil
}

// checkInLine counts g, the request's signal, for the in-line rules, and
// is the problem to answer with when one refuses it (nil: none does).
// refused says the request is refused already: then a failure to count
// leaves it as it is.
func (s *Server) checkInLine(ctx context.Context, g signals.Signal, refused bool) *Problem {
	if s.counter == nil || g.EnterpriseID == uuid.Nil {
		return nil
	}
	set := s.inline.get(ctx, s)
	if set == nil || !set.classes[g.Class] {
		return nil
	}
	hits, err := detect.CheckInLine(ctx, inlineEnv{s: s, set: set}, s.counter, set.rules, g)
	if err != nil {
		metrics.CacheError("inline_rules")
		if refused {
			slog.WarnContext(ctx, "in-line rules: unchecked, the request is refused already", "class", g.Class, "err", err)
			return nil
		}
		slog.ErrorContext(ctx, "in-line rules: can't count", "class", g.Class, "err", err)
		metrics.SecurityRefused("security_rules_unavailable")
		return problem(http.StatusServiceUnavailable, "security_rules_unavailable",
			"Hagane can't check this request against its security rules just now; try again.")
	}
	if len(hits) == 0 {
		return nil
	}
	throttle := true
	var worst *detect.InLineHit
	for i := range hits {
		h := &hits[i]
		if h.First {
			s.raiseInLine(h.Hit)
		}
		if h.Response != detect.Throttle {
			throttle = false
		}
		if worst == nil || detect.SeverityRank(h.Rule.Severity) > detect.SeverityRank(worst.Rule.Severity) {
			worst = h
		}
	}
	why := worst.Rule.Name + ": " + strconv.Itoa(worst.Count) + " in " + worst.Window.String() + ", over the limit of " +
		strconv.Itoa(worst.Threshold)
	if throttle {
		metrics.SecurityRefused("security_throttled")
		p := problem(http.StatusTooManyRequests, "security_throttled", "Slowed by a security rule ("+why+"). Wait for Retry-After seconds.")
		p.Header = http.Header{"Retry-After": {strconv.Itoa(int(worst.Window.Seconds()))}}
		return p
	}
	metrics.SecurityRefused("security_refused")
	return problem(http.StatusForbidden, "security_refused", "Refused by a security rule ("+why+"); your security page says more.")
}

// raiseInLine raises an in-line hit's finding, and when it's new responds
// as the detector would, apart from the request: the request may hold a
// row (its credential's) the response writes.
func (s *Server) raiseInLine(h detect.Hit) {
	s.inline.raising.Add(1)
	go func() {
		defer s.inline.raising.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		qs := s.store.Queries()
		summary, _ := json.Marshal(h.Summary)
		sigs := h.Signals
		if sigs == nil {
			sigs = []int64{}
		}
		row, err := qs.RaiseFinding(ctx, db.RaiseFindingParams{EnterpriseID: h.EnterpriseID, OrgID: h.OrgID, Rule: h.Rule.ID,
			Severity: h.Rule.Severity, GroupKey: h.GroupKey, Mode: string(h.Mode), PrincipalID: h.PrincipalID, CredentialID: h.CredentialID,
			Run: h.Run, SourceIp: h.SourceIP, Win: pgtype.Interval{Microseconds: h.Window.Microseconds(), Valid: true}, At: h.At,
			Count: int64(h.Count), Signals: sigs, Summary: summary})
		if err != nil {
			slog.Error("in-line rules: raise the finding", "rule", h.Rule.ID, "err", err)
			return
		}
		if !row.Raised || row.ID == uuid.Nil {
			return // the detector's, or an earlier request's, responded
		}
		metrics.FindingRaised(h.Rule.ID, h.Rule.Severity)
		// Refused, at least: a throttle without rate limits is no more.
		if h.Response == detect.Refuse || (h.Response == detect.Throttle && s.limiter == nil) {
			err = qs.FindingResponse(ctx, db.FindingResponseParams{ID: row.ID, Response: "refused"})
		} else {
			err = (&detector{s: s, qs: qs}).respond(ctx, row.ID, h)
		}
		if err != nil {
			slog.Error("in-line rules: respond", "rule", h.Rule.ID, "finding", row.ID, "err", err)
		}
	}()
}

// recordChecked enriches g, checks it in-line and records it; refused
// says the request is refused already. A download refused in-line is
// recorded as refused, so the detector doesn't count it as made.
func (s *Server) recordChecked(ctx context.Context, g signals.Signal, refused bool) *Problem {
	if s.signals == nil || g.EnterpriseID == uuid.Nil {
		return nil
	}
	s.enrich(ctx, &g)
	p := s.checkInLine(ctx, g, refused)
	if p != nil && !refused {
		g.Outcome = signals.Refused
		if g.Detail == nil {
			g.Detail = map[string]any{}
		}
		g.Detail["refused"] = p.Code
	}
	s.signals.Record(g)
	return p
}

// checkedSignal is signal for a request not yet answered: the in-line
// rules check it first, and what refuses it is the error.
func (s *Server) checkedSignal(ctx context.Context, r *http.Request, class string, repo *repoRow, detail map[string]any) error {
	if s.signals == nil {
		return nil
	}
	g := s.signalOf(ctx, r, class, repo, detail)
	p := s.recordChecked(ctx, g, false)
	// A refused download was still its credential's use.
	s.sightDownload(ctx, class, repo, g)
	if p != nil {
		return p
	}
	return nil
}

// GitRead checks an access to a repo over git against the in-line rules,
// as gitdb asks for the caller's role before a clone, fetch or push
// (authz.InLine): principal and repo are gitdb's ids. It's counted as a
// git.access fetch of the repo, not recorded: gitdb's stream records what
// was done. refuse is why it's refused; an error, that it couldn't be
// checked.
func (s *Server) GitRead(ctx context.Context, principal, repo int64, ip string) (string, error) {
	if s.signals == nil || s.counter == nil || principal == 0 {
		return "", nil
	}
	if set := s.inline.get(ctx, s); set == nil || !set.classes[signals.GitAccess] {
		return "", nil
	}
	m := signalMapper{qs: s.store.Queries(), repos: map[int64]*db.SignalRepoRow{}, principals: map[[2]int64]*db.SignalPrincipalRow{}}
	g, ok, err := m.gitAccess(ctx, GitAccessRecord{At: s.now(), Repo: repo, Principal: principal, Kind: "fetch", Outcome: "ok", ClientIP: ip})
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	s.enrich(ctx, &g)
	p := s.checkInLine(ctx, g, false)
	switch {
	case p == nil:
		return "", nil
	case p.Status == http.StatusServiceUnavailable:
		return "", p
	}
	return p.Detail, nil
}
