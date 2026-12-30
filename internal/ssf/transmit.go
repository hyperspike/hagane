package ssf

// Hagane as an OpenID Shared Signals Framework 1.0 transmitter
// (docs/design/step-up-ssf-dbsc.md §2, Transmitting): an enterprise's owner makes a
// receiver, a bearer token; with it the receiver finds the transmitter at
// /.well-known/ssf-configuration and manages its streams, and Hagane
// sends them SETs about the enterprise's people, signed with keys of
// their own (/ssf/jwks.json):
//
//	GET    /.well-known/ssf-configuration
//	GET    /ssf/jwks.json
//	GET    /ssf/stream[?stream_id=]          read (one, or every one of the receiver's)
//	POST   /ssf/stream                       create
//	PATCH  /ssf/stream, PUT /ssf/stream      update, replace
//	DELETE /ssf/stream?stream_id=            delete
//	GET    /ssf/status?stream_id=, POST /ssf/status
//	POST   /ssf/subjects:add, /ssf/subjects:remove
//	POST   /ssf/verify
//	POST   /ssf/streams/{id}/poll            RFC 8936 poll delivery
//
// Push delivery (RFC 8935) is the worker's (deliver.go).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

const (
	// TokenPrefix begins every receiver's bearer token.
	TokenPrefix = "hgssf_"
	// MaxStreams is how many streams one receiver may have.
	MaxStreams = 5
	// MinVerificationInterval is how often a stream may ask for a
	// verification event, in seconds.
	MinVerificationInterval = 10
	maxBody                 = 64 << 10
	// keep is how long a SET waits to be taken.
	keep = 7 * 24 * time.Hour
)

// TransmitterOptions configure the transmitter.
type TransmitterOptions struct {
	// BaseURL is Hagane's external URL: the transmitter's issuer.
	BaseURL string
	// Keys sign the SETs: an issuer on the ssf purpose's keys (ES256).
	Keys *issuer.Issuer
	// KeysES384 sign the SETs of receivers that chose ES384: an issuer on
	// the ssf-es384 purpose's keys. Without it, only ES256 is offered.
	KeysES384 *issuer.Issuer
	// Secrets seals and opens streams' authorization headers.
	Secrets secrets.Sealer
	// HTTPClient pushes; it should be an egress client, as endpoints are a
	// receiver's.
	HTTPClient *http.Client
	// Now is the clock (tests).
	Now func() time.Time
	// Refusing, when set, says whether the database is read-only just now:
	// then the stream management API's writes are refused with 503.
	Refusing func() (string, bool)
	// Batch is the most audit records one tick reads per stream (500).
	Batch int
}

// Transmitter serves the transmitter's metadata and stream management
// API, and delivers.
type Transmitter struct {
	pool *pgxpool.Pool
	q    *db.Queries
	opt  TransmitterOptions
	base string

	// es384 is whether KeysES384 has been made ready (its Init run). It's
	// done the first time it's needed, not at start, so a deployment whose
	// OpenBao policy doesn't cover the ES384 key starts, and only choosing
	// ES384 fails.
	es384Mu    sync.Mutex
	es384Ready bool
}

// NewTransmitter is a transmitter on pool (as hagane_app).
func NewTransmitter(pool *pgxpool.Pool, opt TransmitterOptions) *Transmitter {
	if opt.HTTPClient == nil {
		opt.HTTPClient = http.DefaultClient
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Secrets == nil {
		opt.Secrets = secrets.None{}
	}
	if opt.Batch <= 0 {
		opt.Batch = 500
	}
	return &Transmitter{pool: pool, q: db.New(pool), opt: opt, base: strings.TrimRight(opt.BaseURL, "/")}
}

// ConfigurationURL is where the transmitter's metadata is.
func ConfigurationURL(base string) string {
	return strings.TrimRight(base, "/") + "/.well-known/ssf-configuration"
}

// JWKSURL is where the SETs' keys are.
func JWKSURL(base string) string { return strings.TrimRight(base, "/") + "/ssf/jwks.json" }

// PollURL is where a polled stream's receiver polls.
func PollURL(base string, stream uuid.UUID) string {
	return strings.TrimRight(base, "/") + "/ssf/streams/" + stream.String() + "/poll"
}

// Audience is a stream's SETs' aud: the receiver's, else the push
// endpoint, else (polled) the stream's own URL.
func Audience(base, receiverAud, delivery, endpoint string, stream uuid.UUID) string {
	switch {
	case receiverAud != "":
		return receiverAud
	case delivery == "push":
		return endpoint
	}
	return strings.TrimRight(base, "/") + "/ssf/streams/" + stream.String()
}

// NewToken is a receiver's bearer token and the hash kept of it.
func NewToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	tok := TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(tok))
	return tok, sum[:], nil
}

