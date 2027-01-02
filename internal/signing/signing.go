// Package signing verifies commit signatures: SSH signatures (git's
// gpg.format=ssh) and OpenPGP ones (gpg), against users' registered keys
// and gitdb's own signing keys. It reads keys and signatures; it holds no
// secret and signs nothing.
package signing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"golang.org/x/crypto/ssh"
)

// Kinds of keys and signatures.
const (
	SSH = "ssh"
	GPG = "gpg"
)

// Key is a public key that may sign commits.
type Key struct {
	Kind string
	// Fingerprint is OpenSSH's ("SHA256:...") or the OpenPGP primary key's
	// (40 hex digits, upper case).
	Fingerprint string
	// KeyIDs are what a signature names its key by: the SSH fingerprint, or
	// the 16-hex-digit ids of an OpenPGP key and its subkeys.
	KeyIDs []string
	// Emails are an OpenPGP key's user ids' addresses (what it claims, not
	// what Hagane knows of its owner).
	Emails []string
	// Public is the key as stored: an authorized-keys line without its
	// comment, or the armored OpenPGP key.
	Public string
	// pgpKey is a gitdb key's OpenPGP form, which has no armored key.
	pgpKey *packet.PublicKey
}

// ErrKey is a key that can't be used.
var ErrKey = errors.New("signing: not a usable public key")

// ParseKey reads an SSH public key ("ssh-ed25519 AAAA... comment") or an
// armored OpenPGP public key with exactly one primary key.
func ParseKey(text string) (Key, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
		return parsePGPKey(text)
	}
	if strings.HasPrefix(text, "-----BEGIN PGP PRIVATE KEY BLOCK-----") {
		return Key{}, fmt.Errorf("%w: that is a private key; give the public one", ErrKey)
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil || len(bytes.TrimSpace(rest)) > 0 {
		return Key{}, fmt.Errorf("%w: neither an SSH public key nor an armored OpenPGP one", ErrKey)
	}
	if _, ok := pub.(ssh.CryptoPublicKey); !ok {
		return Key{}, fmt.Errorf("%w: an SSH certificate or security key handle; give the plain public key", ErrKey)
	}
	fp := ssh.FingerprintSHA256(pub)
	return Key{Kind: SSH, Fingerprint: fp, KeyIDs: []string{fp},
		Public: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))}, nil
}

func parsePGPKey(text string) (Key, error) {
	el, err := openpgp.ReadArmoredKeyRing(strings.NewReader(text))
	if err != nil {
		return Key{}, fmt.Errorf("%w: %v", ErrKey, err)
	}
	if len(el) != 1 {
		return Key{}, fmt.Errorf("%w: give one key, not %d", ErrKey, len(el))
	}
	e := el[0]
	if e.PrivateKey != nil {
		return Key{}, fmt.Errorf("%w: that is a private key; give the public one", ErrKey)
	}
	k := Key{Kind: GPG, Fingerprint: strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint)), Public: text,
		KeyIDs: []string{keyID(e.PrimaryKey.KeyId)}}
	for _, s := range e.Subkeys {
		k.KeyIDs = append(k.KeyIDs, keyID(s.PublicKey.KeyId))
	}
	for _, id := range e.Identities {
		if id.UserId != nil && id.UserId.Email != "" {
			k.Emails = append(k.Emails, id.UserId.Email)
		}
	}
	return k, nil
}

func keyID(id uint64) string { return fmt.Sprintf("%016X", id) }

// SplitCommit cuts a raw commit object into its signature and what it
// signs: the object without that header, as git verify-commit takes it.
// A sha256 repo's gpgsig-sha256 comes first, else gpgsig. An unsigned
// commit gives nil, nil.
func SplitCommit(raw []byte, sha256 bool) (sig, payload []byte) {
	hdr, msg, found := bytes.Cut(raw, []byte("\n\n"))
	lines := bytes.Split(hdr, []byte("\n"))
	want := []string{"gpgsig", "gpgsig-sha256"}
	if sha256 {
		want[0], want[1] = want[1], want[0]
	}
	for _, key := range want {
		prefix := []byte(key + " ")
		var p bytes.Buffer
		in, got := false, false
		for _, line := range lines {
			switch {
			case !got && bytes.HasPrefix(line, prefix):
				sig, in, got = append([]byte(nil), line[len(prefix):]...), true, true
				continue
			case in && len(line) > 0 && line[0] == ' ':
				sig = append(append(sig, '\n'), line[1:]...)
				continue
			}
			in = false
			p.Write(line)
			p.WriteByte('\n')
		}
		if !got {
			continue
		}
		if found {
			p.WriteByte('\n')
			p.Write(msg)
		}
		return append(sig, '\n'), p.Bytes()
	}
	return nil, nil
}

