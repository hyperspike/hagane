// Package window keeps, in Valkey, what Hagane must write while its
// database can't be (docs/design/maintenance-and-upgrades.md, decision
// 11): sign-ins' state and sessions, the credentials signed out or revoked,
// and the audit records of both. One replica writes them all to Postgres
// once it can again (Flush), and the keys go.
//
// Keys, all under hagane:win:
//
//	login:<state hash>    a sign-in begun, for 10 minutes (taken once)
//	once:<key>            a SAML assertion seen, until it expires
//	sess:<secret hash>    a session, until it expires: what requests read
//	sessions              secret hash → the session as made, for the flush:
//	                      written even once expired, as its audit records
//	                      name its credential
//	deny                  credential id → when it was signed out or revoked
//	audit                 the audit records, oldest first
//	pending               present while any of the above wants a flush
//
// Valkey must keep the deny list through a restart (AOF), or credentials
// signed out during the window are live again.
package window

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/valkey-io/valkey-go"
)

const (
	prefix      = "hagane:win:"
	keySessions = prefix + "sessions"
	keyDeny     = prefix + "deny"
	keyAudit    = prefix + "audit"
	keyPending  = prefix + "pending"
	// LoginTTL is how long a sign-in may take.
	LoginTTL = 10 * time.Minute
)

// Window is the store. Its methods are safe for concurrent use.
type Window struct {
	c       valkey.Client
	pending atomic.Bool
}

// New is the window on c.
func New(c valkey.Client) *Window { return &Window{c: c} }

// Login is a sign-in begun: what the callback checks.
type Login struct {
	ProviderID uuid.UUID `json:"provider_id"`
	Verifier   string    `json:"verifier,omitempty"`
	Nonce      string    `json:"nonce,omitempty"`
	ReturnTo   string    `json:"return_to,omitempty"`
	RequestID  string    `json:"request_id,omitempty"` // SAML's AuthnRequest id
}

// Session is a session made during the window. Its id is the credential's
// id from the first request on: the flush writes the credential with it.
type Session struct {
	ID               uuid.UUID     `json:"id"`
	PrincipalID      uuid.UUID     `json:"principal_id"`
	ProviderID       uuid.UUID     `json:"provider_id"`
	SecretHash       []byte        `json:"secret_hash"`
	CreatedAt        time.Time     `json:"created_at"`
	ExpiresAt        time.Time     `json:"expires_at"`
	IdleTimeout      time.Duration `json:"idle_timeout"`
	LastUsedAt       time.Time     `json:"last_used_at"`
	AMR              []string      `json:"amr"`
	ACR              string        `json:"acr"`
	SourceIP         string        `json:"source_ip,omitempty"`
	UserAgent        string        `json:"user_agent,omitempty"`
	SAMLNameID       string        `json:"saml_name_id,omitempty"`
	SAMLSessionIndex string        `json:"saml_session_index,omitempty"`
}

// Live is whether the session may be used at now.
func (s Session) Live(now time.Time) bool {
	return now.Before(s.ExpiresAt) && (s.IdleTimeout <= 0 || now.Before(s.LastUsedAt.Add(s.IdleTimeout)))
}

// The kinds of Record.
const (
	AuditAuth = "auth" // login's records: db.AuditAuthParams
	AuditAPI  = "api"  // the API's: db.InsertAuditParams
)

// Record is an audit record kept for the flush: Kind says which query
// writes it, Body its arguments as that query takes them.
type Record struct {
	Kind string          `json:"kind"` // "auth" (db.AuditAuthParams) or "api" (db.InsertAuditParams)
	Body json.RawMessage `json:"body"`
}

// Pending is whether anything waits for a flush, as last seen (Run).
// Authentication asks Valkey only while it does.
func (w *Window) Pending() bool { return w != nil && w.pending.Load() }

// Run keeps Pending up to date every 5 seconds, for the window's writes
// other replicas made, until ctx ends.
func (w *Window) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		w.Refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Refresh reads whether anything is pending.
func (w *Window) Refresh(ctx context.Context) {
	n, err := w.c.Do(ctx, w.c.B().Exists().Key(keyPending).Build()).AsInt64()
	if err == nil {
		w.pending.Store(n > 0)
	}
}