// AuthorizationAAD binds a stream's sealed Authorization header to it.
func AuthorizationAAD(stream uuid.UUID) string {
	return secrets.AAD("ssf_tx_streams", "authorization_header", stream.String())
}

// Register adds the metadata, the keys and the stream management API to
// mux.
func (t *Transmitter) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/ssf-configuration", t.metadata)
	mux.HandleFunc("GET /ssf/jwks.json", t.jwks)
	mux.HandleFunc("GET /ssf/stream", t.auth(t.readStreams))
	mux.HandleFunc("POST /ssf/stream", t.auth(t.writes(t.createStream)))
	mux.HandleFunc("PATCH /ssf/stream", t.auth(t.writes(t.updateStream(false))))
	mux.HandleFunc("PUT /ssf/stream", t.auth(t.writes(t.updateStream(true))))
	mux.HandleFunc("DELETE /ssf/stream", t.auth(t.writes(t.deleteStream)))
	mux.HandleFunc("GET /ssf/status", t.auth(t.getStatus))
	mux.HandleFunc("POST /ssf/status", t.auth(t.writes(t.setStatus)))
	mux.HandleFunc("POST /ssf/subjects:add", t.auth(t.writes(t.subject(true))))
	mux.HandleFunc("POST /ssf/subjects:remove", t.auth(t.writes(t.subject(false))))
	mux.HandleFunc("POST /ssf/verify", t.auth(t.writes(t.verify)))
	mux.HandleFunc("POST /ssf/streams/{id}/poll", t.auth(t.writes(t.poll)))
}

func (t *Transmitter) metadata(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{
		"spec_version":               "1_0",
		"issuer":                     t.base,
		"jwks_uri":                   JWKSURL(t.base),
		"delivery_methods_supported": []string{DeliveryPush, DeliveryPoll},
		"configuration_endpoint":     t.base + "/ssf/stream",
		"status_endpoint":            t.base + "/ssf/status",
		"add_subject_endpoint":       t.base + "/ssf/subjects:add",
		"remove_subject_endpoint":    t.base + "/ssf/subjects:remove",
		"verification_endpoint":      t.base + "/ssf/verify",
		"authorization_schemes":      []map[string]string{{"spec_urn": "urn:ietf:rfc:6750"}},
		"default_subjects":           "ALL",
		// Not SSF's (which allows other claims): what SETs may be signed
		// with, as OAuth's metadata names it. Each key in jwks_uri has its alg.
		"signing_alg_values_supported": t.algs(),
	})
}

// algs are the algorithms a receiver's SETs may be signed with.
func (t *Transmitter) algs() []string {
	if t.opt.KeysES384 == nil {
		return []string{AlgES256}
	}
	return []string{AlgES256, AlgES384}
}

// Algorithms SETs are signed with: a receiver's signing_alg (00693).
const (
	AlgES256 = "ES256"
	AlgES384 = "ES384"
)

// keys are what signs a receiver's SETs, as its signing_alg says.
func (t *Transmitter) keys(ctx context.Context, alg string) (*issuer.Issuer, error) {
	switch alg {
	case "", AlgES256:
		return t.opt.Keys, nil
	case AlgES384:
		if err := t.EnsureES384(ctx); err != nil {
			return nil, err
		}
		return t.opt.KeysES384, nil
	}
	return nil, fmt.Errorf("ssf: no %s keys to sign with", alg)
}

// EnsureES384 makes the ES384 keys ready, making the key if it's missing
// (in OpenBao, the Transit key HAGANE_BAO_SSF_ES384_KEY). It's called when
// an owner chooses ES384 for a receiver, and before the keys are first
// used; a failure is tried again the next time.
func (t *Transmitter) EnsureES384(ctx context.Context) error {
	if t.opt.KeysES384 == nil {
		return errors.New("ssf: no ES384 keys are configured")
	}
	t.es384Mu.Lock()
	defer t.es384Mu.Unlock()
	if t.es384Ready {
		return nil
	}
	if err := t.opt.KeysES384.Init(ctx); err != nil {
		return fmt.Errorf("ssf: the ES384 signing key: %w", err)
	}
	t.es384Ready = true
	return nil
}

