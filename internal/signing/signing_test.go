package signing

import (
	"bytes"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // OpenPGP v4 fingerprints are SHA-1
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"golang.org/x/crypto/ssh"
)

const payload = "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nauthor A <a@x> 1700000000 +0000\ncommitter A <ada@example.com> 1700000000 +0000\n\nmsg\n"

// sshSign makes an SSHSIG signature, as ssh-keygen -Y sign -n git does.
func sshSign(t *testing.T, s ssh.Signer, msg []byte) []byte { return sshSignIn(t, s, msg, "git") }

// sshSignIn signs in a namespace, as ssh-keygen -Y sign -n ns does.
func sshSignIn(t *testing.T, s ssh.Signer, msg []byte, ns string) []byte {
	t.Helper()
	h := sha512.Sum512(msg)
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{ns, "", "sha512", h[:]})...)
	sig, err := s.Sign(rand.Reader, signed)
	if err != nil {
		t.Fatal(err)
	}
	blob := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		Hash      string
		Signature []byte
	}{1, s.PublicKey().Marshal(), ns, "", "sha512", ssh.Marshal(sig)})...)
	b64 := base64.StdEncoding.EncodeToString(blob)
	var out strings.Builder
	out.WriteString("-----BEGIN SSH SIGNATURE-----\n")
	for len(b64) > 70 {
		out.WriteString(b64[:70] + "\n")
		b64 = b64[70:]
	}
	out.WriteString(b64 + "\n-----END SSH SIGNATURE-----\n")
	return []byte(out.String())
}

func TestSSH(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParseKey(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) + " ada@laptop")
	if err != nil || k.Kind != SSH || k.Fingerprint != ssh.FingerprintSHA256(s.PublicKey()) || strings.Contains(k.Public, "laptop") {
		t.Fatalf("key %+v: %v", k, err)
	}
	armored := sshSign(t, s, []byte(payload))
	sig, err := ParseSignature(armored)
	if err != nil || sig.Kind != SSH || sig.KeyIDs[0] != k.Fingerprint {
		t.Fatalf("signature %+v: %v", sig, err)
	}
	if err := sig.Verify([]byte(payload), k, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := sig.Verify([]byte(payload+"x"), k, time.Now()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a changed payload: %v", err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	os, _ := ssh.NewSignerFromKey(other)
	ok, _ := ParseKey(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(os.PublicKey()))))
	if err := sig.Verify([]byte(payload), ok, time.Now()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another key: %v", err)
	}
}