// markPending follows every write: after it, so that a flush that found
// nothing left and dropped pending can't miss what was written meanwhile.
func (w *Window) markPending(ctx context.Context) error {
	w.pending.Store(true)
	return w.c.Do(ctx, w.c.B().Set().Key(keyPending).Value("1").Build()).Error()
}

func hexOf(b []byte) string { return hex.EncodeToString(b) }

// BeginLogin keeps a sign-in begun under its state's hash.
func (w *Window) BeginLogin(ctx context.Context, stateHash []byte, l Login) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return w.c.Do(ctx, w.c.B().Set().Key(prefix+"login:"+hexOf(stateHash)).Value(string(b)).Ex(LoginTTL).Build()).Error()
}

// TakeLogin takes a sign-in begun, once: false when there's none.
func (w *Window) TakeLogin(ctx context.Context, stateHash []byte) (Login, bool, error) {
	var l Login
	s, err := w.c.Do(ctx, w.c.B().Getdel().Key(prefix+"login:"+hexOf(stateHash)).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	return l, true, json.Unmarshal([]byte(s), &l)
}

// Once says whether key is seen for the first time, and keeps it until
// until: a SAML assertion is consumed once.
func (w *Window) Once(ctx context.Context, key string, until time.Time) (bool, error) {
	ttl := time.Until(until)
	if ttl < time.Minute {
		ttl = time.Minute
	}
	err := w.c.Do(ctx, w.c.B().Set().Key(prefix+"once:"+key).Value("1").Nx().Ex(ttl).Build()).Error()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return err == nil, err
}

// PutSession keeps s until it expires, for every replica and the flush.
func (w *Window) PutSession(ctx context.Context, s Session) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	h := hexOf(s.SecretHash)
	for _, r := range w.c.DoMulti(ctx,
		w.c.B().Set().Key(prefix+"sess:"+h).Value(string(b)).Pxat(s.ExpiresAt).Build(),
		w.c.B().Hset().Key(keySessions).FieldValue().FieldValue(h, string(b)).Build()) {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return w.markPending(ctx)
}

// Session is the live session with secretHash: false when there's none.
func (w *Window) Session(ctx context.Context, secretHash []byte, now time.Time) (Session, bool, error) {
	var s Session
	v, err := w.c.Do(ctx, w.c.B().Get().Key(prefix+"sess:"+hexOf(secretHash)).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return s, false, err
	}
	return s, s.Live(now), nil
}

// Touch moves s's idle clock to now, at most once a minute.
func (w *Window) Touch(ctx context.Context, s Session, now time.Time) error {
	if now.Sub(s.LastUsedAt) < time.Minute {
		return nil
	}
	s.LastUsedAt = now
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return w.c.Do(ctx, w.c.B().Set().Key(prefix+"sess:"+hexOf(s.SecretHash)).Value(string(b)).Xx().Pxat(s.ExpiresAt).Build()).Error()
}

// Deny signs out, or revokes, the credential id at at: every replica
// refuses it from now, and the flush revokes it in Postgres.
func (w *Window) Deny(ctx context.Context, id uuid.UUID, at time.Time) error {
	w.pending.Store(true) // this replica checks the list from now
	if err := w.c.Do(ctx, w.c.B().Hset().Key(keyDeny).FieldValue().FieldValue(id.String(), strconv.FormatInt(at.UnixMicro(), 10)).Build()).Error(); err != nil {
		return err
	}
	return w.markPending(ctx)
}

// Denied is whether id was signed out or revoked during the window.
func (w *Window) Denied(ctx context.Context, id uuid.UUID) (bool, error) {
	n, err := w.c.Do(ctx, w.c.B().Hexists().Key(keyDeny).Field(id.String()).Build()).AsBool()
	return n, err
}

// Audit keeps a record for the flush, after those before it.
func (w *Window) Audit(ctx context.Context, kind string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	rec, err := json.Marshal(Record{Kind: kind, Body: b})
	if err != nil {
		return err
	}
	if err := w.c.Do(ctx, w.c.B().Rpush().Key(keyAudit).Element(string(rec)).Build()).Error(); err != nil {
		return err
	}
	return w.markPending(ctx)
}

// Flusher writes what the window kept to Postgres. Each call is
// idempotent: a flush cut off part way is resumed by the next.
type Flusher interface {
	// Session writes s as a credential, revoked at revokedAt when it isn't
	// zero.
	Session(ctx context.Context, s Session, revokedAt time.Time) error
	// Revoke revokes credential id at at.
	Revoke(ctx context.Context, id uuid.UUID, at time.Time) error
	// Audit writes one record.
	Audit(ctx context.Context, r Record) error
}

// Flush writes the sessions, then the denials, then the audit records, and
// drops each from Valkey once written. It says how many of each. With
// nothing left, nothing is pending.
func (w *Window) Flush(ctx context.Context, f Flusher) (sessions, denials, records int, err error) {
	deny, err := w.c.Do(ctx, w.c.B().Hgetall().Key(keyDeny).Build()).AsStrMap()
	if err != nil {
		return 0, 0, 0, err
	}
	denied := map[uuid.UUID]time.Time{}
	for k, v := range deny {
		id, err := uuid.Parse(k)
		us, perr := strconv.ParseInt(v, 10, 64)
		if err != nil || perr != nil {
			return 0, 0, 0, errors.New("window: a deny entry doesn't parse: " + k)
		}
		denied[id] = time.UnixMicro(us).UTC()
	}
	made, err := w.c.Do(ctx, w.c.B().Hgetall().Key(keySessions).Build()).AsStrMap()
	if err != nil {
		return 0, 0, 0, err
	}
	for h, v := range made {
		// The live copy has the idle clock; an expired one is gone.
		live, err := w.c.Do(ctx, w.c.B().Get().Key(prefix+"sess:"+h).Build()).ToString()
		if err != nil && !valkey.IsValkeyNil(err) {
			return sessions, 0, 0, err
		}
		if err == nil {
			v = live
		}
		var s Session
		if err := json.Unmarshal([]byte(v), &s); err != nil {
			return sessions, 0, 0, err
		}
		if err := f.Session(ctx, s, denied[s.ID]); err != nil {
			return sessions, 0, 0, err
		}
		sessions++
		// Postgres has it now: requests read it there.
		for _, r := range w.c.DoMulti(ctx, w.c.B().Del().Key(prefix+"sess:"+h).Build(), w.c.B().Hdel().Key(keySessions).Field(h).Build()) {
			if err := r.Error(); err != nil {
				return sessions, 0, 0, err
			}
		}
	}
	for id, at := range denied {
		if err := f.Revoke(ctx, id, at); err != nil {
			return sessions, denials, 0, err
		}
		if err := w.c.Do(ctx, w.c.B().Hdel().Key(keyDeny).Field(id.String()).Build()).Error(); err != nil {
			return sessions, denials, 0, err
		}
		denials++
	}
	for {
		v, err := w.c.Do(ctx, w.c.B().Lindex().Key(keyAudit).Index(0).Build()).ToString()
		if valkey.IsValkeyNil(err) {
			break
		}
		if err != nil {
			return sessions, denials, records, err
		}
		var r Record
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return sessions, denials, records, err
		}
		if err := f.Audit(ctx, r); err != nil {
			return sessions, denials, records, err
		}
		if err := w.c.Do(ctx, w.c.B().Lpop().Key(keyAudit).Build()).Error(); err != nil {
			return sessions, denials, records, err
		}
		records++
	}
	// Nothing left: unless another replica added something meanwhile.
	// One key a command: in a cluster, the keys are in different slots.
	var left int64
	for _, r := range w.c.DoMulti(ctx, w.c.B().Exists().Key(keySessions).Build(), w.c.B().Exists().Key(keyDeny).Build(),
		w.c.B().Exists().Key(keyAudit).Build()) {
		n, err := r.AsInt64()
		if err != nil {
			return sessions, denials, records, err
		}
		left += n
	}
	if left == 0 {
		if err := w.c.Do(ctx, w.c.B().Del().Key(keyPending).Build()).Error(); err != nil {
			return sessions, denials, records, err
		}
		w.pending.Store(false)
	}
	return sessions, denials, records, nil
}
