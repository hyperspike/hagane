// Package ssf is Hagane as an OpenID Shared Signals Framework 1.0
// receiver (docs/design/step-up-ssf-dbsc.md §2): an enterprise's identity
// provider pushes Security Event Tokens (RFC 8417) about its people, by
// RFC 8935 push delivery, and Hagane acts on the CAEP and RISC events
// among them:
//
//	POST /ssf/{idp}/events   Content-Type: application/secevent+jwt
//
// A SET must be signed with a key in the transmitter's JWKS (the
// receiver's jwks_uri, or the one its /.well-known/ssf-configuration
// names), name the configured issuer and audience, carry a new jti and
// one event, and have neither exp nor sub. Its subject is the top-level
// sub_id, or the event's subject (CAEP and RISC's older form): iss_sub,
// email, opaque, complex with a user of those, or aliases of them. Hagane answers 202 for
// a SET it took, whether or not it acted on it, and 400 with RFC 8935's
// {"err", "description"} for one it refused.
//
// Hagane is a transmitter too (transmit.go): it sends its own CAEP and
// RISC events to the receivers an enterprise's owner lets have them.
package ssf

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Event types Hagane acts on.
const (
	CAEP = "https://schemas.openid.net/secevent/caep/event-type/"
	RISC = "https://schemas.openid.net/secevent/risc/event-type/"

	SessionRevoked       = CAEP + "session-revoked"
	CredentialChange     = CAEP + "credential-change"
	AssuranceLevelChange = CAEP + "assurance-level-change"
	SessionsRevoked      = RISC + "sessions-revoked"
	CredentialCompromise = RISC + "credential-compromise"
	AccountDisabled      = RISC + "account-disabled"
	AccountPurged        = RISC + "account-purged"
	AccountEnabled       = RISC + "account-enabled"
	Verification         = "https://schemas.openid.net/secevent/ssf/event-type/verification"

	// DeliveryPush is RFC 8935's delivery method.
	DeliveryPush = "urn:ietf:rfc:8935"
)

// algorithms are the signatures a SET may have: never none, nor a
// shared secret.
var algorithms = []jose.SignatureAlgorithm{jose.RS256, jose.RS384, jose.RS512, jose.ES256, jose.ES384, jose.ES512,
	jose.PS256, jose.PS384, jose.PS512, jose.EdDSA}

const (
	maxSET = 64 << 10
	// maxAge is how old a SET's iat may be: its jti is kept as long.
	maxAge = 7 * 24 * time.Hour
	// maxSkew is how far ahead of Hagane's clock its iat may be.
	maxSkew = 5 * time.Minute
	// configTTL is how long a transmitter's SSF configuration is kept.
	configTTL = time.Hour
)

// PushURL is where a provider's transmitter pushes, under Hagane's base URL.
func PushURL(base, slug string) string {
	return strings.TrimRight(base, "/") + "/ssf/" + slug + "/events"
}

// Options configure the receiver.
type Options struct {
	// BaseURL is Hagane's external URL: a receiver's default audience is
	// its push URL under it.
	BaseURL string
	// HTTPClient fetches transmitters' JWKS and SSF configuration; it
	// should be an egress client, as their URLs are an admin's.
	HTTPClient *http.Client
	// Now is the clock (tests).
	Now func() time.Time
	// Refusing, when set, says whether the database is read-only just now:
	// then pushes are refused with 503, and the transmitter retries.
	Refusing func() (string, bool)
}

// Handler receives SETs.
type Handler struct {
	q   *db.Queries
	opt Options

	mu      sync.Mutex
	keys    map[string]*oidc.RemoteKeySet // by JWKS URL
	configs map[string]config             // by issuer
}

type config struct {
	jwks string
	at   time.Time
}

// New is a receiver on pool (as hagane_app).
func New(pool *pgxpool.Pool, opt Options) *Handler {
	if opt.HTTPClient == nil {
		opt.HTTPClient = http.DefaultClient
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Handler{q: db.New(pool), opt: opt, keys: map[string]*oidc.RemoteKeySet{}, configs: map[string]config{}}
}

// Register adds the push endpoint to mux. It is a cross-site POST by
// design: the SET's signature is what makes it safe.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /ssf/{idp}/events", h.push)
}

// refusal is RFC 8935 §2.3's error.
type refusal struct {
	err, description string
}

func (r *refusal) Error() string { return r.err + ": " + r.description }

func refuse(err, format string, a ...any) *refusal {
	return &refusal{err: err, description: fmt.Sprintf(format, a...)}
}