func TestOpenPGP(t *testing.T) {
	e, err := openpgp.NewEntity("Ada", "", "ada@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pub bytes.Buffer
	w, _ := armor.Encode(&pub, openpgp.PublicKeyType, nil)
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	k, err := ParseKey(pub.String())
	if err != nil || k.Kind != GPG || len(k.KeyIDs) < 1 || k.Emails[0] != "ada@example.com" ||
		k.Fingerprint != strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint)) {
		t.Fatalf("key %+v: %v", k, err)
	}
	var priv bytes.Buffer
	pw, _ := armor.Encode(&priv, openpgp.PrivateKeyType, nil)
	_ = e.SerializePrivate(pw, nil)
	_ = pw.Close()
	if _, err := ParseKey(priv.String()); err == nil {
		t.Fatal("a private key parsed")
	}

	var armored bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&armored, e, strings.NewReader(payload), nil); err != nil {
		t.Fatal(err)
	}
	sig, err := ParseSignature(armored.Bytes())
	if err != nil || sig.Kind != GPG || !contains(k.KeyIDs, sig.KeyIDs[0]) {
		t.Fatalf("signature %+v (key ids %v): %v", sig, k.KeyIDs, err)
	}
	if err := sig.Verify([]byte(payload), k, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := sig.Verify([]byte(payload+"x"), k, time.Now()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a changed payload: %v", err)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestSplitCommit(t *testing.T) {
	raw := "tree x\nauthor A <a@x> 1 +0000\ncommitter C <c@x> 1 +0000\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NI\n -----END SSH SIGNATURE-----\n\nmsg\n"
	sig, p := SplitCommit([]byte(raw), false)
	if string(sig) != "-----BEGIN SSH SIGNATURE-----\nU1NI\n-----END SSH SIGNATURE-----\n" ||
		string(p) != "tree x\nauthor A <a@x> 1 +0000\ncommitter C <c@x> 1 +0000\n\nmsg\n" {
		t.Fatalf("%q %q", sig, p)
	}
	if Committer([]byte(raw)) != "c@x" {
		t.Fatal(Committer([]byte(raw)))
	}
	if s, p := SplitCommit([]byte("tree x\n\nm\n"), false); s != nil || p != nil {
		t.Fatal("unsigned")
	}
	if _, err := ParseSignature([]byte("-----BEGIN SIGNED MESSAGE-----\nx\n")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("x509: %v", err)
	}
}

// TestForgeKey: gitdb's key, in its OpenPGP form, has the fingerprint
// gitdb computes, and verifies an EdDSA signature made with the same seed.
func TestForgeKey(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sp, _ := ssh.NewPublicKey(pub)
	created := time.Unix(1766300000, 0)
	// gitdb's fingerprint: SHA-1 over 0x99, the length and the v4 body.
	var body bytes.Buffer
	body.Write([]byte{4})
	_ = binary.Write(&body, binary.BigEndian, uint32(created.Unix()))
	body.Write([]byte{22, 9, 0x2b, 0x06, 0x01, 0x04, 0x01, 0xda, 0x47, 0x0f, 0x01, 0x01, 0x07, 0x40})
	body.Write(pub)
	h := sha1.New() //nolint:gosec // the v4 fingerprint
	h.Write([]byte{0x99, byte(body.Len() >> 8), byte(body.Len())})
	h.Write(body.Bytes())
	fp := strings.ToUpper(hex.EncodeToString(h.Sum(nil)))

	fk := ForgeKey{PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))), Created: created, OpenPGPFingerprint: fp}
	keys, err := fk.Keys()
	if err != nil || len(keys) != 2 || keys[1].Fingerprint != fp {
		t.Fatalf("keys %+v: %v", keys, err)
	}
	if _, err := (ForgeKey{PublicKey: fk.PublicKey, Created: created.Add(time.Second), OpenPGPFingerprint: fp}).Keys(); err == nil {
		t.Fatal("a fingerprint for another creation time")
	}

	// Sign as gitdb does: a v4 EdDSA binary signature, from a secret-key
	// packet over the same seed.
	seed := priv.Seed()
	var sk bytes.Buffer
	sk.Write(body.Bytes())
	sk.WriteByte(0) // no S2K: the secret is in the clear
	bits := 256
	for m := byte(0x80); m > 0 && seed[0]&m == 0; m >>= 1 {
		bits--
	}
	mpi := append([]byte{byte(bits >> 8), byte(bits)}, bytes.TrimLeft(seed, "\x00")...)
	sk.Write(mpi)
	var sum uint16
	for _, b := range mpi {
		sum += uint16(b)
	}
	_ = binary.Write(&sk, binary.BigEndian, sum)
	p, err := packet.Read(bytes.NewReader(append([]byte{0x95, byte(sk.Len() >> 8), byte(sk.Len())}, sk.Bytes()...)))
	if err != nil {
		t.Fatal(err)
	}
	pk := p.(*packet.PrivateKey)
	sig := &packet.Signature{Version: 4, SigType: packet.SigTypeBinary, PubKeyAlgo: packet.PubKeyAlgoEdDSA, Hash: crypto.SHA512,
		CreationTime: time.Now(), IssuerKeyId: &pk.KeyId}
	hh, _ := sig.PrepareSign(nil)
	hh.Write([]byte(payload))
	if err := sig.Sign(hh, pk, nil); err != nil {
		t.Fatal(err)
	}
	var armored bytes.Buffer
	aw, _ := armor.Encode(&armored, openpgp.SignatureType, nil)
	_ = sig.Serialize(aw)
	_ = aw.Close()
	s, err := ParseSignature(armored.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Verify([]byte(payload), keys[1], time.Now()); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := s.Verify([]byte(payload+"x"), keys[1], time.Now()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("a changed payload: %v", err)
	}
}

