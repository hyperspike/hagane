package client

import (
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

// change is one path a commit changed, compared with its first parent:
// From is set when the path was renamed from From.
type change struct {
	Path string `json:"p"`
	From string `json:"f,omitempty"`
}

// HistoryCache keeps each commit's changed paths, keyed by commit hash, so
// after the first sync a new commit costs one tree diff. A commit's diff
// against its first parent never changes, so entries never go stale.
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

// History lists up to n commits on commit's first-parent chain, newest
// first, each with the paths it changed compared with its first parent
// (a merge counts once, as its first-parent diff). Paths are named as they
// are at commit: renames, as go-git detects them, are followed. The walk
// stops early at a shallow clone's boundary.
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
	for c != nil && len(out) < n {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var parent *object.Commit
		if c.NumParents() > 0 {
			parent, err = c.Parent(0)
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				break // shallow: the parent is not here, so neither is its diff
			}
			if err != nil {
				return nil, err
			}
		}
		h := c.Hash.String()
		chs, ok := cache.get(h)
		if !ok {
			if chs, err = diffFirstParent(ctx, c, parent); err != nil {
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
		c = parent
	}
	return out, cache.save(keep)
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

func diffFirstParent(ctx context.Context, c, parent *object.Commit) ([]change, error) {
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
