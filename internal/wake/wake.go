// Package wake wakes a process's pollers when the database says there is
// work for them (NOTIFY hagane_wake, from triggers: migration 00180),
// rather than at their next tick (docs/design/caching.md §3).
//
// A poller is correct without it. While the listener is connected, a
// poller's tick grows to Idle, since a write that makes it work wakes it;
// while it isn't, the poller ticks as it always has. A reconnect wakes
// every poller, since notices may have been missed meanwhile.
package wake

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Channel is the notification channel; a notice's payload is the name of
// the poller it wakes.
const Channel = "hagane_wake"

// The pollers' names, as the triggers send them.
const (
	Events    = "events"
	AutoMerge = "auto_merge"
	Restacks  = "restacks"
	Actions   = "actions"
	Webhooks  = "webhooks"
)

// Idle is how long a poller sleeps while the listener is connected and
// nothing wakes it: the fallback for a notice that never comes.
const Idle = 30 * time.Second

// Gap is the least time between a poller's runs when it is woken, so that
// a burst of writes is one run, and steady writes don't turn each replica's
// pollers into a loop.
const Gap = 250 * time.Millisecond

// Hub is a process's wake-ups. The zero Hub, and a nil one, never wake
// anything, and their pollers tick as before.
type Hub struct {
	mu   sync.Mutex
	subs map[string][]chan struct{}
	live atomic.Bool
}

// New is a Hub with no listener yet (Listen).
func New() *Hub { return &Hub{} }

// Poller is one poller's wake-ups.
type Poller struct {
	h    *Hub
	c    chan struct{}
	last time.Time
}

// Subscribe is a poller woken by notices for any of names.
func (h *Hub) Subscribe(names ...string) *Poller {
	p := &Poller{h: h, c: make(chan struct{}, 1)}
	if h == nil {
		return p
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[string][]chan struct{}{}
	}
	for _, n := range names {
		h.subs[n] = append(h.subs[n], p.c)
	}
	return p
}

// Wake wakes the pollers subscribed to name; without a name, every poller.
// A poller already woken stays woken once.
func (h *Hub) Wake(name string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for n, cs := range h.subs {
		if name != "" && n != name {
			continue
		}
		for _, c := range cs {
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}
}

// Live says whether the listener is connected, so that notices arrive.
func (h *Hub) Live() bool { return h != nil && h.live.Load() }

// Wait waits until p is woken, or until its tick: every, or Idle while the
// listener is connected (or every, when that is longer). It returns false
// when ctx ends. A wake-up comes no sooner than Gap after the last Wait
// returned.
func (p *Poller) Wait(ctx context.Context, every time.Duration) bool {
	return p.wait(ctx, every, 0)
}

func (p *Poller) wait(ctx context.Context, every, by time.Duration) bool {
	tick := every
	if p.h.Live() && Idle > tick {
		tick = Idle
	}
	if by > 0 && by < tick {
		tick = by
	}
	t := time.NewTimer(tick)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-p.c:
		if d := Gap - time.Since(p.last); d > 0 {
			g := time.NewTimer(d)
			select {
			case <-ctx.Done():
				g.Stop()
				return false
			case <-g.C:
			}
		}
		// A notice that came while waiting out the gap is this run's.
		select {
		case <-p.c:
		default:
		}
	}
	p.last = time.Now()
	return true
}

// WaitBy is Wait, ticking no later than by as well: for a poller with
// work due at a time no write announces, such as a schedule.
func (p *Poller) WaitBy(ctx context.Context, every time.Duration, by time.Time) bool {
	return p.wait(ctx, every, time.Until(by))
}

// Listen relays NOTIFY hagane_wake to the pollers until ctx ends,
// listening again after losing its connection.
func (h *Hub) Listen(ctx context.Context, pool *pgxpool.Pool) {
	for {
		err := h.listen(ctx, pool)
		h.live.Store(false)
		h.Wake("")
		if ctx.Err() != nil {
			return
		}
		slog.Warn("wake: lost the notification connection; polling on ticks", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (h *Hub) listen(ctx context.Context, pool *pgxpool.Pool) error {
	pc, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection is in LISTEN mode for good: don't give it back.
	conn := pc.Hijack()
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	h.live.Store(true)
	h.Wake("")
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return errors.Join(err, ctx.Err())
			}
			return err
		}
		h.Wake(n.Payload)
	}
}
