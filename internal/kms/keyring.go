package kms

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// TTL is how long an unwrapped DEK, or what a scope's enterprise has, is
// kept in a process (customer-kms.md §6). A change to either table drops
// it sooner, through hagane_auth.
const TTL = 2 * time.Minute

// dekPrefix marks a value sealed under a DEK.
const dekPrefix = secrets.Prefix + "dek:"

// Keyring seals under an enterprise's own DEKs when the context's scope's
// enterprise has a KEK, and with the instance's store otherwise. Opening
// goes by what the value names. It is a secrets.Sealer, and it gives
// blobstore.Encrypted its keys.
//
// Its queries run on its own, outside any request's transaction and with
// no principal: what it reads is wrapped, and its functions are the
// worker's.
type Keyring struct {
	base secrets.Sealer
	q    *db.Queries
	p    *Providers
	now  func() time.Time
	ttl  time.Duration

	mu     sync.Mutex
	gen    uint64
	deks   map[uuid.UUID]*dek
	scopes map[secrets.Scope]scopeEntry
	states map[uuid.UUID]stateEntry
	keks   map[uuid.UUID]kekEntry
}

type dek struct {
	id, enterprise uuid.UUID
	key            []byte
	aead           cipher.AEAD
	until          time.Time
}

type scopeEntry struct {
	enterprise  uuid.UUID
	hasKey      bool
	unavailable bool
	dek         uuid.UUID
	until       time.Time
}

type stateEntry struct {
	hasKey, unavailable bool
	until               time.Time
}

type kekEntry struct {
	cfg  string
	kek  KEK
	gen  int32
	conf Config
}

// NewKeyring is a keyring around base, reading q (on the pool, with no
// principal) and opening KEKs with p.
func NewKeyring(base secrets.Sealer, q *db.Queries, p *Providers) *Keyring {
	if base == nil {
		base = secrets.None{}
	}
	return &Keyring{base: base, q: q, p: p, now: time.Now, ttl: TTL,
		deks: map[uuid.UUID]*dek{}, scopes: map[secrets.Scope]scopeEntry{}, states: map[uuid.UUID]stateEntry{}, keks: map[uuid.UUID]kekEntry{}}
}

// SetClock is for tests.
func (k *Keyring) SetClock(now func() time.Time) { k.now = now }

// Base is the instance's store the keyring wraps.
func (k *Keyring) Base() secrets.Sealer { return k.base }

// Name implements secrets.Sealer: the instance's store's.
func (k *Keyring) Name() string { return k.base.Name() }

// Drop forgets what the keyring keeps for enterprise eid, for a hagane_auth
// notice k:<eid>.
func (k *Keyring) Drop(eid uuid.UUID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.gen++
	for id, d := range k.deks {
		if d.enterprise == eid {
			delete(k.deks, id)
		}
	}
	for s, e := range k.scopes {
		if e.enterprise == eid {
			delete(k.scopes, s)
		}
	}
	delete(k.states, eid)
}

// Reset forgets everything, as when the notices' connection is lost.
func (k *Keyring) Reset() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.gen++
	clear(k.deks)
	clear(k.scopes)
	clear(k.states)
}

// DEKAAD is what a DEK's wrapping is bound to.
func DEKAAD(id, enterprise uuid.UUID, scope string, scopeID uuid.UUID) []byte {
	return []byte("hagane:dek:" + id.String() + ":" + enterprise.String() + ":" + scope + ":" + scopeID.String())
}

// unavailable is the error for enterprise eid's key failing with err.
func unavailable(eid uuid.UUID, err error) error {
	if err == nil {
		return fmt.Errorf("%w: enterprise %s", secrets.ErrTenantKeyUnavailable, eid)
	}
	return fmt.Errorf("%w: enterprise %s: %w", secrets.ErrTenantKeyUnavailable, eid, err)
}

// kek is enterprise eid's KEK as cfg says, opened once per config.
func (k *Keyring) kek(ctx context.Context, eid uuid.UUID, c Config, gen int32) (KEK, error) {
	key := c.Provider + "\x00" + c.Key + "\x00" + string(c.Options())
	k.mu.Lock()
	e, ok := k.keks[eid]
	k.mu.Unlock()
	if ok && e.cfg == key {
		return e.kek, nil
	}
	kek, err := k.p.Open(ctx, c)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.keks[eid] = kekEntry{cfg: key, kek: kek, gen: gen, conf: c}
	k.mu.Unlock()
	return kek, nil
}

