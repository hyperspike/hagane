// Package ratelimit is Hagane's per-principal rate limits
// (docs/design/token-policy.md): a token bucket per principal and class,
// shared in Valkey when there is one, and in each process's memory when
// there isn't or when Valkey fails.
package ratelimit

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/metrics"
)

// Class is whose budget a request spends.
type Class string

// The classes.
const (
	User      Class = "user"      // a person, through an API token or git
	Session   Class = "session"   // the SPA: a person's browser session, or a browser by address
	Bot       Class = "bot"       // a bot, or a workload by its SVID
	Agent     Class = "agent"     // an agent
	Anonymous Class = "anonymous" // no credential, by client address
)

// Budget is a class's refill rate and burst.
type Budget struct {
	PerHour float64
	Burst   float64
}

// Defaults are the budgets with no settings: GitHub's 5,000 an hour for
// people and bots, a fifth of that for agents, and GitHub's anonymous
// limit's fivefold, since a clone is several requests.
var Defaults = map[Class]Budget{
	User:      {PerHour: 5000, Burst: 500},
	Session:   {PerHour: 10000, Burst: 1000},
	Bot:       {PerHour: 5000, Burst: 500},
	Agent:     {PerHour: 1000, Burst: 100},
	Anonymous: {PerHour: 300, Burst: 60},
}

// WriteCost is what a write costs; a read costs 1.
const WriteCost = 5

// Result is a request's take from its budget.
type Result struct {
	Allowed bool
	// Limit is the bucket's size and Remaining what's left in it.
	Limit, Remaining int
	// Reset is when the bucket is full again.
	Reset time.Time
	// RetryAfter is how long until the request's cost is there again, when
	// it isn't allowed.
	RetryAfter time.Duration
}

// Limiter takes from budgets.
type Limiter struct {
	budgets map[Class]Budget
	shared  *valkeyStore // nil without Valkey
	local   *memoryStore
	now     func() time.Time
}

// New is a limiter with the default budgets, sharing buckets in c (nil:
// in this process).
func New(c *cache.Cache) *Limiter {
	l := &Limiter{budgets: Defaults, local: newMemoryStore(), now: time.Now}
	if c != nil {
		l.shared = &valkeyStore{c: c.Client}
	}
	return l
}

// WithBudgets is l with these budgets in place of the defaults (a class
// left out isn't limited).
func (l *Limiter) WithBudgets(b map[Class]Budget) *Limiter {
	c := *l
	c.budgets = b
	return &c
}

// Budget is class's budget; false for a class that isn't limited.
func (l *Limiter) Budget(class Class) (Budget, bool) {
	b, ok := l.budgets[class]
	return b, ok
}

// Take spends cost from id's budget in class (0 to read it).
func (l *Limiter) Take(ctx context.Context, class Class, id string, cost int) Result {
	b, ok := l.budgets[class]
	if !ok {
		return Result{Allowed: true}
	}
	return l.TakeBudget(ctx, class, id, cost, b)
}

// TakeBudget is Take with budget b in place of class's: an enterprise's.
func (l *Limiter) TakeBudget(ctx context.Context, class Class, id string, cost int, b Budget) Result {
	if l.throttled(ctx, id) {
		b = Budget{PerHour: b.PerHour / ThrottleFactor, Burst: math.Max(1, b.Burst/ThrottleFactor)}
	}
	rate := b.PerHour / float64(time.Hour/time.Millisecond) // tokens a millisecond
	key := "hagane:rl:" + string(class) + ":" + id
	var tokens float64
	var allowed bool
	if l.shared != nil {
		var err error
		tokens, allowed, err = l.shared.take(ctx, key, rate, b.Burst, float64(cost))
		if err != nil {
			metrics.CacheError("ratelimit")
			slog.WarnContext(ctx, "rate limits: valkey", "err", err)
			tokens, allowed = l.local.take(key, rate, b.Burst, float64(cost), l.now())
		}
	} else {
		tokens, allowed = l.local.take(key, rate, b.Burst, float64(cost), l.now())
	}
	now := l.now()
	r := Result{Allowed: allowed, Limit: int(b.Burst), Remaining: int(math.Floor(tokens)),
		Reset: now.Add(time.Duration(math.Ceil((b.Burst-tokens)/rate)) * time.Millisecond)}
	if !allowed {
		r.RetryAfter = time.Duration(math.Ceil((float64(cost)-tokens)/rate)) * time.Millisecond
		metrics.RateLimited(string(class))
	}
	return r
}