func (h *Handler) push(w http.ResponseWriter, r *http.Request) {
	if h.opt.Refusing != nil {
		if why, refused := h.opt.Refusing(); refused {
			w.Header().Set("Retry-After", "60")
			http.Error(w, why, http.StatusServiceUnavailable)
			return
		}
	}
	rec, err := h.q.SSFReceiver(r.Context(), r.PathValue("idp"))
	if store.NotFound(err) {
		http.Error(w, "No such receiver.", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("ssf: receiver", "err", err)
		http.Error(w, "Internal error.", http.StatusInternalServerError)
		return
	}
	set, err := h.verify(r, rec)
	var rf *refusal
	if errors.As(err, &rf) {
		slog.Info("ssf: refused a SET", "idp", r.PathValue("idp"), "err", rf.err, "why", rf.description)
		metrics.SSFEvent("", "refused_"+rf.err)
		writeRefusal(w, rf)
		return
	}
	if err != nil {
		slog.Error("ssf: verify", "idp", r.PathValue("idp"), "err", err)
		http.Error(w, "Internal error.", http.StatusInternalServerError)
		return
	}
	outcome, err := h.apply(r.Context(), rec, set)
	if err != nil {
		slog.Error("ssf: apply", "idp", r.PathValue("idp"), "err", err)
		http.Error(w, "Internal error.", http.StatusInternalServerError)
		return
	}
	metrics.SSFEvent(set.event, outcome)
	w.WriteHeader(http.StatusAccepted)
}

func writeRefusal(w http.ResponseWriter, rf *refusal) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"err": rf.err, "description": rf.description})
}

// set is a verified SET's one event.
type set struct {
	jti, txn, event string
	body            map[string]any
	subject         map[string]any
}

// claims are the SET's, as RFC 8417 and SSF 1.0 §4 have them.
type claims struct {
	Iss    string                     `json:"iss"`
	Aud    audience                   `json:"aud"`
	Iat    *float64                   `json:"iat"`
	Jti    string                     `json:"jti"`
	Txn    string                     `json:"txn"`
	Exp    any                        `json:"exp"`
	Sub    any                        `json:"sub"`
	SubID  map[string]any             `json:"sub_id"`
	Events map[string]json.RawMessage `json:"events"`
}

// audience is aud, a string or an array of them.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func (h *Handler) verify(r *http.Request, rec db.SSFReceiverRow) (*set, error) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/secevent+jwt" {
		return nil, refuse("invalid_request", "The body must be one SET, as application/secevent+jwt.")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxSET))
	if err != nil {
		return nil, refuse("invalid_request", "The SET is too large.")
	}
	token := strings.TrimSpace(string(raw))
	jws, err := jose.ParseSigned(token, algorithms)
	if err != nil || len(jws.Signatures) != 1 {
		return nil, refuse("invalid_request", "The SET isn't a JWS signed with an asymmetric key.")
	}
	if typ, _ := jws.Signatures[0].Header.ExtraHeaders[jose.HeaderType].(string); !strings.EqualFold(strings.TrimPrefix(typ, "application/"), "secevent+jwt") {
		return nil, refuse("invalid_request", "The SET's typ must be secevent+jwt.")
	}
	ks, err := h.keySet(r.Context(), rec)
	if err != nil {
		return nil, refuse("invalid_key", "The transmitter's keys can't be read: %v.", err)
	}
	payload, err := ks.VerifySignature(r.Context(), token)
	if err != nil {
		return nil, refuse("invalid_key", "The SET's signature doesn't verify with the transmitter's keys.")
	}
	var c claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, refuse("invalid_request", "The SET's claims aren't JSON.")
	}
	if c.Iss != rec.Issuer {
		return nil, refuse("invalid_issuer", "The SET's iss isn't this receiver's transmitter.")
	}
	if !slices.Contains(c.Aud, rec.Audience) {
		return nil, refuse("invalid_audience", "The SET's aud doesn't name this receiver.")
	}
	if c.Exp != nil || c.Sub != nil {
		return nil, refuse("invalid_request", "A SET has neither exp nor sub (SSF 1.0 §4.1).")
	}
	if c.Jti == "" || c.Iat == nil {
		return nil, refuse("invalid_request", "The SET needs jti and iat.")
	}
	now := h.opt.Now()
	iat := time.Unix(int64(*c.Iat), 0)
	if iat.After(now.Add(maxSkew)) || iat.Before(now.Add(-maxAge)) {
		return nil, refuse("invalid_request", "The SET's iat is in the future, or more than 7 days ago.")
	}
	if len(c.Events) != 1 {
		return nil, refuse("invalid_request", "A SET carries one event.")
	}
	s := &set{jti: c.Jti, txn: c.Txn, subject: c.SubID}
	for typ, body := range c.Events {
		s.event = typ
		if err := json.Unmarshal(body, &s.body); err != nil || s.body == nil {
			return nil, refuse("invalid_request", "The event's claims must be an object.")
		}
	}
	if s.subject == nil {
		// CAEP and RISC's older form: the subject in the event.
		s.subject, _ = s.body["subject"].(map[string]any)
	}
	return s, nil
}

