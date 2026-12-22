package client

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// Indexer keeps one worktree's local graph index at its checked-out
// commit, and tells the agent hooks which files that graph holds. It
// uploads nothing: Hagane builds graphs from pushes.
type Indexer struct {
	Repo  *Repo
	Local *LocalGraph
	// Extractors defaults to every language's.
	Extractors []extract.Extractor
	Logger     *slog.Logger
	// Guard, when set, records each index for the agent hooks (guard.go).
	Guard *Guard

	mu   sync.Mutex
	last Outcome
}

// Outcome reports one index.
type Outcome struct {
	Time   time.Time `json:"time"`
	Commit string    `json:"commit,omitempty"`
	Ref    string    `json:"ref,omitempty"`
	Action string    `json:"action"` // indexed | up_to_date | skipped | failed
	Reason string    `json:"reason,omitempty"`
}

// Last is the latest Index's outcome.
func (x *Indexer) Last() Outcome {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.last
}

func (x *Indexer) logger() *slog.Logger {
	if x.Logger != nil {
		return x.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// Index brings the local index to HEAD. Extraction runs in the background
// (LocalGraph.indexed) when the commit has no snapshot yet.
func (x *Indexer) Index(ctx context.Context) (out Outcome, err error) {
	defer func() {
		out.Time = time.Now()
		if err != nil {
			out.Action, out.Reason = "failed", err.Error()
		}
		x.mu.Lock()
		x.last = out
		x.mu.Unlock()
	}()
	head, err := x.Repo.Head()
	if errors.Is(err, ErrNoCommits) {
		return Outcome{Action: "skipped", Reason: err.Error()}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	out = Outcome{Commit: head.Commit, Ref: head.Ref, Action: "indexed"}
	if head.Ref == "HEAD" {
		out.Action, out.Reason = "skipped", "detached HEAD; check out a branch"
		return out, nil
	}
	if st, ok := x.Local.Status(); ok && st.Commit == head.Commit && st.Ref == head.Ref {
		out.Action = "up_to_date"
		return out, nil
	}
	// A watcher's repository stays open for the session; reopen it so a
	// repack since (git gc) cannot wedge every index with "object not
	// found".
	if err := x.Repo.Reopen(); err != nil {
		return out, err
	}
	x.Local.indexed(ctx, indexInput{head: head, extract: func(ctx context.Context) ([]codegraph.File, fs.FS, error) {
		files, fsys, err := x.extractAt(ctx, head)
		if err == nil {
			x.recordStatus(head, files)
		}
		return files, fsys, err
	}})
	return out, nil
}

func (x *Indexer) extractAt(ctx context.Context, head Head) ([]codegraph.File, fs.FS, error) {
	fsys, err := x.Repo.TreeFS(head.Commit)
	if err != nil {
		return nil, nil, err
	}
	xs := x.Extractors
	if len(xs) == 0 {
		xs = languages.All()
	}
	start := time.Now()
	res, err := extract.Extract(ctx, extract.Options{Root: x.Repo.Root, FS: fsys}, xs...)
	if err != nil {
		return nil, nil, err
	}
	for _, w := range res.Warnings {
		x.logger().Warn("extraction", "warning", w)
	}
	x.logger().Info("extracted", "commit", short(head.Commit), "files", len(res.Files), "duration", time.Since(start).String())
	return res.Files, fsys, nil
}

// recordStatus tells the agent hooks which commit and files the graph
// holds. A failure only costs hints, so it is logged, not returned.
func (x *Indexer) recordStatus(head Head, files []codegraph.File) {
	if x.Guard == nil {
		return
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	slices.Sort(paths)
	if err := x.Guard.SaveStatus(GraphStatus{Ref: head.Ref, Commit: head.Commit, SyncedAt: time.Now(), Files: paths}); err != nil {
		x.logger().Warn("record graph status for agent hooks", "err", err)
	}
}
