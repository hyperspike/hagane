package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The detector (security-signals.md §4.2): one replica at a time reads
// every signal as it's recorded, through the rule engine, and raises what
// crosses a rule as a finding, with the rule's response when it enforces.
// Its counts are in its memory: on taking over it reads the last day's
// signals again to rebuild them, raising nothing for those it had read.

const (
	detectCursor = "signals.detect"
	// detectLag: a signal is read once it's this old by the database's
	// clock, so a batch committing meanwhile isn't passed over.
	detectLag = 5 * time.Second
	// detectReplay is how far back the counts are rebuilt from: the
	// longest window.
	detectReplay = 24 * time.Hour
	detectBatch  = 1000
)

// RunDetect runs the detector until ctx ends, while this replica holds it.
func (s *Server) RunDetect(ctx context.Context) {
	if s.sigStore == nil {
		return
	}
	for ctx.Err() == nil {
		wait := 5 * time.Second
		led, err := s.leader(ctx, "signals.detect", s.Detect)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("signals: the detector stopped", "err", err)
		} else if !led {
			wait = 15 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// Detect runs the detector until ctx ends or it fails: it reads every
// signal recorded after the stored cursor (none: from now), every second.
func (s *Server) Detect(ctx context.Context) error {
	d := s.newDetector()
	for {
		if _, err := d.step(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// DetectOnce reads what has been recorded since the cursor and raises its
// findings, for tests: lag 0, and the counts rebuilt each time.
func (s *Server) DetectOnce(ctx context.Context) error {
	if s.sigStore == nil {
		return nil
	}
	d := s.newDetector()
	d.lag = 0
	for {
		n, err := d.step(ctx)
		if err != nil || n == 0 {
			return err
		}
	}
}

type detector struct {
	s      *Server
	engine *detect.Engine
	qs     *db.Queries
	lag    time.Duration
	// The cursor: the last signal read.
	at     time.Time
	id     int64
	loaded bool
	swept  time.Time

	mu       sync.Mutex
	settings map[uuid.UUID]map[string]detect.Settings
	exempt   map[uuid.UUID]bool
	read     time.Time // when settings and exempt were read
	// versions are the custom rules' as the engine has them, by id and
	// enterprise, so a changed one's counts start again.
	versions map[string]string
	creds    map[uuid.UUID]cachedCred
}

type cachedCred struct {
	c  detect.Credential
	at time.Time
}

func (s *Server) newDetector() *detector {
	return &detector{s: s, engine: detect.New(detect.Builtins), qs: s.store.Queries(), lag: detectLag,
		creds: map[uuid.UUID]cachedCred{}}
}

// step reads one batch; on the first, it replays the day before the
// cursor. It returns how many signals it read.
func (d *detector) step(ctx context.Context) (int, error) {
	if err := d.refresh(ctx); err != nil {
		return 0, err
	}
	if !d.loaded {
		if err := d.load(ctx); err != nil {
			return 0, err
		}
	}
	gs, err := d.s.sigStore.Stream(ctx, d.at, d.id, d.lag, detectBatch)
	if err != nil {
		return 0, err
	}
	for _, g := range gs {
		hits, err := d.engine.Observe(ctx, d, g, false)
		if err != nil {
			return 0, err
		}
		for _, h := range hits {
			if err := d.raise(ctx, h); err != nil {
				return 0, err
			}
		}
	}
	if len(gs) > 0 {
		last := gs[len(gs)-1]
		d.at, d.id = last.RecordedAt, last.ID
		if err := d.qs.PushSetCursor(ctx, db.PushSetCursorParams{Name: detectCursor,
			Cursor: d.at.Format(time.RFC3339Nano) + "/" + strconv.FormatInt(d.id, 10), At: d.s.now()}); err != nil {
			return 0, err
		}
		metrics.DetectLag(time.Since(last.RecordedAt))
	}
	if now := time.Now(); now.Sub(d.swept) > time.Minute {
		d.engine.Sweep(d.s.now())
		// Agents' runs a day unchanged (the trust boundary's, 00189).
		if _, err := d.s.taint.Sweep(ctx); err != nil {
			slog.WarnContext(ctx, "trust boundary: sweep old runs", "err", err)
		}
		d.swept = now
	}
	return len(gs), nil
}

// load reads the cursor, and the day of signals before it again, to count
// them; the first run starts from now.
func (d *detector) load(ctx context.Context) error {
	cur, err := d.qs.PushCursor(ctx, detectCursor)
	if err != nil {
		return err
	}
	if cur == "" {
		d.at = d.s.now().Add(-d.lag)
	} else {
		at, id, _ := strings.Cut(cur, "/")
		if d.at, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return err
		}
		if d.id, err = strconv.ParseInt(id, 10, 64); err != nil {
			return err
		}
	}
	// The replay: what was read before the cursor, counted, not raised.
	ra, rid := d.at.Add(-detectReplay), int64(0)
	for {
		gs, err := d.s.sigStore.Stream(ctx, ra, rid, 0, detectBatch)
		if err != nil {
			return err
		}
		done := len(gs) < detectBatch
		for _, g := range gs {
			if g.RecordedAt.After(d.at) || (g.RecordedAt.Equal(d.at) && g.ID > d.id) {
				done = true
				break
			}
			if _, err := d.engine.Observe(ctx, d, g, true); err != nil {
				return err
			}
			ra, rid = g.RecordedAt, g.ID
		}
		if done {
			break
		}
	}
	d.loaded = true
	return nil
}

// refresh rereads the enterprises' rule settings and exempt principals,
// once a minute.
func (d *detector) refresh(ctx context.Context) error {
	if time.Since(d.read) < time.Minute && d.settings != nil {
		return nil
	}
	rows, err := d.qs.SecurityRuleSettingsAll(ctx)
	if err != nil {
		return err
	}
	ex, err := d.qs.SecurityExempt(ctx)
	if err != nil {
		return err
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
	customs, err := d.qs.SecurityRulesAll(ctx)
	if err != nil {
		return err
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
	d.engine.SetRules(rules, versions, d.versions)
	d.versions = versions
	d.mu.Lock()
	d.settings, d.exempt, d.read = settings, exempt, time.Now()
	d.mu.Unlock()
	return nil
}

// --- detect.Env ---

func (d *detector) Settings(eid uuid.UUID, rule string) detect.Settings {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.settings[eid][rule]
}

func (d *detector) Exempt(_, p uuid.UUID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.exempt[p]
}

func (d *detector) Credential(ctx context.Context, id uuid.UUID) (detect.Credential, error) {
	d.mu.Lock()
	c, ok := d.creds[id]
	d.mu.Unlock()
	if ok && time.Since(c.at) < 10*time.Minute {
		return c.c, nil
	}
	row, err := d.qs.SecurityCredential(ctx, id)
	if err != nil {
		return detect.Credential{}, err
	}
	c = cachedCred{c: detect.Credential{Found: row.Found, Kind: row.Kind, Job: row.Job, Created: row.CreatedAt}, at: time.Now()}
	d.mu.Lock()
	if len(d.creds) > 100_000 {
		d.creds = map[uuid.UUID]cachedCred{}
	}
	d.creds[id] = c
	d.mu.Unlock()
	return c.c, nil
}

func (d *detector) Known(ctx context.Context, eid uuid.UUID, rule, group string, credential uuid.UUID, field, value string,
	before time.Time) (bool, error) {
	known, err := d.qs.SecurityBaseline(ctx, db.SecurityBaselineParams{EnterpriseID: eid, Rule: rule, GroupKey: group, Value: value})
	if err != nil || known {
		return known, err
	}
	if field == detect.FieldWorkspace {
		// An outside agent's (or issuer's) first grant is no new
		// workspace: there's nothing yet to compare it with.
		var p *uuid.UUID
		issuer, isIssuer := strings.CutPrefix(group, "issuer:")
		if !isIssuer {
			issuer = ""
		}
		if id, ok := strings.CutPrefix(group, "principal:"); ok {
			u, err := uuid.Parse(id)
			if err != nil {
				return false, nil
			}
			p = &u
		} else if !isIssuer {
			return false, nil
		}
		prior, seen, err := d.s.sigStore.GrantSeen(ctx, eid, p, issuer, value, before)
		return !prior || seen, err
	}
	if field != detect.FieldASN {
		return false, nil
	}
	var asn int64
	network := value
	if n, ok := strings.CutPrefix(value, "AS"); ok {
		if asn, err = strconv.ParseInt(n, 10, 64); err != nil {
			return false, nil
		}
		network = ""
	}
	return d.s.sigStore.SeenBefore(ctx, eid, credential, asn, network, before)
}

// --- raising ---

// raise makes h a finding, or adds to the open one; a new one is told to
// the engine (for sequences that start with a finding) and, when its rule
// enforces, responded to.
func (d *detector) raise(ctx context.Context, h detect.Hit) error {
	summary, err := json.Marshal(h.Summary)
	if err != nil {
		return err
	}
	signalIDs := h.Signals
	if signalIDs == nil {
		signalIDs = []int64{}
	}
	row, err := d.qs.RaiseFinding(ctx, db.RaiseFindingParams{EnterpriseID: h.EnterpriseID, OrgID: h.OrgID, Rule: h.Rule.ID,
		Severity: h.Rule.Severity, GroupKey: h.GroupKey, Mode: string(h.Mode), PrincipalID: h.PrincipalID, CredentialID: h.CredentialID,
		Run: h.Run, SourceIp: h.SourceIP, Win: pgtype.Interval{Microseconds: h.Window.Microseconds(), Valid: true}, At: h.At,
		Count: int64(h.Count), Signals: signalIDs, Summary: summary})
	if err != nil {
		return err
	}
	if !row.Raised || row.ID == uuid.Nil {
		return nil
	}
	metrics.FindingRaised(h.Rule.ID, h.Rule.Severity)
	if h.PrincipalID != nil {
		d.engine.Finding(h.EnterpriseID, *h.PrincipalID, h.Rule.Severity, h.At)
	}
	if h.Mode != detect.Enforce {
		return nil
	}
	return d.respond(ctx, row.ID, h)
}

// respond applies an enforcing rule's response to finding fid.
func (d *detector) respond(ctx context.Context, fid uuid.UUID, h detect.Hit) error {
	switch h.Response {
	case detect.FreezeCredential, detect.FreezePrincipal:
		// A credential when the hit has one; gitdb's signals don't, and
		// for a rule counting by principal the principal is frozen.
		target, key := "principal", (*uuid.UUID)(nil)
		if h.Response == detect.FreezeCredential {
			switch {
			case h.CredentialID != nil:
				target, key = "credential", h.CredentialID
			case !strings.HasPrefix(h.GroupKey, "principal:"):
				return nil
			}
		}
		done, err := d.qs.FindingFreeze(ctx, db.FindingFreezeParams{ID: fid, Target: target, Key: key, At: d.s.now()})
		if err != nil {
			return err
		}
		if done != "" {
			metrics.Frozen()
			slog.Info("signals: froze", "rule", h.Rule.ID, "finding", fid, "what", done)
		}
	case detect.StepUp:
		done, err := d.qs.FindingStepUp(ctx, db.FindingStepUpParams{ID: fid, At: d.s.now()})
		if err != nil {
			return err
		}
		if done != "" {
			slog.Info("signals: asked for step-up", "rule", h.Rule.ID, "finding", fid, "what", done)
		}
	case detect.Throttle:
		if d.s.limiter == nil {
			return nil
		}
		id := ""
		switch {
		case strings.HasPrefix(h.GroupKey, "address:"):
			id = "ip:" + strings.TrimPrefix(h.GroupKey, "address:")
		case strings.HasPrefix(h.GroupKey, "issuer:"):
			// The token endpoint spends its budget by issuer as wag:<iss>.
			id = "wag:" + strings.TrimPrefix(h.GroupKey, "issuer:")
		case h.PrincipalID != nil:
			id = h.PrincipalID.String()
		default:
			return nil
		}
		d.s.limiter.Throttle(ctx, id, h.Window)
		return d.qs.FindingResponse(ctx, db.FindingResponseParams{ID: fid, Response: "throttled"})
	}
	return nil
}

// signalsFrom is a finding's evidence: its signal ids and summary.
func signalsFrom(evidence []byte) ([]int64, map[string]any) {
	var e struct {
		Signals []int64        `json:"signals"`
		Summary map[string]any `json:"summary"`
	}
	_ = json.Unmarshal(evidence, &e)
	if e.Signals == nil {
		e.Signals = []int64{}
	}
	if e.Summary == nil {
		e.Summary = map[string]any{}
	}
	return e.Signals, e.Summary
}

var _ detect.Env = (*detector)(nil)