// es384InUse says whether the ES384 keys are to be published: they're
// ready, or a receiver has chosen ES384 (another replica may have made
// the key), in which case they're made ready here.
func (t *Transmitter) es384InUse(ctx context.Context) (bool, error) {
	if t.opt.KeysES384 == nil {
		return false, nil
	}
	t.es384Mu.Lock()
	ready := t.es384Ready
	t.es384Mu.Unlock()
	if ready {
		return true, nil
	}
	var used bool
	if err := t.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ssf_tx_receivers WHERE signing_alg = 'ES384')`).Scan(&used); err != nil {
		return false, err
	}
	if !used {
		return false, nil
	}
	return true, t.EnsureES384(ctx)
}

// jwks publishes both algorithms' keys: a receiver picks by kid and alg.
func (t *Transmitter) jwks(w http.ResponseWriter, r *http.Request) {
	set, err := t.opt.Keys.JWKS(r.Context())
	if err != nil {
		http.Error(w, "no keys", http.StatusServiceUnavailable)
		return
	}
	use, err := t.es384InUse(r.Context())
	if err != nil {
		http.Error(w, "no keys", http.StatusServiceUnavailable)
		return
	}
	if use {
		more, err := t.opt.KeysES384.JWKS(r.Context())
		if err != nil {
			http.Error(w, "no keys", http.StatusServiceUnavailable)
			return
		}
		set.Keys = append(set.Keys, more.Keys...)
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, set)
}

// receiver is the authenticated caller of the stream management API.
type receiver struct {
	id, enterprise uuid.UUID
	audience, alg  string
}

type handler func(w http.ResponseWriter, r *http.Request, rc receiver)

// auth authenticates the receiver's bearer token (RFC 6750).
func (t *Transmitter) auth(next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(tok, TokenPrefix) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ssf"`)
			apiError(w, http.StatusUnauthorized, "A receiver's bearer token is needed.")
			return
		}
		sum := sha256.Sum256([]byte(tok))
		var row db.SSFTxAuthenticateRow
		var err error
		if _, refused := t.refusing(); refused {
			// Read-only: the token can't be marked used, but is still checked.
			var ro db.SSFTxAuthenticateReadOnlyRow
			ro, err = t.q.SSFTxAuthenticateReadOnly(r.Context(), sum[:])
			row = db.SSFTxAuthenticateRow(ro)
		} else {
			row, err = t.q.SSFTxAuthenticate(r.Context(), db.SSFTxAuthenticateParams{TokenHash: sum[:], At: t.opt.Now()})
		}
		if store.NotFound(err) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ssf", error="invalid_token"`)
			apiError(w, http.StatusUnauthorized, "The token isn't a live receiver's.")
			return
		}
		if err != nil {
			internal(w, "authenticate", err)
			return
		}
		next(w, r, receiver{id: row.ID, enterprise: row.EnterpriseID, audience: row.Audience, alg: row.SigningAlg})
	}
}

func (t *Transmitter) refusing() (string, bool) {
	if t.opt.Refusing == nil {
		return "", false
	}
	return t.opt.Refusing()
}

// writes refuses next while the database is read-only.
func (t *Transmitter) writes(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request, rc receiver) {
		if why, refused := t.refusing(); refused {
			w.Header().Set("Retry-After", "60")
			apiError(w, http.StatusServiceUnavailable, why)
			return
		}
		next(w, r, rc)
	}
}

// Delivery is a stream's delivery method, as SSF has it.
type Delivery struct {
	Method              string `json:"method"`
	EndpointURL         string `json:"endpoint_url,omitempty"`
	AuthorizationHeader string `json:"authorization_header,omitempty"`
}

// StreamConfig is SSF 1.0 §8.1.1's stream configuration.
type StreamConfig struct {
	StreamID                string   `json:"stream_id"`
	Iss                     string   `json:"iss"`
	Aud                     string   `json:"aud"`
	EventsSupported         []string `json:"events_supported"`
	EventsRequested         []string `json:"events_requested"`
	EventsDelivered         []string `json:"events_delivered"`
	Delivery                Delivery `json:"delivery"`
	MinVerificationInterval int      `json:"min_verification_interval"`
	Description             string   `json:"description,omitempty"`
}

// Method is a delivery's method URN.
func Method(delivery string) string {
	if delivery == "poll" {
		return DeliveryPoll
	}
	return DeliveryPush
}

