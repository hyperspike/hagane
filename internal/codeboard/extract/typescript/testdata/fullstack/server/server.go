// Package server serves the shop API.
package server

import "net/http"

type server struct{}

func (s *server) item(w http.ResponseWriter, r *http.Request)   {}
func (s *server) create(w http.ResponseWriter, r *http.Request) {}

func health(w http.ResponseWriter, r *http.Request) {}

type router interface {
	Get(pattern string, h http.HandlerFunc)
}

// Routes registers the API.
func Routes(mux *http.ServeMux, r router) {
	s := &server{}
	mux.HandleFunc("GET /api/items/{id}", s.item)
	mux.HandleFunc("POST /api/items", s.create)
	r.Get("/api/health", health)
	mux.Handle("/static/", http.FileServer(http.Dir("static")))
}