// Committer reads a raw commit's committer email.
func Committer(raw []byte) string {
	hdr, _, _ := bytes.Cut(raw, []byte("\n\n"))
	for _, line := range bytes.Split(hdr, []byte("\n")) {
		if v, ok := bytes.CutPrefix(line, []byte("committer ")); ok {
			lt, gt := bytes.LastIndexByte(v, '<'), bytes.LastIndexByte(v, '>')
			if lt >= 0 && gt > lt {
				return string(v[lt+1 : gt])
			}
		}
	}
	return ""
}

// Signature is what a signature says of its key, before it is checked.
type Signature struct {
	Kind string
	// KeyIDs are the ids to look its key up by: the SSH key's fingerprint,
	// or the OpenPGP issuer's key id (and fingerprint's id).
	KeyIDs []string
	ssh    *sshsig
	pgp    *packet.Signature
}

// ErrUnsupported is a signature in a format Hagane doesn't verify (X.509).
var ErrUnsupported = errors.New("signing: unsupported signature format")

// ErrMalformed is a signature that can't be read.
var ErrMalformed = errors.New("signing: malformed signature")

// ParseSignature reads an armored signature.
func ParseSignature(armored []byte) (Signature, error) {
	t := bytes.TrimSpace(armored)
	switch {
	case bytes.HasPrefix(t, []byte("-----BEGIN SSH SIGNATURE-----")):
		s, err := parseSSHSig(t)
		if err != nil {
			return Signature{}, err
		}
		return Signature{Kind: SSH, KeyIDs: []string{ssh.FingerprintSHA256(s.pub)}, ssh: s}, nil
	case bytes.HasPrefix(t, []byte("-----BEGIN PGP SIGNATURE-----")):
		blk, err := armor.Decode(bytes.NewReader(t))
		if err != nil {
			return Signature{}, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		p, err := packet.Read(blk.Body)
		if err != nil {
			return Signature{}, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		sig, ok := p.(*packet.Signature)
		if !ok {
			return Signature{}, fmt.Errorf("%w: not a signature packet", ErrMalformed)
		}
		out := Signature{Kind: GPG, pgp: sig}
		if sig.IssuerKeyId != nil {
			out.KeyIDs = append(out.KeyIDs, keyID(*sig.IssuerKeyId))
		}
		if n := len(sig.IssuerFingerprint); n >= 8 {
			id := strings.ToUpper(hex.EncodeToString(sig.IssuerFingerprint[n-8:])) // a v4 key id is its fingerprint's low 64 bits
			if len(out.KeyIDs) == 0 || out.KeyIDs[0] != id {
				out.KeyIDs = append(out.KeyIDs, id)
			}
		}
		if len(out.KeyIDs) == 0 {
			return Signature{}, fmt.Errorf("%w: it names no key", ErrMalformed)
		}
		return out, nil
	case bytes.HasPrefix(t, []byte("-----BEGIN SIGNED MESSAGE-----")), bytes.HasPrefix(t, []byte("-----BEGIN CMS-----")):
		return Signature{}, ErrUnsupported
	}
	return Signature{}, ErrMalformed
}

// ErrBadSignature is a signature that doesn't verify with the key.
var ErrBadSignature = errors.New("signing: the signature doesn't verify")

// ErrKeyExpired and ErrKeyRevoked come with ErrBadSignature when an
// OpenPGP signature checks out but its key has since expired or been
// revoked.
var (
	ErrKeyExpired = errors.New("signing: the key has expired")
	ErrKeyRevoked = errors.New("signing: the key is revoked")
)

// Verify checks s over payload with k, at now (for OpenPGP expiry and
// revocation).
func (s Signature) Verify(payload []byte, k Key, now time.Time) error {
	switch {
	case s.Kind != k.Kind:
		return ErrBadSignature
	case s.ssh != nil:
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Public))
		if err != nil {
			return ErrKey
		}
		return s.ssh.verify(payload, pub, gitNamespace)
	case s.pgp != nil && k.pgpKey != nil:
		if s.pgp.IssuerKeyId != nil && *s.pgp.IssuerKeyId != k.pgpKey.KeyId {
			return ErrBadSignature
		}
		h, err := s.pgp.PrepareVerify()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		h.Write(payload)
		if err := k.pgpKey.VerifySignature(h, s.pgp); err != nil {
			return fmt.Errorf("%w: %v", ErrBadSignature, err)
		}
		return nil
	case s.pgp != nil:
		el, err := openpgp.ReadArmoredKeyRing(strings.NewReader(k.Public))
		if err != nil {
			return ErrKey
		}
		var buf bytes.Buffer
		if err := s.pgp.Serialize(&buf); err != nil {
			return ErrMalformed
		}
		cfg := &packet.Config{Time: func() time.Time { return now }}
		if _, err := openpgp.CheckDetachedSignature(el, bytes.NewReader(payload), &buf, cfg); err != nil {
			switch {
			case errors.Is(err, pgperrors.ErrKeyRevoked):
				return fmt.Errorf("%w: %w", ErrBadSignature, ErrKeyRevoked)
			case errors.Is(err, pgperrors.ErrKeyExpired), errors.Is(err, pgperrors.ErrSignatureExpired):
				return fmt.Errorf("%w: %w", ErrBadSignature, ErrKeyExpired)
			}
			return fmt.Errorf("%w: %v", ErrBadSignature, err)
		}
		return nil
	}
	return ErrMalformed
}

