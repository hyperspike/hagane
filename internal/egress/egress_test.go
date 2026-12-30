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
