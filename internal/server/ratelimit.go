package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/ratelimit"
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
		if id == "" {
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
		res := s.limiter.Take(r.Context(), class, id, cost)
		r = r.WithContext(context.WithValue(r.Context(), rateKey, &rateInfo{class: class, res: res}))
		h := w.Header()
		h.Set("X-RateLimit-Limit", strconv.Itoa(res.Limit))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		h.Set("X-RateLimit-Used", strconv.Itoa(res.Limit-res.Remaining))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(res.Reset.Unix(), 10))
		if !res.Allowed {
			h.Set("Retry-After", strconv.Itoa(int(res.RetryAfter.Seconds())+1))
			writeProblem(w, r, problem(http.StatusTooManyRequests, "rate_limited",
				"You've made too many requests: wait for Retry-After seconds. GET /api/v1/rate_limit shows your budget."))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateInfo is the request's take from its budget, for getRateLimit.
type rateInfo struct {
	class ratelimit.Class // "job" or "none" when it isn't limited
	res   ratelimit.Result
}

// GetRateLimit says how much of the caller's budget is left.
func (s *Server) GetRateLimit(ctx context.Context, _ api.GetRateLimitRequestObject) (api.GetRateLimitResponseObject, error) {
	ri, ok := ctx.Value(rateKey).(*rateInfo)
	if !ok || s.limiter == nil {
		return api.GetRateLimit200JSONResponse{Class: api.RateLimitClassNone, Reset: s.now()}, nil
	}
	out := api.GetRateLimit200JSONResponse{Class: api.RateLimitClass(ri.class), Reset: s.now()}
	if b, ok := s.limiter.Budget(ri.class); ok {
		out.Limited = true
		out.Limit, out.Remaining, out.Used, out.PerHour = ri.res.Limit, ri.res.Remaining, ri.res.Limit-ri.res.Remaining, int(b.PerHour)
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
	p, c, err := s.authenticate(r.Context(), secret)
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
