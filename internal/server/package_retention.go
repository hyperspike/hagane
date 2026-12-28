package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Retention and the collection window (R3, docs/design/registry.md §8).

// packageRetainBatch is how many repos one call of hagane_package_retain
// looks at.
const packageRetainBatch = 50

// RetainPackages applies every repo's retention rules once, and gives
// how many tags and manifests went. The worker calls it; tests too. The
// dependency proxy's cache is expired in the same round (ExpireProxy,
// ExpireProxyPackages).
func (s *Server) RetainPackages(ctx context.Context) (int64, error) {
	if err := s.ExpireProxy(ctx); err != nil {
		return 0, err
	}
	if err := s.ExpireProxyPackages(ctx); err != nil {
		return 0, err
	}
	var total int64
	round, now := time.Now(), s.now()
	for {
		n, err := s.store.Queries().PackageRetain(ctx, db.PackageRetainParams{Now: now, Round: round, Lim: packageRetainBatch})
		if err != nil || n < 0 {
			return total, err
		}
		total += n
	}
}

// ExpireProxy deletes what nobody has pulled through the dependency proxy
// for its upstream's cache_days (00332). Its bytes are then the
// collector's. It's a cache, so it isn't audited: a log line says what
// went.
func (s *Server) ExpireProxy(ctx context.Context) error {
	n, err := s.store.Queries().ProxyExpire(ctx, s.now())
	if err == nil && n.Tags+n.Manifests+n.Blobs > 0 {
		slog.InfoContext(ctx, "registry: the dependency proxy's cache expired", "tags", n.Tags, "manifests", n.Manifests, "blobs", n.Blobs)
	}
	return err
}

// RunPackageRetention applies retention every interval until ctx ends.
func (s *Server) RunPackageRetention(ctx context.Context, every time.Duration) {
	if s.registry == nil && s.blobs == nil {
		return
	}
	for {
		var n int64
		if err := metrics.Run(ctx, "package_retention", func(ctx context.Context) (err error) { n, err = s.RetainPackages(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("registry: retention", "err", err)
		} else if n > 0 {
			slog.Info("registry: retention deleted", "tags_and_versions", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// collectionWindow caches whether the operator's window is open: each
// replica reads it at most every few seconds.
type collectionWindow struct {
	mu    sync.Mutex
	read  time.Time
	until time.Time // zero: closed
}

// collectionCache is how long a replica trusts what it read.
const collectionCache = 5 * time.Second

// CollectingUntil is when the collection window closes, or zero when it
// isn't open.
func (s *Server) CollectingUntil(ctx context.Context) (time.Time, error) {
	c := &s.registry.collecting
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.read.IsZero() && time.Since(c.read) < collectionCache {
		if !c.until.IsZero() && !c.until.After(s.now()) {
			return time.Time{}, nil
		}
		return c.until, nil
	}
	until, err := s.store.Queries().RegistryWindow(ctx, s.now())
	if err != nil {
		return time.Time{}, err
	}
	c.read, c.until = time.Now(), time.Time{}
	if until.After(time.Unix(0, 0)) {
		c.until = until
	}
	return c.until, nil
}

// SetCollectionWindow opens the window until until, or closes it with
// the zero time, and forgets what this replica read.
func (s *Server) SetCollectionWindow(ctx context.Context, until time.Time, by string) error {
	if _, err := SetCollectionWindow(ctx, s.store.Queries(), until, by, s.now()); err != nil {
		return err
	}
	if s.registry != nil {
		s.registry.collecting.mu.Lock()
		s.registry.collecting.read = time.Time{}
		s.registry.collecting.mu.Unlock()
	}
	return nil
}

// SetCollectionWindow is the operator's command's: it gives when the
// window was to close, zero when it was closed.
func SetCollectionWindow(ctx context.Context, q *db.Queries, until time.Time, by string, now time.Time) (time.Time, error) {
	arg := db.RegistryWindowSetParams{By: by, Now: now}
	if !until.IsZero() {
		arg.Until = &until
	}
	was, err := q.RegistryWindowSet(ctx, arg)
	if err != nil || !was.After(time.Unix(0, 0)) {
		return time.Time{}, err
	}
	return was, nil
}

// refuseWhileCollecting refuses a push while the window is open, so that
// distribution's collector sees no uploads: 503, which clients retry.
func (s *Server) refuseWhileCollecting(w http.ResponseWriter, r *http.Request) error {
	until, err := s.CollectingUntil(r.Context())
	if err != nil || until.IsZero() {
		return err
	}
	wait := int(min(until.Sub(s.now()), time.Hour).Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(wait))
	return &registryError{status: http.StatusServiceUnavailable, code: "UNAVAILABLE",
		msg: "The registry is collecting garbage until " + until.UTC().Format(time.RFC3339) + ": pushes wait until then, pulls go on."}
}
