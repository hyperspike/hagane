package signing

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// pgpKey makes ada's key, created at made and living for life (0 for
// ever), and signs payload with it at made.
func pgpKey(t *testing.T, made time.Time, life uint32, revoke bool) (Key, []byte) {
	t.Helper()
	cfg := &packet.Config{Time: func() time.Time { return made }, KeyLifetimeSecs: life}
	e, err := openpgp.NewEntity("Ada", "", "ada@example.com", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var sig bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&sig, e, strings.NewReader(payload), cfg); err != nil {
		t.Fatal(err)
	}
	if revoke {
		if err := e.RevokeKey(packet.KeyCompromised, "lost", cfg); err != nil {
			t.Fatal(err)
		}
	}
	var pub bytes.Buffer
	w, _ := armor.Encode(&pub, openpgp.PublicKeyType, nil)
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	k, err := ParseKey(pub.String())
	if err != nil {
		t.Fatal(err)
	}
	return k, sig.Bytes()
}

func TestDescribePGP(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	check := func(k Key, sig []byte) Result {
		t.Helper()
		res, err := Check(sig, []byte(payload), nil, func([]string) ([]Owned, error) {
			return []Owned{{Key: k, Login: "ada", Emails: []string{"ada@example.com"}, Confirmed: true}}, nil
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	k, sig := pgpKey(t, now.Add(-time.Hour), 0, false)
	d, err := DescribePGP(k.Public, now)
	if err != nil || d.State != StateValid || !d.Expires.IsZero() || d.KeyID != k.KeyIDs[0] || len(d.Subkeys) != 1 {
		t.Fatalf("a lasting key: %+v, %v", d, err)
	}
	// NewEntity's subkey encrypts.
	if s := d.Subkeys[0]; s.CanSign || s.State != StateValid || s.KeyID != k.KeyIDs[1] {
		t.Fatalf("its subkey: %+v", s)
	}
	if r := check(k, sig); !r.Verified {
		t.Fatalf("a lasting key's signature: %+v", r)
	}

	made := now.Add(-2 * time.Hour)
	k, sig = pgpKey(t, made, 3600, false)
	d, err = DescribePGP(k.Public, now)
	if err != nil || d.State != StateExpired || !d.Expires.Equal(made.Add(time.Hour)) {
		t.Fatalf("an expired key: %+v, %v", d, err)
	}
	if d, _ := DescribePGP(k.Public, made.Add(time.Minute)); d.State != StateValid {
		t.Fatalf("the key before it expired: %+v", d)
	}
	if r := check(k, sig); r.Verified || r.Reason != "expired_key" || r.Signer != "ada" {
		t.Fatalf("an expired key's signature: %+v", r)
	}

	k, sig = pgpKey(t, now.Add(-time.Hour), 0, true)
	if d, err := DescribePGP(k.Public, now); err != nil || d.State != StateRevoked {
		t.Fatalf("a revoked key: %+v, %v", d, err)
	}
	if r := check(k, sig); r.Verified || r.Reason != "revoked_key" {
		t.Fatalf("a revoked key's signature: %+v", r)
	}

	if _, err := DescribePGP("not a key", now); err == nil {
		t.Fatal("garbage described")
	}
}