// unwrap unwraps a DEK with enterprise eid's KEK. A refusal makes the
// enterprise unavailable at once, for every process.
func (k *Keyring) unwrap(ctx context.Context, eid uuid.UUID, kek KEK, wrapped, aad []byte) ([]byte, error) {
	key, err := kek.Unwrap(ctx, wrapped, aad)
	switch {
	case err == nil && len(key) != 32:
		err = refused(errors.New("kms: the unwrapped key isn't 32 bytes"))
	case err == nil:
		metrics.TenantKeyUnwrap("ok")
		return key, nil
	}
	if errors.Is(err, ErrRefused) {
		metrics.TenantKeyUnwrap("refused")
		k.report(ctx, eid, err)
	} else {
		metrics.TenantKeyUnwrap("error")
	}
	return nil, unavailable(eid, err)
}

// report records the KMS's refusal for enterprise eid, outside the
// request's own transaction, which the refusal may roll back.
func (k *Keyring) report(ctx context.Context, eid uuid.UUID, err error) {
	state, rerr := k.q.TenantKeyCheck(context.WithoutCancel(ctx), db.TenantKeyCheckParams{EnterpriseID: eid, Ok: false, Refused: true,
		Error: err.Error(), At: k.now()})
	if rerr != nil {
		slog.Error("kms: recording a refusal", "enterprise", eid, "err", rerr)
		return
	}
	if state != "" {
		slog.Warn("kms: an enterprise's key refused: the enterprise is unavailable", "enterprise", eid, "err", err)
	}
	k.Drop(eid)
}

func newDEK(id, eid uuid.UUID, key []byte, until time.Time) (*dek, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &dek{id: id, enterprise: eid, key: key, aead: g, until: until}, nil
}

// current is scope s's current DEK, made on first use; nil when its
// enterprise has no KEK (or the org isn't there).
func (k *Keyring) current(ctx context.Context, s secrets.Scope) (*dek, error) {
	now := k.now()
	k.mu.Lock()
	gen := k.gen
	if e, ok := k.scopes[s]; ok && now.Before(e.until) {
		d := k.deks[e.dek]
		k.mu.Unlock()
		switch {
		case !e.hasKey:
			return nil, nil
		case e.unavailable:
			return nil, unavailable(e.enterprise, nil)
		case d != nil && now.Before(d.until):
			return d, nil
		}
	} else {
		k.mu.Unlock()
	}
	rows, err := k.q.TenantDEKCurrent(ctx, db.TenantDEKCurrentParams{Scope: s.Kind, ScopeID: s.ID})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	r := rows[0]
	e := scopeEntry{enterprise: r.EnterpriseID, hasKey: r.HasKey, unavailable: r.State == "unavailable", dek: r.DekID, until: now.Add(k.ttl)}
	if !r.HasKey || e.unavailable {
		k.putScope(gen, s, e, nil)
		if e.unavailable {
			return nil, unavailable(r.EnterpriseID, nil)
		}
		return nil, nil
	}
	c, err := ParseConfig(r.Provider, r.Key, r.Options)
	if err != nil {
		return nil, unavailable(r.EnterpriseID, err)
	}
	kek, err := k.kek(ctx, r.EnterpriseID, c, r.Generation)
	if err != nil {
		return nil, unavailable(r.EnterpriseID, err)
	}
	var key []byte
	id := r.DekID
	if id == uuid.Nil {
		if id, key, err = k.create(ctx, r.EnterpriseID, kek, s, r.Generation); err != nil {
			return nil, err
		}
	}
	if key == nil {
		if key, err = k.unwrap(ctx, r.EnterpriseID, kek, r.Wrapped, DEKAAD(id, r.EnterpriseID, s.Kind, s.ID)); err != nil {
			return nil, err
		}
	}
	d, err := newDEK(id, r.EnterpriseID, key, now.Add(k.ttl))
	if err != nil {
		return nil, err
	}
	e.dek = id
	k.putScope(gen, s, e, d)
	return d, nil
}

