package auditlog

// The people in audit records, under a key per person (00520;
// docs/design/audit-iceberg-and-shred.md). The database commits to each
// role's fields when a record is written; Seal encrypts them under the
// person's key, Reveal reads them back, and a shred (in the database)
// destroys the keys.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Roles are a record's people, in the order of pii_subjects, pii_salts and
// pii_commits, and their bits in pii_shredded.
var Roles = [3]string{"actor", "on_behalf", "approver"}

// Unattributed is the subject of a role that names nobody Hagane knows:
// the enterprise's own key, which retention, not a shred, removes.
var Unattributed = uuid.Nil

// KeyWrapper wraps the per-person keys under a key-encryption key outside
// the database. SealerWrapper is the one there is: with the instance's
// store (OpenBao Transit, or the key file), or with the KMS keyring
// (customer-kms.md), which puts an enterprise's people's keys under its
// DEK, so its own KEK covers them. A wrapped value names its backend, so
// keys wrapped before a KEK was configured still open.
type KeyWrapper interface {
	Wrap(ctx context.Context, enterprise uuid.UUID, dek []byte, aad string) (string, error)
	Unwrap(ctx context.Context, enterprise uuid.UUID, wrapped, aad string) ([]byte, error)
	Name() string
}

// SealerWrapper wraps keys with s.
func SealerWrapper(s secrets.Sealer) KeyWrapper { return sealerWrapper{s} }

type sealerWrapper struct{ s secrets.Sealer }

// Wrap seals dek in enterprise's scope: a keyring seals it under the
// enterprise's DEK when it has a KEK of its own (revoking the KEK then
// locks every person's key at once), the instance's store otherwise.
func (w sealerWrapper) Wrap(ctx context.Context, enterprise uuid.UUID, dek []byte, aad string) (string, error) {
	if enterprise != uuid.Nil {
		ctx = secrets.ForEnterprise(ctx, enterprise)
	}
	return w.s.Seal(ctx, base64.StdEncoding.EncodeToString(dek), aad)
}

func (w sealerWrapper) Unwrap(ctx context.Context, enterprise uuid.UUID, wrapped, aad string) ([]byte, error) {
	if enterprise != uuid.Nil {
		ctx = secrets.ForEnterprise(ctx, enterprise)
	}
	if !secrets.Sealed(wrapped) {
		return nil, errors.New("auditlog: a person's key isn't sealed")
	}
	v, err := w.s.Open(ctx, wrapped, aad)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(v)
}

func (w sealerWrapper) Name() string { return w.s.Name() }

// CanSeal says w can wrap keys: not secrets.None.
func CanSeal(w KeyWrapper) bool {
	return w != nil && w.Name() != (secrets.None{}).Name()
}

func keyAAD(enterprise, subject, key uuid.UUID) string {
	return secrets.AAD("audit_subject_keys", "wrapped", enterprise.String()+"/"+subject.String()+"/"+key.String())
}

func envelopeAAD(enterprise uuid.UUID, seq int64, role int, key uuid.UUID) []byte {
	return fmt.Appendf(nil, "hagane:audit_pii:%s:%d:%s:%s", enterprise, seq, Roles[role-1], key)
}

// Commitment is a role's commitment as the database computes it
// (hagane_audit_commit): sha256(salt || role || 0 || field || 0 || ...).
func Commitment(salt []byte, role string, fields ...string) []byte {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(role))
	for _, f := range fields {
		h.Write([]byte{0})
		h.Write([]byte(f))
	}
	return h.Sum(nil)
}

// sealedRole is what an envelope holds.
type sealedRole struct {
	Salt   []byte   `json:"s"`
	Fields []string `json:"f"`
}

// Keys unwraps people's keys and keeps them a while, so a page of records
// costs one unwrap per person.
type Keys struct {
	wrap KeyWrapper
	ttl  time.Duration

	mu   sync.Mutex
	open map[uuid.UUID]openKey
}

type openKey struct {
	aead cipher.AEAD
	at   time.Time
}

// NewKeys returns a cache over w. Keys are kept for a minute: a shred's
// destroyed key is never unwrapped again, and no envelope is written with
// it (hagane_audit_seal checks), but one already open stays readable to
// this process until it expires.
func NewKeys(w KeyWrapper) *Keys {
	return &Keys{wrap: w, ttl: time.Minute, open: map[uuid.UUID]openKey{}}
}

