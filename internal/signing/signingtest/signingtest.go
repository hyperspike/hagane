// Package signingtest signs as git does, for tests of verification.
package signingtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Key is an SSH signing key.
type Key struct {
	Signer ssh.Signer
	// Public is its authorized-keys line.
	Public string
	// Ed25519 is the raw key.
	Ed25519 ed25519.PrivateKey
}

// NewKey makes an ed25519 key.
func NewKey(t testing.TB) Key {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return Key{Signer: s, Public: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))), Ed25519: priv}
}

// Sign makes an armored SSHSIG signature of msg, as ssh-keygen -Y sign -n
// git does for gpg.format=ssh.
func (k Key) Sign(t testing.TB, msg []byte) []byte {
	t.Helper()
	return k.SignIn(t, msg, "git")
}

// SignProof signs a key's challenge, as ssh-keygen -Y sign -n hagane does.
func (k Key) SignProof(t testing.TB, challenge string) []byte {
	t.Helper()
	return k.SignIn(t, []byte(challenge), "hagane")
}

// SignIn signs msg in namespace ns, as ssh-keygen -Y sign -n ns does.
func (k Key) SignIn(t testing.TB, msg []byte, ns string) []byte {
	t.Helper()
	h := sha512.Sum512(msg)
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{ns, "", "sha512", h[:]})...)
	sig, err := k.Signer.Sign(rand.Reader, signed)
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
	}{1, k.Signer.PublicKey().Marshal(), ns, "", "sha512", ssh.Marshal(sig)})...)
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

// Commit is a commit object's payload (what a signature signs), with the
// given committer email.
func Commit(committer, message string) []byte {
	return []byte("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nauthor A <" + committer + "> 1700000000 +0000\ncommitter A <" +
		committer + "> 1700000000 +0000\n\n" + message + "\n")
}
