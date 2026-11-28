package server

import "net/http"

type portal struct{ base string }

func (p *portal) login(w http.ResponseWriter, r *http.Request)  {}
func (p *portal) memory(w http.ResponseWriter, r *http.Request) {}

func (p *portal) authed(fn http.HandlerFunc) http.HandlerFunc { return fn }
func (p *portal) wrap(fn http.HandlerFunc) http.Handler       { return fn }

// Register mounts the portal through a local helper, under a base
// computed at run time.
func (p *portal) Register(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, p.wrap(fn)) }
	b := p.base
	h("GET "+b+"/login", p.login)
	h("POST "+b+"/m/{id}/approve", p.authed(p.memory))
}

type metrics struct{}

// HTTPMiddleware counts requests.
func (m *metrics) HTTPMiddleware(next http.Handler) http.Handler { return next }

func withRequestID(next http.Handler) http.Handler { return next }

// check is given the router but returns an error: not middleware.
func check(h http.Handler) error { return nil }

// Serve mounts the API and the portal behind middleware.
func Serve(m *metrics) http.Handler {
	mux := http.NewServeMux()
	Routes(mux, nil)
	pm := http.NewServeMux()
	p := &portal{}
	p.Register(pm)
	mux.Handle(p.base+"/", pm)
	_ = check(mux)
	h := withRequestID(mux)
	h = m.HTTPMiddleware(h)
	return h
}

type useRouter interface {
	Use(mw ...func(http.Handler) http.Handler)
	Get(pattern string, h http.HandlerFunc)
}

func requireAuth(next http.Handler) http.Handler { return next }

func me(w http.ResponseWriter, r *http.Request) {}

// Account registers behind a router's middleware.
func Account(r useRouter) {
	r.Use(requireAuth)
	r.Get("/api/me", me)
}
