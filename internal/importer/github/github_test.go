package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hyperspike/hagane/internal/egress"
)

var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	host, err := ParseHost(srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{Host: host, HTTP: egress.ClientAllowing(loopback, 10*time.Second)}
}

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

func TestParseHost(t *testing.T) {
	for in, want := range map[string]Host{
		"https://github.com":         {"https://github.com", "https://api.github.com"},
		"https://GitHub.com/":        {"https://github.com", "https://api.github.com"},
		"https://acme.ghe.com":       {"https://acme.ghe.com", "https://api.acme.ghe.com"},
		"https://git.acme.test:8443": {"https://git.acme.test:8443", "https://git.acme.test:8443/api/v3"},
	} {
		if got, err := ParseHost(in, false); err != nil || got != want {
			t.Errorf("ParseHost(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "github.com", "http://github.com", "ftp://x", "https://u:p@github.com", "https://github.com/acme", "https://github.com?x=1"} {
		if got, err := ParseHost(in, false); err == nil {
			t.Errorf("ParseHost(%q) = %v, want an error", in, got)
		}
	}
}

func TestRegister(t *testing.T) {
	h, _ := ParseHost("https://github.com", false)
	r, err := h.Register("acme", "Hagane import", "https://hagane.test", "https://hagane.test/back", "a&b=c", "members")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(r.Action)
	if err != nil || u.Host != "github.com" || u.Path != "/organizations/acme/settings/apps/new" || u.Query().Get("state") != "a&b=c" {
		t.Fatalf("Action = %s", r.Action)
	}
	var m struct {
		Public      *bool             `json:"public"`
		Hook        any               `json:"hook_attributes"`
		Permissions map[string]string `json:"default_permissions"`
	}
	if err := json.Unmarshal([]byte(r.Manifest), &m); err != nil {
		t.Fatal(err)
	}
	if m.Public == nil || *m.Public || m.Hook != nil || m.Permissions["members"] != "read" || m.Permissions["administration"] != "" {
		t.Fatalf("Manifest = %s", r.Manifest)
	}
	for k, v := range m.Permissions {
		if v != "read" {
			t.Errorf("the App asks for %s: %s", k, v)
		}
	}
	for _, org := range []string{"", "../x", "a/b", "a?b", "-a"} {
		if _, err := h.Register(org, "n", "h", "r", "s"); err == nil {
			t.Errorf("Register(%q) passed", org)
		}
	}
	if _, err := h.Register("acme", "n", "h", "r", "s", "secrets"); err == nil {
		t.Error("an unknown permission passed")
	}
}

// The App's whole way: a code becomes an App, the App signs in with its
// key and finds its installation, and tokens are as narrow as asked.
func TestApp(t *testing.T) {
	key, pemKey := testKey(t)
	now := time.Now()
	var asked map[string]any
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		asApp := func() bool {
			tok, err := jwt.ParseSigned(bearer, []jose.SignatureAlgorithm{jose.RS256})
			if err != nil {
				return false
			}
			var cl jwt.Claims
			if tok.Claims(&key.PublicKey, &cl) != nil || cl.Issuer != "42" {
				return false
			}
			return cl.IssuedAt.Time().Before(now) && cl.Expiry.Time().Sub(now) <= 10*time.Minute
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v3/app-manifests/c0de/conversions":
			if bearer != "" {
				t.Error("a credential went with the code")
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "slug": "hagane", "pem": pemKey, "client_secret": "s", "owner": map[string]any{"login": "acme"}})
		case "GET /api/v3/app/installations":
			if !asApp() {
				t.Error("not signed in as the App")
			}
			fmt.Fprint(w, `[{"id":9,"account":{"id":1,"login":"acme","type":"Organization"},"repository_selection":"selected","permissions":{"contents":"read"},"suspended_at":null}]`)
		case "POST /api/v3/app/installations/9/access_tokens":
			if !asApp() {
				t.Error("not signed in as the App")
			}
			asked = nil
			_ = json.NewDecoder(r.Body).Decode(&asked)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"t0ken","expires_at":"2030-01-01T00:00:00Z"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	app, err := c.Convert(t.Context(), "c0de")
	if err != nil || app.ID != 42 || app.Owner != "acme" {
		t.Fatalf("Convert = %v, %v", app.ID, err)
	}
	as, err := c.AsApp(app.ID, app.PEM)
	if err != nil {
		t.Fatal(err)
	}
	ins, err := as.Installations(t.Context())
	if err != nil || len(ins) != 1 || ins[0].ID != 9 || ins[0].Account.Login != "acme" || ins[0].SuspendedAt != nil {
		t.Fatalf("Installations = %+v, %v", ins, err)
	}
	tok, exp, err := as.InstallationToken(t.Context(), 9, []int64{77}, map[string]string{"contents": "read"})
	if err != nil || tok != "t0ken" || exp.Year() != 2030 {
		t.Fatalf("InstallationToken = %v, %v", exp, err)
	}
	if got, _ := json.Marshal(asked); string(got) != `{"permissions":{"contents":"read"},"repository_ids":[77]}` {
		t.Fatalf("the git token was asked for with %s", got)
	}
	if _, _, err := as.InstallationToken(t.Context(), 9, nil, nil); err == nil {
		t.Error("a token with every permission was asked for")
	}
	if _, err := c.AsApp(1, "not a key"); err == nil || strings.Contains(err.Error(), "not a key") {
		t.Errorf("a bad key = %v", err)
	}
}

func TestRepos(t *testing.T) {
	var c *Client
	leak := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request left the API") }))
	defer leak.Close()
	c = serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/api/v3/repos/acme/a/tags":
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", `<`+c.Host.api+`/repos/acme/a/tags?per_page=100&page=2>; rel="next", <x>; rel="last"`)
				fmt.Fprint(w, `[{"name":"v1"},{"name":"v2"}]`)
				return
			}
			w.Header().Set("Link", `<`+leak.URL+`/steal>; rel="next"`)
			fmt.Fprint(w, `[{"name":"release/3"}]`)
		case "/api/v3/installation/repositories", "/api/v3/user/repos":
			if r.URL.Query().Get("page") != "3" {
				t.Errorf("asked for %s", r.URL)
			}
			w.Header().Set("Link", `<`+c.Host.api+`/anything?page=4>; rel="next"`)
			one := `[{"id":1,"full_name":"acme/a","description":null,"topics":["go"]}]`
			if strings.HasPrefix(r.URL.Path, "/api/v3/installation") {
				one = `{"total_count":2,"repositories":` + one + `}`
			}
			fmt.Fprint(w, one)
		case "/api/v3/user":
			w.Header().Set("GitHub-Authentication-Token-Expiration", "2027-01-22 10:00:00 UTC")
			fmt.Fprint(w, `{"login":"olga"}`)
		case "/api/v3/repos/acme/a/contents/.gitattributes":
			fmt.Fprint(w, `{"encoding":"base64","content":"Ki5iaW4g\nZmlsdGVyPWxmcw==\n"}`)
		case "/api/v3/repos/acme/a/contents/.github/workflows":
			fmt.Fprint(w, `[{"name":"ci.yml","type":"file"},{"name":"old","type":"dir"}]`)
		case "/api/v3/repos/acme/b/contents/.gitattributes", "/api/v3/repos/acme/b/contents/.github/workflows":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case "/api/v3/repos/acme/old":
			http.Redirect(w, r, leak.URL+"/repositories/5", http.StatusMovedPermanently)
		default:
			w.Header().Set("X-Accepted-GitHub-Permissions", "contents=read")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		}
	})
	c.Auth = Token("tok")
	names, all, err := c.RefNames(t.Context(), "acme", "a", "tags", 10)
	if err != nil || !all || strings.Join(names, " ") != "v1 v2 release/3" {
		t.Fatalf("RefNames = %v, %v, %v", names, all, err)
	}
	if names, all, err = c.RefNames(t.Context(), "acme", "a", "tags", 1); err != nil || all || len(names) != 1 {
		t.Fatalf("RefNames of at most one = %v, %v, %v", names, all, err)
	}
	for _, installation := range []bool{true, false} {
		rs, more, err := c.ReposPage(t.Context(), installation, 3)
		if err != nil || !more || len(rs) != 1 || rs[0].Topics[0] != "go" {
			t.Fatalf("ReposPage(%v) = %+v, %v, %v", installation, rs, more, err)
		}
	}
	login, expires, err := c.User(t.Context())
	if err != nil || login != "olga" || expires == nil || !expires.Equal(time.Date(2027, 1, 22, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("User = %v, %v, %v", login, expires, err)
	}
	if f, err := c.File(t.Context(), "acme", "a", ".gitattributes"); err != nil || f != "*.bin filter=lfs" {
		t.Fatalf("File = %q, %v", f, err)
	}
	if fs, err := c.Files(t.Context(), "acme", "a", ".github/workflows"); err != nil || strings.Join(fs, " ") != "ci.yml" {
		t.Fatalf("Files = %v, %v", fs, err)
	}
	if f, err := c.File(t.Context(), "acme", "b", ".gitattributes"); err != nil || f != "" {
		t.Fatalf("no File = %q, %v", f, err)
	}
	if fs, err := c.Files(t.Context(), "acme", "b", ".github/workflows"); err != nil || fs != nil {
		t.Fatalf("no Files = %v, %v", fs, err)
	}
	_, err = c.Repo(t.Context(), "acme", "old")
	if e := (*Error)(nil); !errors.As(err, &e) || e.Status != http.StatusMovedPermanently || e.Location == "" {
		t.Fatalf("a renamed repo = %v", err)
	}
	_, err = c.Repo(t.Context(), "acme", "no")
	if Status(err) != http.StatusForbidden || !strings.Contains(err.Error(), "contents=read") {
		t.Fatalf("a refusal = %v", err)
	}
}

