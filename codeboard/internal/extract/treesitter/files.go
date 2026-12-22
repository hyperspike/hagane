package treesitter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sync"
)

// MaxWorkers bounds concurrent parsers. Each holds a module instance whose
// memory grows to fit the largest file it has parsed.
const MaxWorkers = 8

// Memory bounds. An instance needs about 60 times a file's size, and its
// memory never shrinks. So files over bigFile parse one at a time, and an
// instance that has grown past retireBytes is replaced: peak memory stays
// near MaxWorkers small instances plus one large one, rather than
// MaxWorkers large ones. On a 394 MB node_modules tree, peak RSS fell from
// 6.2 GB to 2.7 GB.
const (
	bigFile     = 512 << 10
	retireBytes = 32 << 20
)

// ParseFiles reads and parses paths from fsys concurrently and calls build
// for each parsed file, from several goroutines at once. Results are in the
// order of paths, with ok false for files that could not be read or parsed;
// those are described in the warnings, which are in path order too.
func ParseFiles[T any](ctx context.Context, fsys fs.FS, paths []string, lang func(path string) *Language,
	build func(path string, tree *Tree) T) (results []T, ok []bool, warnings []string, err error) {
	return ParseFilesPrep(ctx, fsys, paths, lang, nil, build)
}

// ParseFilesPrep is ParseFiles with prep, when set, rewriting each file's
// source before it is parsed (keeping its length and lines, so positions
// still match the file).
func ParseFilesPrep[T any](ctx context.Context, fsys fs.FS, paths []string, lang func(path string) *Language,
	prep func(path string, src []byte) []byte, build func(path string, tree *Tree) T) (results []T, ok []bool, warnings []string, err error) {
	results, ok = make([]T, len(paths)), make([]bool, len(paths))
	warn := make([]string, len(paths))
	workers := min(runtime.GOMAXPROCS(0), MaxWorkers, max(len(paths), 1))
	next := make(chan int)
	var (
		wg      sync.WaitGroup
		errOnce sync.Once
		fatal   error
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	big := make(chan struct{}, 1)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := map[*Language]*Parser{}
			defer func() {
				for _, p := range parsers {
					p.Close(ctx)
				}
			}()
			for i := range next {
				l := lang(paths[i])
				src, err := fs.ReadFile(fsys, paths[i])
				if err != nil {
					warn[i] = fmt.Sprintf("%s: %v", paths[i], err)
					continue
				}
				if prep != nil && len(src) <= MaxSource {
					src = prep(paths[i], src)
				}
				p := parsers[l]
				if p == nil {
					if p, err = NewParser(ctx, l); err != nil {
						errOnce.Do(func() { fatal = err; cancel() })
						continue
					}
					parsers[l] = p
				}
				large := len(src) > bigFile && len(src) <= MaxSource
				if large {
					select {
					case big <- struct{}{}:
					case <-ctx.Done():
						continue
					}
				}
				tree, err := p.Parse(ctx, src)
				switch {
				case errors.Is(err, ErrTooLarge):
					warn[i] = fmt.Sprintf("%s: skipped: larger than %d bytes", paths[i], MaxSource)
				case err != nil:
					// The instance is gone; the next file gets a fresh one.
					delete(parsers, l)
					if ctx.Err() == nil {
						warn[i] = fmt.Sprintf("%s: not parsed: %v", paths[i], err)
					}
				default:
					if p.MemoryBytes() > retireBytes {
						p.Close(ctx)
						delete(parsers, l)
					}
					results[i], ok[i] = build(paths[i], tree), true
				}
				if large {
					<-big
				}
			}
		}()
	}
feed:
	for i := range paths {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if fatal != nil {
		return nil, nil, nil, fatal
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	for _, w := range warn {
		if w != "" {
			warnings = append(warnings, w)
		}
	}
	return results, ok, warnings, nil
}
