package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"runtime/debug"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/markup"
)

// markupKind is rendered Markdown, stored as its own bytes. Rendering
// takes ten to twenty times as long as reading it back, at any size
// (docs/design/caching.md, C6).
var markupKind = cache.Kind[string]{Name: "markup", Version: 1, TTL: 24 * time.Hour,
	Encode: func(s string) ([]byte, error) { return []byte(s), nil },
	Decode: func(b []byte) (string, error) { return string(b), nil }}

// buildRevision is the commit this binary was built from, part of every
// rendered body's key: what markup allows through its sanitiser is
// Hagane's own code, so a build that changes it never serves HTML another
// build cleaned. A build without one (a test, go run) or with local
// changes gets a key of its own, shared with no other process.
var buildRevision = sync.OnceValue(func() string {
	rev, modified := "", false
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
	}
	if rev == "" || modified {
		return "process:" + rand.Text()
	}
	return rev
})

// markupSource is a body to render, and how.
type markupSource struct {
	src  string
	base markup.Base
}

// markupKey is a digest of what a rendering depends on: the build, the
// whole Base (links included, so two viewers who may see different issues
// never share one) and the source.
func markupKey(x markupSource) string {
	b, _ := json.Marshal(x.base)
	h := sha256.New()
	for _, p := range [][]byte{[]byte(buildRevision()), b, []byte(x.src)} {
		h.Write(p)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// renderAll is xs rendered, through the results cache in one round trip.
func (s *Server) renderAll(ctx context.Context, xs []markupSource) ([]string, error) {
	keys := make([]string, len(xs))
	for i, x := range xs {
		keys[i] = markupKey(x)
	}
	return cache.GetMany(ctx, s.results, markupKind, keys, func(_ context.Context, missing []int) ([]string, []bool, error) {
		out := make([]string, len(missing))
		keep := make([]bool, len(missing))
		for j, i := range missing {
			h, err := markup.Render([]byte(xs[i].src), xs[i].base)
			if err != nil {
				return nil, nil, err
			}
			out[j], keep[j] = h, true
		}
		return out, keep, nil
	})
}

// render is one body rendered, through the results cache.
func (s *Server) render(ctx context.Context, src string, base markup.Base) (string, error) {
	out, err := s.renderAll(ctx, []markupSource{{src, base}})
	if err != nil {
		return "", err
	}
	return out[0], nil
}
