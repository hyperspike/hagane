package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// limited is a server behind RateLimit, every class's bucket holding 12
// and refilling too slowly for a test to notice.
func limited(t *testing.T) *httptest.Server {
	t.Helper()
	f := servertest.New(t)
	b := ratelimit.Budget{PerHour: 1, Burst: 12}
	f.Server.SetLimiter(ratelimit.New(nil).WithBudgets(map[ratelimit.Class]ratelimit.Budget{
		ratelimit.User: b, ratelimit.Session: b, ratelimit.Bot: b, ratelimit.Agent: b, ratelimit.Anonymous: b}))
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(f.Server))
	ts := httptest.NewServer(f.Server.RateLimit(mux))
	t.Cleanup(ts.Close)
	return ts
}

type call struct {
	method, path, token, cookie string
}

func (c call) do(t *testing.T, ts *httptest.Server) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(c.method, ts.URL+c.path, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-session", Value: c.cookie})
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func remaining(t *testing.T, r *http.Response) int {
	t.Helper()
	n, err := strconv.Atoi(r.Header.Get("X-RateLimit-Remaining"))
	if err != nil {
		t.Fatalf("X-RateLimit-Remaining %q", r.Header.Get("X-RateLimit-Remaining"))
	}
	return n
}

// A caller spends their own budget, a read 1 and a write 5, and is refused
// with a 429 and Retry-After once it's spent; asking what's left is free.
func TestRateLimits(t *testing.T) {
	ts := limited(t)
	repo := call{"GET", "/api/v1/repos/acme/widgets", fixture.TokenAlice, ""}
	r, _ := repo.do(t, ts)
	if r.StatusCode != 200 || remaining(t, r) != 11 || r.Header.Get("X-RateLimit-Limit") != "12" {
		t.Fatalf("a read: %d, %s left of %s", r.StatusCode, r.Header.Get("X-RateLimit-Remaining"), r.Header.Get("X-RateLimit-Limit"))
	}
	// A write costs 5, whatever it answers.
	r, _ = call{"POST", "/api/v1/repos/acme/widgets/issues", fixture.TokenAlice, ""}.do(t, ts)
	if remaining(t, r) != 6 {
		t.Fatalf("after a write: %d left, want 6", remaining(t, r))
	}
	for range 6 {
		repo.do(t, ts)
	}
	r, body := repo.do(t, ts)
	if r.StatusCode != http.StatusTooManyRequests || code(t, body) != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("an empty budget: %d %s, Retry-After %q", r.StatusCode, body, r.Header.Get("Retry-After"))
	}
	// Free, and says so.
	rl := call{"GET", "/api/v1/rate_limit", fixture.TokenAlice, ""}
	for range 3 {
		r, body = rl.do(t, ts)
	}
	var got struct {
		Limited                bool
		Class                  string
		Limit, Remaining, Used int
		PerHour                int `json:"per_hour"`
	}
	if err := json.Unmarshal(body, &got); err != nil || r.StatusCode != 200 {
		t.Fatalf("rate_limit: %d %s", r.StatusCode, body)
	}
	if !got.Limited || got.Class != "user" || got.Limit != 12 || got.Remaining != 0 || got.Used != 12 || got.PerHour != 1 {
		t.Fatalf("rate_limit: %+v", got)
	}

	// Bob's budget is his; his agent's is the agent's, not his.
	if r, _ := (call{"GET", "/api/v1/repos/acme/widgets", fixture.TokenBob, ""}).do(t, ts); r.StatusCode != 200 || remaining(t, r) != 11 {
		t.Fatalf("bob: %d, %d left", r.StatusCode, remaining(t, r))
	}
	_, body = call{"GET", "/api/v1/rate_limit", fixture.TokenAgentBob, ""}.do(t, ts)
	if !strings.Contains(string(body), `"class":"agent"`) || !strings.Contains(string(body), `"remaining":12`) {
		t.Fatalf("bob's agent: %s", body)
	}
	// Alice's browser has its own budget, untouched by her token's.
	r, body = call{"GET", "/api/ui/user", "", fixture.SessionAlice}.do(t, ts)
	if r.StatusCode != 200 || remaining(t, r) != 11 {
		t.Fatalf("alice's session: %d %s", r.StatusCode, body)
	}
	_, body = call{"GET", "/api/ui/rate_limit", "", fixture.SessionAlice}.do(t, ts)
	if !strings.Contains(string(body), `"class":"session"`) {
		t.Fatalf("alice's session's class: %s", body)
	}
}

// Without a credential, or with one that isn't, a caller spends their
// address's budget, which bounds guessing tokens.
func TestRateLimitsByAddress(t *testing.T) {
	ts := limited(t)
	for i := range 6 {
		r, _ := call{"GET", "/api/v1/user", "not-a-token-" + strconv.Itoa(i), ""}.do(t, ts)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a wrong token: %d", r.StatusCode)
		}
	}
	for range 6 {
		call{"GET", "/api/v1/repos/acme/site", "", ""}.do(t, ts)
	}
	r, _ := call{"GET", "/api/v1/user", "not-a-token", ""}.do(t, ts)
	if r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the 13th guess from one address: %d, want 429", r.StatusCode)
	}
	// A real token is still its owner's budget, from the same address.
	if r, _ := (call{"GET", "/api/v1/user", fixture.TokenCarol, ""}).do(t, ts); r.StatusCode != 200 {
		t.Fatalf("carol after the guesses: %d", r.StatusCode)
	}
	_, body := call{"GET", "/api/v1/rate_limit", "", ""}.do(t, ts)
	if !strings.Contains(string(body), `"class":"anonymous"`) {
		t.Fatalf("anonymous: %s", body)
	}
}

// Actions' runners and the paths that aren't the API's aren't limited.
func TestRateLimitsLeaveRunnersAlone(t *testing.T) {
	ts := limited(t)
	for range 20 {
		r, _ := call{"POST", "/api/actions/runner.v1.PingService/Ping", "", ""}.do(t, ts)
		if r.Header.Get("X-RateLimit-Limit") != "" || r.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("a runner's call was limited: %d", r.StatusCode)
		}
	}
}
