package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Security signals, slice 2 (docs/design/security-signals.md §2.3, §3):
// the API's refusals (api.refused), where each credential is used from
// (credential.use and its sightings), and the network, country and city of
// every signal's address, as each enterprise's geo setting allows.

// --- settings ---

// sigSetting is an enterprise's signal settings.
type sigSetting struct {
	geo           geoip.Level
	orgAddresses  bool
	retentionDays int
}

// sigSettings is every enterprise's, read at most once a minute
// (updateEnterpriseSignalSettings drops this process's copy).
type sigSettings struct {
	mu  sync.Mutex
	at  time.Time
	all map[uuid.UUID]sigSetting
}

func (c *sigSettings) get(ctx context.Context, s *Server, eid uuid.UUID) sigSetting {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.all == nil || time.Since(c.at) > time.Minute {
		rows, err := s.store.Queries().SignalSettings(context.WithoutCancel(ctx))
		if err != nil {
			slog.WarnContext(ctx, "signals: settings", "err", err)
		} else {
			all := make(map[uuid.UUID]sigSetting, len(rows))
			for _, r := range rows {
				all[r.EnterpriseID] = sigSetting{geo: geoip.Level(r.Geo), orgAddresses: r.OrgAddresses, retentionDays: int(r.RetentionDays)}
			}
			c.all, c.at = all, time.Now()
		}
	}
	if st, ok := c.all[eid]; ok {
		return st
	}
	return sigSetting{geo: geoip.GeoOff, orgAddresses: true, retentionDays: 90}
}

func (c *sigSettings) drop() {
	c.mu.Lock()
	c.all = nil
	c.mu.Unlock()
}

// enrich adds the network, and the place as the enterprise allows, to g.
// With geo off, country and city are never resolved, let alone stored.
func (s *Server) enrich(ctx context.Context, g *signals.Signal) {
	if s.geo == nil || g.SourceIP == "" {
		return
	}
	info := s.geo.Lookup(g.SourceIP, s.sigSettings.get(ctx, s, g.EnterpriseID).geo)
	g.ASN, g.Country, g.City = info.ASN, info.Country, info.City
	if info.ASNName != "" || len(info.Tags) > 0 || info.HasLoc {
		if g.Detail == nil {
			g.Detail = map[string]any{}
		}
		if info.ASNName != "" {
			g.Detail["asn_name"] = info.ASNName
		}
		if len(info.Tags) > 0 {
			g.Detail["network_tags"] = info.Tags
		}
		if info.HasLoc {
			g.Detail["lat"], g.Detail["lon"] = info.Lat, info.Lon
		}
	}
}

// RecordSignal is recordSignal, for what records signals outside the API
// (internal/login's break-glass sign-ins).
func (s *Server) RecordSignal(ctx context.Context, g signals.Signal) { s.recordSignal(ctx, g) }

// recordSignal enriches g and queues it.
func (s *Server) recordSignal(ctx context.Context, g signals.Signal) {
	if s.signals == nil || g.EnterpriseID == uuid.Nil {
		return
	}
	s.enrich(ctx, &g)
	s.signals.Record(g)
}

// sigOrgs caches org logins' enterprises for refusals, a minute each, so
// a flood of anonymous probes costs a lookup a minute an org, not one each.
type sigOrgs struct {
	mu  sync.Mutex
	all map[string]sigOrg
}

type sigOrg struct {
	eid, org uuid.UUID
	ok       bool
	at       time.Time
}

func (c *sigOrgs) get(ctx context.Context, s *Server, login string) (uuid.UUID, uuid.UUID, bool) {
	key := strings.ToLower(login)
	now := time.Now()
	c.mu.Lock()
	o, hit := c.all[key]
	c.mu.Unlock()
	if hit && now.Sub(o.at) < time.Minute {
		return o.eid, o.org, o.ok
	}
	rows, err := s.store.Queries().SignalOrg(context.WithoutCancel(ctx), login)
	if err != nil {
		slog.WarnContext(ctx, "signals: an org's enterprise", "err", err)
		return uuid.Nil, uuid.Nil, false
	}
	o = sigOrg{at: now}
	if len(rows) > 0 {
		o.eid, o.org, o.ok = rows[0].EnterpriseID, rows[0].OrgID, true
	}
	c.mu.Lock()
	if c.all == nil || len(c.all) > 10_000 {
		c.all = map[string]sigOrg{}
	}
	c.all[key] = o
	c.mu.Unlock()
	return o.eid, o.org, o.ok
}

// SetGeo sets the resolver, for tests: before the server serves.
func (s *Server) SetGeo(g *geoip.Resolver) { s.geo = g }

