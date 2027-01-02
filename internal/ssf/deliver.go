package ssf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// pushBatch is the most SETs one tick pushes to a stream.
const pushBatch = 100

// Run delivers every tick until ctx ends; a maintenance window pauses it
// as it does the audit streams (ssf_transmit).
func (t *Transmitter) Run(ctx context.Context, tick time.Duration) {
	tk := time.NewTicker(tick)
	defer tk.Stop()
	for {
		if err := metrics.Run(ctx, "ssf_transmit", func(ctx context.Context) error { _, err := t.Deliver(ctx); return err }); err != nil {
			slog.Error("ssf: deliver", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
}

// Deliver brings every stream up to date: the security events in its
// enterprise's audit log since it last read become SETs in its queue (a
// disabled stream's are dropped), and an enabled push stream's queue is
// pushed, in order, unless it is waiting out a failure. It returns how
// many SETs were pushed.
func (t *Transmitter) Deliver(ctx context.Context) (int, error) {
	if _, err := t.q.SSFTxExpire(ctx, t.opt.Now().Add(-keep)); err != nil {
		return 0, err
	}
	streams, err := t.q.SSFTxAllStreams(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, s := range streams {
		err := t.lock(ctx, s.ID.String(), func(q *db.Queries) error {
			if err := t.fill(ctx, q, s); err != nil {
				return err
			}
			if s.Delivery != "push" || s.Status != "enabled" || t.opt.Now().Before(s.RetryAfter) {
				return nil
			}
			n, err := t.push(ctx, q, s)
			total += n
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("stream %s: %w", s.ID, err))
		}
	}
	return total, errors.Join(errs...)
}

// lock runs f in a transaction holding a transaction-scoped advisory lock
// on the stream, so two replicas don't deliver it at once; it skips f
// when another holds it.
func (t *Transmitter) lock(ctx context.Context, name string, f func(q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, t.pool, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, "hagane_ssf_stream:"+name).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return nil
		}
		return f(db.New(tx))
	})
}

// fill queues the SETs of the stream's next windows of the audit log.
func (t *Transmitter) fill(ctx context.Context, q *db.Queries, s db.SSFTxAllStreamsRow) error {
	want := Delivered(s.EventsRequested)
	aud := Audience(t.base, s.Audience, s.Delivery, s.EndpointUrl, s.ID)
	for range 10 {
		w, err := q.SSFTxWindow(ctx, db.SSFTxWindowParams{ID: s.ID, Lim: int32(t.opt.Batch)}) // #nosec G115 -- Batch is set in code (default 500), never from a request
		if err != nil || w.Through <= w.FromSeq {
			return err
		}
		if s.Status != "disabled" && len(want) > 0 {
			rows, err := q.SSFTxBatch(ctx, db.SSFTxBatchParams{ID: s.ID, FromSeq: w.FromSeq, Through: w.Through})
			if err != nil {
				return err
			}
			now := t.opt.Now()
			for _, r := range rows {
				typ, body, ok := eventFor(r)
				send := ok && !r.Excluded && slices.Contains(want, typ)
				if ok && typ == RiskLevelChange {
					// The person's level, whether or not it is sent: a change
					// only when it isn't what the receiver was last told.
					if send, err = t.risk(ctx, q, s, r, body, send); err != nil {
						return err
					}
				}
				if !send {
					continue
				}
				if err := t.queue(ctx, q, s.ID, s.EnterpriseID, aud, s.SigningAlg, typ, subjectFor(t.base, r.PrincipalID, r.Email, s.IncludeEmail), body, now); err != nil {
					return err
				}
			}
		}
		if err := q.SSFTxAdvance(ctx, db.SSFTxAdvanceParams{ID: s.ID, Through: w.Through}); err != nil {
			return err
		}
		if w.Through-w.FromSeq < int64(t.opt.Batch) {
			return nil
		}
	}
	return nil
}

// risk reads a finding's record into what the stream knows of the
// person's risk, and fills body's levels: whether there is a change to
// send. Unless sending (the person removed, or the event not requested),
// the level told stays as it was.
func (t *Transmitter) risk(ctx context.Context, q *db.Queries, s db.SSFTxAllStreamsRow, r db.SSFTxBatchRow, body map[string]any, sending bool) (bool, error) {
	rows, err := q.SSFTxRisk(ctx, db.SSFTxRiskParams{StreamID: s.ID, PrincipalID: r.PrincipalID})
	if err != nil {
		return false, err
	}
	k := Risk{Findings: map[string]string{}}
	if len(rows) > 0 {
		if err := json.Unmarshal(rows[0].Findings, &k.Findings); err != nil || k.Findings == nil {
			k.Findings = map[string]string{}
		}
		k.Told = rows[0].Told
	}
	k.Read(r)
	told := k.Told
	change := k.Change(body)
	if !sending {
		k.Told, change = told, false
	}
	js, err := json.Marshal(k.Findings)
	if err != nil {
		return false, err
	}
	return change, q.SSFTxSetRisk(ctx, db.SSFTxSetRiskParams{StreamID: s.ID, PrincipalID: r.PrincipalID, EnterpriseID: s.EnterpriseID,
		Findings: js, Told: k.Told})
}

// push sends the stream's queue, in order (RFC 8935): a SET the receiver
// takes (2xx) goes from the queue; one it refuses (400, with RFC 8935's
// error) goes too, and its error is kept on the stream; anything else
// stops the push, and the stream waits before it is tried again.
func (t *Transmitter) push(ctx context.Context, q *db.Queries, s db.SSFTxAllStreamsRow) (int, error) {
	rows, err := q.SSFTxPending(ctx, db.SSFTxPendingParams{StreamID: s.ID, Lim: pushBatch})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	auth := ""
	if s.AuthorizationHeader != "" {
		if auth, err = t.opt.Secrets.Open(secrets.ForEnterprise(ctx, s.EnterpriseID), s.AuthorizationHeader, AuthorizationAAD(s.ID)); err != nil {
			return 0, q.SSFTxPushResult(ctx, db.SSFTxPushResultParams{ID: s.ID, At: t.opt.Now(), Err: "The authorization header doesn't open: " + err.Error()})
		}
	}
	n := 0
	refused := ""
	for _, e := range rows {
		code, msg, err := t.post(ctx, s.EndpointUrl, auth, e.Set)
		switch {
		case err == nil && code >= 200 && code < 300:
			n++
		case err == nil && code == http.StatusBadRequest:
			// Refused for good: sending it again won't change that.
			refused = fmt.Sprintf("The receiver refused SET %s (%s): %s", e.Jti, short(e.Event), msg)
			slog.Warn("ssf: a receiver refused a SET", "stream", s.ID, "jti", e.Jti, "event", e.Event, "why", msg)
			metrics.SSFSent("refused", 1)
		default:
			if err == nil {
				err = fmt.Errorf("%d: %s", code, msg)
			}
			slog.Warn("ssf: push failed", "stream", s.ID, "err", err)
			metrics.SSFSent("delivered", n)
			return n, q.SSFTxPushResult(ctx, db.SSFTxPushResultParams{ID: s.ID, At: t.opt.Now(), Err: err.Error()})
		}
		if err := q.SSFTxDropEvent(ctx, e.ID); err != nil {
			return n, err
		}
	}
	metrics.SSFSent("delivered", n)
	return n, q.SSFTxPushResult(ctx, db.SSFTxPushResultParams{ID: s.ID, At: t.opt.Now(), Err: refused, Ok: true})
}

func short(event string) string {
	if i := strings.LastIndexByte(event, '/'); i >= 0 {
		return event[i+1:]
	}
	return event
}

// post pushes one SET: the status, and for a failure what the receiver
// said.
func (t *Transmitter) post(ctx context.Context, url, auth, set string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(set))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/secevent+jwt")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Hagane-SSF-Transmitter")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := t.opt.HTTPClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, "", nil
	}
	var e struct {
		Err         string `json:"err"`
		Description string `json:"description"`
	}
	if json.Unmarshal(b, &e) == nil && e.Err != "" {
		return resp.StatusCode, e.Err + ": " + e.Description, nil
	}
	return resp.StatusCode, strings.TrimSpace(string(bytes.ToValidUTF8(b[:min(len(b), 300)], nil))), nil
}