// ErrNamespace is an SSH signature made for another purpose: a commit's
// is in git's namespace, a key's proof in ProofNamespace.
var ErrNamespace = errors.New("signing: the SSH signature is in the wrong namespace")

// ProofNamespace is the SSHSIG namespace of a key's proof, so that a
// proof is never a commit's signature or the other way round:
// ssh-keygen -Y sign -n hagane.
const ProofNamespace = "hagane"

// VerifyProof checks that sig is k's detached signature over challenge,
// as given or with the newline echo adds: an SSHSIG in ProofNamespace,
// or an armored OpenPGP signature by k or one of its subkeys, which must
// be able to sign at now.
func VerifyProof(k Key, challenge string, sig []byte, now time.Time) error {
	s, err := ParseSignature(sig)
	if err != nil {
		return err
	}
	if s.Kind != k.Kind {
		return fmt.Errorf("%w: an %s signature, for an %s key", ErrBadSignature, kindName(s.Kind), kindName(k.Kind))
	}
	var last error
	for _, msg := range []string{challenge, challenge + "\n"} {
		if s.ssh != nil {
			pub, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(k.Public))
			if perr != nil {
				return ErrKey
			}
			last = s.ssh.verify([]byte(msg), pub, ProofNamespace)
		} else {
			last = s.Verify([]byte(msg), k, now)
		}
		if last == nil || errors.Is(last, ErrNamespace) || errors.Is(last, ErrKeyExpired) || errors.Is(last, ErrKeyRevoked) {
			return last
		}
	}
	return last
}

func kindName(kind string) string {
	if kind == GPG {
		return "OpenPGP"
	}
	return "SSH"
}

// ForgeKey is one of gitdb's signing keys, as ListSigningKeys gives it.
type ForgeKey struct {
	// PublicKey is the ed25519 key in authorized-keys form.
	PublicKey string
	// Created is its creation time, which its OpenPGP form hashes.
	Created time.Time
	// OpenPGPFingerprint is the fingerprint gitdb gives that form.
	OpenPGPFingerprint string
	// OpenPGPPublicKey is that form armored and self-certified, for gpg
	// --import; empty when gitdb's routers may not certify it.
	OpenPGPPublicKey string
	// Org is the gitdb org whose own key it is; 0 for the instance key.
	Org int64
}

// Published are the versions of gitdb's instance key among fks, which sign
// the commits of every org without a key of its own. The orgs' own keys
// are left out: their OpenPGP user ids name their orgs.
func Published(fks []ForgeKey) []ForgeKey {
	var out []ForgeKey
	for _, f := range fks {
		if f.Org == 0 {
			out = append(out, f)
		}
	}
	return out
}

// ArmoredKeys are fks' armored OpenPGP keys, one after another, as gpg
// --import takes several. A key without its armored form is left out, and
// so is one that isn't the key gitdb gives the fingerprint of (err says
// which).
func ArmoredKeys(fks []ForgeKey) ([]byte, error) {
	var out bytes.Buffer
	var errs []error
	for _, f := range fks {
		if f.OpenPGPPublicKey == "" {
			continue
		}
		el, err := openpgp.ReadArmoredKeyRing(strings.NewReader(f.OpenPGPPublicKey))
		if err != nil {
			errs = append(errs, fmt.Errorf("signing: gitdb's OpenPGP key %s: %w", f.OpenPGPFingerprint, err))
			continue
		}
		if len(el) != 1 || !strings.EqualFold(hex.EncodeToString(el[0].PrimaryKey.Fingerprint), f.OpenPGPFingerprint) {
			errs = append(errs, fmt.Errorf("signing: gitdb's armored OpenPGP key isn't %s", f.OpenPGPFingerprint))
			continue
		}
		out.WriteString(strings.TrimRight(f.OpenPGPPublicKey, "\n") + "\n")
	}
	return out.Bytes(), errors.Join(errs...)
}

