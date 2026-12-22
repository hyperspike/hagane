package server

import (
	"net/http"

	"example.com/shop/server/api"
)

type webRouter interface {
	Group(pattern string, fn func(), middlewares ...any)
	Get(pattern string, h ...any)
	Post(pattern string, h ...any)
	Methods(methods, pattern string, h ...any)
	Combo(pattern string, h ...any) *combo
	Route(pattern string, fn func(r chiRouter))
	Mount(pattern string, r any)
}

type chiRouter interface {
	Get(pattern string, h http.HandlerFunc)
}

type combo struct{}

func (c *combo) Get(h ...any) *combo  { return c }
func (c *combo) Post(h ...any) *combo { return c }

type ginEngine struct{}

func (g *ginEngine) Group(prefix string) *ginEngine { return g }
func (g *ginEngine) GET(pattern string, h ...any)   {}

func list(w http.ResponseWriter, r *http.Request)   {}
func detail(w http.ResponseWriter, r *http.Request) {}
func edit(w http.ResponseWriter, r *http.Request)   {}
func posters()                                      {}
func info()                                         {}

// Web registers the web routes, Gitea style.
func Web(m webRouter) {
	addIssueRoutes := func() {
		m.Get("/posters", posters)
		m.Group("/{index}", func() {
			m.Get("/info", info)
		})
	}
	addSettings := func() {
		m.Post("/settings", edit)
	}
	m.Group("/{owner}/{repo}", func() {
		m.Get("", list)
		m.Combo("/labels").Get(list).Post(edit)
		m.Methods("GET,POST", "/topics", list)
		addSettings()
	})
	m.Group("/{owner}/{repo}/{type:issues}", addIssueRoutes)
	m.Route("/admin", func(r chiRouter) {
		r.Get("/stats", detail)
	})
	m.Mount("/api/v2", api.Routes())
}

// Gin registers routes on router variables.
func Gin(e *ginEngine) {
	v1 := e.Group("/api/v1")
	users := v1.Group("/users")
	users.GET("/:id", detail)
}
