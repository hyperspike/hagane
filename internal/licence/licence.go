// Package licence reads and checks Hagane's licence files, offline
// (docs/design/shipping.md, §3): a payload signed with Ed25519 by a key
// whose public half is compiled into the binary, and the state a cell is
// in from its licence, its trial and the clock. Enforcement is off unless
// the cell turns it on (HAGANE_LICENCE_ENFORCE): Hagane is open source,
// and with it off nothing is limited (StateOff).
package licence

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	begin = "-----BEGIN HAGANE LICENCE-----"
	end   = "-----END HAGANE LICENCE-----"

	// Trial is how long a cell runs with no licence; Grace how long after
	// expiry it keeps working; Warn how long before expiry owners are told.
	Trial = 30 * 24 * time.Hour
	Grace = 30 * 24 * time.Hour
	Warn  = 30 * 24 * time.Hour
)

// Payload is what a licence says. Every field is required but Notes.
type Payload struct {
	V        int       `json:"v"`
	ID       uuid.UUID `json:"id"`
	Key      string    `json:"key"`
	Customer string    `json:"customer"`
	Issued   time.Time `json:"issued"`
	Starts   time.Time `json:"starts"`
	Expires  time.Time `json:"expires"`
	Seats    int       `json:"seats"`
	Notes    string    `json:"notes,omitempty"`
}

// Licence is a verified licence: its payload, and the file it came from.
type Licence struct {
	Payload
	Raw string
}

// Keyring holds the public keys licences may be signed with, by id.
type Keyring map[string]ed25519.PublicKey

// Keys are Hyperspike's licence keys. A key is retired by removing it in
// a release; licences it signed stop verifying there.
var Keys = Keyring{
	"hs-2026-1": mustKey("jlJ-oOQha96kKWtcEHVDG6zbMkB6EC3ePKwFEj5TGRs"),
}

func mustKey(s string) ed25519.PublicKey {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		panic("licence: a bad public key")
	}
	return ed25519.PublicKey(b)
}

var (
	ErrFormat    = errors.New("not a Hagane licence file")
	ErrSignature = errors.New("the licence's signature doesn't verify")
	ErrKey       = errors.New("the licence is signed by a key this release doesn't know")
)

// Parse verifies a licence file against keys. Whitespace around and
// inside the armour is ignored, so a file mangled by mail still reads.
func Parse(raw []byte, keys Keyring) (*Licence, error) {
	s := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(s, begin) || !strings.HasSuffix(s, end) {
		return nil, ErrFormat
	}
	body := strings.Join(strings.Fields(s[len(begin):len(s)-len(end)]), "")
	p64, s64, ok := strings.Cut(body, ".")
	if !ok {
		return nil, ErrFormat
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p64)
	sig, err2 := base64.RawURLEncoding.DecodeString(s64)
	if err1 != nil || err2 != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrFormat
	}
	// Which key, before trusting anything else the payload says.
	var head struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(payload, &head) != nil {
		return nil, ErrFormat
	}
	pub, ok := keys[head.Key]
	if !ok {
		return nil, ErrKey
	}
	if !ed25519.Verify(pub, payload, sig) {
		return nil, ErrSignature
	}
	var p Payload
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	return &Licence{Payload: p, Raw: Armour(payload, sig)}, nil
}

func (p Payload) check() error {
	switch {
	case p.V != 1:
		return fmt.Errorf("%w: version %d", ErrFormat, p.V)
	case p.ID == uuid.Nil, p.Customer == "", len(p.Customer) > 200, len(p.Notes) > 2000:
		return fmt.Errorf("%w: id, customer or notes", ErrFormat)
	case p.Issued.IsZero(), p.Starts.IsZero(), !p.Expires.After(p.Starts):
		return fmt.Errorf("%w: its dates", ErrFormat)
	case p.Seats < 1, p.Seats > math.MaxInt32:
		return fmt.Errorf("%w: seats", ErrFormat)
	}
	return nil
}

// Armour is the file for a signed payload.
func Armour(payload, sig []byte) string {
	body := base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
	var b strings.Builder
	b.WriteString(begin + "\n")
	for len(body) > 64 {
		b.WriteString(body[:64] + "\n")
		body = body[64:]
	}
	b.WriteString(body + "\n" + end + "\n")
	return b.String()
}

