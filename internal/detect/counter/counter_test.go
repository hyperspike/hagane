package counter

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/detect"
)

var ctx = context.Background()

// behaves checks a counter, made by mk (two of them share counts when
// they share a store), as every counter must.
func behaves(t *testing.T, mk func() detect.Counter) {
	t.Helper()
	t0 := time.Date(2026, 12, 29, 10, 0, 30, 0, time.UTC)
	key := t.Name() + "/" + strconv.FormatInt(time.Now().UnixNano(), 10)
	a, b := mk(), mk()
	add := func(c detect.Counter, at time.Time, cs ...detect.Count) []detect.Counted {
		t.Helper()
		got, err := c.Add(ctx, at, cs)
		if err != nil || len(got) != len(cs) {
			t.Fatalf("add: %v %v", got, err)
		}
		return got
	}
	th := detect.Count{Key: key + "/t", Window: 10 * time.Minute, Threshold: 3}
	di := detect.Count{Key: key + "/d", Window: time.Hour, Threshold: 3, Distinct: true}
	dv := func(v string) detect.Count { c := di; c.Value = v; return c }

	// A threshold: three in ten minutes, the third the first crossing.
	for i, want := range []detect.Counted{{N: 1}, {N: 2}, {N: 3, First: true}, {N: 4}} {
		if got := add(a, t0.Add(time.Duration(i)*time.Minute), th)[0]; got != want {
			t.Fatalf("threshold %d: %+v, want %+v", i, got, want)
		}
	}
	// Ten minutes past the first, it has left the window.
	if got := add(a, t0.Add(10*time.Minute), th)[0]; got.N != 4 || got.First {
		t.Fatalf("a window on: %+v, want 4 (the first gone, this one in)", got)
	}
	// A window's length after its crossing, a crossing is a first again.
	if got := add(a, t0.Add(12*time.Minute), th)[0]; got.N != 3 || !got.First {
		t.Fatalf("crossing again a window later: %+v", got)
	}

	// Distinct: the same value is counted once, in one call with the
	// threshold's count.
	got := add(a, t0, dv("r1"), dv("r1"))
	if got[0].N != 1 || got[1].N != 1 {
		t.Fatalf("one value twice: %+v", got)
	}
	add(a, t0.Add(time.Minute), dv("r2"))
	if got := add(a, t0.Add(2*time.Minute), dv("r3"))[0]; got.N != 3 || !got.First {
		t.Fatalf("the third repo: %+v", got)
	}
	if got := add(a, t0.Add(3*time.Minute), dv("r2"))[0]; got.N != 3 || got.First {
		t.Fatalf("a repo again: %+v", got)
	}
	// An hour on, the window has slid past the first two.
	if got := add(a, t0.Add(time.Hour), dv("r4"))[0]; got.N != 3 || got.First {
		t.Fatalf("an hour on: %+v, want r2, r3, r4", got)
	}

	// Shared: b sees a's counts when they share a store.
	if _, shares := a.(*Valkey); shares {
		if got := add(b, t0.Add(4*time.Minute), dv("r5"))[0]; got.N != 4 {
			t.Fatalf("the other process: %+v, want a's 3 and its 1", got)
		}
	} else if got := add(b, t0.Add(4*time.Minute), dv("r5"))[0]; got.N != 1 {
		t.Fatalf("another process's memory: %+v, want its own 1", got)
	}
}

func TestMemory(t *testing.T) {
	t.Parallel()
	behaves(t, func() detect.Counter { return NewMemory() })
	m := NewMemory()
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if _, err := m.Add(ctx, at, []detect.Count{{Key: "k", Window: time.Hour, Threshold: 1}}); err != nil {
		t.Fatal(err)
	}
	// Swept once its window and a bucket have passed.
	if _, err := m.Add(ctx, at.Add(2*time.Hour), []detect.Count{{Key: "other", Window: time.Minute, Threshold: 1}}); err != nil {
		t.Fatal(err)
	}
	if m.Groups() != 1 {
		t.Fatalf("%d groups kept, want the one in its window", m.Groups())
	}
}

func TestValkey(t *testing.T) {
	t.Parallel()
	if os.Getenv("HAGANE_TEST_NO_DOCKER") != "" {
		t.Skip("no Docker")
	}
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: testcontainers.ContainerRequest{
		Image: "valkey/valkey:8.1-alpine", ExposedPorts: []string{"6379/tcp"},
		WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(60 * time.Second)}, Started: true})
	if err != nil {
		t.Fatalf("valkey: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	ep, err := c.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	vc, err := cache.Open(ctx, cache.Config{URL: "valkey://" + ep})
	if err != nil {
		t.Fatal(err)
	}
	behaves(t, func() detect.Counter { return NewValkey(vc.Client) })

	// Keys share their count's hash tag, and go once their window has.
	keys, err := vc.Client.Do(ctx, vc.Client.B().Keys().Pattern(Prefix+"*").Build()).AsStrSlice()
	if err != nil || len(keys) == 0 {
		t.Fatalf("keys %v %v", keys, err)
	}
	for _, k := range keys {
		ttl, err := vc.Client.Do(ctx, vc.Client.B().Pttl().Key(k).Build()).AsInt64()
		if err != nil || ttl <= 0 || ttl > (time.Hour+2*time.Minute).Milliseconds() {
			t.Errorf("%s expires in %dms (%v)", k, ttl, err)
		}
	}

	// Valkey gone: an error, never a count of this process's.
	vc.Close()
	if _, err := NewValkey(vc.Client).Add(ctx, time.Now(), []detect.Count{{Key: "x", Window: time.Minute, Threshold: 1}}); err == nil {
		t.Fatal("no error with Valkey closed")
	}
}