// keySet is the transmitter's JWKS: the receiver's jwks_uri, or the one
// its SSF configuration names.
func (h *Handler) keySet(ctx context.Context, rec db.SSFReceiverRow) (*oidc.RemoteKeySet, error) {
	uri := rec.JwksUri
	if uri == "" {
		var err error
		if uri, err = h.jwksFromConfig(ctx, rec.Issuer); err != nil {
			return nil, err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ks := h.keys[uri]
	if ks == nil {
		// The key set refetches with this context when a kid is new.
		ks = oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), h.opt.HTTPClient), uri)
		h.keys[uri] = ks
	}
	return ks, nil
}

func (h *Handler) jwksFromConfig(ctx context.Context, issuer string) (string, error) {
	h.mu.Lock()
	c, ok := h.configs[issuer]
	h.mu.Unlock()
	if ok && h.opt.Now().Sub(c.at) < configTTL {
		return c.jwks, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(issuer, "/")+"/.well-known/ssf-configuration", nil)
	if err != nil {
		return "", err
	}
	resp, err := h.opt.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("its SSF configuration answered %d", resp.StatusCode)
	}
	var meta struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta); err != nil {
		return "", fmt.Errorf("its SSF configuration: %w", err)
	}
	if meta.Issuer != issuer || !strings.HasPrefix(meta.JWKSURI, "https://") {
		return "", errors.New("its SSF configuration names another issuer, or no https jwks_uri")
	}
	h.mu.Lock()
	h.configs[issuer] = config{jwks: meta.JWKSURI, at: h.opt.Now()}
	h.mu.Unlock()
	return meta.JWKSURI, nil
}

// action is what an event does to its subject (§2's table).
func action(event string, body map[string]any) string {
	switch event {
	case SessionRevoked, SessionsRevoked:
		return "revoke_sessions"
	case CredentialChange:
		return "step_up"
	case AssuranceLevelChange:
		if body["change_direction"] == "decrease" {
			return "step_up"
		}
		return "none"
	case CredentialCompromise:
		return "revoke_step_up"
	case AccountDisabled, AccountPurged:
		return "freeze"
	case Verification:
		return "verify"
	}
	return "none"
}

// subjectOf is who an event is about, as the store finds people: sub (a
// subject at the provider) or email; ok false when it names no one Hagane
// can find this way.
func subjectOf(s map[string]any, rec db.SSFReceiverRow) (kind, value, format string, ok bool) {
	format, _ = s["format"].(string)
	switch format {
	case "iss_sub":
		iss, _ := s["iss"].(string)
		sub, _ := s["sub"].(string)
		if sub != "" && (iss == rec.ProviderIssuer || iss == rec.Issuer) {
			return "sub", sub, format, true
		}
	case "email":
		if e, _ := s["email"].(string); e != "" && len(e) <= 254 {
			return "email", e, format, true
		}
	case "opaque":
		if id, _ := s["id"].(string); id != "" {
			return "sub", id, format, true
		}
	case "complex":
		if u, _ := s["user"].(map[string]any); u != nil {
			kind, value, _, ok = subjectOf(u, rec)
			return kind, value, format, ok
		}
	case "aliases":
		// RFC 9493 §3.2.8: the first identifier Hagane can find people by
		// (as Hagane's own transmitter sends: iss_sub, then email).
		ids, _ := s["identifiers"].([]any)
		for _, x := range ids {
			if m, _ := x.(map[string]any); m != nil && m["format"] != "aliases" {
				if kind, value, _, ok = subjectOf(m, rec); ok {
					return kind, value, format, ok
				}
			}
		}
	}
	return "", "", format, false
}

func (h *Handler) apply(ctx context.Context, rec db.SSFReceiverRow, s *set) (string, error) {
	act := action(s.event, s.body)
	kind, value, format := "", "", ""
	if act != "verify" {
		var ok bool
		kind, value, format, ok = subjectOf(s.subject, rec)
		if !ok {
			// Taken, as RFC 8935 asks, and counted; nobody to act on.
			kind, value = "none", ""
		}
	}
	detail := map[string]any{"jti": s.jti, "subject_format": format}
	if s.txn != "" {
		detail["txn"] = s.txn
	}
	for _, k := range []string{"change_direction", "current_level", "previous_level", "reason_admin", "initiating_entity", "event_timestamp"} {
		if v, ok := s.body[k]; ok {
			detail[k] = v
		}
	}
	js, err := json.Marshal(detail)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(s.jti))
	row, err := h.q.SSFApply(ctx, db.SSFApplyParams{ProviderID: rec.ProviderID, JtiHash: sum[:], Event: s.event,
		SubjectKind: kind, Subject: value, Action: act, Detail: js, At: h.opt.Now()})
	if err != nil {
		return "", err
	}
	if row.Login != "" {
		slog.Info("ssf: event", "event", s.event, "outcome", row.Outcome, "login", row.Login)
	}
	return row.Outcome, nil
}