// create makes scope s's first DEK. Another process may make one at the
// same time: then the key is nil and id is the one that was kept.
func (k *Keyring) create(ctx context.Context, eid uuid.UUID, kek KEK, s secrets.Scope, gen int32) (uuid.UUID, []byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return uuid.Nil, nil, err
	}
	id := uuid.New()
	wrapped, err := kek.Wrap(ctx, key, DEKAAD(id, eid, s.Kind, s.ID))
	if err != nil {
		if errors.Is(err, ErrRefused) {
			k.report(ctx, eid, err)
		}
		return uuid.Nil, nil, unavailable(eid, err)
	}
	got, err := k.q.TenantDEKCreate(context.WithoutCancel(ctx), db.TenantDEKCreateParams{ID: id, Scope: s.Kind, ScopeID: s.ID,
		Wrapped: wrapped, Generation: gen, At: k.now()})
	if err != nil {
		return uuid.Nil, nil, err
	}
	if got != id {
		d, err := k.byID(ctx, got)
		if err != nil {
			return uuid.Nil, nil, err
		}
		return got, d.key, nil
	}
	return id, key, nil
}

func (k *Keyring) putScope(gen uint64, s secrets.Scope, e scopeEntry, d *dek) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if gen != k.gen {
		return
	}
	k.scopes[s] = e
	if d != nil {
		k.deks[d.id] = d
	}
}

// byID is DEK id, unwrapped.
func (k *Keyring) byID(ctx context.Context, id uuid.UUID) (*dek, error) {
	now := k.now()
	k.mu.Lock()
	gen := k.gen
	d := k.deks[id]
	k.mu.Unlock()
	if d != nil && now.Before(d.until) {
		return d, nil
	}
	rows, err := k.q.TenantDEK(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no key %s", secrets.ErrTenantKeyUnavailable, id)
	}
	r := rows[0]
	if r.State == "unavailable" {
		return nil, unavailable(r.EnterpriseID, nil)
	}
	if r.DekGeneration != r.Generation {
		return nil, unavailable(r.EnterpriseID, errors.New("the key is being changed"))
	}
	c, err := ParseConfig(r.Provider, r.Key, r.Options)
	if err != nil {
		return nil, unavailable(r.EnterpriseID, err)
	}
	kek, err := k.kek(ctx, r.EnterpriseID, c, r.Generation)
	if err != nil {
		return nil, unavailable(r.EnterpriseID, err)
	}
	key, err := k.unwrap(ctx, r.EnterpriseID, kek, r.Wrapped, DEKAAD(id, r.EnterpriseID, r.Scope, r.ScopeID))
	if err != nil {
		return nil, err
	}
	if d, err = newDEK(id, r.EnterpriseID, key, now.Add(k.ttl)); err != nil {
		return nil, err
	}
	k.mu.Lock()
	if gen == k.gen {
		k.deks[id] = d
	}
	k.mu.Unlock()
	return d, nil
}

// Seal implements secrets.Sealer: under the scope's current DEK when its
// enterprise has a KEK, with the instance's store otherwise. An enterprise
// whose key is unavailable gets ErrTenantKeyUnavailable, never the
// instance's store.
func (k *Keyring) Seal(ctx context.Context, plaintext, aad string) (string, error) {
	s, ok := secrets.ScopeFrom(ctx)
	if !ok {
		return k.base.Seal(ctx, plaintext, aad)
	}
	d, err := k.current(ctx, s)
	if err != nil {
		return "", err
	}
	if d == nil {
		return k.base.Seal(ctx, plaintext, aad)
	}
	return sealWith(d, plaintext, aad)
}