// Endpoint is where a stream delivers: its push endpoint, or Hagane's
// poll URL.
func Endpoint(base, delivery, endpoint string, id uuid.UUID) string {
	if delivery == "poll" {
		return PollURL(base, id)
	}
	return endpoint
}

func (t *Transmitter) config(s db.ListSSFTxStreamsRow) StreamConfig {
	return StreamConfig{StreamID: s.ID.String(), Iss: t.base, Aud: Audience(t.base, s.Audience, s.Delivery, s.EndpointUrl, s.ID),
		EventsSupported: Supported, EventsRequested: nonNil(s.EventsRequested), EventsDelivered: Delivered(s.EventsRequested),
		Delivery:                Delivery{Method: Method(s.Delivery), EndpointURL: Endpoint(t.base, s.Delivery, s.EndpointUrl, s.ID)},
		MinVerificationInterval: MinVerificationInterval, Description: s.Description}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// stream is the receiver's stream id names; ok false (answered) when
// there is none.
func (t *Transmitter) stream(w http.ResponseWriter, r *http.Request, rc receiver, id string) (db.ListSSFTxStreamsRow, bool) {
	sid, err := uuid.Parse(id)
	if err != nil {
		apiError(w, http.StatusNotFound, "No such stream.")
		return db.ListSSFTxStreamsRow{}, false
	}
	rows, err := t.q.ListSSFTxStreams(r.Context(), db.ListSSFTxStreamsParams{EnterpriseID: rc.enterprise, ReceiverID: &rc.id, ID: &sid})
	if err != nil {
		internal(w, "stream", err)
		return db.ListSSFTxStreamsRow{}, false
	}
	if len(rows) == 0 {
		apiError(w, http.StatusNotFound, "No such stream.")
		return db.ListSSFTxStreamsRow{}, false
	}
	return rows[0], true
}

func (t *Transmitter) readStreams(w http.ResponseWriter, r *http.Request, rc receiver) {
	if id := r.URL.Query().Get("stream_id"); id != "" {
		s, ok := t.stream(w, r, rc, id)
		if ok {
			writeJSON(w, http.StatusOK, t.config(s))
		}
		return
	}
	rows, err := t.q.ListSSFTxStreams(r.Context(), db.ListSSFTxStreamsParams{EnterpriseID: rc.enterprise, ReceiverID: &rc.id})
	if err != nil {
		internal(w, "streams", err)
		return
	}
	out := []StreamConfig{}
	for _, s := range rows {
		out = append(out, t.config(s))
	}
	writeJSON(w, http.StatusOK, out)
}

// streamRequest is what a receiver supplies: create's, update's (partial)
// and replace's body.
type streamRequest struct {
	StreamID        string    `json:"stream_id"`
	Delivery        *Delivery `json:"delivery"`
	EventsRequested *[]string `json:"events_requested"`
	Description     *string   `json:"description"`
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(v); err != nil {
		apiError(w, http.StatusBadRequest, "The body must be a JSON object.")
		return false
	}
	return true
}

// StreamFields are a stream's receiver-supplied fields, checked.
type StreamFields struct {
	Delivery, Endpoint, Description string
	Authorization                   string // in the clear; "" for none
	Events                          []string
}

// CheckStream checks what a receiver (or an owner) supplies for a stream:
// an error message for one that won't do.
func CheckStream(f StreamFields) string {
	switch {
	case f.Delivery != "push" && f.Delivery != "poll":
		return "delivery.method must be " + DeliveryPush + " or " + DeliveryPoll + "."
	case f.Delivery == "push" && (!strings.HasPrefix(f.Endpoint, "https://") || len(f.Endpoint) > 1000):
		return "A push stream's delivery.endpoint_url must be an https URL of at most 1000 bytes."
	case len(f.Authorization) > 4096:
		return "delivery.authorization_header is at most 4096 bytes."
	case len(f.Description) > 500:
		return "description is at most 500 bytes."
	case len(f.Events) > 32:
		return "events_requested has at most 32 event types."
	}
	for _, e := range f.Events {
		if len(e) > 200 {
			return "An event type is at most 200 bytes."
		}
	}
	return ""
}

func (f *StreamFields) apply(d *Delivery) string {
	switch d.Method {
	case DeliveryPush:
		f.Delivery = "push"
	case DeliveryPoll:
		f.Delivery = "poll"
	default:
		f.Delivery = ""
	}
	f.Endpoint, f.Authorization = d.EndpointURL, d.AuthorizationHeader
	if f.Delivery == "poll" {
		f.Endpoint, f.Authorization = "", ""
	}
	return CheckStream(*f)
}

func (t *Transmitter) seal(ctx context.Context, eid, sid uuid.UUID, v string) (string, error) {
	if v == "" {
		return "", nil
	}
	return t.opt.Secrets.Seal(secrets.ForEnterprise(ctx, eid), v, AuthorizationAAD(sid))
}

func (t *Transmitter) createStream(w http.ResponseWriter, r *http.Request, rc receiver) {
	var b streamRequest
	if !decode(w, r, &b) {
		return
	}
	if b.Delivery == nil {
		apiError(w, http.StatusBadRequest, "delivery is needed.")
		return
	}
	f := StreamFields{Events: []string{}}
	if b.EventsRequested != nil {
		f.Events = *b.EventsRequested
	}
	if b.Description != nil {
		f.Description = *b.Description
	}
	if msg := f.apply(b.Delivery); msg != "" {
		apiError(w, http.StatusBadRequest, msg)
		return
	}
	n, err := t.q.CountSSFTxStreams(r.Context(), rc.id)
	if err != nil {
		internal(w, "count", err)
		return
	}
	if n >= MaxStreams {
		apiError(w, http.StatusConflict, fmt.Sprintf("A receiver has at most %d streams.", MaxStreams))
		return
	}
	sid := uuid.New()
	sealed, err := t.seal(r.Context(), rc.enterprise, sid, f.Authorization)
	if err != nil {
		sealError(w, err)
		return
	}
	now := t.opt.Now()
	err = pgx.BeginFunc(r.Context(), t.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if err := q.CreateSSFTxStream(r.Context(), db.CreateSSFTxStreamParams{ID: sid, ReceiverID: rc.id, EnterpriseID: rc.enterprise,
			Description: f.Description, Delivery: f.Delivery, EndpointUrl: f.Endpoint, AuthorizationHeader: sealed,
			EventsRequested: f.Events, At: now}); err != nil {
			return err
		}
		return Audit(r.Context(), tx, "ssf.stream.created", rc.id, sid, map[string]any{"delivery": f.Delivery,
			"endpoint_url": f.Endpoint, "events_requested": f.Events}, now)
	})
	if err != nil {
		internal(w, "create", err)
		return
	}
	s, ok := t.stream(w, r, rc, sid.String())
	if ok {
		writeJSON(w, http.StatusCreated, t.config(s))
	}
}

