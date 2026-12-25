package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"runtime/debug"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/cache"
)

// highlightKind is syntax runs, by a digest of the text and what picks its
// lexer: tokenising takes some forty times as long as decoding what it
// made, at any size (docs/design/caching.md §2).
var highlightKind = cache.JSON[[][][2]string]("highlight", 1, 24*time.Hour)

// errNoHighlight is a text with no runs: no lexer, or too large. It is
// quick to find again, and isn't stored.
var errNoHighlight = errors.New("no highlighting")

// chromaVersion is the highlighter's version, part of every key, so that
// an upgrade's runs replace the last one's.
var chromaVersion = sync.OnceValue(func() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, d := range bi.Deps {
			if d.Path == "github.com/alecthomas/chroma/v2" {
				return d.Version
			}
		}
	}
	return "unknown"
})

// highlighted is f's runs for text, through the results cache. op says
// which of markup's highlighters f is; filename and language pick the
// lexer, and only the file's name matters to it.
func (s *Server) highlighted(ctx context.Context, op, filename, language, text string, f func() ([][][2]string, bool)) ([][][2]string, bool) {
	h := sha256.New()
	for _, p := range []string{op, chromaVersion(), path.Base(filename), language, text} {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	runs, err := cache.Get(ctx, s.results, highlightKind, hex.EncodeToString(h.Sum(nil)), func(context.Context) ([][][2]string, error) {
		if hl, ok := f(); ok {
			return hl, nil
		}
		return nil, errNoHighlight
	})
	return runs, err == nil
}
