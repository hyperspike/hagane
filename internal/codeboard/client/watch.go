package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

// WatchOptions tunes Watch.
type WatchOptions struct {
	// Debounce waits for git to finish a burst of writes (a rebase, a
	// merge) before syncing once. Default 750ms.
	Debounce time.Duration
	// Poll re-reads HEAD periodically in case a file event was missed
	// (network file systems, refs moved by another worktree). Default 30s.
	Poll time.Duration
	// Stop, when closed, ends Watch between syncs: unlike cancelling ctx,
	// it lets a sync in flight finish (a daemon draining for an upgrade).
	Stop <-chan struct{}
}

// Watch syncs now, then whenever HEAD moves: a commit, checkout, merge,
// rebase or reset. It watches the git directory (HEAD, packed-refs) and its
// logs directory (git appends the HEAD reflog on every move), with a slow
// poll as a backstop. Sync failures are logged and retried on the next
// move or poll; Watch returns only when ctx ends or o.Stop closes.
func (s *Syncer) Watch(ctx context.Context, o WatchOptions) error {
	if o.Debounce <= 0 {
		o.Debounce = 750 * time.Millisecond
	}
	if o.Poll <= 0 {
		o.Poll = 30 * time.Second
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	for _, dir := range []string{s.Repo.GitDir, filepath.Join(s.Repo.GitDir, "logs")} {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			if err := w.Add(dir); err != nil {
				s.logger().Warn("watch", "dir", dir, "err", err)
			}
		}
	}

	var lastHead Head
	var retryAt time.Time
	sync := func(reason string) {
		head, err := s.Repo.Head()
		if err == nil && head == lastHead && retryAt.IsZero() {
			return
		}
		if !retryAt.IsZero() && time.Now().Before(retryAt) {
			return
		}
		retryAt = time.Time{}
		out, err := s.Sync(ctx)
		var apiErr *APIError
		switch {
		case errors.Is(err, context.Canceled):
			return
		case errors.As(err, &apiErr) && apiErr.RetryAfter > 0:
			retryAt = time.Now().Add(apiErr.RetryAfter)
			s.logger().Warn("sync deferred", "reason", reason, "retry_after", apiErr.RetryAfter.String(), "err", err)
			return
		case err != nil:
			// Retry on the next poll even if HEAD does not move.
			retryAt = time.Now()
			s.logger().Error("sync failed", "reason", reason, "err", err)
			return
		}
		lastHead = head
		attrs := []any{"reason", reason, "action", out.Action, "ref", out.Ref, "commit", short(out.Commit)}
		if out.Reason != "" {
			attrs = append(attrs, "detail", out.Reason)
		}
		if out.Result != nil {
			attrs = append(attrs, "full", out.Full, "files", out.Result.FilesChanged, "removed", out.Result.FilesRemoved,
				"nodes", out.Result.NodesWritten, "edges", out.Result.EdgesWritten)
		}
		s.logger().Info("sync", attrs...)
	}

	sync("start")
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	poll := time.NewTicker(o.Poll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-o.Stop:
			return nil
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) != 0 {
				debounce.Reset(o.Debounce)
			}
		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			s.logger().Warn("watch", "err", err)
		case <-debounce.C:
			sync("git")
		case <-poll.C:
			sync("poll")
		}
	}
}
