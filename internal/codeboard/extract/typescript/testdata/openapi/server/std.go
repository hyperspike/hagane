package server

import "net/http"

type gorillaRouter interface {
	HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) gorillaRoute
}

type gorillaRoute interface {
	Methods(methods ...string) gorillaRoute
}

func remove(w http.ResponseWriter, r *http.Request) {}
func add(w http.ResponseWriter, r *http.Request)    {}

// Std registers routes as oapi-codegen's stdhttp and gorilla servers do.
func Std(m *http.ServeMux, r gorillaRouter, baseURL string) {
	m.HandleFunc(http.MethodDelete+" "+baseURL+"/pets/{petId}", remove)
	r.HandleFunc(baseURL+"/pets", add).Methods(http.MethodPost)
}