// Audit records a receiver's change to its streams (actor: the
// receiver).
func Audit(ctx context.Context, tx pgx.Tx, event string, rid, sid uuid.UUID, detail map[string]any, at time.Time) error {
	if detail == nil {
		detail = map[string]any{}
	}
	js, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT hagane_ssf_tx_audit($1, $2, $3, $4, $5)`, rid, event, "ssf_stream:"+sid.String(), js, at)
	return err
}

func (t *Transmitter) updateStream(replace bool) handler {
	return func(w http.ResponseWriter, r *http.Request, rc receiver) {
		var b streamRequest
		if !decode(w, r, &b) {
			return
		}
		s, ok := t.stream(w, r, rc, b.StreamID)
		if !ok {
			return
		}
		f := StreamFields{Delivery: s.Delivery, Endpoint: s.EndpointUrl, Description: s.Description, Events: nonNil(s.EventsRequested)}
		var sealed *string
		if replace {
			if b.Delivery == nil {
				apiError(w, http.StatusBadRequest, "delivery is needed.")
				return
			}
			f.Description, f.Events = "", []string{}
		}
		if b.Description != nil {
			f.Description = *b.Description
		}
		if b.EventsRequested != nil {
			f.Events = *b.EventsRequested
		}
		if b.Delivery != nil {
			if msg := f.apply(b.Delivery); msg != "" {
				apiError(w, http.StatusBadRequest, msg)
				return
			}
			v, err := t.seal(r.Context(), rc.enterprise, s.ID, f.Authorization)
			if err != nil {
				sealError(w, err)
				return
			}
			sealed = &v
		} else if msg := CheckStream(f); msg != "" {
			apiError(w, http.StatusBadRequest, msg)
			return
		}
		now := t.opt.Now()
		err := pgx.BeginFunc(r.Context(), t.pool, func(tx pgx.Tx) error {
			q := db.New(tx)
			auth := ""
			if sealed != nil {
				auth = *sealed
			} else if err := tx.QueryRow(r.Context(), `SELECT authorization_header FROM ssf_tx_streams WHERE id = $1`, s.ID).Scan(&auth); err != nil {
				return err
			}
			if _, err := q.UpdateSSFTxStream(r.Context(), db.UpdateSSFTxStreamParams{ID: s.ID, ReceiverID: rc.id, EnterpriseID: rc.enterprise,
				Description: f.Description, Delivery: f.Delivery, EndpointUrl: f.Endpoint, AuthorizationHeader: auth,
				EventsRequested: f.Events, At: now}); err != nil {
				return err
			}
			return Audit(r.Context(), tx, "ssf.stream.updated", rc.id, s.ID, map[string]any{"delivery": f.Delivery,
				"endpoint_url": f.Endpoint, "events_requested": f.Events}, now)
		})
		if err != nil {
			internal(w, "update", err)
			return
		}
		if s, ok = t.stream(w, r, rc, s.ID.String()); ok {
			writeJSON(w, http.StatusOK, t.config(s))
		}
	}
}

func (t *Transmitter) deleteStream(w http.ResponseWriter, r *http.Request, rc receiver) {
	s, ok := t.stream(w, r, rc, r.URL.Query().Get("stream_id"))
	if !ok {
		return
	}
	now := t.opt.Now()
	err := pgx.BeginFunc(r.Context(), t.pool, func(tx pgx.Tx) error {
		if _, err := db.New(tx).DeleteSSFTxStream(r.Context(), db.DeleteSSFTxStreamParams{ID: s.ID, EnterpriseID: rc.enterprise, ReceiverID: &rc.id}); err != nil {
			return err
		}
		return Audit(r.Context(), tx, "ssf.stream.deleted", rc.id, s.ID, nil, now)
	})
	if err != nil {
		internal(w, "delete", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type status struct {
	StreamID string `json:"stream_id"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
}

