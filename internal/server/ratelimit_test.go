package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// limited is a server behind RateLimit, every class's bucket holding 12
// and refilling too slowly for a test to notice.
func limited(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := limitedFixture(t, 12)
	return ts
}

func limitedFixture(t *testing.T, burst float64) (*httptest.Server, *servertest.Fixture) {
	t.Helper()
	f := servertest.New(t)
	b := ratelimit.Budget{PerHour: 1, Burst: burst}
	f.Server.SetLimiter(ratelimit.New(nil).WithBudgets(map[ratelimit.Class]ratelimit.Budget{
		ratelimit.User: b, ratelimit.Session: b, ratelimit.Bot: b, ratelimit.Agent: b, ratelimit.Anonymous: b}))
	mux := http.NewServeMux()
	mux.Handle("/api/", server.New(f.Server))
	ts := httptest.NewServer(f.Server.RateLimit(mux))
	t.Cleanup(ts.Close)
	return ts, f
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	ts := limited(t)
	for range 20 {
		r, _ := call{"POST", "/api/actions/runner.v1.PingService/Ping", "", ""}.do(t, ts)
		if r.Header.Get("X-RateLimit-Limit") != "" || r.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("a runner's call was limited: %d", r.StatusCode)
		}
	}
}

// An enterprise's owners set its budgets and exempt its principals; other
// enterprises keep Hagane's own. A refusal is in the audit log once an
// hour.
func TestEnterpriseRateLimits(t *testing.T) {
	t.Parallel()
	ts, f := limitedFixture(t, 40)
	put := func(token, body string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("PUT", ts.URL+"/api/v1/enterprises/acme/rate-limits", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	if r, _ := put(fixture.TokenDave, `{"budgets":{},"exempt":[]}`); r.StatusCode == 200 {
		t.Fatal("dave, not an owner, set the enterprise's rate limits")
	}
	if r, b := put(fixture.TokenAlice, `{"budgets":{"user":{"per_hour":3600,"burst":0}},"exempt":[]}`); r.StatusCode != 400 {
		t.Fatalf("a burst of 0: %d %s", r.StatusCode, b)
	}
	if r, b := put(fixture.TokenAlice, `{"budgets":{},"exempt":["carol"]}`); r.StatusCode != 400 || !strings.Contains(string(b), "carol") {
		t.Fatalf("exempting another enterprise's carol: %d %s", r.StatusCode, b)
	}
	r, b := put(fixture.TokenAlice, `{"budgets":{"user":{"per_hour":1,"burst":3}},"exempt":["bob"]}`)
	if r.StatusCode != 200 {
		t.Fatalf("set: %d %s", r.StatusCode, b)
	}
	var got struct {
		Effective struct {
			User, Agent struct{ PerHour, Burst int } `json:"-"`
		}
		Exempt []struct{ Login, Kind string }
	}
	_ = json.Unmarshal(b, &got)
	if len(got.Exempt) != 1 || got.Exempt[0].Login != "bob" || got.Exempt[0].Kind != "user" {
		t.Fatalf("exempt: %s", b)
	}
	if !strings.Contains(string(b), `"effective":{"agent":{"burst":100,"per_hour":1000}`) {
		t.Errorf("agents keep Hagane's own budget: %s", b)
	}

	repo := call{"GET", "/api/v1/repos/acme/widgets", fixture.TokenAlice, ""}
	if r, _ := repo.do(t, ts); r.Header.Get("X-RateLimit-Limit") != "3" {
		t.Fatalf("alice's budget is acme's: limit %q", r.Header.Get("X-RateLimit-Limit"))
	}
	if r, _ := (call{"GET", "/api/v1/user", fixture.TokenCarol, ""}).do(t, ts); r.Header.Get("X-RateLimit-Limit") != "40" {
		t.Fatalf("carol's enterprise keeps Hagane's: limit %q", r.Header.Get("X-RateLimit-Limit"))
	}
	for range 30 {
		if r, _ := (call{"GET", "/api/v1/repos/acme/widgets", fixture.TokenBob, ""}).do(t, ts); r.StatusCode != 200 || r.Header.Get("X-RateLimit-Limit") != "" {
			t.Fatalf("exempt bob: %d, limit %q", r.StatusCode, r.Header.Get("X-RateLimit-Limit"))
		}
	}
	if _, b := (call{"GET", "/api/v1/rate_limit", fixture.TokenBob, ""}).do(t, ts); !strings.Contains(string(b), `"limited":false`) {
		t.Fatalf("bob's rate_limit: %s", b)
	}

	// Refused three times, in the audit log once.
	for range 5 {
		repo.do(t, ts)
	}
	var found []server.AuditRecord
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		found = found[:0]
		for _, a := range f.Audit(t) {
			if a.Event == "rate_limit.exceeded" {
				found = append(found, a)
			}
		}
		if len(found) > 0 {
			break
		}
	}
	time.Sleep(200 * time.Millisecond)
	found = found[:0]
	for _, a := range f.Audit(t) {
		if a.Event == "rate_limit.exceeded" {
			found = append(found, a)
		}
	}
	if len(found) != 1 || found[0].Actor != "alice" || found[0].Detail["class"] != "user" {
		t.Fatalf("rate_limit.exceeded records: %+v", found)
	}
	var updated bool
	for _, a := range f.Audit(t) {
		updated = updated || (a.Event == "enterprise.ratelimits.updated" && a.Actor == "alice")
	}
	if !updated {
		t.Error("the change isn't audited")
	}
}

// A git token Hagane signed spends its person's budget, not its sender's
// address's: everyone's git over HTTPS comes through Hagane's own proxy,
// and a NAT puts many people behind one address.
func TestRateLimitsGitTokens(t *testing.T) {
	t.Parallel()
	ts, f := limitedFixture(t, 40)
	is := issuer.New(f.DB.App, issuer.Options{URL: "https://hagane.test"})
	if err := is.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.Server.SetIssuer(is)
	if _, err := f.DB.Super.Exec(t.Context(), `UPDATE principals SET gitdb_id = 41 WHERE id = $1`, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	r, body := call{"POST", "/api/v1/user/git-tokens", fixture.TokenAlice, ""}.do(t, ts)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("a git token: %d %s", r.StatusCode, body)
	}
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		t.Fatal(err)
	}
	before := remaining(t, r)
	r, _ = call{"GET", "/api/v1/user", tok.Token, ""}.do(t, ts)
	if got := remaining(t, r); got != before-1 {
		t.Fatalf("a git token's request left %d of alice's budget, want %d (her %d less one)", got, before-1, before)
	}
	// The address's budget is untouched.
	_, body = call{"GET", "/api/v1/rate_limit", "", ""}.do(t, ts)
	if !strings.Contains(string(body), `"remaining":40`) {
		t.Fatalf("the address spent: %s", body)
	}
}