// TestVerifyProof: a key's proof is its signature over the challenge, with
// or without echo's newline; an SSH one is in Hagane's namespace, never
// git's, and an OpenPGP one needs a key that can sign now.
func TestVerifyProof(t *testing.T) {
	const challenge = "hagane-key-proof-abc"
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, _ := ssh.NewSignerFromKey(priv)
	k, _ := ParseKey(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))))
	now := time.Now()
	for _, msg := range []string{challenge, challenge + "\n"} {
		if err := VerifyProof(k, challenge, sshSignIn(t, s, []byte(msg), ProofNamespace), now); err != nil {
			t.Fatalf("%q: %v", msg, err)
		}
	}
	if err := VerifyProof(k, challenge, sshSign(t, s, []byte(challenge)), now); !errors.Is(err, ErrNamespace) {
		t.Fatalf("a signature in git's namespace: %v", err)
	}
	if err := VerifyProof(k, challenge, sshSignIn(t, s, []byte("another"), ProofNamespace), now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another challenge: %v", err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	os, _ := ssh.NewSignerFromKey(other)
	if err := VerifyProof(k, challenge, sshSignIn(t, os, []byte(challenge), ProofNamespace), now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another key: %v", err)
	}
	// A proof in Hagane's namespace is no commit signature either.
	if err := (Signature{}).Verify(nil, k, now); err == nil {
		t.Fatal("an empty signature verified")
	}
	ps, _ := ParseSignature(sshSignIn(t, s, []byte(payload), ProofNamespace))
	if err := ps.Verify([]byte(payload), k, now); !errors.Is(err, ErrNamespace) {
		t.Fatalf("a proof as a commit's signature: %v", err)
	}

	gpgKey := func(cfg *packet.Config) (*openpgp.Entity, Key) {
		e, err := openpgp.NewEntity("Ada", "", "ada@example.com", cfg)
		if err != nil {
			t.Fatal(err)
		}
		var pub bytes.Buffer
		w, _ := armor.Encode(&pub, openpgp.PublicKeyType, nil)
		_ = e.Serialize(w)
		_ = w.Close()
		k, err := ParseKey(pub.String())
		if err != nil {
			t.Fatal(err)
		}
		return e, k
	}
	gpgSign := func(e *openpgp.Entity, msg string, cfg *packet.Config) []byte {
		var b bytes.Buffer
		if err := openpgp.ArmoredDetachSign(&b, e, strings.NewReader(msg), cfg); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	e, gk := gpgKey(nil)
	// OpenPGP counts in whole seconds: check after the key and its
	// signatures were made, whichever second they fell in.
	now = time.Now().Add(time.Second)
	if err := VerifyProof(gk, challenge, gpgSign(e, challenge+"\n", nil), now); err != nil {
		t.Fatal(err)
	}
	if err := VerifyProof(gk, challenge, gpgSign(e, "another", nil), now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another challenge: %v", err)
	}
	if err := VerifyProof(k, challenge, gpgSign(e, challenge, nil), now); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("an OpenPGP signature for an SSH key: %v", err)
	}
	made := now.Add(-2 * time.Hour)
	old := &packet.Config{Time: func() time.Time { return made }, KeyLifetimeSecs: 3600}
	oe, ok := gpgKey(old)
	if err := VerifyProof(ok, challenge, gpgSign(oe, challenge, old), now); !errors.Is(err, ErrKeyExpired) {
		t.Fatalf("an expired key: %v", err)
	}
}

// TestPublishedKeys: the instance key's versions are published, the orgs'
// own aren't; their armored OpenPGP forms come one after another and import
// as one key ring, and one that isn't the key its fingerprint names is left
// out, with an error.
func TestPublishedKeys(t *testing.T) {
	t.Parallel()
	armored := func(comment string) (string, string) {
		e, err := openpgp.NewEntity("gitdb", comment, "", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		w, _ := armor.Encode(&b, openpgp.PublicKeyType, nil)
		if err := e.Serialize(w); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
		return b.String(), strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint))
	}
	v1, fp1 := armored("")
	v2, fp2 := armored("")
	org, fpOrg := armored("acme")
	fks := []ForgeKey{
		{PublicKey: "ssh-ed25519 AAAA1", OpenPGPFingerprint: fp1, OpenPGPPublicKey: v1},
		{PublicKey: "ssh-ed25519 AAAA2\n", OpenPGPFingerprint: fp2, OpenPGPPublicKey: v2},
		{PublicKey: "ssh-ed25519 AAAAorg", OpenPGPFingerprint: fpOrg, OpenPGPPublicKey: org, Org: 7},
		{PublicKey: "ssh-ed25519 AAAA3"},
	}
	pub := Published(fks)
	if len(pub) != 3 || pub[2].PublicKey != "ssh-ed25519 AAAA3" {
		t.Fatalf("published %+v", pub)
	}
	if got := AuthorizedKeys(pub); got != "ssh-ed25519 AAAA1\nssh-ed25519 AAAA2\nssh-ed25519 AAAA3\n" {
		t.Fatalf("authorized keys %q", got)
	}
	b, err := ArmoredKeys(pub)
	if err != nil {
		t.Fatal(err)
	}
	el, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(b))
	if err != nil || len(el) != 1 {
		// ReadArmoredKeyRing reads the first armored block only.
		t.Fatalf("the first key: %d %v", len(el), err)
	}
	if strings.Count(string(b), "-----BEGIN PGP PUBLIC KEY BLOCK-----") != 2 || !strings.HasPrefix(string(b), v1[:20]) ||
		!strings.HasSuffix(string(b), "-----END PGP PUBLIC KEY BLOCK-----\n") {
		t.Fatalf("armored keys:\n%s", b)
	}
	none, err := ArmoredKeys([]ForgeKey{{OpenPGPFingerprint: fp2, OpenPGPPublicKey: v1}, {OpenPGPFingerprint: fp1, OpenPGPPublicKey: "junk"}})
	if len(none) != 0 || err == nil || !strings.Contains(err.Error(), "isn't "+fp2) {
		t.Fatalf("mismatched keys: %q %v", none, err)
	}
}
