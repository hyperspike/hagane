// Package api is mounted at /api/v2.
package api

type mux struct{}

func (m *mux) Get(pattern string, h ...any) {}

func version() {}

// Routes builds the API router.
func Routes() *mux {
	m := &mux{}
	m.Get("/version", version)
	return m
}
