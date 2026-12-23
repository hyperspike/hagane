package signing

import (
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// Key states, as of a time: valid, or why the key's signatures don't
// verify then. Verification checks a key at the time it runs, not when
// the commit was signed, so a key that expires or is revoked turns every
// commit it signed Unverified.
const (
	StateValid      = "valid"
	StateExpired    = "expired"
	StateRevoked    = "revoked"
	StateCannotSign = "cannot_sign"
)

// PGPKey describes an OpenPGP key as a keys page shows it.
type PGPKey struct {
	// KeyID is the primary key's long id, as gpg --keyid-format long
	// shows it and git's user.signingkey takes it.
	KeyID   string
	Created time.Time
	// Expires is when the primary key expires; zero when it doesn't.
	Expires time.Time
	// State is the whole key's: cannot_sign when no key in it may sign.
	State   string
	Subkeys []PGPSubkey
}

// PGPSubkey is one of a key's subkeys.
type PGPSubkey struct {
	KeyID   string
	Created time.Time
	Expires time.Time
	// CanSign is whether its self-signature lets it sign.
	CanSign bool
	// State is valid, expired or revoked.
	State string
}

// DescribePGP reads an armored OpenPGP public key, as ParseKey stores it,
// as of now.
func DescribePGP(armored string, now time.Time) (PGPKey, error) {
	el, err := openpgp.ReadArmoredKeyRing(strings.NewReader(armored))
	if err != nil || len(el) != 1 {
		return PGPKey{}, ErrKey
	}
	e := el[0]
	pk := e.PrimaryKey
	out := PGPKey{KeyID: keyID(pk.KeyId), Created: pk.CreationTime, State: StateValid}
	self, ident := e.PrimarySelfSignature()
	if self != nil {
		out.Expires = expiry(pk, self)
	}
	switch {
	case e.Revoked(now) || (ident != nil && ident.Revoked(now)):
		out.State = StateRevoked
	case self == nil:
		out.State = StateCannotSign
	case pk.KeyExpired(self, now) || self.SigExpired(now):
		out.State = StateExpired
	default:
		if _, ok := e.SigningKey(now); !ok {
			out.State = StateCannotSign
		}
	}
	for _, s := range e.Subkeys {
		sub := PGPSubkey{KeyID: keyID(s.PublicKey.KeyId), Created: s.PublicKey.CreationTime, State: StateValid}
		if s.Sig != nil {
			sub.Expires = expiry(s.PublicKey, s.Sig)
			sub.CanSign = s.Sig.FlagsValid && s.Sig.FlagSign && s.PublicKey.PubKeyAlgo.CanSign()
		}
		switch {
		case s.Revoked(now):
			sub.State = StateRevoked
		case s.Sig != nil && (s.PublicKey.KeyExpired(s.Sig, now) || s.Sig.SigExpired(now)):
			sub.State = StateExpired
		}
		out.Subkeys = append(out.Subkeys, sub)
	}
	return out, nil
}

// expiry is when sig says pk expires, or zero.
func expiry(pk *packet.PublicKey, sig *packet.Signature) time.Time {
	if sig.KeyLifetimeSecs == nil || *sig.KeyLifetimeSecs == 0 {
		return time.Time{}
	}
	return pk.CreationTime.Add(time.Duration(*sig.KeyLifetimeSecs) * time.Second)
}