func sealWith(d *dek, plaintext, aad string) (string, error) {
	nonce := make([]byte, d.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := d.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return dekPrefix + d.id.String() + ":" + base64.RawStdEncoding.EncodeToString(ct), nil
}

// SealedDEK is the DEK a sealed value is under, if it is under one.
func SealedDEK(v string) (uuid.UUID, bool) {
	rest, ok := strings.CutPrefix(v, dekPrefix)
	if !ok {
		return uuid.Nil, false
	}
	id, _, ok := strings.Cut(rest, ":")
	if !ok {
		return uuid.Nil, false
	}
	u, err := uuid.Parse(id)
	return u, err == nil
}

// Open implements secrets.Sealer.
func (k *Keyring) Open(ctx context.Context, v, aad string) (string, error) {
	rest, ok := strings.CutPrefix(v, dekPrefix)
	if !ok {
		return k.base.Open(ctx, v, aad)
	}
	ids, ct, ok := strings.Cut(rest, ":")
	id, err := uuid.Parse(ids)
	if !ok || err != nil {
		return "", errors.New("secrets: malformed sealed value")
	}
	d, err := k.byID(ctx, id)
	if err != nil {
		return "", err
	}
	b, err := base64.RawStdEncoding.DecodeString(ct)
	n := d.aead.NonceSize()
	if err != nil || len(b) < n {
		return "", errors.New("secrets: malformed sealed value")
	}
	pt, err := d.aead.Open(nil, b[:n], b[n:], []byte(aad))
	if err != nil {
		return "", errors.New("secrets: the sealed value doesn't open here")
	}
	return string(pt), nil
}

// ResealValue is v sealed again: under the current DEK of the scope its DEK is
// for, when that has changed (a rotation), or under scope s's when the
// instance's store sealed it and s's enterprise now has a KEK. Unchanged
// is v itself and false.
func (k *Keyring) ResealValue(ctx context.Context, v, aad string, s secrets.Scope) (string, bool, error) {
	if !secrets.Sealed(v) {
		return v, false, nil
	}
	if id, ok := SealedDEK(v); ok {
		rows, err := k.q.TenantDEK(ctx, id)
		if err != nil || len(rows) == 0 || rows[0].Current {
			return v, false, err
		}
		s = secrets.Scope{Kind: rows[0].Scope, ID: rows[0].ScopeID}
	}
	d, err := k.current(ctx, s)
	if err != nil || d == nil {
		return v, false, err
	}
	pt, err := k.Open(ctx, v, aad)
	if err != nil {
		return v, false, err
	}
	out, err := sealWith(d, pt, aad)
	return out, err == nil, err
}

// BlobKey is the current DEK of ctx's scope, for a blob: ok false when it
// has none (the blob is stored as it is).
func (k *Keyring) BlobKey(ctx context.Context) (uuid.UUID, []byte, bool, error) {
	s, ok := secrets.ScopeFrom(ctx)
	if !ok {
		return uuid.Nil, nil, false, nil
	}
	d, err := k.current(ctx, s)
	if err != nil || d == nil {
		return uuid.Nil, nil, false, err
	}
	return d.id, d.key, true, nil
}

// BlobKeyByID is DEK id, for a blob it sealed.
func (k *Keyring) BlobKeyByID(ctx context.Context, id uuid.UUID) ([]byte, error) {
	d, err := k.byID(ctx, id)
	if err != nil {
		return nil, err
	}
	return d.key, nil
}

// state is whether enterprise eid has a KEK, and whether it is
// unavailable, kept for the TTL.
func (k *Keyring) state(ctx context.Context, eid uuid.UUID) (stateEntry, error) {
	now := k.now()
	k.mu.Lock()
	st, ok := k.states[eid]
	gen := k.gen
	k.mu.Unlock()
	if ok && now.Before(st.until) {
		return st, nil
	}
	rows, err := k.q.TenantDEKCurrent(ctx, db.TenantDEKCurrentParams{Scope: secrets.ScopeEnterprise, ScopeID: eid})
	if err != nil || len(rows) == 0 {
		return stateEntry{}, err
	}
	st = stateEntry{hasKey: rows[0].HasKey, unavailable: rows[0].State == "unavailable", until: now.Add(k.ttl)}
	k.mu.Lock()
	if gen == k.gen {
		k.states[eid] = st
	}
	k.mu.Unlock()
	return st, nil
}

// Unavailable says whether enterprise eid's key is unavailable.
func (k *Keyring) Unavailable(ctx context.Context, eid uuid.UUID) (bool, error) {
	st, err := k.state(ctx, eid)
	return st.unavailable, err
}

// HasKey says whether enterprise eid has a KEK of its own.
func (k *Keyring) HasKey(ctx context.Context, eid uuid.UUID) (bool, error) {
	st, err := k.state(ctx, eid)
	return st.hasKey, err
}
