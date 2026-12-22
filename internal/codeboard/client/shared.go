package client

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Shared is what sessions in one process share. An in-process `client run`
// has its own; a daemon shares one across every shim it serves
// (docs/decisions/client-daemon.md).
type Shared struct {
	Transports *TransportPool
	Watchers   *WatcherPool
	Tools      *ToolCache
}

// NewShared is an empty Shared whose watchers run until ctx ends.
func NewShared(ctx context.Context, logger *slog.Logger) *Shared {
	return &Shared{Transports: &TransportPool{}, Watchers: NewWatcherPool(ctx, logger), Tools: &ToolCache{}}
}

// TransportPool shares one HTTP transport, and so one HTTP/2 connection,
// per server, CA file and token. Different tokens never share a
// connection.
type TransportPool struct {
	mu sync.Mutex
	m  map[string]http.RoundTripper
}

// Get is the transport for server, trusting caFile, used with token.
func (p *TransportPool) Get(server, caFile, token string) (http.RoundTripper, error) {
	key := server + "\x00" + caFile + "\x00" + fingerprint(token)
	p.mu.Lock()
	defer p.mu.Unlock()
	if rt, ok := p.m[key]; ok {
		return rt, nil
	}
	rt, err := TransportWithCA(caFile)
	if err != nil {
		return nil, err
	}
	if p.m == nil {
		p.m = map[string]http.RoundTripper{}
	}
	p.m[key] = rt
	return rt, nil
}

// WatchKey identifies one worktree's watcher: the same worktree synced to
// another server, scope, repository name or as another user is another
// watcher (the sync state lock still serializes them).
type WatchKey struct {
	GitDir, Server, CAFile, Scope, Repo string
	// TokenFP is the user token's fingerprint, never the token.
	TokenFP string
}

type watcher struct {
	key       WatchKey
	syncer    *Syncer
	identity  *Identity
	refs      int
	pinned    bool
	followers []*Identity
	stop      chan struct{}
	done      chan struct{}
	since     time.Time
}

// WatcherPool runs one Syncer.Watch per WatchKey while anyone holds it:
// sessions in the worktree, or a pin from the daemon's watch list.
type WatcherPool struct {
	ctx    context.Context
	logger *slog.Logger
	mu     sync.Mutex
	m      map[WatchKey]*watcher
	// draining refuses new watchers once Drain has begun.
	draining bool
}

// NewWatcherPool runs watchers until ctx ends.
func NewWatcherPool(ctx context.Context, logger *slog.Logger) *WatcherPool {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &WatcherPool{ctx: ctx, logger: logger, m: map[WatchKey]*watcher{}}
}

// Acquire holds key's watcher, starting it with newSyncer when none runs.
// newSyncer's Identity argument is the watcher's own, which follows the
// most recent session attached (follower), so syncs are attributed to a
// live agent while there is one. A nil follower holds the watcher without
// an agent (the watch list). release drops the hold; the last release
// stops the watcher once any sync in flight finishes.
func (p *WatcherPool) Acquire(key WatchKey, follower *Identity, newSyncer func(*Identity) *Syncer) (s *Syncer, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.m[key]
	if !ok {
		w = &watcher{key: key, identity: &Identity{}, stop: make(chan struct{}), done: make(chan struct{}), since: time.Now()}
		w.syncer = newSyncer(w.identity)
		p.m[key] = w
		if p.draining {
			close(w.done) // never started: the pool is shutting down
		} else {
			go p.run(w)
		}
	}
	w.refs++
	if follower != nil {
		w.followers = append(w.followers, follower)
		w.identity.Follow(follower)
	} else {
		w.pinned = true
	}
	var once sync.Once
	return w.syncer, func() { once.Do(func() { p.release(w, follower) }) }
}

func (p *WatcherPool) run(w *watcher) {
	defer close(w.done)
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	if err := w.syncer.Watch(ctx, WatchOptions{Stop: w.stop}); err != nil {
		p.logger.Error("watch stopped", "worktree", w.syncer.Repo.Root, "err", err)
	}
}

func (p *WatcherPool) release(w *watcher, follower *Identity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.refs--
	if follower != nil {
		if i := slices.Index(w.followers, follower); i >= 0 {
			w.followers = slices.Delete(w.followers, i, i+1)
		}
		var next *Identity
		if n := len(w.followers); n > 0 {
			next = w.followers[n-1]
		}
		w.identity.Follow(next)
	} else {
		w.pinned = false
	}
	// Drain may have stopped it already, and a newer watcher may hold its
	// key.
	if w.refs > 0 || p.m[w.key] != w {
		return
	}
	delete(p.m, w.key)
	close(w.stop)
}

// Drain stops every watcher, letting syncs in flight finish for up to
// timeout, and refuses new ones.
func (p *WatcherPool) Drain(timeout time.Duration) {
	p.mu.Lock()
	p.draining = true
	ws := make([]*watcher, 0, len(p.m))
	for _, w := range p.m {
		ws = append(ws, w)
		close(w.stop)
	}
	p.m = map[WatchKey]*watcher{}
	p.mu.Unlock()
	deadline := time.After(timeout)
	for _, w := range ws {
		select {
		case <-w.done:
		case <-deadline:
			p.logger.Warn("drain: a sync is still running; abandoning it", "worktree", w.syncer.Repo.Root)
			return
		}
	}
}

// WatcherStatus describes one running watcher.
type WatcherStatus struct {
	Worktree string    `json:"worktree"`
	Scope    string    `json:"scope"`
	Repo     string    `json:"repo"`
	Server   string    `json:"server"`
	Sessions int       `json:"sessions"`
	Pinned   bool      `json:"pinned"`
	Since    time.Time `json:"since"`
	LastSync Outcome   `json:"last_sync"`
}

// Status lists the running watchers.
func (p *WatcherPool) Status() []WatcherStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]WatcherStatus, 0, len(p.m))
	for _, w := range p.m {
		out = append(out, WatcherStatus{Worktree: w.syncer.Repo.Root, Scope: w.key.Scope, Repo: w.key.Repo,
			Server: w.key.Server, Sessions: len(w.followers), Pinned: w.pinned, Since: w.since, LastSync: w.syncer.Last()})
	}
	slices.SortFunc(out, func(a, b WatcherStatus) int {
		if a.Worktree < b.Worktree {
			return -1
		}
		if a.Worktree > b.Worktree {
			return 1
		}
		return 0
	})
	return out
}

// Len is the number of running watchers.
func (p *WatcherPool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.m)
}
