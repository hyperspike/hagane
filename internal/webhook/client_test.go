package webhook

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestClient: a delivery reaches a private address only for a host allowed
// by name, or with every private address allowed.
func TestClient(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(srv.Close)
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	get := func(c *http.Client, u string) error {
		resp, err := c.Get(u)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := get(Client(false), "http://localhost"+port); err == nil {
		t.Fatal("reached localhost")
	}
	if err := get(Client(false, "localhost"), "http://localhost"+port); err != nil {
		t.Fatalf("an allowed host: %v", err)
	}
	if err := get(Client(false, "localhost"), srv.URL); err == nil {
		t.Fatal("reached the allowed host's address by another name")
	}
	if err := get(Client(true), srv.URL); err != nil {
		t.Fatalf("every private address allowed: %v", err)
	}
}
