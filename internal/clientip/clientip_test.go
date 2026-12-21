package clientip

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient(t *testing.T) {
	r, err := Parse("10.0.0.0/8, 192.168.1.5, fd00::/8")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, peer string
		xff        []string
		want       string
		fwd        bool
	}{
		{"no proxy", "203.0.113.7:5000", nil, "203.0.113.7", false},
		{"an untrusted peer's header is ignored", "203.0.113.7:5000", []string{"198.51.100.1"}, "203.0.113.7", false},
		{"one proxy", "10.1.2.3:443", []string{"198.51.100.1"}, "198.51.100.1", true},
		{"a spoofed hop left of the client", "10.1.2.3:443", []string{"6.6.6.6, 198.51.100.1"}, "198.51.100.1", true},
		{"two proxies", "10.1.2.3:443", []string{"198.51.100.1, 192.168.1.5"}, "198.51.100.1", true},
		{"several headers", "10.1.2.3:443", []string{"6.6.6.6", "198.51.100.1", "10.9.9.9"}, "198.51.100.1", true},
		{"garbage stops the walk", "10.1.2.3:443", []string{"198.51.100.1, nonsense"}, "10.1.2.3", false},
		{"only proxies", "10.1.2.3:443", []string{"10.4.4.4"}, "10.4.4.4", true},
		{"no header", "10.1.2.3:443", nil, "10.1.2.3", false},
		{"IPv6", "[fd00::1]:443", []string{"2001:db8::9"}, "2001:db8::9", true},
		{"a mapped peer", "[::ffff:10.1.2.3]:443", []string{"198.51.100.1"}, "198.51.100.1", true},
		{"a hop with a port", "10.1.2.3:443", []string{"198.51.100.1:8080"}, "198.51.100.1", true},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = c.peer
		for _, h := range c.xff {
			req.Header.Add("X-Forwarded-For", h)
		}
		got, fwd := r.Client(req)
		if got.String() != c.want || fwd != c.fwd {
			t.Errorf("%s: %s %v, want %s %v", c.what, got, fwd, c.want, c.fwd)
		}
	}
}

func TestParse(t *testing.T) {
	for _, bad := range []string{"0.0.0.0/0", "::/0", "not-an-ip", "10.0.0.0/33"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
	if r, err := Parse(""); err != nil || len(r.trusted) != 0 {
		t.Fatalf("empty: %v %v", r, err)
	}
}

func TestMiddleware(t *testing.T) {
	r, _ := Parse("10.0.0.0/8")
	var seen string
	h := r.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { seen = req.RemoteAddr }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:443"
	req.Header.Set("X-Forwarded-For", "198.51.100.1")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "198.51.100.1:0" {
		t.Fatalf("RemoteAddr %q", seen)
	}
}
