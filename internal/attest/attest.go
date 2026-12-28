// Package attest is Hagane's signed attestations
// (docs/design/attestations.md): in-toto v1 statements, SLSA v1
// provenance written from Hagane's own records, DSSE envelopes signed
// with a key of Hagane's own, and Sigstore bundles (v0.3) holding them.
// The format is a keyless bundle's, but for its verification material,
// so a Fulcio and a Rekor could be added later without signing again.
package attest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
)

// Media and statement types.
const (
	// BundleMediaType is a Sigstore bundle's, and the artifactType of the
	// referrer that holds one.
	BundleMediaType = "application/vnd.dev.sigstore.bundle.v0.3+json"
	// PayloadType is DSSE's for an in-toto statement.
	PayloadType = "application/vnd.in-toto+json"
	// StatementType is in-toto v1's.
	StatementType = "https://in-toto.io/Statement/v1"
	// SLSAProvenance is SLSA v1's predicate type.
	SLSAProvenance = "https://slsa.dev/provenance/v1"
)

// Statement is an in-toto v1 statement.
type Statement struct {
	Type          string          `json:"_type"`
	Subject       []Subject       `json:"subject"`
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
}

// Subject is what a statement is about.
type Subject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// NewStatement is a statement about name at digest ("sha256:<hex>").
func NewStatement(name, digest, predicateType string, predicate any) ([]byte, error) {
	algo, hexed, ok := cutDigest(digest)
	if !ok {
		return nil, fmt.Errorf("attest: %q isn't a sha256 digest", digest)
	}
	p, err := json.Marshal(predicate)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Statement{Type: StatementType, Subject: []Subject{{Name: name, Digest: map[string]string{algo: hexed}}},
		PredicateType: predicateType, Predicate: p})
}

func cutDigest(d string) (algo, hexed string, ok bool) {
	if len(d) != 71 || d[:7] != "sha256:" {
		return "", "", false
	}
	if _, err := hex.DecodeString(d[7:]); err != nil {
		return "", "", false
	}
	return "sha256", d[7:], true
}