// The bucket, in one round trip: refilled for the time since it was last
// touched (by the server's clock, the same for every Hagane), taken from
// if it has the cost, and kept until it would be full again.
var takeScript = valkey.NewLuaScript(`
local rate, burst, cost = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local v = redis.call('HMGET', KEYS[1], 't', 'ts')
local tokens = tonumber(v[1]) or burst
local ts = tonumber(v[2]) or now
tokens = math.min(burst, tokens + math.max(0, now - ts) * rate)
local ok = 0
if tokens >= cost then
  tokens = tokens - cost
  ok = 1
end
redis.call('HSET', KEYS[1], 't', tostring(tokens), 'ts', now)
redis.call('PEXPIRE', KEYS[1], math.max(1, math.ceil((burst - tokens) / rate)))
return {ok, tostring(tokens)}
`)

type valkeyStore struct{ c valkey.Client }

func (s *valkeyStore) take(ctx context.Context, key string, rate, burst, cost float64) (float64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	f := strconv.FormatFloat
	arr, err := takeScript.Exec(ctx, s.c, []string{key}, []string{f(rate, 'g', -1, 64), f(burst, 'g', -1, 64), f(cost, 'g', -1, 64)}).ToArray()
	if err != nil {
		return 0, false, err
	}
	ok, err := arr[0].AsInt64()
	if err != nil {
		return 0, false, err
	}
	ts, err := arr[1].ToString()
	if err != nil {
		return 0, false, err
	}
	tokens, err := strconv.ParseFloat(ts, 64)
	return tokens, ok == 1, err
}

// memoryStore is buckets in this process, swept of full ones.
type memoryStore struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	refusals  map[string]*window
	throttles map[string]throttle
	swept     time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
	full   time.Time // when it's full again: it can go
}

func newMemoryStore() *memoryStore {
	return &memoryStore{buckets: map[string]*bucket{}, refusals: map[string]*window{}, throttles: map[string]throttle{}}
}

func (s *memoryStore) take(key string, rate, burst, cost float64, now time.Time) (float64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.swept) > time.Minute {
		for k, b := range s.buckets {
			if now.After(b.full) {
				delete(s.buckets, k)
			}
		}
		for k, w := range s.refusals {
			if now.Sub(w.since) > 24*time.Hour {
				delete(s.refusals, k)
			}
		}
		s.swept = now
	}
	b, ok := s.buckets[key]
	if !ok {
		b = &bucket{tokens: burst, at: now}
		s.buckets[key] = b
	}
	b.tokens = math.Min(burst, b.tokens+math.Max(0, float64(now.Sub(b.at).Milliseconds()))*rate)
	b.at = now
	allowed := b.tokens >= cost
	if allowed {
		b.tokens -= cost
	}
	b.full = now.Add(time.Duration(math.Ceil((burst-b.tokens)/rate)) * time.Millisecond)
	return b.tokens, allowed
}

// ThrottleFactor is how much smaller a throttled caller's budget is.
const ThrottleFactor = 10

// throttleCache is how long a process takes a throttle's state as it last
// read it from Valkey.
const throttleCache = 10 * time.Second

// Throttle cuts id's budget, in every class, to a tenth for d: the
// detector's throttle response (security-signals.md §5.2). id is a
// principal's id, or ip:<address> for callers with no credential.
func (l *Limiter) Throttle(ctx context.Context, id string, d time.Duration) {
	until := l.now().Add(d)
	l.local.mu.Lock()
	l.local.throttles[id] = throttle{until: until, checked: l.now()}
	l.local.mu.Unlock()
	if l.shared == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := l.shared.c.B().Set().Key("hagane:rl:throttle:" + id).Value("1").PxMilliseconds(d.Milliseconds()).Build()
	if err := l.shared.c.Do(ctx, cmd).Error(); err != nil {
		metrics.CacheError("ratelimit")
		slog.WarnContext(ctx, "rate limits: valkey", "err", err)
	}
}