func (t *Transmitter) getStatus(w http.ResponseWriter, r *http.Request, rc receiver) {
	s, ok := t.stream(w, r, rc, r.URL.Query().Get("stream_id"))
	if ok {
		writeJSON(w, http.StatusOK, status{StreamID: s.ID.String(), Status: s.Status, Reason: s.StatusReason})
	}
}

// SetStatus changes a stream's status: the receiver's change, or (receiver
// nil) an owner's, by (nil when the owner isn't a principal). An owner's
// paused or disabled sticks: a receiver's change to it is refused (false,
// as for no such stream). Disabled drops what the stream held.
func SetStatus(ctx context.Context, q *db.Queries, eid, sid uuid.UUID, receiver, by *uuid.UUID, st, reason string, at time.Time) (bool, error) {
	n, err := q.SetSSFTxStreamStatus(ctx, db.SetSSFTxStreamStatusParams{ID: sid, EnterpriseID: eid, ReceiverID: receiver, By: by,
		Status: st, Reason: reason, At: at})
	if err != nil || n == 0 {
		return false, err
	}
	if st == "disabled" {
		return true, q.DropSSFTxQueue(ctx, db.DropSSFTxQueueParams{StreamID: sid, EnterpriseID: eid})
	}
	return true, nil
}

func (t *Transmitter) setStatus(w http.ResponseWriter, r *http.Request, rc receiver) {
	var b status
	if !decode(w, r, &b) {
		return
	}
	if !slices.Contains([]string{"enabled", "paused", "disabled"}, b.Status) || len(b.Reason) > 500 {
		apiError(w, http.StatusBadRequest, "status is enabled, paused or disabled; reason at most 500 bytes.")
		return
	}
	s, ok := t.stream(w, r, rc, b.StreamID)
	if !ok {
		return
	}
	if OwnerHeld(s.StatusBy, s.Status) {
		apiError(w, http.StatusForbidden, ownerHeld(s.Status))
		return
	}
	now := t.opt.Now()
	errHeld := errors.New("held")
	err := pgx.BeginFunc(r.Context(), t.pool, func(tx pgx.Tx) error {
		done, err := SetStatus(r.Context(), db.New(tx), rc.enterprise, s.ID, &rc.id, nil, b.Status, b.Reason, now)
		if err != nil {
			return err
		}
		if !done {
			// An owner paused or disabled it since it was read.
			return errHeld
		}
		return Audit(r.Context(), tx, "ssf.stream.status", rc.id, s.ID, map[string]any{"status": b.Status, "reason": b.Reason}, now)
	})
	if errors.Is(err, errHeld) {
		apiError(w, http.StatusForbidden, ownerHeld("paused or disabled"))
		return
	}
	if err != nil {
		internal(w, "status", err)
		return
	}
	writeJSON(w, http.StatusOK, status{StreamID: s.ID.String(), Status: b.Status, Reason: b.Reason})
}