// PAE is DSSE's pre-authentication encoding: what is signed.
func PAE(payloadType string, payload []byte) []byte {
	b := []byte("DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(payload)) + " ")
	return append(b, payload...)
}

// Envelope is a DSSE envelope, as a bundle has it.
type Envelope struct {
	Payload     []byte      `json:"payload"` // base64 in JSON
	PayloadType string      `json:"payloadType"`
	Signatures  []Signature `json:"signatures"`
}

// Signature is one of an envelope's.
type Signature struct {
	Sig   []byte `json:"sig"`
	KeyID string `json:"keyid,omitempty"`
}

// Bundle is a Sigstore bundle v0.3 with a DSSE envelope, signed with a
// public key (no certificate, no log entries).
type Bundle struct {
	MediaType            string               `json:"mediaType"`
	VerificationMaterial VerificationMaterial `json:"verificationMaterial"`
	DSSEEnvelope         Envelope             `json:"dsseEnvelope"`
}

// VerificationMaterial names the key. A keyless bundle would have a
// certificate here, and log entries.
type VerificationMaterial struct {
	PublicKey                 *PublicKeyHint `json:"publicKey,omitempty"`
	TLogEntries               []any          `json:"tlogEntries"`
	TimestampVerificationData struct{}       `json:"timestampVerificationData"`
}

// PublicKeyHint is the key's id; a verifier uses the key it was given.
type PublicKeyHint struct {
	Hint string `json:"hint"`
}

// Signer signs with one key.
type Signer interface {
	// KeyID is the key's id (KeyID).
	KeyID() string
	// Sign gives an ECDSA P-256 signature over SHA-256 of msg, ASN.1 DER.
	Sign(ctx context.Context, msg []byte) ([]byte, error)
}

// KeySigner is a Signer of a private key in memory.
type KeySigner struct {
	Key *ecdsa.PrivateKey
	id  string
}

// NewKeySigner is k's Signer; k must be P-256.
func NewKeySigner(k *ecdsa.PrivateKey) (*KeySigner, error) {
	if k.Curve != elliptic.P256() {
		return nil, errors.New("attest: the key isn't ECDSA P-256")
	}
	id, err := KeyID(&k.PublicKey)
	if err != nil {
		return nil, err
	}
	return &KeySigner{Key: k, id: id}, nil
}

// KeyID implements Signer.
func (s *KeySigner) KeyID() string { return s.id }

// Sign implements Signer.
func (s *KeySigner) Sign(_ context.Context, msg []byte) ([]byte, error) {
	sum := sha256.Sum256(msg)
	return ecdsa.SignASN1(rand.Reader, s.Key, sum[:])
}

// KeyID is the hex SHA-256 of pub's SubjectPublicKeyInfo DER, as
// Sigstore's trusted roots name keys.
func KeyID(pub crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// PublicPEM is pub as a PEM PUBLIC KEY, as cosign --key reads one.
func PublicPEM(pub crypto.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// Sign wraps statement in a DSSE envelope signed by s, in a bundle.
func Sign(ctx context.Context, s Signer, statement []byte) ([]byte, error) {
	sig, err := s.Sign(ctx, PAE(PayloadType, statement))
	if err != nil {
		return nil, fmt.Errorf("attest: signing: %w", err)
	}
	return json.Marshal(Bundle{MediaType: BundleMediaType,
		VerificationMaterial: VerificationMaterial{PublicKey: &PublicKeyHint{Hint: s.KeyID()}, TLogEntries: []any{}},
		// No keyid on the signature: DSSE verifiers skip a signature whose
		// keyid isn't the one they compute for their key, and each tool
		// computes its own (cosign's is not Sigstore's). The bundle's hint
		// names the key.
		DSSEEnvelope: Envelope{Payload: statement, PayloadType: PayloadType, Signatures: []Signature{{Sig: sig}}}})
}

// ErrUnverified is a bundle no key given verifies.
var ErrUnverified = errors.New("attest: no published key verifies the bundle")

// Verify checks bundle's envelope against keys (by id), and gives its
// statement and the id of the key that verified it. The bundle's hint is
// only tried first.
func Verify(bundle []byte, keys map[string]*ecdsa.PublicKey) (*Statement, string, error) {
	var b Bundle
	if err := json.Unmarshal(bundle, &b); err != nil {
		return nil, "", fmt.Errorf("attest: the bundle isn't JSON: %w", err)
	}
	if b.MediaType != BundleMediaType {
		return nil, "", fmt.Errorf("attest: the bundle is %q", b.MediaType)
	}
	e := b.DSSEEnvelope
	if e.PayloadType != PayloadType || len(e.Signatures) == 0 {
		return nil, "", errors.New("attest: the envelope isn't an in-toto statement's, or isn't signed")
	}
	sum := sha256.Sum256(PAE(e.PayloadType, e.Payload))
	try := func(id string) bool {
		k := keys[id]
		if k == nil {
			return false
		}
		for _, s := range e.Signatures {
			if ecdsa.VerifyASN1(k, sum[:], s.Sig) {
				return true
			}
		}
		return false
	}
	by := ""
	if h := b.VerificationMaterial.PublicKey; h != nil && try(h.Hint) {
		by = h.Hint
	} else {
		for id := range keys {
			if try(id) {
				by = id
				break
			}
		}
	}
	if by == "" {
		return nil, "", ErrUnverified
	}
	var st Statement
	if err := json.Unmarshal(e.Payload, &st); err != nil {
		return nil, "", fmt.Errorf("attest: the statement isn't JSON: %w", err)
	}
	if st.Type != StatementType {
		return nil, "", fmt.Errorf("attest: the statement is %q", st.Type)
	}
	return &st, by, nil
}

// Decode gives bundle's statement without verifying it.
func Decode(bundle []byte) (*Statement, string, error) {
	var b Bundle
	if err := json.Unmarshal(bundle, &b); err != nil {
		return nil, "", err
	}
	var st Statement
	if err := json.Unmarshal(b.DSSEEnvelope.Payload, &st); err != nil {
		return nil, "", err
	}
	hint := ""
	if b.VerificationMaterial.PublicKey != nil {
		hint = b.VerificationMaterial.PublicKey.Hint
	}
	return &st, hint, nil
}
