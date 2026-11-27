package client

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"vouchersecurity.com/codeboard/internal/extract"
)

// change is one path a commit changed, compared with its parent:
// From is set when the path was renamed from From.
type change struct {
	Path string `json:"p"`
	From string `json:"f,omitempty"`
}

// HistoryCache keeps each commit's changed paths, keyed by commit hash, so
// after the first sync a new commit costs one tree diff. A commit's diff
// against its parent never changes, so entries never go stale.
type HistoryCache struct {
	file    string
	entries map[string][]change
	dirty   bool
}

// historyCache opens the cache for one synced ref; a missing or corrupt
// file starts empty.
func (s StateStore) historyCache(server, scope, repo, ref string) *HistoryCache {
	c := &HistoryCache{file: s.path(server, scope, repo, ref) + ".history.json", entries: map[string][]change{}}
	if b, err := os.ReadFile(c.file); err == nil {
		if json.Unmarshal(b, &c.entries) != nil {
			c.entries = map[string][]change{}
		}
	}
	return c
}

// save keeps only the entries in keep (the current window).
func (c *HistoryCache) save(keep map[string]bool) error {
	if c == nil || c.file == "" {
		return nil
	}
	for h := range c.entries {
		if !keep[h] {
			delete(c.entries, h)
			c.dirty = true
		}
	}
	if !c.dirty {
		return nil
	}
	b, err := json.Marshal(c.entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.file), 0o700); err != nil {
		return err
	}
	tmp := c.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.file)
}

// History lists up to n of commit's ancestors (commit included), newest
// first by committer time (then hash, so the order is fixed), each with
// the paths it changed compared with its parent. Merges are skipped: what
// they bring in is counted in the commits they merge, and a release merge
// of a long-lived branch would otherwise be one huge diff hiding every
// commit on it. Paths are named as they are at commit: renames, as go-git
// detects them, are followed. Parents missing from a shallow clone end
// the walk along that line.
func (r *Repo) History(ctx context.Context, commit string, n int, cache *HistoryCache) ([]extract.Commit, error) {
	c, err := r.git.CommitObject(plumbing.NewHash(commit))
	if err != nil {
		return nil, err
	}
	alias := map[string]string{} // older name -> name at commit
	current := func(p string) string {
		if q, ok := alias[p]; ok {
			return q
		}
		return p
	}
	var out []extract.Commit
	keep := map[string]bool{}
	queue := &commitQueue{}
	seen := map[plumbing.Hash]bool{c.Hash: true}
	heap.Push(queue, c)
	for queue.Len() > 0 && len(out) < n {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c := heap.Pop(queue).(*object.Commit)
		var parents []*object.Commit
		for _, h := range c.ParentHashes {
			p, err := r.git.CommitObject(h)
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				continue // shallow: the parent is not here
			}
			if err != nil {
				return nil, err
			}
			parents = append(parents, p)
			if !seen[h] {
				seen[h] = true
				heap.Push(queue, p)
			}
		}
		if len(c.ParentHashes) > 1 || len(parents) < len(c.ParentHashes) {
			continue // a merge, or a commit whose parent a shallow clone lacks
		}
		var parent *object.Commit
		if len(parents) == 1 {
			parent = parents[0]
		}
		h := c.Hash.String()
		chs, ok := cache.get(h)
		if !ok {
			if chs, err = diffParent(ctx, c, parent); err != nil {
				return nil, fmt.Errorf("diff %s: %w", h, err)
			}
			cache.put(h, chs)
		}
		keep[h] = true
		ec := extract.Commit{Hash: h, Paths: make([]string, 0, len(chs))}
		for _, ch := range chs {
			ec.Paths = append(ec.Paths, current(ch.Path))
		}
		// Older commits name a renamed file by its old name.
		for _, ch := range chs {
			if ch.From != "" {
				alias[ch.From] = current(ch.Path)
			}
		}
		out = append(out, ec)
	}
	return out, cache.save(keep)
}

// commitQueue orders commits newest first by committer time, then by hash.
type commitQueue []*object.Commit

func (q commitQueue) Len() int { return len(q) }
func (q commitQueue) Less(i, j int) bool {
	if ti, tj := q[i].Committer.When, q[j].Committer.When; !ti.Equal(tj) {
		return ti.After(tj)
	}
	return q[i].Hash.String() < q[j].Hash.String()
}
func (q commitQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *commitQueue) Push(x any)   { *q = append(*q, x.(*object.Commit)) }
func (q *commitQueue) Pop() any {
	old := *q
	c := old[len(old)-1]
	*q = old[:len(old)-1]
	return c
}

func (c *HistoryCache) get(h string) ([]change, bool) {
	if c == nil {
		return nil, false
	}
	v, ok := c.entries[h]
	return v, ok
}

func (c *HistoryCache) put(h string, chs []change) {
	if c == nil {
		return
	}
	if chs == nil {
		chs = []change{}
	}
	c.entries[h], c.dirty = chs, true
}

func diffParent(ctx context.Context, c, parent *object.Commit) ([]change, error) {
	tree, err := c.Tree()
	if err != nil {
		return nil, err
	}
	var from *object.Tree
	if parent != nil {
		if from, err = parent.Tree(); err != nil {
			return nil, err
		}
	}
	diff, err := object.DiffTreeWithOptions(ctx, from, tree, object.DefaultDiffTreeOptions)
	if err != nil {
		return nil, err
	}
	out := make([]change, 0, len(diff))
	for _, d := range diff {
		switch {
		case d.To.Name == "":
			out = append(out, change{Path: d.From.Name})
		case d.From.Name != "" && d.From.Name != d.To.Name:
			out = append(out, change{Path: d.To.Name, From: d.From.Name})
		default:
			out = append(out, change{Path: d.To.Name})
		}
	}
	return out, nil
}