// --- refusals ---

// refusalMark is how authorize tells refusals that it let the request
// through: a 404 after that is the handler's (no such issue), not a
// refusal; a 404 before it is a repo or org the caller can't see.
type refusalMark struct{ passed bool }

type refusalKeyT struct{}

var refusalKey refusalKeyT

func passedAuthorize(ctx context.Context) {
	if m, ok := ctx.Value(refusalKey).(*refusalMark); ok {
		m.passed = true
	}
}

// authorized says whether authorize let ctx's request through: the API's
// requests, whose credential bearerAuth or sessionAuth has sighted, and
// authorize the org's.
func authorized(ctx context.Context) bool {
	m, ok := ctx.Value(refusalKey).(*refusalMark)
	return ok && m.passed
}

// refusals records the API's refusals as api.refused signals: 401s, 403s
// and 429s from anywhere below it (authorize, agentPolicy, the handlers),
// authorize's 404s for what the caller can't see, and the 404s for a user
// the path names (/users/{login}), which is what enumerating people gets.
// It runs outside authorize, which has no record of what it refused.
func (s *Server) refusals(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	meta := specmeta.ByHandler[operationID]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		mark := &refusalMark{}
		resp, err := f(context.WithValue(ctx, refusalKey, mark), w, r, req)
		var p *Problem
		if err == nil || s.signals == nil || !errors.As(err, &p) {
			return resp, err
		}
		switch {
		case p.Status == http.StatusUnauthorized, p.Status == http.StatusForbidden, p.Status == http.StatusTooManyRequests:
		case p.Status == http.StatusNotFound && !mark.passed:
		case p.Status == http.StatusNotFound && userPath(r):
		default:
			return resp, err
		}
		if rp := s.refused(ctx, r, meta.ID, p); rp != nil {
			return nil, rp // an in-line rule's (inline_rules.go)
		}
		return resp, err
	}
}

// refused records a refusal of r with p. Whose it is: the caller's
// enterprise, or for an anonymous caller the enterprise of the org the
// path names (a repo's owner); with neither, it isn't recorded. It's the
// in-line rules' problem in p's place when one takes it over a limit.
func (s *Server) refused(ctx context.Context, r *http.Request, op string, p *Problem) *Problem {
	g := signals.Signal{At: s.now(), Class: signals.APIRefused, Outcome: signals.Refused, SourceIP: sourceIP(r),
		UserAgent: r.UserAgent(), Detail: map[string]any{"status": p.Status, "code": p.Code, "method": r.Method}}
	if op != "" {
		g.Detail["operation"] = op
	}
	org := r.PathValue("org")
	if owner, repo := r.PathValue("owner"), r.PathValue("repo"); owner != "" {
		org = owner
		if repo != "" {
			g.Detail["repo"] = owner + "/" + repo
		}
	}
	if org == "" {
		org = orgFromPath(r.URL.Path)
	}
	if org != "" {
		g.Detail["org"] = org
	}
	// What was refused, for enumeration: a repo, else an org, else a user.
	switch repo, _ := g.Detail["repo"].(string); {
	case repo != "":
		g.Detail["target"] = "repo:" + strings.ToLower(repo)
	case org != "":
		g.Detail["target"] = "org:" + strings.ToLower(org)
	case userPath(r):
		g.Detail["user"] = r.PathValue("login")
		g.Detail["target"] = "user:" + strings.ToLower(r.PathValue("login"))
	}
	prin, cred := principalFrom(ctx), credentialFrom(ctx)
	if prin != nil {
		g.EnterpriseID = uuid.MustParse(prin.Enterprise)
		id := uuid.MustParse(prin.ID)
		g.PrincipalID, g.PrincipalKind = &id, prin.Kind
		if prin.OnBehalfOf != "" {
			b := uuid.MustParse(prin.OnBehalfOf)
			g.OnBehalfOf = &b
		}
		if cred != nil {
			cid := uuid.MustParse(cred.ID)
			g.CredentialID = &cid
		}
	}
	if tok, ok := ctx.Value(presentedKey).(string); ok && tok != "" {
		g.Detail["token_sha256_prefix"] = tok
	}
	if org != "" {
		if eid, oid, ok := s.sigOrgs.get(ctx, s, org); ok {
			switch {
			case g.EnterpriseID == uuid.Nil || g.EnterpriseID == eid:
				g.EnterpriseID, g.OrgID = eid, &oid
			default:
				// A caller from another enterprise: the target's owners see
				// that one probed them, not who (that's the caller's
				// enterprise's to see, in its own copy).
				t := g
				t.EnterpriseID, t.OrgID = eid, &oid
				t.PrincipalID, t.OnBehalfOf, t.CredentialID = nil, nil, nil
				t.Detail = maps.Clone(g.Detail)
				t.Detail["foreign"] = true
				s.recordSignal(ctx, t)
			}
		}
	}
	rp := s.recordChecked(ctx, g, true)
	if p.Code == "ip_not_allowed" && prin != nil {
		s.auditRefusedIP(ctx, r, op, g)
	}
	return rp
}