// AuthorizedKeys are fks' SSH public keys, one authorized-keys line each.
func AuthorizedKeys(fks []ForgeKey) string {
	var b strings.Builder
	for _, f := range fks {
		if k := strings.TrimSpace(f.PublicKey); k != "" {
			b.WriteString(k + "\n")
		}
	}
	return b.String()
}

// Keys gives a gitdb signing key as an SSH and an OpenPGP Key. Its
// OpenPGP form is built from the same ed25519 key and creation time, as a
// v4 EdDSA key, and must have the fingerprint gitdb gives.
func (f ForgeKey) Keys() ([]Key, error) {
	k, err := ParseKey(f.PublicKey)
	if err != nil {
		return nil, err
	}
	out := []Key{k}
	pub, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(f.PublicKey))
	cp, ok := pub.(ssh.CryptoPublicKey)
	if !ok || f.OpenPGPFingerprint == "" {
		return out, nil
	}
	ed, ok := cp.CryptoPublicKey().(ed25519.PublicKey)
	if !ok {
		return out, nil
	}
	pk, err := pgpEdDSA(ed, f.Created)
	if err != nil {
		return nil, err
	}
	fp := strings.ToUpper(hex.EncodeToString(pk.Fingerprint))
	if !strings.EqualFold(fp, f.OpenPGPFingerprint) {
		return nil, fmt.Errorf("signing: gitdb's key %s has OpenPGP fingerprint %s, not %s", k.Fingerprint, fp, f.OpenPGPFingerprint)
	}
	return append(out, Key{Kind: GPG, Fingerprint: fp, KeyIDs: []string{keyID(pk.KeyId)}, Public: "", pgpKey: pk}), nil
}

// pgpEdDSA builds the v4 EdDSA key packet for an ed25519 key (RFC 4880bis:
// algorithm 22, the Ed25519 curve's OID, the point prefixed 0x40).
func pgpEdDSA(pub ed25519.PublicKey, created time.Time) (*packet.PublicKey, error) {
	oid := []byte{0x2b, 0x06, 0x01, 0x04, 0x01, 0xda, 0x47, 0x0f, 0x01}
	var body bytes.Buffer
	body.WriteByte(4)
	_ = binary.Write(&body, binary.BigEndian, uint32(created.Unix())) // #nosec G115 -- OpenPGP v4 key times are 32-bit (RFC 4880 5.5.2)
	body.WriteByte(22)
	body.WriteByte(byte(len(oid))) // #nosec G115 -- the Ed25519 OID, 9 bytes
	body.Write(oid)
	point := append([]byte{0x40}, pub...)
	_ = binary.Write(&body, binary.BigEndian, uint16(len(point)*8-1)) // #nosec G115 -- the MPI's bit count: 0x40 has 7 significant bits; 33 bytes
	body.Write(point)
	pkt := append([]byte{0x99}, byte(body.Len()>>8), byte(body.Len())) // #nosec G115 -- old format, tag 6, two-byte length; an Ed25519 key packet is about 50 bytes
	pkt = append(pkt, body.Bytes()...)
	p, err := packet.Read(bytes.NewReader(pkt))
	if err != nil {
		return nil, err
	}
	pk, ok := p.(*packet.PublicKey)
	if !ok {
		return nil, errors.New("signing: not a public key packet")
	}
	return pk, nil
}

// --- SSHSIG (OpenSSH's PROTOCOL.sshsig) ---

type sshsig struct {
	pub       ssh.PublicKey
	namespace string
	hash      string
	sig       *ssh.Signature
}

func parseSSHSig(armored []byte) (*sshsig, error) {
	b64 := strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimPrefix(string(armored),
		"-----BEGIN SSH SIGNATURE-----"), "-----END SSH SIGNATURE-----")), "")
	blob, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || !bytes.HasPrefix(blob, []byte("SSHSIG")) {
		return nil, ErrMalformed
	}
	var w struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		Hash      string
		Signature []byte
	}
	if err := ssh.Unmarshal(blob[6:], &w); err != nil || w.Version != 1 {
		return nil, ErrMalformed
	}
	pub, err := ssh.ParsePublicKey(w.PublicKey)
	if err != nil {
		return nil, ErrMalformed
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(w.Signature, &sig); err != nil {
		return nil, ErrMalformed
	}
	return &sshsig{pub: pub, namespace: w.Namespace, hash: w.Hash, sig: &sig}, nil
}