func (k *Keys) aead(ctx context.Context, enterprise, subject, id uuid.UUID, wrapped string) (cipher.AEAD, error) {
	k.mu.Lock()
	o, ok := k.open[id]
	k.mu.Unlock()
	if ok && time.Since(o.at) < k.ttl {
		return o.aead, nil
	}
	dek, err := k.wrap.Unwrap(ctx, enterprise, wrapped, keyAAD(enterprise, subject, id))
	if err != nil {
		return nil, fmt.Errorf("auditlog: open key %s: %w", id, err)
	}
	a, err := newAEAD(dek)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	if len(k.open) > 10000 {
		clear(k.open)
	}
	k.open[id] = openKey{a, time.Now()}
	k.mu.Unlock()
	return a, nil
}

func (k *Keys) forget(id uuid.UUID) {
	k.mu.Lock()
	delete(k.open, id)
	k.mu.Unlock()
}

func newAEAD(dek []byte) (cipher.AEAD, error) {
	if len(dek) != 32 {
		return nil, errors.New("auditlog: a person's key isn't 32 bytes")
	}
	b, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Seal encrypts up to lim records' people under their keys, making a
// person's key when they have none, and returns how many roles it sealed.
// It does nothing without a key wrapper that can wrap.
func (k *Keys) Seal(ctx context.Context, q *db.Queries, lim int, now time.Time) (int, error) {
	if !CanSeal(k.wrap) {
		return 0, nil
	}
	rows, err := q.AuditUnsealed(ctx, int32(lim)) // #nosec G115 -- lim is the worker's Batch, set in code (default 500)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	type live struct {
		id      uuid.UUID
		wrapped string
	}
	keys := map[[2]uuid.UUID]live{}
	n := 0
	for _, r := range rows {
		type env struct {
			Role    int       `json:"role"`
			Subject uuid.UUID `json:"subject"`
			Key     uuid.UUID `json:"key"`
			Sealed  []byte    `json:"sealed"`
		}
		var envs []env
		fields := [3][]string{{r.ActorLogin, r.SourceIp, r.UserAgent}, {r.OnBehalfLogin}, {r.ApprovedByLogin}}
		for i := range 3 {
			if i >= len(r.Salts) || r.Salts[i] == nil {
				continue
			}
			subject := r.Subjects[i]
			kk := [2]uuid.UUID{r.EnterpriseID, subject}
			l, ok := keys[kk]
			if !ok {
				got, err := q.AuditLiveKeys(ctx, db.AuditLiveKeysParams{EnterpriseID: r.EnterpriseID, Subjects: []uuid.UUID{subject}})
				if err != nil {
					return n, err
				}
				if len(got) == 1 {
					l = live{got[0].ID, got[0].Wrapped}
				} else {
					l, err = k.makeKey(ctx, q, r.EnterpriseID, subject, now)
					if err != nil {
						return n, err
					}
				}
				keys[kk] = l
			}
			a, err := k.aead(ctx, r.EnterpriseID, subject, l.id, l.wrapped)
			if err != nil {
				return n, err
			}
			plain, _ := json.Marshal(sealedRole{Salt: r.Salts[i], Fields: fields[i]})
			nonce := make([]byte, a.NonceSize())
			if _, err := rand.Read(nonce); err != nil {
				return n, err
			}
			envs = append(envs, env{Role: i + 1, Subject: subject, Key: l.id,
				Sealed: a.Seal(nonce, nonce, plain, envelopeAAD(r.EnterpriseID, r.Seq, i+1, l.id))})
		}
		if len(envs) == 0 {
			continue
		}
		b, _ := json.Marshal(envs)
		got, err := q.AuditSeal(ctx, db.AuditSealParams{EnterpriseID: r.EnterpriseID, Seq: r.Seq, Envs: b})
		if err != nil {
			return n, err
		}
		if int(got) < len(envs) {
			// A shred came between: its key is gone, so look again next time.
			for _, e := range envs {
				delete(keys, [2]uuid.UUID{r.EnterpriseID, e.Subject})
				k.forget(e.Key)
			}
		}
		n += int(got)
	}
	return n, nil
}

