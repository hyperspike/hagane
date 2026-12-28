package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Caching credentials and repo metadata (docs/design/caching.md §4, C8).
//
// authCache keeps what hagane_authenticate answered for a secret, and what
// GetRepo answered for a repo, in this process. An answer is kept for at
// most authTTL, and never past its credential's expiry or idle deadline.
// It is kept only while the hagane_auth listener (RunAuthCache) is
// connected: the database's triggers send a notice for every change an
// answer depends on, whatever made it, and the listener drops what the
// notice names. While it isn't connected nothing is kept, and on
// reconnecting everything is dropped, since notices may have been missed.
//
// Nothing goes to Valkey: an answer is a credential's principal and
// scopes, worth keeping only where a notice can drop it at once. A miss
// is never kept, so a new token works at once. A notice reaches another
// replica a moment after the commit, not before it: a credential revoked
// through one replica may still be used once at another within that
// moment, as it could before the revoke committed.
type authCache struct {
	live atomic.Bool

	mu    sync.Mutex
	gen   uint64 // raised by every drop: an answer read before one isn't kept
	creds *lru.Cache[string, credEntry]
	repos *lru.Cache[uuid.UUID, repoEntry]
	// What a notice names, to the entries it drops: credential and
	// principal (its own or its agents') ids to secrets' hashes, and org
	// ids to repos. Kept with the caches, by their eviction.
	byCred      map[uuid.UUID]map[string]struct{}
	byPrincipal map[uuid.UUID]map[string]struct{}
	byOrg       map[uuid.UUID]map[uuid.UUID]struct{}
}

const (
	// authTTL bounds an answer's age even with no notice (§4: at most
	// 30 seconds).
	authTTL = 30 * time.Second
	// maxCredEntries and maxRepoEntries bound the process's caches.
	maxCredEntries = 10000
	maxRepoEntries = 10000
	// authPing is how long the listener waits for a notice before it
	// checks its connection, and for the check.
	authPing = 5 * time.Second
)

type credEntry struct {
	row   db.AuthenticateRow
	until time.Time
}

type repoEntry struct {
	row   db.GetRepoRow
	until time.Time
}

func newAuthCache() *authCache {
	c := &authCache{byCred: map[uuid.UUID]map[string]struct{}{}, byPrincipal: map[uuid.UUID]map[string]struct{}{},
		byOrg: map[uuid.UUID]map[uuid.UUID]struct{}{}}
	// The callbacks run inside the caches' own calls, which run under mu.
	c.creds, _ = lru.NewWithEvict(maxCredEntries, func(k string, e credEntry) {
		unindex(c.byCred, e.row.CredentialID, k)
		unindex(c.byPrincipal, e.row.PrincipalID, k)
		unindex(c.byPrincipal, e.row.OnBehalfOf, k)
	})
	c.repos, _ = lru.NewWithEvict(maxRepoEntries, func(k uuid.UUID, e repoEntry) {
		unindex(c.byOrg, e.row.OrgID, k)
	})
	return c
}

func index[K comparable](m map[uuid.UUID]map[K]struct{}, id uuid.UUID, k K) {
	if id == uuid.Nil {
		return
	}
	if m[id] == nil {
		m[id] = map[K]struct{}{}
	}
	m[id][k] = struct{}{}
}

func unindex[K comparable](m map[uuid.UUID]map[K]struct{}, id uuid.UUID, k K) {
	if set := m[id]; set != nil {
		delete(set, k)
		if len(set) == 0 {
			delete(m, id)
		}
	}
}