// gitNamespace is the SSHSIG namespace git signs commits in.
const gitNamespace = "git"

func (s *sshsig) verify(msg []byte, want ssh.PublicKey, namespace string) error {
	if !bytes.Equal(s.pub.Marshal(), want.Marshal()) {
		return ErrBadSignature
	}
	if s.namespace != namespace {
		return fmt.Errorf("%w: %w (it is %q, not %q)", ErrBadSignature, ErrNamespace, s.namespace, namespace)
	}
	var h hash.Hash
	switch s.hash {
	case "sha512":
		h = sha512.New()
	case "sha256":
		h = sha256.New()
	default:
		return ErrUnsupported
	}
	h.Write(msg)
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{s.namespace, "", s.hash, h.Sum(nil)})...)
	if err := want.Verify(signed, s.sig); err != nil {
		return ErrBadSignature
	}
	return nil
}

// Owned is a user's registered key, with what verification needs of its
// owner: their login and their emails (lower case), and whether they have
// proven the key is theirs.
type Owned struct {
	Key
	Login     string
	Emails    []string
	Confirmed bool
}

// Result is a commit's verification. Reason is valid, unsigned,
// unknown_key, unconfirmed_key, bad_signature, expired_key, revoked_key,
// unverified_email, unsupported or malformed. expired_key and revoked_key
// are a signature that checks out with a key that has since expired or
// been revoked; unconfirmed_key one that checks out with a key its owner
// hasn't proven is theirs.
type Result struct {
	Verified                  bool
	Reason, Kind, Signer, Key string
}

// Check verifies a commit's signature over payload: with gitdb's keys
// (forge; the signer is then "hagane"), else with the users' keys lookup
// finds by the ids the signature names, one of whose owners must have the
// committer's email. An error is lookup's.
func Check(sig, payload []byte, forge []Key, lookup func(ids []string) ([]Owned, error), now time.Time) (Result, error) {
	if len(sig) == 0 {
		return Result{Reason: "unsigned"}, nil
	}
	s, err := ParseSignature(sig)
	switch {
	case errors.Is(err, ErrUnsupported):
		return Result{Reason: "unsupported"}, nil
	case err != nil:
		return Result{Reason: "malformed"}, nil
	}
	named := func(k Key) bool {
		for _, a := range k.KeyIDs {
			for _, b := range s.KeyIDs {
				if strings.EqualFold(a, b) {
					return true
				}
			}
		}
		return false
	}
	for _, k := range forge {
		if k.Kind == s.Kind && named(k) {
			if s.Verify(payload, k, now) == nil {
				return Result{Verified: true, Reason: "valid", Kind: s.Kind, Signer: "hagane", Key: k.Fingerprint}, nil
			}
			return Result{Reason: "bad_signature", Kind: s.Kind, Key: k.Fingerprint}, nil
		}
	}
	keys, err := lookup(s.KeyIDs)
	if err != nil {
		return Result{}, err
	}
	committer := strings.ToLower(Committer(payload))
	out := Result{Reason: "unknown_key", Kind: s.Kind}
	for _, k := range keys {
		if k.Kind != s.Kind || !named(k.Key) {
			continue
		}
		if err := s.Verify(payload, k.Key, now); err != nil {
			switch {
			case errors.Is(err, ErrKeyRevoked):
				out = Result{Reason: "revoked_key", Kind: s.Kind, Signer: k.Login, Key: k.Fingerprint}
			case errors.Is(err, ErrKeyExpired):
				out = Result{Reason: "expired_key", Kind: s.Kind, Signer: k.Login, Key: k.Fingerprint}
			default:
				out = Result{Reason: "bad_signature", Kind: s.Kind, Key: k.Fingerprint}
			}
			continue
		}
		if !k.Confirmed {
			out = Result{Reason: "unconfirmed_key", Kind: s.Kind, Signer: k.Login, Key: k.Fingerprint}
			continue
		}
		for _, e := range k.Emails {
			if committer != "" && e == committer {
				return Result{Verified: true, Reason: "valid", Kind: s.Kind, Signer: k.Login, Key: k.Fingerprint}, nil
			}
		}
		out = Result{Reason: "unverified_email", Kind: s.Kind, Signer: k.Login, Key: k.Fingerprint}
	}
	return out, nil
}