// OwnerHeld reports whether a stream's status is an owner's that its
// receiver can't change: paused or disabled by an owner.
func OwnerHeld(by, status string) bool { return by == "owner" && status != "enabled" }

// ownerHeld is the 403 SSF 1.0 §8.1.2.2 gives a receiver "not allowed to
// update the stream status".
func ownerHeld(status string) string {
	return "The enterprise's owner " + status + " this stream: only they can change its status."
}

// person is the enterprise's person a subject names: iss_sub with
// Hagane's issuer and their id, email (their address), or aliases of
// those; uuid.Nil for none.
func (t *Transmitter) person(ctx context.Context, eid uuid.UUID, s map[string]any) (uuid.UUID, error) {
	find := func(kind, value string) (uuid.UUID, error) {
		return t.q.SSFTxSubject(ctx, db.SSFTxSubjectParams{EnterpriseID: eid, Kind: kind, Value: value})
	}
	format, _ := s["format"].(string)
	switch format {
	case "iss_sub":
		iss, _ := s["iss"].(string)
		sub, _ := s["sub"].(string)
		if strings.TrimRight(iss, "/") == t.base && sub != "" {
			return find("id", sub)
		}
	case "email":
		if e, _ := s["email"].(string); e != "" && len(e) <= 254 {
			return find("email", e)
		}
	case "aliases":
		ids, _ := s["identifiers"].([]any)
		for _, x := range ids {
			if m, ok := x.(map[string]any); ok && m["format"] != "aliases" {
				if id, err := t.person(ctx, eid, m); err != nil || id != uuid.Nil {
					return id, err
				}
			}
		}
	}
	return uuid.Nil, nil
}

