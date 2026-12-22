package api

import (
	"net/http"

	"example.com/shop/cart"
)

// Server serves the shop.
type Server struct {
	http.Handler
	store cart.Store
}

// Default is the process-wide server.
var Default = NewServer()

// NewServer builds a server.
func NewServer() *Server { return &Server{store: cart.New()} }

// Lookup returns an item's name.
func (s *Server) Lookup(id string) string {
	it, _ := s.store.Get(id)
	return it.Name
}

// Get makes Server look like a cart.Store to a name matcher, but its
// signature differs.
func (s *Server) Get(id int) (cart.Item, error) { return cart.Item{}, nil }
