// Package taint keeps what an agent's run has read, for the trust boundary
// (security-signals.md §6): whether it read untrusted content, whose
// non-public data it read, and how many repos it has touched. It lives in
// Valkey when there is one, so every replica sees the same run, and in this
// process otherwise; either way for a day.
package taint

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/metrics"
)

// TTL is how long a run's state lasts from its last change.
const TTL = 24 * time.Hour

// State is a run's: Untrusted is what made it untrusted ("" for nothing),
// Private the owners (org ids) whose non-public data it read, each with
// the first thing of theirs it read, and Repos how many distinct repos it
// has called.
type State struct {
	Untrusted string
	Private   map[string]string
	Repos     int
}

// Store keeps runs' state.
type Store struct {
	c   valkey.Client // nil: in this process
	mu  sync.Mutex
	mem map[string]*entry
	now func() time.Time
}

type entry struct {
	st    State
	repos map[string]bool
	at    time.Time
}

// New is a store in c (nil: in this process).
func New(c *cache.Cache) *Store {
	s := &Store{mem: map[string]*entry{}, now: time.Now}
	if c != nil {
		s.c = c.Client
	}
	return s
}

func hashKey(run string) string  { return "hagane:taint:" + run }
func reposKey(run string) string { return "hagane:taint:" + run + ":r" }

// enterScript: KEYS hash, repos; ARGV repo (” for none), limit (0 for
// none), ttl ms. A repo new to the run past limit is refused and not
// added. Returns refused, the repo count, then the hash's fields and values.
var enterScript = valkey.NewLuaScript(`
local repo, limit, ttl = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3])
local refused = 0
if repo ~= '' then
  if redis.call('SISMEMBER', KEYS[2], repo) == 0 then
    if limit > 0 and redis.call('SCARD', KEYS[2]) >= limit then
      refused = 1
    else
      redis.call('SADD', KEYS[2], repo)
      redis.call('PEXPIRE', KEYS[2], ttl)
      redis.call('PEXPIRE', KEYS[1], ttl)
    end
  end
end
local out = {refused, redis.call('SCARD', KEYS[2])}
for _, v in ipairs(redis.call('HGETALL', KEYS[1])) do out[#out + 1] = v end
return out
`)

// markScript: KEYS hash, repos; ARGV ttl ms, then field, value pairs, each
// set only if it isn't yet: the first thing that tainted the run stays.
var markScript = valkey.NewLuaScript(`
for i = 2, #ARGV, 2 do redis.call('HSETNX', KEYS[1], ARGV[i], ARGV[i + 1]) end
redis.call('PEXPIRE', KEYS[1], tonumber(ARGV[1]))
redis.call('PEXPIRE', KEYS[2], tonumber(ARGV[1]))
return 1
`)

// Enter is run's state as a call on repo ("" for none) begins, counting
// repo among its repos unless that would make more than limit (0: no
// limit), when refused is true.
func (s *Store) Enter(ctx context.Context, run, repo string, limit int) (st State, refused bool, err error) {
	if s.c == nil {
		st, refused = s.enterLocal(run, repo, limit)
		return st, refused, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	arr, err := enterScript.Exec(ctx, s.c, []string{hashKey(run), reposKey(run)},
		[]string{repo, strconv.Itoa(limit), strconv.FormatInt(TTL.Milliseconds(), 10)}).ToArray()
	if err != nil {
		metrics.CacheError("taint")
		return State{}, false, err
	}
	st.Private = map[string]string{}
	for i, v := range arr {
		switch i {
		case 0:
			n, _ := v.AsInt64()
			refused = n == 1
		case 1:
			n, _ := v.AsInt64()
			st.Repos = int(n)
		default:
			if i%2 == 1 {
				continue
			}
			field, _ := v.ToString()
			value := ""
			if i+1 < len(arr) {
				value, _ = arr[i+1].ToString()
			}
			put(&st, field, value)
		}
	}
	return st, refused, nil
}

// Mark records that run read untrusted content (why, when not "") or an
// owner's non-public data (what of theirs, when owner isn't "").
func (s *Store) Mark(ctx context.Context, run, why, owner, what string) error {
	var pairs []string
	if why != "" {
		pairs = append(pairs, "u", why)
	}
	if owner != "" {
		pairs = append(pairs, "o:"+owner, what)
	}
	if len(pairs) == 0 {
		return nil
	}
	if s.c == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		e := s.entryLocked(run)
		for i := 0; i < len(pairs); i += 2 {
			if !has(e.st, pairs[i]) {
				put(&e.st, pairs[i], pairs[i+1])
			}
		}
		e.at = s.now()
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	args := append([]string{strconv.FormatInt(TTL.Milliseconds(), 10)}, pairs...)
	if err := markScript.Exec(ctx, s.c, []string{hashKey(run), reposKey(run)}, args).Error(); err != nil {
		metrics.CacheError("taint")
		return err
	}
	return nil
}

func put(st *State, field, value string) {
	switch {
	case field == "u":
		st.Untrusted = value
	case strings.HasPrefix(field, "o:"):
		if st.Private == nil {
			st.Private = map[string]string{}
		}
		st.Private[strings.TrimPrefix(field, "o:")] = value
	}
}

func has(st State, field string) bool {
	if field == "u" {
		return st.Untrusted != ""
	}
	_, ok := st.Private[strings.TrimPrefix(field, "o:")]
	return ok
}

func (s *Store) entryLocked(run string) *entry {
	now := s.now()
	e := s.mem[run]
	if e == nil || now.Sub(e.at) > TTL {
		if len(s.mem) > 100_000 {
			for k, v := range s.mem {
				if now.Sub(v.at) > TTL {
					delete(s.mem, k)
				}
			}
		}
		e = &entry{st: State{Private: map[string]string{}}, repos: map[string]bool{}, at: now}
		s.mem[run] = e
	}
	return e
}

func (s *Store) enterLocal(run, repo string, limit int) (State, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(run)
	refused := false
	if repo != "" && !e.repos[repo] {
		if limit > 0 && len(e.repos) >= limit {
			refused = true
		} else {
			e.repos[repo] = true
			e.at = s.now()
		}
	}
	st := e.st
	st.Private = make(map[string]string, len(e.st.Private))
	for k, v := range e.st.Private {
		st.Private[k] = v
	}
	st.Repos = len(e.repos)
	return st, refused
}