// orgFromPath is the org an API path names before routing (a 401 from
// bearerAuth): /api/v1/repos/<owner>/..., /api/v1/orgs/<org>/....
func orgFromPath(path string) string {
	for _, prefix := range []string{"/api/v1/", "/api/ui/"} {
		rest, ok := strings.CutPrefix(path, prefix)
		if !ok {
			continue
		}
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) >= 2 && (parts[0] == "repos" || parts[0] == "orgs") {
			return parts[1]
		}
	}
	return ""
}

// userPath says whether r's path is a user's: /api/v1/users/{login}...
func userPath(r *http.Request) bool {
	if r.PathValue("login") == "" {
		return false
	}
	for _, prefix := range []string{"/api/v1/users/", "/api/ui/users/"} {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return true
		}
	}
	return false
}

type presentedKeyT struct{}

// presentedKey holds the first 8 hex characters of the SHA-256 of a bearer
// token that didn't authenticate: enough to group probes with one stolen
// token, too little to reverse (§2.3).
var presentedKey presentedKeyT

func tokenPrefix(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:4])
}

// refusedUnauthenticated records bearerAuth's 401, and is the in-line
// rules' problem in its place, if any.
func (s *Server) refusedUnauthenticated(r *http.Request, tok string, p *Problem) *Problem {
	if s.signals == nil {
		return nil
	}
	ctx := r.Context()
	if tok != "" {
		ctx = context.WithValue(ctx, presentedKey, tokenPrefix(tok))
	}
	return s.refused(ctx, r, "", p)
}

// refusedRateLimited records a 429, once a minute a caller and class: a
// flood is one signal a minute, with the audit log's hourly count beside it.
func (s *Server) refusedRateLimited(r *http.Request, class ratelimit.Class, id string, auth *authResult, p *Problem) {
	if s.signals == nil {
		return
	}
	if first, _ := s.minutely.first(string(class)+":"+id, s.now()); !first {
		return
	}
	ctx := r.Context()
	if auth != nil && auth.p != nil {
		ctx = context.WithValue(ctx, principalKey, auth.p)
		if auth.c != nil {
			ctx = context.WithValue(ctx, credentialKey, auth.c)
		}
	}
	_ = s.refused(ctx, r, "", p) // a 429 already
}

// auditRefusedIP puts a principal's first IP-allowlist refusal in an hour
// in its enterprise's audit log (§2.3), apart from the request.
func (s *Server) auditRefusedIP(ctx context.Context, r *http.Request, op string, g signals.Signal) {
	first, before := s.onceAnHour(ctx, "refused-ip", g.PrincipalID.String())
	if !first {
		return
	}
	arg := db.AuditRefusedIPParams{Principal: *g.PrincipalID, Credential: g.CredentialID, Org: g.OrgID, Op: op, Refused: before,
		Ip: g.SourceIP, UserAgent: r.UserAgent(), At: s.now()}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.store.Queries().AuditRefusedIP(ctx, arg); err != nil {
			slog.WarnContext(ctx, "signals: audit an IP refusal", "err", err)
		}
	}()
}

// onceAnHour says whether this is key's first time in an hour, shared by
// every replica through the rate limiter's Valkey when there is one, and
// how many times the hour before had.
//
// This process's own gate is asked first, so a key it has seen this hour
// costs no round trip.
func (s *Server) onceAnHour(ctx context.Context, kind, key string) (bool, int64) {
	first, before := s.hourly.first(kind+":"+key, s.now())
	if !first || s.limiter == nil {
		return first, before
	}
	return s.limiter.Refused(ctx, ratelimit.Class(kind), key)
}

// gate says whether a key is new in its window, for one process.
type gate struct {
	window time.Duration
	mu     sync.Mutex
	seen   map[string]time.Time
}

func (h *gate) first(key string, now time.Time) (bool, int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil || len(h.seen) > 100_000 {
		h.seen = map[string]time.Time{}
	}
	if at, ok := h.seen[key]; ok && now.Sub(at) < h.window {
		return false, 0
	}
	h.seen[key] = now
	return true, 0
}

// --- sightings ---