func TestRateLimits(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for name, tc := range map[string]struct {
		status  int
		headers map[string]string
		message string
		wait    time.Duration // 0: not a rate limit
	}{
		"retry-after":        {403, map[string]string{"Retry-After": "30", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800009999"}, "", 30 * time.Second},
		"primary":            {403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000600"}, "", 601 * time.Second},
		"reset in the past":  {429, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1"}, "", time.Second},
		"reset far too late": {403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "9999999999"}, "", 24 * time.Hour},
		"secondary, no hint": {403, map[string]string{"X-RateLimit-Remaining": "4000"}, "You have exceeded a secondary rate limit.", time.Minute},
		"bare 429":           {429, nil, "", time.Minute},
		"forbidden":          {403, map[string]string{"X-RateLimit-Remaining": "4000"}, "Must have admin rights", 0},
		"not found":          {404, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000600"}, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": tc.message})
			})
			c.Now = func() time.Time { return now }
			_, err := c.Repo(context.Background(), "a", "b")
			rl := (*RateLimited)(nil)
			if got := errors.As(err, &rl); got != (tc.wait > 0) {
				t.Fatalf("err = %v", err)
			}
			if rl != nil && rl.Until.Sub(now) != tc.wait {
				t.Fatalf("wait %v, want %v", rl.Until.Sub(now), tc.wait)
			}
		})
	}
}