// throttled says whether id is throttled: by this process's last look,
// for throttleCache, then by Valkey's.
func (l *Limiter) throttled(ctx context.Context, id string) bool {
	now := l.now()
	l.local.mu.Lock()
	t, ok := l.local.throttles[id]
	l.local.mu.Unlock()
	if ok && now.Before(t.until) {
		return true
	}
	if l.shared == nil || (ok && now.Sub(t.checked) < throttleCache) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ms, err := l.shared.c.Do(ctx, l.shared.c.B().Pttl().Key("hagane:rl:throttle:"+id).Build()).AsInt64()
	if err != nil {
		metrics.CacheError("ratelimit")
		slog.WarnContext(ctx, "rate limits: valkey", "err", err)
		return false
	}
	t = throttle{checked: now}
	if ms > 0 {
		t.until = now.Add(time.Duration(ms) * time.Millisecond)
	}
	l.local.mu.Lock()
	if len(l.local.throttles) > 100_000 {
		l.local.throttles = map[string]throttle{}
	}
	l.local.throttles[id] = t
	l.local.mu.Unlock()
	return ms > 0
}

type throttle struct {
	until, checked time.Time
}

// RefusalWindow is how long after a principal's first refusal its next
// ones count as the same: they're in the audit log once a window.
const RefusalWindow = time.Hour

// Refused counts a refusal of id's request in class. first is whether it
// begins a window (RefusalWindow), and before how many there were in the
// window before it (within a day), for the audit record.
func (l *Limiter) Refused(ctx context.Context, class Class, id string) (first bool, before int64) {
	key := "hagane:rl:refused:" + string(class) + ":" + id
	if l.shared != nil {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		arr, err := refusedScript.Exec(ctx, l.shared.c, []string{key},
			[]string{strconv.FormatInt(RefusalWindow.Milliseconds(), 10)}).AsIntSlice()
		if err == nil && len(arr) == 2 {
			return arr[0] == 1, arr[1]
		}
		metrics.CacheError("ratelimit")
		slog.WarnContext(ctx, "rate limits: valkey", "err", err)
	}
	return l.local.refused(key, l.now())
}

// A refusal, in one round trip: counted in its window, or beginning one.
var refusedScript = valkey.NewLuaScript(`
local window = tonumber(ARGV[1])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local v = redis.call('HMGET', KEYS[1], 'n', 'since')
local n, since = tonumber(v[1]) or 0, tonumber(v[2])
if since and now - since < window then
  redis.call('HINCRBY', KEYS[1], 'n', 1)
  return {0, 0}
end
redis.call('HSET', KEYS[1], 'n', 1, 'since', now)
redis.call('PEXPIRE', KEYS[1], 86400000)
return {1, n}
`)

func (s *memoryStore) refused(key string, now time.Time) (bool, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.refusals[key]
	if ok && now.Sub(w.since) < RefusalWindow {
		w.n++
		return false, 0
	}
	var before int64
	if ok && now.Sub(w.since) < 24*time.Hour {
		before = w.n
	}
	s.refusals[key] = &window{n: 1, since: now}
	return true, before
}

type window struct {
	n     int64
	since time.Time
}

// Buckets is how many buckets this process holds in memory.
func (l *Limiter) Buckets() int {
	l.local.mu.Lock()
	defer l.local.mu.Unlock()
	return len(l.local.buckets)
}

// settingsKey counts changes to the rate limit settings, so that every
// process sees one within a second (docs/design/caching.md §3).
const settingsKey = "hagane:ver:ratelimits"

// settingsTimeout bounds a settings version call: a slow Valkey costs a
// request at most this, and the settings fall back to their minute.
const settingsTimeout = 250 * time.Millisecond

// SettingsVersion is how many times the rate limit settings have changed,
// as every process sees it. ok is false without Valkey or when it fails.
func (l *Limiter) SettingsVersion(ctx context.Context) (v int64, ok bool) {
	if l == nil || l.shared == nil {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, settingsTimeout)
	defer cancel()
	v, err := l.shared.c.Do(ctx, l.shared.c.B().Get().Key(settingsKey).Build()).AsInt64()
	if valkey.IsValkeyNil(err) {
		return 0, true
	}
	if err != nil {
		metrics.CacheError("ratelimit")
		return 0, false
	}
	return v, true
}

// SettingsChanged tells every process that the rate limit settings
// changed. Without Valkey, each sees it within the minute it keeps them.
func (l *Limiter) SettingsChanged(ctx context.Context) {
	if l == nil || l.shared == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := l.shared.c.Do(ctx, l.shared.c.B().Incr().Key(settingsKey).Build()).Error(); err != nil {
		metrics.CacheError("ratelimit")
		slog.WarnContext(ctx, "rate limits: settings version", "err", err)
	}
}
