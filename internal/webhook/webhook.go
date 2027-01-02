// Package webhook delivers the event outbox (00035) to webhooks (00038).
//
// A Worker fans each new event out into a delivery per matching hook, in
// the database (hagane_webhook_fanout: only hooks whose creator may read
// the event), then claims due deliveries for a lease and POSTs each, signed,
// retrying with Backoff until one is delivered or fails for good. Delivery
// is at least once: a worker that dies mid-send leaves the delivery to be
// sent again when its lease ends, so receivers dedupe on webhook-id (the
// event's id) and order by seq.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" // #nosec G505 -- GitHub's X-Hub-Signature is HMAC-SHA1; X-Hub-Signature-256 is sent beside it
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// Backoff is the wait after each failed attempt: the last attempt is the
// eighth, about 21 hours after the first; then the delivery fails.
var Backoff = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute,
	2 * time.Hour, 6 * time.Hour, 12 * time.Hour}

// Options configure a Worker.
type Options struct {
	// Wake, when set, wakes the worker when an event is recorded or a
	// delivery asked for again (wake.Events, wake.Webhooks).
	Wake *wake.Hub
	// HTTP sends deliveries. Nil uses Client(AllowPrivate, AllowedHosts).
	HTTP         *http.Client
	AllowPrivate bool
	// AllowedHosts may be reached at private addresses even without
	// AllowPrivate (egress.ClientAllowingHosts: a name, or name:port).
	AllowedHosts []string
	// Secrets opens the hooks' sealed secrets.
	Secrets secrets.Sealer
	// Batch is the most deliveries one tick sends (default 200), and
	// Parallel how many at once (default 8).
	Batch, Parallel int
	// Lease is how long a claimed delivery is the worker's (default 2m,
	// well over Client's timeout).
	Lease time.Duration
	// Keep is how long deliveries are listed (default 30 days).
	Keep time.Duration
	// URL is Hagane's base URL, for the links in the github and gitea
	// formats.
	URL string
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Worker delivers webhooks, as hagane_app with no principal (the functions
// it calls refuse a request's).
type Worker struct {
	pool *pgxpool.Pool
	opt  Options
}

// New returns a worker on pool, connected as hagane_app.
func New(pool *pgxpool.Pool, opt Options) *Worker {
	if opt.Secrets == nil {
		opt.Secrets = secrets.None{}
	}
	if opt.Batch <= 0 {
		opt.Batch = 200
	}
	if opt.Parallel <= 0 {
		opt.Parallel = 8
	}
	if opt.Lease <= 0 {
		opt.Lease = 2 * time.Minute
	}
	if opt.Keep <= 0 {
		opt.Keep = 30 * 24 * time.Hour
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.HTTP == nil {
		opt.HTTP = Client(opt.AllowPrivate, opt.AllowedHosts...)
	}
	return &Worker{pool: pool, opt: opt}
}

// Client is the HTTP client for webhooks (internal/egress): a 10s timeout,
// no redirects, and unless allowPrivate no connections to private,
// loopback or link-local addresses, but for the hosts allowed by name
// (egress.ClientAllowingHosts). The address dialled is checked, so another
// name can't resolve its way past it.
func Client(allowPrivate bool, allowed ...string) *http.Client {
	if allowPrivate {
		return egress.Client(true, 10*time.Second)
	}
	return egress.ClientAllowingHosts(allowed, 10*time.Second)
}

// Run delivers when woken and every tick (wake.Idle while the notices
// arrive, for retries), and prunes old deliveries daily, until ctx ends.
func (w *Worker) Run(ctx context.Context, tick time.Duration) {
	var lastPrune time.Time
	p := w.opt.Wake.Subscribe(wake.Events, wake.Webhooks)
	for {
		for {
			var n int
			err := metrics.Run(ctx, "webhooks", func(ctx context.Context) (err error) { n, err = w.Tick(ctx); return err })
			if err != nil {
				slog.Error("webhooks: deliver", "err", err)
			}
			if err != nil || n < w.opt.Batch {
				break // caught up; a full batch means there's more now
			}
		}
		if now := w.opt.Now(); now.Sub(lastPrune) >= 24*time.Hour {
			var n int64
			if err := metrics.Run(ctx, "webhooks_prune", func(ctx context.Context) (err error) { n, err = w.Prune(ctx); return err }); err != nil {
				slog.Error("webhooks: prune", "err", err)
			} else {
				lastPrune = now
				if n > 0 {
					slog.Info("webhooks: pruned", "deliveries", n)
				}
			}
		}
		if !p.Wait(ctx, tick) {
			return
		}
	}
}

// Tick fans new events out and sends the deliveries due, saying how many
// it sent (delivered or not).
func (w *Worker) Tick(ctx context.Context) (int, error) {
	q := db.New(w.pool)
	now := w.opt.Now()
	if _, err := q.WebhookFanout(ctx, db.WebhookFanoutParams{Lim: 1000, At: now}); err != nil {
		return 0, fmt.Errorf("fan out: %w", err)
	}
	due, err := q.WebhookDue(ctx, db.WebhookDueParams{Lim: int32(w.opt.Batch), At: now, LeaseSecs: int32(w.opt.Lease / time.Second)}) // #nosec G115 -- Batch (default 200) and Lease (default 2 minutes) are set in code
	if err != nil {
		return 0, fmt.Errorf("claim: %w", err)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, w.opt.Parallel)
	for _, d := range due {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			w.deliver(ctx, q, d)
		}()
	}
	wg.Wait()
	return len(due), nil
}

func (w *Worker) deliver(ctx context.Context, q *db.Queries, d db.WebhookDueRow) {
	start := w.opt.Now()
	t0 := time.Now()
	status, err := w.send(ctx, q, d, start)
	ms := int32(min(time.Since(t0)/time.Millisecond, math.MaxInt32)) // #nosec G115 -- clamped to MaxInt32 on this line
	arg := db.WebhookAttemptParams{ID: d.ID, Ok: err == nil, Status: status, Ms: ms, At: w.opt.Now()}
	if err != nil {
		arg.Err = err.Error()
		if n := int(d.Attempts); n < len(Backoff) && !errors.Is(err, errNoRetry) {
			next := arg.At.Add(Backoff[n])
			arg.NextAt = &next
		}
	}
	// The attempt is recorded even if ctx ended mid-send.
	if rerr := q.WebhookAttempt(context.WithoutCancel(ctx), arg); rerr != nil {
		slog.Error("webhooks: record attempt", "delivery", d.ID, "err", rerr)
	}
}

// event is a delivery's body: the API's Event, or for an org's own event
// the org in place of the repository.
type event struct {
	ID         uuid.UUID        `json:"id"`
	Seq        int64            `json:"seq"`
	Type       string           `json:"type"`
	At         time.Time        `json:"at"`
	Actor      api.PrincipalRef `json:"actor"`
	Repository *eventRepo       `json:"repository,omitempty"`
	Org        *eventOrg        `json:"org,omitempty"`
	Payload    map[string]any   `json:"payload"`
}

type eventRepo struct {
	ID       uuid.UUID `json:"id"`
	FullName string    `json:"full_name"`
}

type eventOrg struct {
	ID    uuid.UUID `json:"id"`
	Login string    `json:"login"`
}

// send makes d's request, or requests: a github or gitea hook's event may
// be several messages. All go again if one fails, so each has an id that
// stays its own.
func (w *Worker) send(ctx context.Context, q *db.Queries, d db.WebhookDueRow, at time.Time) (*int32, error) {
	secret, err := w.opt.Secrets.Open(ctx, d.Secret, secrets.AAD("webhooks", "secret", d.WebhookID.String()))
	if err != nil {
		return nil, fmt.Errorf("the hook's secret doesn't open: %w", err)
	}
	if d.Format != formatHagane {
		about, err := q.WebhookContext(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		ms, err := translate(d.Format, w.opt.URL, d, about)
		if err != nil {
			return nil, err
		}
		var status *int32
		for i, m := range ms {
			body, err := json.Marshal(m.body)
			if err != nil {
				return status, err
			}
			id, delivery := d.EventID, d.ID
			if i > 0 {
				part := []byte(strconv.Itoa(i))
				id, delivery = uuid.NewSHA1(id, part), uuid.NewSHA1(delivery, part)
			}
			st, err := w.post(ctx, d, id, secret, at, body, formatHeaders(d.Format, m, d.WebhookID, delivery, secret, body))
			if m.companion && st != nil && *st >= 400 && *st < 500 {
				continue
			}
			if err != nil {
				return st, fmt.Errorf("%s: %w", m.event, err)
			}
			if status == nil {
				status = st
			}
		}
		return status, nil
	}
	e := event{ID: d.EventID, Seq: d.Seq, Type: d.Type, At: d.EventAt,
		Actor: api.PrincipalRef{Login: d.ActorLogin, Kind: api.PrincipalRefKind(d.ActorKind), OnBehalfOf: d.OnBehalfLogin}}
	if d.RepoID != uuid.Nil {
		e.Repository = &eventRepo{d.RepoID, d.RepoFullName}
	} else {
		e.Org = &eventOrg{d.OrgID, d.OrgLogin}
	}
	if err := json.Unmarshal(d.Payload, &e.Payload); err != nil {
		return nil, err
	}
	body, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return w.post(ctx, d, d.EventID, secret, at, body, nil)
}

// formatHeaders are the headers GitHub's, or Gitea's, webhooks have. Gitea
// sends Gogs' and GitHub's too, which is how Argo CD knows it.
func formatHeaders(format string, m message, hook, delivery uuid.UUID, secret string, body []byte) map[string]string {
	if format == formatSlack {
		return map[string]string{} // Slack's URL is the secret
	}
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write(body)
	h := map[string]string{"X-GitHub-Event": m.event, "X-GitHub-Delivery": delivery.String(),
		"X-Hub-Signature": "sha1=" + hex.EncodeToString(mac.Sum(nil))}
	if format == formatGitHub {
		h["X-GitHub-Hook-ID"] = strconv.FormatInt(numID(hook.String()), 10)
		return h
	}
	typ := m.typ
	if typ == "" {
		typ = m.event
	}
	h["X-GitHub-Event-Type"] = typ
	for _, forge := range []string{"X-Gitea-", "X-Gogs-"} {
		h[forge+"Event"], h[forge+"Event-Type"], h[forge+"Delivery"] = m.event, typ, delivery.String()
		h[forge+"Signature"] = strings.TrimPrefix(HubSignature(secret, body), "sha256=")
	}
	return h
}

// post sends one request, message id's, signed with secret.
func (w *Worker) post(ctx context.Context, d db.WebhookDueRow, msg uuid.UUID, secret string, at time.Time, body []byte, headers map[string]string) (*int32, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	id, ts := msg.String(), strconv.FormatInt(at.Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Hagane-Hookshot/1")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", Sign(secret, id, ts, body))
	req.Header.Set("X-Hub-Signature-256", HubSignature(secret, body))
	req.Header.Set("X-Hagane-Event", d.Type)
	req.Header.Set("X-Hagane-Delivery", d.ID.String())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := w.opt.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	said, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	status := int32(resp.StatusCode) // #nosec G115 -- an HTTP status code, three digits
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &status, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(said)))
	}
	return &status, nil
}

// Prune removes deliveries older than Keep that aren't pending.
func (w *Worker) Prune(ctx context.Context) (int64, error) {
	return db.New(w.pool).WebhookPrune(ctx, w.opt.Now().Add(-w.opt.Keep))
}

// Sign is the Standard Webhooks signature (webhook-signature): "v1," and
// the base64 HMAC-SHA256 of "id.timestamp.body". A whsec_ secret's key is
// the base64 after the prefix; any other's is the secret itself.
func Sign(secret, id, timestamp string, body []byte) string {
	key := []byte(secret)
	if k, ok := strings.CutPrefix(secret, "whsec_"); ok {
		if b, err := base64.StdEncoding.DecodeString(k); err == nil {
			key = b
		}
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id + "." + timestamp + "."))
	m.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// HubSignature is the GitHub-style signature (X-Hub-Signature-256):
// "sha256=" and the hex HMAC-SHA256 of the body, keyed by the secret as
// it is.
func HubSignature(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}
