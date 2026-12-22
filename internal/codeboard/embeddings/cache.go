package embeddings

import (
	"container/list"
	"context"
	"slices"
	"sync"
	"time"
)

// QueryCache remembers a provider's embeddings of single texts (search
// queries: EmbedQuery embeds one at a time) for a while, so a search that
// fans out over many repos, or is repeated, embeds its query once.
// Concurrent asks for the same text wait for one embedding. Batches (the
// texts of symbols being indexed) pass through uncached.
type QueryCache struct {
	p    EmbeddingProvider
	size int
	ttl  time.Duration
	now  func() time.Time

	mu       sync.Mutex
	entries  map[string]*list.Element
	order    *list.List // most recently used first
	inflight map[string]*call
}

type cacheEntry struct {
	text string
	vec  []float32
	at   time.Time
}

type call struct {
	done chan struct{}
	vec  []float32
	err  error
}

// NewQueryCache caches up to size texts' embeddings, each for ttl.
func NewQueryCache(p EmbeddingProvider, size int, ttl time.Duration) *QueryCache {
	return &QueryCache{p: p, size: size, ttl: ttl, now: time.Now, entries: map[string]*list.Element{},
		order: list.New(), inflight: map[string]*call{}}
}

func (c *QueryCache) Model() Model { return c.p.Model() }

func (c *QueryCache) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) != 1 {
		return c.p.Embed(ctx, texts)
	}
	text := texts[0]
	c.mu.Lock()
	if e, ok := c.entries[text]; ok {
		ent := e.Value.(*cacheEntry)
		if c.now().Sub(ent.at) < c.ttl {
			c.order.MoveToFront(e)
			c.mu.Unlock()
			return [][]float32{slices.Clone(ent.vec)}, nil
		}
		c.order.Remove(e)
		delete(c.entries, text)
	}
	if cl, ok := c.inflight[text]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if cl.err != nil {
			return nil, cl.err
		}
		return [][]float32{slices.Clone(cl.vec)}, nil
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[text] = cl
	c.mu.Unlock()

	v, err := c.p.Embed(ctx, texts)
	if err == nil && len(v) != 1 {
		err = errWrongCount
	}
	c.mu.Lock()
	delete(c.inflight, text)
	if err == nil {
		cl.vec = v[0]
		c.entries[text] = c.order.PushFront(&cacheEntry{text: text, vec: v[0], at: c.now()})
		for c.order.Len() > c.size {
			last := c.order.Back()
			c.order.Remove(last)
			delete(c.entries, last.Value.(*cacheEntry).text)
		}
	}
	cl.err = err
	c.mu.Unlock()
	close(cl.done)
	if err != nil {
		return nil, err
	}
	return [][]float32{slices.Clone(v[0])}, nil
}

type cacheError string

func (e cacheError) Error() string { return string(e) }

const errWrongCount = cacheError("embeddings: the provider returned the wrong number of embeddings")