func (k *Keys) makeKey(ctx context.Context, q *db.Queries, enterprise, subject uuid.UUID, now time.Time) (struct {
	id      uuid.UUID
	wrapped string
}, error) {
	var out struct {
		id      uuid.UUID
		wrapped string
	}
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return out, err
	}
	id := uuid.New()
	w, err := k.wrap.Wrap(ctx, enterprise, dek, keyAAD(enterprise, subject, id))
	if err != nil {
		return out, fmt.Errorf("auditlog: wrap a key: %w", err)
	}
	got, err := q.AuditPutKey(ctx, db.AuditPutKeyParams{EnterpriseID: enterprise, Subject: subject, ID: id, Wrapped: w, At: now})
	if err != nil {
		return out, err
	}
	out.id, out.wrapped = got.ID, got.Wrapped
	return out, nil
}

// Revealed is what Reveal learned of a record beyond its columns.
type Revealed struct {
	// Shredded are the roles whose people were shredded.
	Shredded []string
	// Salts are each role's salt, where it can still be read: to check
	// the record's commitments.
	Salts [3][]byte
}

// Reveal fills in the people of enterprise's records that were sealed,
// and says which were shredded. A role whose key won't open (the wrapper
// is gone, or the envelope was tampered with) is an error.
func (k *Keys) Reveal(ctx context.Context, q *db.Queries, enterprise uuid.UUID, rows []Row) ([]Revealed, error) {
	out := make([]Revealed, len(rows))
	var seqs []int64
	at := map[int64]int{}
	for i, r := range rows {
		for j := range 3 {
			if j < len(r.PiiSalts) && r.PiiSalts[j] != nil {
				out[i].Salts[j] = r.PiiSalts[j]
			}
			if r.PiiShredded&(1<<j) != 0 {
				out[i].Shredded = append(out[i].Shredded, Roles[j])
			}
		}
		if r.PiiVersion == 1 {
			seqs = append(seqs, r.Seq)
			at[r.Seq] = i
		}
	}
	if len(seqs) == 0 {
		return out, nil
	}
	envs, err := q.AuditPII(ctx, db.AuditPIIParams{EnterpriseID: enterprise, Seqs: seqs})
	if err != nil {
		return nil, err
	}
	for _, e := range envs {
		i, ok := at[e.Seq]
		if !ok || e.Role < 1 || e.Role > 3 {
			continue
		}
		if e.Wrapped == "" {
			continue // shredded: the envelope goes with the key
		}
		if k == nil || k.wrap == nil {
			return nil, errors.New("auditlog: records are sealed, and no key wrapper is configured")
		}
		a, err := k.aead(ctx, enterprise, e.SubjectID, e.KeyID, e.Wrapped)
		if err != nil {
			return nil, err
		}
		ns := a.NonceSize()
		if len(e.Sealed) < ns {
			return nil, fmt.Errorf("auditlog: record %d's %s envelope is short", e.Seq, Roles[e.Role-1])
		}
		plain, err := a.Open(nil, e.Sealed[:ns], e.Sealed[ns:], envelopeAAD(enterprise, e.Seq, int(e.Role), e.KeyID))
		if err != nil {
			return nil, fmt.Errorf("auditlog: record %d's %s envelope doesn't open: %w", e.Seq, Roles[e.Role-1], err)
		}
		var s sealedRole
		if err := json.Unmarshal(plain, &s); err != nil {
			return nil, err
		}
		r := &rows[i]
		// The envelope must hold what the record's hash commits to: an
		// envelope moved from another record, or rewritten, doesn't.
		if c := int(e.Role) - 1; c < len(r.PiiCommits) && r.PiiCommits[c] != nil &&
			!bytes.Equal(Commitment(s.Salt, Roles[c], s.Fields...), r.PiiCommits[c]) {
			return nil, fmt.Errorf("auditlog: record %d's %s isn't what its hash commits to", e.Seq, Roles[c])
		}
		switch e.Role {
		case 1:
			if len(s.Fields) == 3 {
				r.ActorLogin, r.SourceIp, r.UserAgent = s.Fields[0], s.Fields[1], s.Fields[2]
			}
		case 2:
			if len(s.Fields) == 1 {
				r.OnBehalfLogin = s.Fields[0]
			}
		case 3:
			if len(s.Fields) == 1 {
				r.ApprovedByLogin = s.Fields[0]
			}
		}
		out[i].Salts[e.Role-1] = s.Salt
	}
	return out, nil
}

// RevealOr is Reveal, or for a nil Keys the rows as stored, each role
// sealed and unread counted as nothing.
func RevealOr(ctx context.Context, k *Keys, q *db.Queries, enterprise uuid.UUID, rows []Row) ([]Revealed, error) {
	if k == nil {
		k = NewKeys(nil)
	}
	return k.Reveal(ctx, q, enterprise, rows)
}
