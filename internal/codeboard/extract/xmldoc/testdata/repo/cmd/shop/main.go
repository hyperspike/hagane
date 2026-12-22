package main

import "net/http"

func acs(w http.ResponseWriter, r *http.Request) {}

func main() {
	http.HandleFunc("POST /saml/acs", acs)
	http.HandleFunc("GET /saml/slo", acs)
}
