package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/hyperspike/hagane/internal/spiffe"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/tracing"
)

// authResult is a secret RateLimit looked up, for authenticate to reuse.
type authResult struct {
	secret string
	p      *Principal
	c      *Credential
}

// RateLimit spends each request's cost from its caller's budget
// (docs/design/token-policy.md), and refuses it with a 429 when it's spent.
// It covers the API, the SPA's, git over HTTPS, LFS, the registry and
// Gitea's API: everything that authenticates a caller. Actions' runners,
// the SPA's files and /mcp itself (whose tools are API calls, counted as
// they're made) aren't limited.
//
// It looks the caller's secret up once, for the handlers to reuse.
func (s *Server) RateLimit(next http.Handler) http.Handler {
	if s.limiter == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch tracing.Kind(r.URL.Path) {
		case "api", "git", "registry":
		default:
			next.ServeHTTP(w, r)
			return
		}
		class, id, auth := s.rateCaller(r)
		if auth != nil {
			r = r.WithContext(context.WithValue(r.Context(), authKey, auth))
		}
		var p *Principal
		if auth != nil {
			p = auth.p
		}
		b, limited := s.limiter.Budget(class)
		if p != nil && id != "" {
			ent := s.rateSettings.get(r.Context(), s)[p.Enterprise]
			if ent.exempt[p.ID] {
				id = "" // the enterprise's owners exempted it
			} else if eb, ok := ent.budgets[class]; ok {
				b, limited = eb, true
			}
		}
		if id == "" || !limited {
			r = r.WithContext(context.WithValue(r.Context(), rateKey, &rateInfo{class: class}))
			next.ServeHTTP(w, r)
			return
		}
		cost := 1
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			cost = ratelimit.WriteCost
		}
		if strings.HasSuffix(r.URL.Path, "/rate_limit") {
			cost = 0 // asking costs nothing, as on GitHub
		}
		res := s.limiter.TakeBudget(r.Context(), class, id, cost, b)
		r = r.WithContext(context.WithValue(r.Context(), rateKey, &rateInfo{class: class, res: res, budget: b, limited: true}))
		h := w.Header()
		h.Set("X-RateLimit-Limit", strconv.Itoa(res.Limit))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		h.Set("X-RateLimit-Used", strconv.Itoa(res.Limit-res.Remaining))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(res.Reset.Unix(), 10))
		if !res.Allowed {
			if p != nil {
				s.auditRefusal(r, class, id, auth)
			}
			h.Set("Retry-After", strconv.Itoa(int(res.RetryAfter.Seconds())+1))
			pr := problem(http.StatusTooManyRequests, "rate_limited",
				"You've made too many requests: wait for Retry-After seconds. GET /api/v1/rate_limit shows your budget.")
			s.refusedRateLimited(r, class, id, auth, pr)
			writeProblem(w, r, pr)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateInfo is the request's take from its budget, for getRateLimit.
type rateInfo struct {
	class   ratelimit.Class // "job" or "none" when it isn't limited
	res     ratelimit.Result
	budget  ratelimit.Budget
	limited bool // false: exempt, or a class without a budget
}

// auditRefusal puts a principal's first refusal in a window in its
// enterprise's audit log, with how many there were in the window before.
// It's written apart from the request, which is answered at once.
func (s *Server) auditRefusal(r *http.Request, class ratelimit.Class, id string, auth *authResult) {
	first, before := s.limiter.Refused(r.Context(), class, id)
	if !first {
		return
	}
	pid, err := uuid.Parse(auth.p.ID)
	if err != nil {
		return
	}
	arg := db.AuditRateLimitedParams{Principal: pid, Class: string(class), Refused: before, Ip: clientIP(r),
		UserAgent: r.UserAgent(), At: s.now()}
	if auth.c != nil {
		if cid, err := uuid.Parse(auth.c.ID); err == nil {
			arg.Credential = &cid
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if err := s.store.Queries().AuditRateLimited(ctx, arg); err != nil {
			slog.WarnContext(ctx, "rate limits: audit", "err", err)
		}
	}()
}

// rateSettings is every enterprise's rate limit settings, read at most
// once a minute. With Valkey, a change is seen sooner: at most once a
// second, a copy compares the settings' version with the one it was read
// at (setEnterpriseRateLimits raises it, and drops this process's copy).
type rateSettings struct {
	mu   sync.Mutex
	at   time.Time
	byID map[string]entRateLimits
	// version is the settings' version when byID was read (hasVersion:
	// there was one), and checked when it was last compared.
	version    int64
	hasVersion bool
	checked    time.Time
}

type entRateLimits struct {
	budgets map[ratelimit.Class]ratelimit.Budget
	exempt  map[string]bool
}

func (rs *rateSettings) get(ctx context.Context, s *Server) map[string]entRateLimits {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.byID != nil && time.Since(rs.at) < time.Minute && rs.current(ctx, s) {
		return rs.byID
	}
	// The version first: a change made while the rows are read is then
	// seen at the next comparison.
	rs.version, rs.hasVersion = s.limiter.SettingsVersion(ctx)
	rs.checked = time.Now()
	rows, err := s.store.Queries().RateLimitSettings(ctx)
	if err != nil {
		slog.WarnContext(ctx, "rate limits: settings", "err", err)
		rs.at = time.Now().Add(-50 * time.Second) // try again in 10s, with what there was
		return rs.byID
	}
	m := make(map[string]entRateLimits, len(rows))
	for _, row := range rows {
		e := entRateLimits{budgets: budgetsFrom(row.Budgets), exempt: map[string]bool{}}
		for _, p := range row.Exempt {
			e.exempt[p.String()] = true
		}
		m[row.EnterpriseID.String()] = e
	}
	rs.byID, rs.at = m, time.Now()
	return m
}

// current says the copy is still the settings' latest, comparing versions
// at most once a second; without a version to compare, it is.
func (rs *rateSettings) current(ctx context.Context, s *Server) bool {
	if !rs.hasVersion || time.Since(rs.checked) < time.Second {
		return true
	}
	v, ok := s.limiter.SettingsVersion(ctx)
	if !ok {
		return true // Valkey failed: the minute stands
	}
	rs.checked = time.Now()
	return v == rs.version
}

func (rs *rateSettings) drop() {
	rs.mu.Lock()
	rs.byID = nil
	rs.mu.Unlock()
}

// budgetsFrom is an enterprise's stored budgets.
func budgetsFrom(raw []byte) map[ratelimit.Class]ratelimit.Budget {
	var v api.RateBudgets
	_ = json.Unmarshal(raw, &v)
	out := map[ratelimit.Class]ratelimit.Budget{}
	for c, b := range map[ratelimit.Class]api.RateBudget{ratelimit.User: v.User, ratelimit.Session: v.Session, ratelimit.Bot: v.Bot, ratelimit.Agent: v.Agent} {
		if b.PerHour > 0 && b.Burst > 0 {
			out[c] = ratelimit.Budget{PerHour: float64(b.PerHour), Burst: float64(b.Burst)}
		}
	}
	return out
}

func toAPIBudget(b ratelimit.Budget) api.RateBudget {
	return api.RateBudget{PerHour: int(b.PerHour), Burst: int(b.Burst)}
}

func (s *Server) rateLimits(ctx context.Context) (api.RateLimits, error) {
	row, err := q(ctx).RateLimits(ctx)
	if err != nil {
		return api.RateLimits{}, internalError(err)
	}
	if !row.Found {
		return api.RateLimits{}, notFound()
	}
	set := budgetsFrom(row.Budgets)
	eff := func(c ratelimit.Class) api.RateBudget {
		if b, ok := set[c]; ok {
			return toAPIBudget(b)
		}
		return toAPIBudget(ratelimit.Defaults[c])
	}
	out := api.RateLimits{Exempt: make([]api.RateLimitExemption, len(row.Logins)),
		Effective: api.RateBudgets{User: eff(ratelimit.User), Session: eff(ratelimit.Session), Bot: eff(ratelimit.Bot), Agent: eff(ratelimit.Agent)}}
	_ = json.Unmarshal(row.Budgets, &out.Budgets)
	for i, l := range row.Logins {
		out.Exempt[i] = api.RateLimitExemption{Login: l, Kind: api.RateLimitExemptionKind(row.Kinds[i]), Since: row.Since[i]}
	}
	return out, nil
}

func (s *Server) GetEnterpriseRateLimits(ctx context.Context, _ api.GetEnterpriseRateLimitsRequestObject) (api.GetEnterpriseRateLimitsResponseObject, error) {
	out, err := s.rateLimits(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseRateLimits200JSONResponse(out), nil
}

func (s *Server) SetEnterpriseRateLimits(ctx context.Context, req api.SetEnterpriseRateLimitsRequestObject) (api.SetEnterpriseRateLimitsResponseObject, error) {
	body := req.Body
	for name, b := range map[string]api.RateBudget{"user": body.Budgets.User, "session": body.Budgets.Session, "bot": body.Budgets.Bot, "agent": body.Budgets.Agent} {
		if b == (api.RateBudget{}) {
			continue
		}
		if b.PerHour < 1 || b.PerHour > 10_000_000 || b.Burst < 1 || b.Burst > 1_000_000 {
			return nil, invalid("budgets", name+": per_hour is 1 to 10,000,000 and burst 1 to 1,000,000")
		}
	}
	if len(body.Exempt) > 1000 {
		return nil, invalid("exempt", "at most 1,000")
	}
	exempt := make([]string, 0, len(body.Exempt))
	for _, l := range body.Exempt {
		if l = strings.TrimSpace(l); l != "" {
			exempt = append(exempt, l)
		}
	}
	was, err := s.rateLimits(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(body.Budgets)
	if err != nil {
		return nil, internalError(err)
	}
	switch res, err := q(ctx).SetRateLimits(ctx, db.SetRateLimitsParams{Budgets: raw, Exempt: exempt}); {
	case err != nil:
		return nil, internalError(err)
	case res == "forbidden":
		return nil, notFound()
	case strings.HasPrefix(res, "unknown:"):
		return nil, invalid("exempt", strings.TrimPrefix(res, "unknown:")+" isn't a user, bot or agent of this enterprise")
	case res != "":
		return nil, internalError(errors.New(res))
	}
	s.rateSettings.drop()
	s.limiter.SettingsChanged(ctx)
	out, err := s.rateLimits(ctx)
	if err != nil {
		return nil, err
	}
	logins := func(l api.RateLimits) []string {
		o := make([]string, len(l.Exempt))
		for i, e := range l.Exempt {
			o[i] = e.Login
		}
		return o
	}
	stateFrom(ctx).detail = map[string]any{"budgets": out.Budgets, "was_budgets": was.Budgets,
		"exempt": logins(out), "was_exempt": logins(was)}
	return api.SetEnterpriseRateLimits200JSONResponse(out), nil
}

// GetRateLimit says how much of the caller's budget is left.
func (s *Server) GetRateLimit(ctx context.Context, _ api.GetRateLimitRequestObject) (api.GetRateLimitResponseObject, error) {
	ri, ok := ctx.Value(rateKey).(*rateInfo)
	if !ok || s.limiter == nil {
		return api.GetRateLimit200JSONResponse{Class: api.RateLimitClassNone, Reset: s.now()}, nil
	}
	out := api.GetRateLimit200JSONResponse{Class: api.RateLimitClass(ri.class), Reset: s.now()}
	if ri.limited {
		out.Limited = true
		out.Limit, out.Remaining, out.Used, out.PerHour = ri.res.Limit, ri.res.Remaining, ri.res.Limit-ri.res.Remaining, int(ri.budget.PerHour)
		out.Reset = ri.res.Reset
	}
	return out, nil
}

// rateCaller is whose budget r spends: its class and the bucket's id (""
// for none: a job, or a gitdb token Hagane doesn't check), and the
// secret's lookup when it made one.
func (s *Server) rateCaller(r *http.Request) (ratelimit.Class, string, *authResult) {
	ui := strings.HasPrefix(r.URL.Path, "/api/ui/")
	var secret string
	if h := r.Header.Get("Authorization"); h != "" {
		if tok, ok := strings.CutPrefix(h, "Bearer "); ok {
			secret = tok
		} else {
			secret = basicSecret(r)
		}
	} else if ck, err := r.Cookie("__Host-session"); err == nil && ui {
		secret = ck.Value
	}
	byAddress := func() (ratelimit.Class, string, *authResult) {
		if ui {
			return ratelimit.Session, "ip:" + clientIP(r), nil
		}
		return ratelimit.Anonymous, "ip:" + clientIP(r), nil
	}
	if secret == "" {
		return byAddress()
	}
	if strings.HasPrefix(secret, gitdbToken) {
		return "none", "", nil // gitdb's own, checked there
	}
	// A git token Hagane signed (createGitToken) spends its person's
	// budget, not its sender's address's: gitdb checks the rest.
	if s.issuer != nil && spiffe.LooksLikeJWT(secret) {
		var extra struct {
			Kind string `json:"hagane_kind"`
		}
		if c, err := s.issuer.Verify(r.Context(), secret, GitdbAudience, &extra); err == nil && c.Subject != "" {
			switch extra.Kind {
			case "agent":
				return ratelimit.Agent, c.Subject, nil
			case "bot":
				return ratelimit.Bot, c.Subject, nil
			}
			return ratelimit.User, c.Subject, nil
		}
	}
	// The lookup bearerAuth reuses: a frozen caller's too, which spends its
	// own budget on being refused.
	p, c, err := s.lookup(r.Context(), secret)
	if err != nil {
		return byAddress()
	}
	if p == nil {
		// A secret that isn't one spends its sender's address's budget,
		// which bounds guessing; the handler needn't look it up again.
		class, id, _ := byAddress()
		return class, id, &authResult{secret: secret}
	}
	auth := &authResult{secret: secret, p: p, c: c}
	switch {
	case c.Kind == "session":
		if !ui || p.Kind == "agent" {
			return byAddress() // sessionAuth and bearerAuth refuse it
		}
		return ratelimit.Session, p.ID, auth
	case strings.HasPrefix(secret, actions.JobTokenPrefix):
		return "job", "", auth // a job's run bounds it
	case p.Kind == "agent":
		return ratelimit.Agent, p.ID, auth
	case p.Kind == "bot" || c.Kind == "svid":
		return ratelimit.Bot, p.ID, auth
	}
	return ratelimit.User, p.ID, auth
}
