package client

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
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

// WatchKey identifies one worktree's watcher: the same worktree indexed
// for another Hagane or repository is another watcher.
type WatchKey struct {
	GitDir, URL, Owner, Repo string
}

type watcher struct {
	key      WatchKey
	indexer  *Indexer
	sessions int
	pinned   bool
	stop     chan struct{}
	done     chan struct{}
	since    time.Time
}

// WatcherPool runs one Indexer.Watch per WatchKey while anyone holds it:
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

// Acquire holds key's watcher, starting it with newIndexer when none
// runs: for a session, or pinned (the watch list). release drops the
// hold; the last release stops the watcher.
func (p *WatcherPool) Acquire(key WatchKey, pin bool, newIndexer func() *Indexer) (x *Indexer, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.m[key]
	if !ok {
		w = &watcher{key: key, stop: make(chan struct{}), done: make(chan struct{}), since: time.Now()}
		w.indexer = newIndexer()
		p.m[key] = w
		if p.draining {
			close(w.done) // never started: the pool is shutting down
		} else {
			go p.run(w)
		}
	}
	if pin {
		w.pinned = true
	} else {
		w.sessions++
	}
	var once sync.Once
	return w.indexer, func() { once.Do(func() { p.release(w, pin) }) }
}

func (p *WatcherPool) run(w *watcher) {
	defer close(w.done)
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	if err := w.indexer.Watch(ctx, WatchOptions{Stop: w.stop}); err != nil {
		p.logger.Error("watch stopped", "worktree", w.indexer.Repo.Root, "err", err)
	}
}

func (p *WatcherPool) release(w *watcher, pin bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pin {
		w.pinned = false
	} else {
		w.sessions--
	}
	// Drain may have stopped it already, and a newer watcher may hold its
	// key.
	if w.sessions > 0 || w.pinned || p.m[w.key] != w {
		return
	}
	delete(p.m, w.key)
	close(w.stop)
}

// Drain stops every watcher, waiting for up to timeout, and refuses new
// ones.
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
			p.logger.Warn("drain: a watcher is still running; abandoning it", "worktree", w.indexer.Repo.Root)
			return
		}
	}
}

// WatcherStatus describes one running watcher.
type WatcherStatus struct {
	Worktree  string    `json:"worktree"`
	Repo      string    `json:"repo"` // owner/repo
	URL       string    `json:"url"`
	Sessions  int       `json:"sessions"`
	Pinned    bool      `json:"pinned"`
	Since     time.Time `json:"since"`
	LastIndex Outcome   `json:"last_index"`
}

// Status lists the running watchers.
func (p *WatcherPool) Status() []WatcherStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]WatcherStatus, 0, len(p.m))
	for _, w := range p.m {
		out = append(out, WatcherStatus{Worktree: w.indexer.Repo.Root, Repo: w.key.Owner + "/" + w.key.Repo, URL: w.key.URL,
			Sessions: w.sessions, Pinned: w.pinned, Since: w.since, LastIndex: w.indexer.Last()})
	}
	slices.SortFunc(out, func(a, b WatcherStatus) int { return strings.Compare(a.Worktree, b.Worktree) })
	return out
}

// Len is the number of running watchers.
func (p *WatcherPool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.m)
}
