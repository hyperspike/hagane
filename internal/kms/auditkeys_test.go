package kms_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/kms"
	"github.com/hyperspike/hagane/internal/secrets"
)

// A person's audit shred key (auditlog.KeyWrapper over the keyring) is
// sealed under its enterprise's DEK when the enterprise has a KEK, so
// the KEK covers it: refused, the key can't be opened, and the person's
// audit records with it (customer-kms.md §9, audit-iceberg-and-shred.md).
func TestAuditShredKeyUnderTheKEK(t *testing.T) {
	t.Parallel()
	ctx := context.Background() // as the audit worker's: no scope of its own
	dek := make([]byte, 32)
	for i := range dek {
		dek[i] = byte(i)
	}
	const aad = "audit_subject_keys:wrapped:test"

	// Without a KEK, the instance's store wraps it.
	plain := newRig(t, false)
	w := auditlog.SealerWrapper(plain.k)
	v, err := w.Wrap(ctx, acme, dek, aad)
	if err != nil {
		t.Fatal(err)
	}
	if _, under := kms.SealedDEK(v); under {
		t.Fatal("wrapped under a DEK with no KEK")
	}

	r := newRig(t, true)
	w = auditlog.SealerWrapper(r.k)
	v, err = w.Wrap(ctx, acme, dek, aad)
	if err != nil {
		t.Fatal(err)
	}
	if _, under := kms.SealedDEK(v); !under {
		t.Fatalf("not under the enterprise's DEK: %.20s", v)
	}
	if got, err := auditlog.SealerWrapper(r.keyring()).Unwrap(ctx, acme, v, aad); err != nil || string(got) != string(dek) {
		t.Fatalf("unwrap elsewhere: %v", err)
	}
	if _, err := r.base.Open(ctx, v, aad); err == nil {
		t.Fatal("the instance's store opens it without the KEK")
	}

	// The KEK is refused: the key is unreadable, here and in every process.
	r.fake.Key(arn).SetDisabled(true)
	r.k.Reset()
	if _, err := w.Unwrap(ctx, acme, v, aad); !errors.Is(err, secrets.ErrTenantKeyUnavailable) {
		t.Fatalf("unwrap, KEK refused: %v", err)
	}
	if _, err := auditlog.SealerWrapper(r.keyring()).Unwrap(ctx, acme, v, aad); !errors.Is(err, secrets.ErrTenantKeyUnavailable) {
		t.Fatalf("unwrap elsewhere, KEK refused: %v", err)
	}
	if _, err := w.Wrap(ctx, acme, dek, aad); !errors.Is(err, secrets.ErrTenantKeyUnavailable) {
		t.Fatalf("a new key, KEK refused: %v", err)
	}
}
