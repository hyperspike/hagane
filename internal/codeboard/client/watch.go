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
	// merge) before indexing once. Default 750ms.
	Debounce time.Duration
	// Poll re-reads HEAD periodically in case a file event was missed
	// (network file systems, refs moved by another worktree). Default 30s.
	Poll time.Duration
	// Stop, when closed, ends Watch between indexes (a daemon draining
	// for an upgrade).
	Stop <-chan struct{}
}

// Watch indexes now, then whenever HEAD moves: a commit, checkout, merge,
// rebase or reset. It watches the git directory (HEAD, packed-refs) and its
// logs directory (git appends the HEAD reflog on every move), with a slow
// poll as a backstop. Failures are logged and retried on the next move or
// poll; Watch returns only when ctx ends or o.Stop closes.
func (x *Indexer) Watch(ctx context.Context, o WatchOptions) error {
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
	for _, dir := range []string{x.Repo.GitDir, filepath.Join(x.Repo.GitDir, "logs")} {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			if err := w.Add(dir); err != nil {
				x.logger().Warn("watch", "dir", dir, "err", err)
			}
		}
	}

	var lastHead Head
	failed := false
	sync := func(reason string) {
		head, err := x.Repo.Head()
		if err == nil && head == lastHead && !failed {
			return
		}
		out, err := x.Index(ctx)
		switch {
		case errors.Is(err, context.Canceled):
			return
		case err != nil:
			failed = true // retry on the next poll even if HEAD does not move
			x.logger().Error("index failed", "reason", reason, "err", err)
			return
		}
		failed, lastHead = false, head
		x.logger().Info("index", "reason", reason, "action", out.Action, "ref", out.Ref, "commit", short(out.Commit))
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
			x.logger().Warn("watch", "err", err)
		case <-debounce.C:
			sync("git")
		case <-poll.C:
			sync("poll")
		}
	}
}
