// Package counter keeps the in-line rules' counts (security-signals.md
// §4.2, detect.CheckInLine): in Valkey, shared by every replica, with an
// integer for threshold rules and a HyperLogLog for distinct ones in each
// bucket of a window; or, without Valkey, in this process.
//
// Valkey's counter never falls back to memory when Valkey fails: it says
// so, and the server decides (a request an enforcing rule would refuse
// is refused with 503, else it goes on and the detector reads it).
package counter

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/hyperspike/hagane/internal/detect"
)

// Prefix is the in-line counts' keys' (caching.md's hagane:sig:).
const Prefix = "hagane:sig:il:"

// Timeout bounds one Add against Valkey: a slow Valkey costs a request at
// most this.
const Timeout = 500 * time.Millisecond

// bucket is at's bucket index for a window of w, and the window's count of
// buckets.
func bucket(at time.Time, w time.Duration) (idx int64, n int) {
	width, n := detect.InLineBuckets(w)
	return at.Unix() / int64(width/time.Second), n
}

// --- Valkey ---

// Valkey counts in Valkey. Each count's keys share a hash tag (its Key),
// so a cluster keeps them on one node and the script touches one slot.
type Valkey struct{ c valkey.Client }

// NewValkey is a counter on c.
func NewValkey(c valkey.Client) *Valkey { return &Valkey{c: c} }

// One count, in one script: the signal added to its bucket, the window's
// buckets read, and whether this is the window's first crossing (the
// bucket it last crossed in is a window or more ago). KEYS: this bucket,
// the window's buckets (this one among them), the crossing. ARGV:
// distinct, value, the keys' lifetime in ms, threshold, this bucket's
// index, the window's buckets.
var addScript = valkey.NewLuaScript(`
local distinct = ARGV[1] == '1'
if distinct then
  redis.call('PFADD', KEYS[1], ARGV[2])
else
  redis.call('INCR', KEYS[1])
end
redis.call('PEXPIRE', KEYS[1], ARGV[3])
local ks = {}
for i = 2, #KEYS - 1 do ks[#ks + 1] = KEYS[i] end
local n = 0
if distinct then
  n = redis.call('PFCOUNT', unpack(ks))
else
  for _, v in ipairs(redis.call('MGET', unpack(ks))) do
    if v then n = n + tonumber(v) end
  end
end
local first = 0
if n >= tonumber(ARGV[4]) then
  local idx, w = tonumber(ARGV[5]), tonumber(ARGV[6])
  local last = tonumber(redis.call('GET', KEYS[#KEYS]))
  if not last or idx - last >= w then
    redis.call('SET', KEYS[#KEYS], ARGV[5], 'PX', ARGV[3])
    first = 1
  end
end
return {n, first}
`)

// Add counts at in each of cs, pipelined: one round trip.
func (v *Valkey) Add(ctx context.Context, at time.Time, cs []detect.Count) ([]detect.Counted, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	execs := make([]valkey.LuaExec, len(cs))
	for i, c := range cs {
		idx, n := bucket(at, c.Window)
		tag := Prefix + "{" + c.Key + "}:"
		keys := make([]string, 0, n+2)
		keys = append(keys, tag+strconv.FormatInt(idx, 10))
		for b := idx - int64(n) + 1; b <= idx; b++ {
			keys = append(keys, tag+strconv.FormatInt(b, 10))
		}
		keys = append(keys, tag+"crossed")
		width, _ := detect.InLineBuckets(c.Window)
		ttl := (c.Window + width).Milliseconds()
		distinct := "0"
		if c.Distinct {
			distinct = "1"
		}
		execs[i] = valkey.LuaExec{Keys: keys, Args: []string{distinct, c.Value, strconv.FormatInt(ttl, 10), strconv.Itoa(c.Threshold),
			strconv.FormatInt(idx, 10), strconv.Itoa(n)}}
	}
	out := make([]detect.Counted, len(cs))
	for i, r := range addScript.ExecMulti(ctx, v.c, execs...) {
		arr, err := r.AsIntSlice()
		if err != nil {
			return nil, err
		}
		if len(arr) != 2 {
			return nil, errors.New("counter: the script's answer isn't two numbers")
		}
		out[i] = detect.Counted{N: int(arr[0]), First: arr[1] == 1}
	}
	return out, nil
}

// --- this process ---

// Memory counts in this process: exact, but each replica counts its own
// requests, so thresholds are looser by the number of replicas.
type Memory struct {
	mu     sync.Mutex
	groups map[string]*group
	swept  time.Time
}

type group struct {
	buckets map[int64]*memBucket
	window  time.Duration
	last    time.Time // the newest signal's
	crossed int64     // the bucket it last crossed in; -1 never
}

type memBucket struct {
	n      int
	values map[string]struct{}
}

// maxGroups bounds what a process keeps: past it, counts start again.
const maxGroups = 100_000

// NewMemory is a counter in this process.
func NewMemory() *Memory { return &Memory{groups: map[string]*group{}} }

// Add counts at in each of cs.
func (m *Memory) Add(_ context.Context, at time.Time, cs []detect.Count) ([]detect.Counted, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.Sub(m.swept) > time.Minute {
		m.sweep(at)
	}
	out := make([]detect.Counted, len(cs))
	for i, c := range cs {
		idx, n := bucket(at, c.Window)
		g := m.groups[c.Key]
		if g == nil {
			if len(m.groups) >= maxGroups {
				m.groups = map[string]*group{}
			}
			g = &group{buckets: map[int64]*memBucket{}, crossed: -1}
			m.groups[c.Key] = g
		}
		g.window = c.Window
		if at.After(g.last) {
			g.last = at
		}
		b := g.buckets[idx]
		if b == nil {
			b = &memBucket{}
			g.buckets[idx] = b
		}
		b.n++
		if c.Distinct {
			if b.values == nil {
				b.values = map[string]struct{}{}
			}
			// As the engine's: a bucket keeps at most 2t+1 values, which
			// is over the threshold whatever more there were.
			if len(b.values) < 2*c.Threshold+1 {
				b.values[c.Value] = struct{}{}
			}
		}
		total := 0
		var seen map[string]struct{}
		if c.Distinct {
			seen = map[string]struct{}{}
		}
		for k, b := range g.buckets {
			if k <= idx-int64(n) {
				delete(g.buckets, k)
				continue
			}
			if k > idx {
				continue
			}
			total += b.n
			for v := range b.values {
				seen[v] = struct{}{}
			}
		}
		if c.Distinct {
			total = len(seen)
		}
		out[i].N = total
		if total >= c.Threshold && (g.crossed < 0 || idx-g.crossed >= int64(n)) {
			g.crossed, out[i].First = idx, true
		}
	}
	return out, nil
}

// sweep forgets groups whose newest bucket has left their window.
func (m *Memory) sweep(at time.Time) {
	for k, g := range m.groups {
		width, _ := detect.InLineBuckets(g.window)
		if at.Sub(g.last) > g.window+width {
			delete(m.groups, k)
		}
	}
	m.swept = at
}

// Groups is how many groups the counter keeps, for tests.
func (m *Memory) Groups() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.groups)
}