// subject adds (include) or removes a subject from a stream. A subject
// Hagane doesn't know is taken all the same, so the answer says nothing
// of who is in the enterprise.
func (t *Transmitter) subject(include bool) handler {
	return func(w http.ResponseWriter, r *http.Request, rc receiver) {
		var b struct {
			StreamID string         `json:"stream_id"`
			Subject  map[string]any `json:"subject"`
		}
		if !decode(w, r, &b) {
			return
		}
		if b.Subject == nil {
			apiError(w, http.StatusBadRequest, "subject is needed.")
			return
		}
		s, ok := t.stream(w, r, rc, b.StreamID)
		if !ok {
			return
		}
		pid, err := t.person(r.Context(), rc.enterprise, b.Subject)
		if err != nil {
			internal(w, "subject", err)
			return
		}
		if pid != uuid.Nil {
			if include {
				err = t.q.SSFTxInclude(r.Context(), db.SSFTxIncludeParams{StreamID: s.ID, PrincipalID: pid})
			} else {
				err = t.q.SSFTxExclude(r.Context(), db.SSFTxExcludeParams{StreamID: s.ID, PrincipalID: pid, EnterpriseID: rc.enterprise})
			}
			if err != nil {
				internal(w, "subject", err)
				return
			}
		}
		if include {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// verify queues a verification event (SSF 1.0 §8.1.4) with the
// receiver's state.
func (t *Transmitter) verify(w http.ResponseWriter, r *http.Request, rc receiver) {
	var b struct {
		StreamID string `json:"stream_id"`
		State    string `json:"state"`
	}
	if !decode(w, r, &b) {
		return
	}
	if len(b.State) > 1000 {
		apiError(w, http.StatusBadRequest, "state is at most 1000 bytes.")
		return
	}
	s, ok := t.stream(w, r, rc, b.StreamID)
	if !ok {
		return
	}
	if s.Status == "disabled" {
		apiError(w, http.StatusConflict, "The stream is disabled.")
		return
	}
	now := t.opt.Now()
	_, err := t.q.SSFTxRequestVerification(r.Context(), db.SSFTxRequestVerificationParams{ID: s.ID, ReceiverID: rc.id, At: now,
		MinSeconds: MinVerificationInterval})
	if store.NotFound(err) {
		w.Header().Set("Retry-After", fmt.Sprint(MinVerificationInterval))
		apiError(w, http.StatusTooManyRequests, fmt.Sprintf("Ask for verification at most every %d seconds.", MinVerificationInterval))
		return
	}
	if err != nil {
		internal(w, "verify", err)
		return
	}
	body := map[string]any{}
	if b.State != "" {
		body["state"] = b.State
	}
	aud := Audience(t.base, s.Audience, s.Delivery, s.EndpointUrl, s.ID)
	if err := t.queue(r.Context(), t.q, s.ID, rc.enterprise, aud, rc.alg, Verification, map[string]any{"format": "opaque", "id": s.ID.String()}, body, now); err != nil {
		internal(w, "verify", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// queue signs a SET of one event with alg's keys and queues it on stream
// sid.
func (t *Transmitter) queue(ctx context.Context, q *db.Queries, sid, eid uuid.UUID, aud, alg, event string, subject, body map[string]any, now time.Time) error {
	keys, err := t.keys(ctx, alg)
	if err != nil {
		return err
	}
	jti := uuid.NewString()
	set, err := keys.SignSET(ctx, map[string]any{"iss": t.base, "aud": aud, "iat": now.Unix(), "jti": jti,
		"sub_id": subject, "events": map[string]any{event: body}})
	if err != nil {
		return err
	}
	return q.SSFTxQueue(ctx, db.SSFTxQueueParams{StreamID: sid, EnterpriseID: eid, Jti: jti, Event: event, Set: set, At: now})
}

// poll is RFC 8936 poll delivery: the receiver acknowledges SETs it took
// (or refused, setErrs), and is given the next ones waiting. It always
// answers at once (no long polling).
func (t *Transmitter) poll(w http.ResponseWriter, r *http.Request, rc receiver) {
	s, ok := t.stream(w, r, rc, r.PathValue("id"))
	if !ok {
		return
	}
	if s.Delivery != "poll" {
		apiError(w, http.StatusBadRequest, "The stream is pushed, not polled.")
		return
	}
	var b struct {
		MaxEvents *int                       `json:"maxEvents"`
		Ack       []string                   `json:"ack"`
		SetErrs   map[string]json.RawMessage `json:"setErrs"`
	}
	if !decode(w, r, &b) {
		return
	}
	acks := slices.Clone(b.Ack)
	for jti := range b.SetErrs {
		acks = append(acks, jti)
	}
	if len(acks) > 0 {
		n, err := t.q.SSFTxAck(r.Context(), db.SSFTxAckParams{StreamID: s.ID, Jtis: acks})
		if err != nil {
			internal(w, "ack", err)
			return
		}
		metrics.SSFSent("refused", len(b.SetErrs))
		metrics.SSFSent("delivered", int(n)-len(b.SetErrs))
		if len(b.SetErrs) > 0 {
			slog.Info("ssf: a receiver refused SETs", "stream", s.ID, "count", len(b.SetErrs))
		}
	}
	limit := 100
	if b.MaxEvents != nil {
		limit = min(max(0, *b.MaxEvents), 100)
	}
	sets := map[string]string{}
	more := false
	if limit > 0 && s.Status == "enabled" {
		rows, err := t.q.SSFTxPending(r.Context(), db.SSFTxPendingParams{StreamID: s.ID, Lim: int32(limit + 1)}) //nolint:gosec // at most 101
		if err != nil {
			internal(w, "poll", err)
			return
		}
		for i, e := range rows {
			if i == limit {
				more = true
				break
			}
			sets[e.Jti] = e.Set
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sets": sets, "moreAvailable": more})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// apiError is the stream management API's error: SSF names only the
// status codes, so the body is a description.
func apiError(w http.ResponseWriter, code int, description string) {
	writeJSON(w, code, map[string]string{"description": description})
}

func internal(w http.ResponseWriter, what string, err error) {
	slog.Error("ssf: transmitter", "what", what, "err", err)
	apiError(w, http.StatusInternalServerError, "Internal error.")
}

func sealError(w http.ResponseWriter, err error) {
	if errors.Is(err, secrets.ErrNoStore) {
		apiError(w, http.StatusServiceUnavailable, "This server has no secret store to keep the authorization header in.")
		return
	}
	slog.Error("ssf: seal", "err", err)
	apiError(w, http.StatusServiceUnavailable, "The secret store didn't answer. Try again.")
}