// Without its range allowed, a server on a private address isn't reached.
func TestPrivateAddress(t *testing.T) {
	c := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("reached") })
	c.HTTP = egress.ClientAllowing([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, time.Second)
	if _, err := c.Repo(t.Context(), "a", "b"); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("err = %v", err)
	}
}

// TestGraphQL: an answer may be a refusal under a 200, or have nulls for
// what is gone.
func TestGraphQL(t *testing.T) {
	var answers []string
	var path string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("X-RateLimit-Reset", "1577880000") // 2020-01-01 12:00
		_, _ = w.Write([]byte(answers[0]))
		answers = answers[1:]
	})
	c.Now = func() time.Time { return time.Date(2020, 1, 1, 11, 0, 0, 0, time.UTC) }

	answers = []string{`{"data":{"nodes":[
		{"id":"new","reactions":{"pageInfo":{"hasNextPage":true,"endCursor":"c1"},"nodes":[{"content":"HEART","createdAt":"2020-01-01T00:00:00Z","user":{"databaseId":5,"login":"zoe","url":"u"}}]}},
		null]},"errors":[{"type":"NOT_FOUND","message":"gone"}]}`,
		`{"data":{"node":{"id":"new","reactions":{"pageInfo":{"hasNextPage":false},"nodes":[{"content":"EYES","user":null},{"content":"NEW_ONE","user":null}]}}}}`}
	got, err := c.Reactions(context.Background(), []string{"a", "b"})
	if err != nil || len(got) != 1 || len(got["a"]) != 2 || got["a"][0].By.ID != 5 || got["a"][1].Content != "eyes" {
		t.Errorf("reactions %+v, %v", got, err)
	}
	if path != "/api/graphql" {
		t.Errorf("asked at %s", path)
	}

	answers = []string{`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`}
	var limited *RateLimited
	if _, err := c.Counts(context.Background(), "a", "b"); !errors.As(err, &limited) || limited.Until.UTC().Hour() != 12 {
		t.Errorf("a rate limit: %v", err)
	}
	answers = []string{`{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","message":"no"}]}`}
	if _, err := c.Counts(context.Background(), "a", "b"); Status(err) != http.StatusNotFound {
		t.Errorf("no repo: %v", err)
	}
	answers = []string{`{"data":null,"errors":[{"type":"FORBIDDEN","message":"not you"}]}`}
	if _, err := c.Counts(context.Background(), "a", "b"); err == nil || !strings.Contains(err.Error(), "not you") {
		t.Errorf("a refusal: %v", err)
	}
	for _, x := range [][2]string{{"https://github.com", "https://api.github.com/graphql"}, {"https://acme.ghe.com", "https://api.acme.ghe.com/graphql"}} {
		if h, _ := ParseHost(x[0], false); h.graphql() != x[1] {
			t.Errorf("%s: %s", x[0], h.graphql())
		}
	}
}