// sight records where c was used from, as credential.use, when that place
// (network, ASN, user-agent family) is new for it or an hour has passed
// since it was last written (§3.1). The signals database keeps the
// sightings from these.
func (s *Server) sight(r *http.Request, p *Principal, c *Credential) {
	s.sightFrom(r.Context(), sourceIP(r), r.UserAgent(), p, c)
}

// sightFrom is sight for a use from ip with user agent userAgent: also for
// the downloads that authenticate on their own (LFS, the registries).
func (s *Server) sightFrom(ctx context.Context, ip, userAgent string, p *Principal, c *Credential) {
	// An outside agent's place is its issuer and workspace, which its
	// auth.grant signals record (wag.md §4): its calls come from the
	// platform's own addresses, so a network says nothing of it, and its
	// tokens last 15 minutes, too short for a sighting to mean anything.
	if s.signals == nil || p == nil || c == nil || c.Kind == "wag" {
		return
	}
	network := geoip.Network(ip)
	if network == "" {
		return
	}
	eid := uuid.MustParse(p.Enterprise)
	ua := geoip.UAFamily(userAgent)
	// The key needs the network's ASN, never the place: no settings read.
	info := s.geo.Lookup(ip, geoip.GeoOff)
	key := c.ID + "|" + network + "|" + ua
	if info.ASN != 0 {
		key += "|" + itoa64(info.ASN)
	}
	// A dormant credential's first use is always written: it's what
	// dormant-credential matches, and the use moves last_used_at on.
	if first, _ := s.onceAnHour(ctx, "sight", key); !first && c.DormantDays == 0 {
		return
	}
	pid, cid := uuid.MustParse(p.ID), uuid.MustParse(c.ID)
	g := signals.Signal{At: s.now(), EnterpriseID: eid, Class: signals.CredentialUse, Outcome: signals.Allowed, PrincipalID: &pid,
		PrincipalKind: p.Kind, CredentialID: &cid, SourceIP: ip, UserAgent: userAgent,
		Detail: map[string]any{"network": network, "ua_family": ua, "credential_kind": c.Kind}}
	if c.DormantDays > 0 {
		g.Detail["dormant_days"] = c.DormantDays
	}
	if p.OnBehalfOf != "" {
		b := uuid.MustParse(p.OnBehalfOf)
		g.OnBehalfOf = &b
	}
	s.recordSignal(ctx, g)
}

// sightOrg records that c was used on org's resources from where r came
// from (§7.2): an org sighting, for the org's owners, once an hour per
// place and org. sight has written the enterprise's sighting already; this
// one is never a signal, so nothing counts the use twice. The sighting is
// the org's enterprise's: eid, or else the enterprise of the org named
// login.
func (s *Server) sightOrg(r *http.Request, p *Principal, c *Credential, org, eid uuid.UUID, login string) {
	if r == nil {
		return
	}
	s.sightOrgFrom(r.Context(), sourceIP(r), r.UserAgent(), p, c, org, eid, login)
}

// sightOrgFrom is sightOrg for a use from ip with user agent ua: also
// for the downloads and git that don't pass through authorize.
func (s *Server) sightOrgFrom(ctx context.Context, ip, userAgent string, p *Principal, c *Credential, org, eid uuid.UUID, login string) {
	// An impersonating admin's session isn't the person's credential, and
	// an outside agent has no place (see sight).
	if s.signals == nil || p == nil || c == nil || c.Kind == "wag" || p.Impersonation != nil || org == uuid.Nil {
		return
	}
	network := geoip.Network(ip)
	if network == "" {
		return
	}
	ua := geoip.UAFamily(userAgent)
	info := s.geo.Lookup(ip, geoip.GeoOff)
	key := org.String() + "|" + c.ID + "|" + network + "|" + ua
	if info.ASN != 0 {
		key += "|" + itoa64(info.ASN)
	}
	if first, _ := s.onceAnHour(ctx, "sight_org", key); !first {
		return
	}
	if eid == uuid.Nil {
		e, o, ok := s.sigOrgs.get(ctx, s, login)
		if !ok || o != org {
			return
		}
		eid = e
	}
	pid, cid := uuid.MustParse(p.ID), uuid.MustParse(c.ID)
	s.recordSignal(ctx, signals.Signal{At: s.now(), EnterpriseID: eid, OrgID: &org,
		Class: signals.OrgSighting, PrincipalID: &pid, PrincipalKind: p.Kind, CredentialID: &cid, SourceIP: ip,
		Detail: map[string]any{"network": network, "ua_family": ua}})
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for ; n > 0; n /= 10 {
		i--
		b[i] = byte('0' + n%10)
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
