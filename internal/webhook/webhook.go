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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Backoff is the wait after each failed attempt: the last attempt is the
// eighth, about 21 hours after the first; then the delivery fails.
var Backoff = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute,
	2 * time.Hour, 6 * time.Hour, 12 * time.Hour}

// Options configure a Worker.
type Options struct {
	// HTTP sends deliveries. Nil uses Client(AllowPrivate).
	HTTP         *http.Client
	AllowPrivate bool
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
		opt.HTTP = Client(opt.AllowPrivate)
	}
	return &Worker{pool: pool, opt: opt}
}

// Client is the HTTP client for webhooks (internal/egress): a 10s timeout,
// no redirects, and unless allowPrivate no connections to private,
// loopback or link-local addresses.
func Client(allowPrivate bool) *http.Client {
	return egress.Client(allowPrivate, 10*time.Second)
}

// Run delivers every tick, and prunes old deliveries daily, until ctx ends.
func (w *Worker) Run(ctx context.Context, tick time.Duration) {
	var lastPrune time.Time
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		for {
			n, err := w.Tick(ctx)
			if err != nil {
				slog.Error("webhooks: deliver", "err", err)
			}
			if err != nil || n < w.opt.Batch {
				break // caught up; a full batch means there's more now
			}
		}
		if now := w.opt.Now(); now.Sub(lastPrune) >= 24*time.Hour {
			if n, err := w.Prune(ctx); err != nil {
				slog.Error("webhooks: prune", "err", err)
			} else {
				lastPrune = now
				if n > 0 {
					slog.Info("webhooks: pruned", "deliveries", n)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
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
	due, err := q.WebhookDue(ctx, db.WebhookDueParams{Lim: int32(w.opt.Batch), At: now, LeaseSecs: int32(w.opt.Lease / time.Second)})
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
	status, err := w.send(ctx, d, start)
	ms := int32(time.Since(t0) / time.Millisecond)
	arg := db.WebhookAttemptParams{ID: d.ID, Ok: err == nil, Status: status, Ms: ms, At: w.opt.Now()}
	if err != nil {
		arg.Err = err.Error()
		if n := int(d.Attempts); n < len(Backoff) {
			next := arg.At.Add(Backoff[n])
			arg.NextAt = &next
		}
	}
	// The attempt is recorded even if ctx ended mid-send.
	if rerr := q.WebhookAttempt(context.WithoutCancel(ctx), arg); rerr != nil {
		slog.Error("webhooks: record attempt", "delivery", d.ID, "err", rerr)
	}
}

func (w *Worker) send(ctx context.Context, d db.WebhookDueRow, at time.Time) (*int32, error) {
	secret, err := w.opt.Secrets.Open(ctx, d.Secret, secrets.AAD("webhooks", "secret", d.WebhookID.String()))
	if err != nil {
		return nil, fmt.Errorf("the hook's secret doesn't open: %w", err)
	}
	e := api.Event{Id: d.EventID, Seq: d.Seq, Type: d.Type, At: d.EventAt,
		Actor: api.PrincipalRef{Login: d.ActorLogin, Kind: api.PrincipalRefKind(d.ActorKind), OnBehalfOf: d.OnBehalfLogin}}
	e.Repository.Id, e.Repository.FullName = d.RepoID, d.RepoFullName
	if err := json.Unmarshal(d.Payload, &e.Payload); err != nil {
		return nil, err
	}
	body, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	id, ts := d.EventID.String(), strconv.FormatInt(at.Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Hagane-Hookshot/1")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", Sign(secret, id, ts, body))
	req.Header.Set("X-Hub-Signature-256", HubSignature(secret, body))
	req.Header.Set("X-Hagane-Event", d.Type)
	req.Header.Set("X-Hagane-Delivery", d.ID.String())
	resp, err := w.opt.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	status := int32(resp.StatusCode)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &status, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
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
