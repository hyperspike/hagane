package kms

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// ErrCurrentKey is the enterprise's current KEK failing to unwrap its
// DEKs, so they can't be put under another.
var ErrCurrentKey = errors.New("kms: the current key can't unwrap the enterprise's keys")

// ErrNewKey is the KEK asked for failing to wrap, or to unwrap what it
// wrapped: Hagane may not use it as it needs to.
var ErrNewKey = errors.New("kms: the new key can't wrap and unwrap")

// PlannedDEK is a DEK as TenantKeyPut takes it.
type PlannedDEK struct {
	ID      uuid.UUID `json:"id"`
	Scope   string    `json:"scope"`
	ScopeID uuid.UUID `json:"scope_id"`
	Wrapped []byte    `json:"wrapped"`
	Current bool      `json:"current"`
}

// Plan is enterprise eid's DEKs (deks, under from, nil when it has no KEK
// yet) wrapped under to, as TenantKeyPut takes them (customer-kms.md §5).
// With newDEKs each scope gets a new current DEK and the old are retired.
// The enterprise's own DEK is made if it has none, and to must unwrap
// what it wrapped, so a key Hagane may encrypt with but not decrypt is
// refused before anything depends on it. Nothing is cached: both keys are
// asked.
func (k *Keyring) Plan(ctx context.Context, eid uuid.UUID, from *Config, to Config, deks []db.TenantKeyDEKsRow, newDEKs bool) ([]PlannedDEK, error) {
	toKEK, err := k.p.Open(ctx, to)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNewKey, err)
	}
	var fromKEK KEK
	if from != nil {
		if fromKEK, err = k.p.Open(ctx, *from); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCurrentKey, err)
		}
	} else if len(deks) > 0 {
		return nil, fmt.Errorf("%w: it has keys but no KEK", ErrCurrentKey)
	}
	var out []PlannedDEK
	wrap := func(id uuid.UUID, scope string, scopeID uuid.UUID, key []byte, current bool) error {
		w, err := toKEK.Wrap(ctx, key, DEKAAD(id, eid, scope, scopeID))
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNewKey, err)
		}
		out = append(out, PlannedDEK{ID: id, Scope: scope, ScopeID: scopeID, Wrapped: w, Current: current})
		return nil
	}
	fresh := func(scope string, scopeID uuid.UUID) error {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return err
		}
		return wrap(uuid.New(), scope, scopeID, key, true)
	}
	own := false
	for _, d := range deks {
		key, err := fromKEK.Unwrap(ctx, d.Wrapped, DEKAAD(d.ID, eid, d.Scope, d.ScopeID))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCurrentKey, err)
		}
		current := d.Current && !newDEKs
		if err := wrap(d.ID, d.Scope, d.ScopeID, key, current); err != nil {
			return nil, err
		}
		if d.Current && newDEKs {
			if err := fresh(d.Scope, d.ScopeID); err != nil {
				return nil, err
			}
		}
		if d.Current && d.Scope == secrets.ScopeEnterprise {
			own = true
		}
	}
	if !own {
		if err := fresh(secrets.ScopeEnterprise, eid); err != nil {
			return nil, err
		}
	}
	// The new key must give back what it wrapped.
	probe := out[len(out)-1]
	if _, err := toKEK.Unwrap(ctx, probe.Wrapped, DEKAAD(probe.ID, eid, probe.Scope, probe.ScopeID)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNewKey, err)
	}
	return out, nil
}

// PlanJSON is plan as TenantKeyPut's deks.
func PlanJSON(plan []PlannedDEK) []byte {
	b, _ := json.Marshal(plan)
	return b
}

// Check unwraps one of enterprise eid's DEKs (dek, of scope, wrapped) with
// c's key, as the key worker does: nil when it works.
func (k *Keyring) Check(ctx context.Context, eid uuid.UUID, c Config, gen int32, dek uuid.UUID, scope secrets.Scope, wrapped []byte) error {
	kek, err := k.kek(ctx, eid, c, gen)
	if err != nil {
		return err
	}
	key, err := kek.Unwrap(ctx, wrapped, DEKAAD(dek, eid, scope.Kind, scope.ID))
	if err == nil && len(key) != 32 {
		err = refused(errors.New("kms: the unwrapped key isn't 32 bytes"))
	}
	clear(key)
	return err
}
