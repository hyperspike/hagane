package kms

import (
	"context"
	"errors"
	"hash/crc32"

	gkms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
	"google.golang.org/api/impersonate"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// gcpKEK is a symmetric key in Cloud KMS. Each call carries CRC32C sums
// both ways, as Google asks, so a corrupted request or answer is caught.
type gcpKEK struct {
	c   *gkms.KeyManagementClient
	key string
}

func gcpErr(err error) error {
	switch status.Code(err) {
	case codes.PermissionDenied, codes.NotFound, codes.FailedPrecondition, codes.InvalidArgument, codes.Unauthenticated:
		return refused(err)
	}
	return err
}

// newGCP reaches c.Key with Application Default Credentials (GKE Workload
// Identity, or workload identity federation's config file elsewhere),
// impersonating c.ServiceAccount from them when set. opts are for tests.
func newGCP(ctx context.Context, c Config, opts ...option.ClientOption) (KEK, error) {
	if c.ServiceAccount != "" {
		ts, err := impersonate.CredentialsTokenSource(ctx, impersonate.CredentialsConfig{TargetPrincipal: c.ServiceAccount,
			Scopes: []string{"https://www.googleapis.com/auth/cloudkms"}}, opts...)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option.WithTokenSource(ts))
	}
	cl, err := gkms.NewKeyManagementClient(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return &gcpKEK{c: cl, key: c.Key}, nil
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func crc(b []byte) *wrapperspb.Int64Value {
	return wrapperspb.Int64(int64(crc32.Checksum(b, castagnoli)))
}

var errCorrupt = errors.New("kms: cloud kms: the request or its answer was corrupted on the way")

func (k *gcpKEK) Wrap(ctx context.Context, dek, aad []byte) ([]byte, error) {
	out, err := k.c.Encrypt(ctx, &kmspb.EncryptRequest{Name: k.key, Plaintext: dek, PlaintextCrc32C: crc(dek),
		AdditionalAuthenticatedData: aad, AdditionalAuthenticatedDataCrc32C: crc(aad)})
	if err != nil {
		return nil, gcpErr(err)
	}
	if !out.VerifiedPlaintextCrc32C || !out.VerifiedAdditionalAuthenticatedDataCrc32C ||
		out.CiphertextCrc32C.GetValue() != crc(out.Ciphertext).GetValue() {
		return nil, errCorrupt
	}
	return out.Ciphertext, nil
}

func (k *gcpKEK) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	out, err := k.c.Decrypt(ctx, &kmspb.DecryptRequest{Name: k.key, Ciphertext: wrapped, CiphertextCrc32C: crc(wrapped),
		AdditionalAuthenticatedData: aad, AdditionalAuthenticatedDataCrc32C: crc(aad)})
	if err != nil {
		return nil, gcpErr(err)
	}
	if out.PlaintextCrc32C.GetValue() != crc(out.Plaintext).GetValue() {
		return nil, errCorrupt
	}
	return out.Plaintext, nil
}