// begin is the generation to store an answer under, read before the
// query; ok is false while answers aren't kept.
func (c *authCache) begin() (gen uint64, ok bool) {
	if !c.live.Load() {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen, true
}

// cred is the answer kept for a secret's hash, if one is and it is still
// good at now.
func (c *authCache) cred(hash []byte, now time.Time) (db.AuthenticateRow, bool) {
	if !c.live.Load() {
		return db.AuthenticateRow{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.creds.Get(string(hash))
	if !ok || !now.Before(e.until) {
		return db.AuthenticateRow{}, false
	}
	return e.row, true
}

// putCred keeps row for hash, read at now, unless something was dropped
// since gen (begin).
func (c *authCache) putCred(gen uint64, hash []byte, row db.AuthenticateRow, now time.Time) {
	until := now.Add(authTTL)
	if v := row.ValidUntil; !v.Equal(time.Unix(0, 0)) && v.Before(until) {
		until = v
	}
	if !now.Before(until) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.live.Load() || gen != c.gen {
		return
	}
	// A concurrent miss may have stored and touched it since this read.
	if e, ok := c.creds.Peek(string(hash)); ok && e.row.LastUsedAt.After(row.LastUsedAt) {
		row.LastUsedAt = e.row.LastUsedAt
	}
	c.creds.Add(string(hash), credEntry{row: row, until: until})
	index(c.byCred, row.CredentialID, string(hash))
	index(c.byPrincipal, row.PrincipalID, string(hash))
	index(c.byPrincipal, row.OnBehalfOf, string(hash))
}

// touched records that the kept answer for hash was used at at, so its
// next use doesn't touch the credential again within the minute.
func (c *authCache) touched(hash []byte, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.creds.Peek(string(hash)); ok {
		e.row.LastUsedAt = at
		c.creds.Add(string(hash), e)
	}
}

// repo is the row kept for a repo, if one is and it is still good at now.
func (c *authCache) repo(id uuid.UUID, now time.Time) (db.GetRepoRow, bool) {
	if !c.live.Load() {
		return db.GetRepoRow{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.repos.Get(id)
	if !ok || !now.Before(e.until) {
		return db.GetRepoRow{}, false
	}
	return cloneRepoRow(e.row), true
}

// putRepo keeps row, read at now, unless something was dropped since gen.
func (c *authCache) putRepo(gen uint64, row db.GetRepoRow, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.live.Load() || gen != c.gen {
		return
	}
	c.repos.Add(row.ID, repoEntry{row: cloneRepoRow(row), until: now.Add(authTTL)})
	index(c.byOrg, row.OrgID, row.ID)
}

// cloneRepoRow copies what a request could change in place.
func cloneRepoRow(r db.GetRepoRow) db.GetRepoRow {
	r.Properties = slices.Clone(r.Properties)
	r.Topics = slices.Clone(r.Topics)
	return r
}

// drop removes what a hagane_auth notice names; a payload it doesn't know
// drops everything.
func (c *authCache) drop(payload string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	if payload == "*" {
		c.creds.Purge()
		return
	}
	kind, v, _ := strings.Cut(payload, ":")
	id, err := uuid.Parse(v)
	if err != nil {
		kind = ""
	}
	switch kind {
	case "c":
		for k := range c.byCred[id] {
			c.creds.Remove(k)
		}
	case "p":
		for k := range c.byPrincipal[id] {
			c.creds.Remove(k)
		}
	case "r":
		c.repos.Remove(id)
	case "o":
		for k := range c.byOrg[id] {
			c.repos.Remove(k)
		}
	case "k":
		// An enterprise's own key (customer-kms.md §6): the keyring's, not
		// this cache's.
	default:
		slog.Error("auth cache: bad notice", "payload", payload)
		c.creds.Purge()
		c.repos.Purge()
	}
}

// reset drops everything.
func (c *authCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.creds.Purge()
	c.repos.Purge()
}

// AuthCacheLive is whether this process keeps credentials and repo
// metadata (RunAuthCache is connected).
func (s *Server) AuthCacheLive() bool { return s.auth.live.Load() }

// RunAuthCache listens on hagane_auth until ctx ends, keeping credentials
// and repo metadata while it is connected, and listening again after
// losing its connection. Without it nothing is kept.
func (s *Server) RunAuthCache(ctx context.Context) {
	for {
		err := s.listenAuth(ctx)
		s.auth.live.Store(false)
		s.auth.reset()
		if s.keys != nil {
			s.keys.Reset()
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("auth cache: lost the notification connection", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) listenAuth(ctx context.Context) error {
	pc, err := s.store.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection is in LISTEN mode for good: don't give it back.
	conn := pc.Hijack()
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN hagane_auth"); err != nil {
		return err
	}
	s.auth.reset()
	s.auth.live.Store(true)
	for {
		// A connection that went quiet may be dead without a reset: one
		// that answers no ping within authPing stops the cache.
		wctx, cancel := context.WithTimeout(ctx, authPing)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			pctx, cancel := context.WithTimeout(ctx, authPing)
			_, err = conn.Exec(pctx, "SELECT 1")
			cancel()
			if err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		s.auth.drop(n.Payload)
		if v, ok := strings.CutPrefix(n.Payload, "k:"); ok && s.keys != nil {
			if id, err := uuid.Parse(v); err == nil {
				s.keys.Drop(id)
			} else {
				s.keys.Reset()
			}
		}
	}
}

// authenticateRow is hagane_authenticate's answer for hash at now,
// kept or read.
func (s *Server) authenticateRow(ctx context.Context, hash []byte, now time.Time) (db.AuthenticateRow, error) {
	if row, ok := s.auth.cred(hash, now); ok {
		metrics.CacheRequest("credentials", "hit")
		return row, nil
	}
	gen, keep := s.auth.begin()
	row, err := s.store.Queries().Authenticate(ctx, db.AuthenticateParams{SecretHash: hash, At: now})
	if err == nil && keep {
		metrics.CacheRequest("credentials", "miss")
		s.auth.putCred(gen, hash, row, now)
	}
	return row, err
}

// getRepo is GetRepo's row for id, kept or read in the request's
// transaction. Only authorize calls it, after the request has passed its
// own check on the repo (caching.md rule 4): the row depends on nothing
// but the repo.
func (s *Server) getRepo(ctx context.Context, id uuid.UUID) (db.GetRepoRow, error) {
	now := s.now()
	if row, ok := s.auth.repo(id, now); ok {
		metrics.CacheRequest("repos", "hit")
		return row, nil
	}
	gen, keep := s.auth.begin()
	row, err := q(ctx).GetRepo(ctx, id)
	if err == nil && keep {
		metrics.CacheRequest("repos", "miss")
		s.auth.putRepo(gen, row, now)
	}
	return row, err
}
