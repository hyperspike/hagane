package wake

import (
	"context"
	"testing"
	"time"
)

// A nil Hub wakes nothing, and its pollers tick.
func TestNil(t *testing.T) {
	var h *Hub
	h.Wake(Events)
	p := h.Subscribe(Events)
	start := time.Now()
	if !p.Wait(context.Background(), 20*time.Millisecond) {
		t.Fatal("Wait ended")
	}
	if d := time.Since(start); d < 20*time.Millisecond {
		t.Fatalf("a nil hub's poller woke after %s, before its tick", d)
	}
	if h.Live() {
		t.Fatal("a nil hub is live")
	}
}

// Wake wakes the pollers of its name, all of them without one, once
// however often it's called, and no sooner than Gap after the last run.
func TestWake(t *testing.T) {
	ctx := context.Background()
	h := New()
	ev, am := h.Subscribe(Events), h.Subscribe(AutoMerge, Actions)
	woken := func(p *Poller) bool {
		select {
		case <-p.c:
			return true
		default:
			return false
		}
	}
	h.Wake(Events)
	if !woken(ev) || woken(am) {
		t.Fatal("events woke the wrong pollers")
	}
	h.Wake(Actions)
	h.Wake(Actions)
	if woken(ev) || !woken(am) || woken(am) {
		t.Fatal("actions woke the wrong pollers, or twice")
	}
	h.Wake("")
	if !woken(ev) || !woken(am) {
		t.Fatal("waking all missed one")
	}

	// A woken Wait returns at once the first time, and after Gap the next.
	h.Wake(Events)
	start := time.Now()
	if !ev.Wait(ctx, time.Hour) || time.Since(start) > Gap/2 {
		t.Fatalf("a woken poller waited %s", time.Since(start))
	}
	h.Wake(Events)
	start = time.Now()
	if !ev.Wait(ctx, time.Hour) {
		t.Fatal("Wait ended")
	}
	if d := time.Since(start); d < Gap*3/4 || d > Gap*4 {
		t.Fatalf("a poller woken again ran after %s, want about %s", d, Gap)
	}

	// An ended context ends Wait.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if ev.Wait(cctx, time.Hour) {
		t.Fatal("Wait didn't end with its context")
	}
}

// While the listener is live, a poller's tick grows to Idle, though a
// deadline still bounds it; while not, it ticks as asked.
func TestTick(t *testing.T) {
	ctx := context.Background()
	h := New()
	p := h.Subscribe(Events)
	start := time.Now()
	p.Wait(ctx, 10*time.Millisecond)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("not live, the tick took %s", d)
	}
	h.live.Store(true)
	done := make(chan struct{})
	go func() {
		p.Wait(ctx, 10*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("live, a poller ticked after its old interval")
	case <-time.After(200 * time.Millisecond):
	}
	h.Wake(Events)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a woken live poller didn't run")
	}
	start = time.Now()
	p.WaitBy(ctx, 10*time.Millisecond, time.Now().Add(Gap+50*time.Millisecond))
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a deadline didn't bound the live tick: %s", d)
	}
}
