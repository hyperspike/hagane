package signals

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Channel is the NOTIFY channel cb_signal_fan_out notifies. Its payload is
// a signal id and nothing else.
const Channel = "codeboard_signal"

// ErrDraining ends subscriptions when the server shuts down.
var ErrDraining = errors.New("server is draining")

// Hub holds this replica's one LISTEN connection and wakes the open signal
// streams. A wake-up carries nothing: each stream then reads its own
// deliveries through RLS as its subscriber, so the listening connection,
// which sees every tenant's notifications, never decides who sees what.
// Streams never hold a pool connection while they wait.
type Hub struct {
	pool   *pgxpool.Pool
	logger *slog.Logger

	mu       sync.Mutex
	subs     map[*Subscription]struct{}
	started  bool
	draining bool
	done     chan struct{}
}

// Subscription is one stream's wake-up channel.
type Subscription struct {
	// C receives a value when a signal may be waiting; values coalesce.
	C chan struct{}
	// Done is closed when the hub drains.
	Done chan struct{}
	hub  *Hub
}

// Close removes the subscription.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	delete(s.hub.subs, s)
	s.hub.mu.Unlock()
}

// NewHub returns a hub; Start begins listening.
func NewHub(pool *pgxpool.Pool, logger *slog.Logger) *Hub {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Hub{pool: pool, logger: logger, subs: map[*Subscription]struct{}{}, done: make(chan struct{})}
}

// Start listens until ctx ends, reconnecting with backoff. It is safe to
// call more than once.
func (h *Hub) Start(ctx context.Context) {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return
	}
	h.started = true
	h.mu.Unlock()
	go h.listen(ctx)
}

// Subscribe registers a stream. It fails once the hub is draining.
func (h *Hub) Subscribe() (*Subscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.draining {
		return nil, ErrDraining
	}
	s := &Subscription{C: make(chan struct{}, 1), Done: h.done, hub: h}
	h.subs[s] = struct{}{}
	return s, nil
}

// Drain ends every subscription; clients reconnect to another replica.
func (h *Hub) Drain() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.draining {
		h.draining = true
		close(h.done)
	}
}

// wake signals every subscription without blocking.
func (h *Hub) wake() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		select {
		case s.C <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) listen(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := h.listenOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		h.logger.Warn("signal listener reconnecting", "err", err, "in", backoff.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (h *Hub) listenOnce(ctx context.Context) error {
	pc, err := h.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// Take the connection out of the pool for good: it carries the
	// LISTEN, and no request may ever run on it.
	conn := pc.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	// Anything sent while the listener was down is caught by a wake-up
	// now; streams also re-read on every heartbeat.
	h.wake()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if n.Channel == Channel {
			h.wake()
		}
	}
}
