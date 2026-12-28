package kms

import (
	"context"
	"encoding/base64"
	"errors"

	"github.com/hyperspike/hagane/internal/secrets"
)

// sealerKEK wraps with a secrets.Sealer: a named OpenBao Transit key
// (openbao), or the instance's secret store (instance).
type sealerKEK struct{ s secrets.Sealer }

func sealerErr(err error) error {
	if errors.Is(err, secrets.ErrDenied) || errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrNoStore) {
		return refused(err)
	}
	return err
}

func (k sealerKEK) Wrap(ctx context.Context, dek, aad []byte) ([]byte, error) {
	v, err := k.s.Seal(ctx, base64.StdEncoding.EncodeToString(dek), string(aad))
	if err != nil {
		return nil, sealerErr(err)
	}
	return []byte(v), nil
}

func (k sealerKEK) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	if !secrets.Sealed(string(wrapped)) {
		return nil, refused(errors.New("kms: not a sealed key"))
	}
	v, err := k.s.Open(ctx, string(wrapped), string(aad))
	if err != nil {
		return nil, sealerErr(err)
	}
	return base64.StdEncoding.DecodeString(v)
}
