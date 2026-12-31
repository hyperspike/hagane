package egress

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientAllowingHosts(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(srv.Close)
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	c := ClientAllowingHosts([]string{"LOCALHOST."}, 5*time.Second)
	resp, err := c.Get("http://localhost" + port)
	if err != nil {
		t.Fatalf("a named private host: %v", err)
	}
	_ = resp.Body.Close()
	if _, err := c.Get("http://127.0.0.1" + port); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("the same address by another name: %v", err)
	}
	if _, err := ClientAllowingHosts(nil, 5*time.Second).Get("http://localhost" + port); err == nil {
		t.Fatal("no hosts named: reached localhost")
	}
}

// TestClientAllowingHostPorts: a host:port entry admits that port alone,
// and a name with a different case or a trailing dot is the same name.
func TestClientAllowingHostPorts(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(srv.Close)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(other.Close)
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	otherPort := other.URL[strings.LastIndex(other.URL, ":"):]
	c := ClientAllowingHosts(Hosts(" Localhost."+port+", ,"), 5*time.Second)
	resp, err := c.Get("http://localhost." + port)
	if err != nil {
		t.Fatalf("the named host and port: %v", err)
	}
	_ = resp.Body.Close()
	if _, err := c.Get("http://localhost" + otherPort); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("another port: %v", err)
	}
	if _, err := c.Get("http://127.0.0.1" + port); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("the same address by another name: %v", err)
	}
}

func TestHosts(t *testing.T) {
	t.Parallel()
	if got := Hosts(" a.example , b.example:8443,,"); len(got) != 2 || got[0] != "a.example" || got[1] != "b.example:8443" {
		t.Fatalf("hosts %q", got)
	}
	if got := Hosts(""); got != nil {
		t.Fatalf("no hosts %q", got)
	}
}
