package gitlab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

func client(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	host, err := ParseHost(srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{Host: host, Auth: func(context.Context) (string, error) { return "tok", nil }, Now: func() time.Time { return time.Unix(1000, 0) },
		HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func TestParseHost(t *testing.T) {
	for in, want := range map[string]string{"https://GitLab.com": "https://gitlab.com", "https://git.example:8443/": "https://git.example:8443",
		"http://gitlab.com": "", "https://x.example/gitlab": "", "https://a@x.example": "", "gitlab.com": ""} {
		h, err := ParseHost(in, false)
		if h.Web() != want || (err != nil) != (want == "") {
			t.Errorf("%s: %q, %v", in, h.Web(), err)
		}
	}
}

func TestPages(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Error("no token")
		}
		if r.URL.Query().Get("cursor") == "" {
			// The server thinks it is somewhere else.
			w.Header().Set("Link", `<http://inside.example/api/v4/projects?cursor=x%2By&per_page=100>; rel="next", <http://inside.example/api/v4/projects>; rel="first"`)
			_, _ = w.Write([]byte(`[{"id":1,"path_with_namespace":"a/b/c","permissions":{"project_access":null,"group_access":{"access_level":20}}}]`))
			return
		}
		if got := r.URL.Query().Get("cursor"); got != "x+y" {
			t.Errorf("cursor %q", got)
		}
		_, _ = w.Write([]byte(`[{"id":2}]`))
	})
	ps, next, err := c.ProjectsPage(t.Context(), "")
	if err != nil || len(ps) != 1 || ps[0].Access() != Reporter || next == "" {
		t.Fatalf("%+v, %q, %v", ps, next, err)
	}
	if ps, next, err = c.ProjectsPage(t.Context(), next); err != nil || len(ps) != 1 || ps[0].ID != 2 || ps[0].Access() != 0 || next != "" {
		t.Fatalf("%+v, %q, %v", ps, next, err)
	}
}

func TestRefusals(t *testing.T) {
	var status int
	var body string
	head := map[string]string{}
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/a%2Fb" {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		for k, v := range head {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	for _, x := range []struct {
		status int
		body   string
		want   string
	}{
		{404, `{"message":"404 Project Not Found"}`, "GitLab answered 404: 404 Project Not Found"},
		{400, `{"message":{"name":["is short"]}}`, `GitLab answered 400: {"name":["is short"]}`},
		{403, `{"error":"insufficient_scope","error_description":"The request requires higher privileges."}`, "GitLab answered 403: The request requires higher privileges."},
		{502, `<html>`, "GitLab answered 502"},
	} {
		status, body = x.status, x.body
		if _, err := c.Project(t.Context(), "a/b"); err == nil || err.Error() != x.want || importer.Status(err) != x.status {
			t.Errorf("%d: %v", x.status, err)
		}
	}
	status, body, head = 301, "", map[string]string{"Location": "https://elsewhere.example/x"}
	var refused *importer.Error
	if _, err := c.Project(t.Context(), "a/b"); !errors.As(err, &refused) || refused.Location == "" {
		t.Errorf("a redirect: %v", err)
	}
	status = 429
	for _, x := range []struct {
		head map[string]string
		want int64
	}{{map[string]string{"Retry-After": "30"}, 1030}, {map[string]string{"RateLimit-Reset": "1200"}, 1201}, {nil, 1060}, {map[string]string{"RateLimit-Reset": "99999999"}, 1000 + 86400}} {
		head = x.head
		var l *importer.RateLimited
		if _, err := c.Project(t.Context(), "a/b"); !errors.As(err, &l) || l.Until.Unix() != x.want {
			t.Errorf("%v: %v", x.head, err)
		}
	}
}

func TestGrant(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s, with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") != "r1" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"The grant is revoked."}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"a1","refresh_token":"r1","expires_in":7200}`))
	})
	app := App{ID: "id", Secret: "s", Redirect: "https://hagane.example/x"}
	g, err := c.Exchange(t.Context(), app, "code", "verifier")
	if err != nil || g.Access != "a1" || g.Expires.Unix() != 8200 {
		t.Fatalf("%+v, %v", g, err)
	}
	if _, err := c.Renew(t.Context(), app, g.Refresh); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Renew(t.Context(), app, "old"); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatal(err)
	}
	if u := c.Host.AuthorizeURL(app, "st", "ch"); !strings.Contains(u, "scope=read_api+read_repository") || strings.Contains(u, "client_secret") {
		t.Error(u)
	}
}
