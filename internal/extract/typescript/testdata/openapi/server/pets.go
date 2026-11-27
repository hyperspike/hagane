// Package server implements the pets API.
package server

import (
	"net/http"

	"example.com/pets/gen"
)

type petStore struct{}

func (petStore) ListPets(w http.ResponseWriter, r *http.Request)                  {}
func (petStore) CreatePet(w http.ResponseWriter, r *http.Request)                 {}
func (petStore) ShowPetById(w http.ResponseWriter, r *http.Request, petId string) {}

func photo(w http.ResponseWriter, r *http.Request) {}

// Register mounts the API.
func Register(mux *http.ServeMux) {
	var _ gen.ServerInterface = petStore{}
	mux.HandleFunc("GET /api/v1/pets/{id}/photo", photo)
}