// Sign makes a licence file of p with key, named keyID. It is for
// cmd/hagane-licence and tests: Hyperspike's private keys never enter
// the repo.
func Sign(p Payload, keyID string, key ed25519.PrivateKey) (string, error) {
	p.V, p.Key = 1, keyID
	if err := p.check(); err != nil {
		return "", err
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return Armour(payload, ed25519.Sign(key, payload)), nil
}

// State is where a cell stands (docs/design/shipping.md, decision 13).
type State string

const (
	// StateOff is a cell that doesn't enforce licences: no trial, no seat
	// limit, never read-only, whatever is installed.
	StateOff      State = "off"
	StateTrial    State = "trial"
	StateValid    State = "valid"
	StateExpiring State = "expiring"
	StateGrace    State = "grace"
	StateExpired  State = "expired"
)

// Status is a cell's state, and what it's judged from.
type Status struct {
	State State
	// Licence is the installed licence, verified; nil for none (or one
	// that doesn't verify, or hasn't started).
	Licence *Licence
	// Ends is when the state's period ends: the trial's end, the
	// licence's expiry, or its grace's end. Zero once expired.
	Ends time.Time
	// Seats is the seat limit, 0 for none (a trial with no licence ever).
	Seats int
	// ReadOnly says the cell must not write (decision 14).
	ReadOnly bool
	// Reason says why, for people: empty when nothing is wrong.
	Reason string
}

// JudgeAt is Judge when enforced, and StateOff otherwise: the licence
// installed, if any, is reported but limits nothing.
func JudgeAt(enforced bool, l *Licence, trialStarted, seen, now time.Time) Status {
	if !enforced {
		return Status{State: StateOff, Licence: l}
	}
	return Judge(l, trialStarted, seen, now)
}

// Judge is the state at now, enforced, for the licence installed (nil for none),
// the cell's trial start and the latest time it has seen. now is taken
// as the later of now and seen, so a clock turned back undoes nothing.
func Judge(l *Licence, trialStarted, seen, now time.Time) Status {
	if seen.After(now) {
		now = seen
	}
	day := func(t time.Time) string { return t.UTC().Format("2006-01-02") }
	if l == nil || now.Before(l.Starts) {
		ends := trialStarted.Add(Trial)
		if now.Before(ends) {
			return Status{State: StateTrial, Ends: ends,
				Reason: fmt.Sprintf("Hagane is in its trial, until %s. Install a licence with hagane licence install.", day(ends))}
		}
		return Status{State: StateExpired, ReadOnly: true,
			Reason: fmt.Sprintf("Hagane's trial ended on %s, so it is read-only. Install a licence with hagane licence install.", day(ends))}
	}
	s := Status{Licence: l, Seats: l.Seats}
	switch {
	case now.Before(l.Expires.Add(-Warn)):
		s.State, s.Ends = StateValid, l.Expires
	case now.Before(l.Expires):
		s.State, s.Ends = StateExpiring, l.Expires
		s.Reason = fmt.Sprintf("Hagane's licence expires on %s. Install its renewal with hagane licence install.", day(l.Expires))
	case now.Before(l.Expires.Add(Grace)):
		s.State, s.Ends = StateGrace, l.Expires.Add(Grace)
		s.Reason = fmt.Sprintf("Hagane's licence expired on %s. It turns read-only on %s unless a new one is installed with hagane licence install.",
			day(l.Expires), day(s.Ends))
	default:
		s.State, s.ReadOnly = StateExpired, true
		s.Reason = fmt.Sprintf("Hagane's licence expired on %s, so it is read-only. Install a new one with hagane licence install.", day(l.Expires))
	}
	return s
}

// SeatRefusal is the SQLSTATE the database raises when a person would
// take a seat past the licence's count (00239).
const SeatRefusal = "HG402"

// SeatRefused says err is the licence refusing a seat, and gives its
// message for people ("the licence's 50 seats are taken").
func SeatRefused(err error) (string, bool) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == SeatRefusal {
		return pg.Message, true
	}
	return "", false
}
