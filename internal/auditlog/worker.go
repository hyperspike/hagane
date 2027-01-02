package auditlog

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Store keeps anchors where the database's owner can't change them: an
// object store with write-once retention (S3 Object Lock in compliance
// mode). Put writes body at key, unchangeable until retainUntil, and says
// where it is.
type Store interface {
	Put(ctx context.Context, key string, body []byte, retainUntil time.Time) (location string, err error)
}

// Options configure a Worker.
type Options struct {
	// Anchors is where chain heads go. Nil anchors nothing, and so (as
	// retention removes only anchored records) removes nothing either.
	Anchors Store
	// Retain is how long an anchor is locked (default 7 years).
	Retain time.Duration
	// AnchorEvery is how often each enterprise's head is anchored, when it
	// has moved (default 1h).
	AnchorEvery time.Duration
	// PruneEvery is how often retention runs (default 24h).
	PruneEvery time.Duration
	// HTTP delivers to streams. Nil uses a client that refuses private,
	// loopback and link-local addresses unless AllowPrivate.
	HTTP         *http.Client
	AllowPrivate bool
	// Batch is the most records one delivery carries (default 500).
	Batch int
	// Secrets opens the streams' sealed secrets; secrets.None (legacy
	// plaintext only) if nil.
	Secrets secrets.Sealer
	// Signals is the security signals database, for streams whose classes
	// name signals; nil sends them none.
	Signals *signals.Store
	// Keys seals records' people under their keys each tick, and reveals
	// them for streams; nil seals nothing (00520).
	Keys *Keys
	// Lake exports the audit log as Iceberg tables each tick; nil exports
	// nothing.
	Lake interface {
		Run(ctx context.Context) error
	}
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Worker runs the audit log's background work, as hagane_app with no
// principal (the functions it calls refuse a request's).
type Worker struct {
	pool *pgxpool.Pool
	opt  Options
}

// New returns a worker on pool, connected as hagane_app.
func New(pool *pgxpool.Pool, opt Options) *Worker {
	if opt.Retain <= 0 {
		opt.Retain = 7 * 365 * 24 * time.Hour
	}
	if opt.AnchorEvery <= 0 {
		opt.AnchorEvery = time.Hour
	}
	if opt.PruneEvery <= 0 {
		opt.PruneEvery = 24 * time.Hour
	}
	if opt.Secrets == nil {
		opt.Secrets = secrets.None{}
	}
	if opt.Batch <= 0 {
		opt.Batch = 500
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.HTTP == nil {
		opt.HTTP = StreamClient(opt.AllowPrivate)
	}
	return &Worker{pool: pool, opt: opt}
}

// StreamClient is the HTTP client for SIEM streams (internal/egress): a
// 30s timeout, no redirects, and unless allowPrivate no connections to
// private, loopback or link-local addresses.
func StreamClient(allowPrivate bool) *http.Client {
	return egress.Client(allowPrivate, 30*time.Second)
}

// Run anchors, delivers and prunes until ctx ends, delivering every tick.
func (w *Worker) Run(ctx context.Context, tick time.Duration) {
	var lastAnchor, lastPrune time.Time
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		now := w.opt.Now()
		if w.opt.Anchors != nil && now.Sub(lastAnchor) >= w.opt.AnchorEvery {
			if err := metrics.Run(ctx, "audit_anchor", func(ctx context.Context) error { _, err := w.Anchor(ctx); return err }); err != nil {
				slog.Error("audit: anchor", "err", err)
			} else {
				lastAnchor = now
			}
			if now.Sub(lastPrune) >= w.opt.PruneEvery {
				var rows []db.PruneAuditLogRow
				if err := metrics.Run(ctx, "audit_prune", func(ctx context.Context) (err error) { rows, err = w.Prune(ctx); return err }); err != nil {
					slog.Error("audit: prune", "err", err)
				} else {
					lastPrune = now
					for _, r := range rows {
						slog.Info("audit: pruned", "enterprise", r.EnterpriseID, "through", r.Through, "removed", r.Removed)
					}
				}
			}
		}
		if err := metrics.Run(ctx, "audit_seal", func(ctx context.Context) error { _, err := w.Seal(ctx); return err }); err != nil {
			slog.Error("audit: seal", "err", err)
		}
		if err := metrics.Run(ctx, "audit_deliver", func(ctx context.Context) error { _, err := w.Deliver(ctx); return err }); err != nil {
			slog.Error("audit: deliver", "err", err)
		}
		if w.opt.Lake != nil {
			if err := metrics.Run(ctx, "audit_lake", w.opt.Lake.Run); err != nil {
				slog.Error("audit: lake", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// lock runs f in a transaction holding a transaction-scoped advisory lock
// on name, so two Hagane replicas don't do the same work at once; it skips
// f when another holds it.
func (w *Worker) lock(ctx context.Context, name string, f func(q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, "hagane_audit_worker:"+name).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return nil
		}
		return f(db.New(tx))
	})
}

// anchor is an anchor object's content.
type anchor struct {
	EnterpriseID string    `json:"enterprise_id"`
	Enterprise   string    `json:"enterprise"`
	Seq          int64     `json:"seq"`
	Hash         string    `json:"hash"`
	At           time.Time `json:"at"`
}

// Anchor writes each enterprise's chain head to the store, where it has
// moved since its last anchor, and records it. It returns how many.
func (w *Worker) Anchor(ctx context.Context) (int, error) {
	if w.opt.Anchors == nil {
		return 0, nil
	}
	n := 0
	err := w.lock(ctx, "anchor", func(q *db.Queries) error {
		heads, err := q.AuditUnanchored(ctx)
		if err != nil {
			return err
		}
		for _, h := range heads {
			now := w.opt.Now().UTC()
			body, _ := json.Marshal(anchor{EnterpriseID: h.EnterpriseID.String(), Enterprise: h.Slug, Seq: h.Seq,
				Hash: hex.EncodeToString(h.Hash), At: now})
			until := now.Add(w.opt.Retain)
			key := fmt.Sprintf("%s/%020d.json", h.EnterpriseID, h.Seq)
			loc, err := w.opt.Anchors.Put(ctx, key, body, until)
			if err != nil {
				return fmt.Errorf("anchor %s at %d: %w", h.Slug, h.Seq, err)
			}
			ok, err := q.RecordAuditAnchor(ctx, db.RecordAuditAnchorParams{EnterpriseID: h.EnterpriseID, Seq: h.Seq, Hash: h.Hash,
				At: now, Location: loc, RetainUntil: until})
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("anchor %s at %d: the record changed", h.Slug, h.Seq)
			}
			n++
		}
		return nil
	})
	return n, err
}

// Seal encrypts the people of records not sealed yet under their keys,
// a batch at a time until none are left, and returns how many roles.
func (w *Worker) Seal(ctx context.Context) (int, error) {
	if w.opt.Keys == nil {
		return 0, nil
	}
	total := 0
	for range 20 {
		var n int
		err := w.lock(ctx, "seal", func(q *db.Queries) (err error) {
			n, err = w.opt.Keys.Seal(ctx, q, w.opt.Batch, w.opt.Now().UTC())
			return err
		})
		total += n
		if err != nil || n == 0 {
			return total, err
		}
	}
	return total, nil
}

// Prune removes records past each enterprise's retention (the database
// decides how far it may go) and returns what it removed.
func (w *Worker) Prune(ctx context.Context) ([]db.PruneAuditLogRow, error) {
	var rows []db.PruneAuditLogRow
	err := w.lock(ctx, "prune", func(q *db.Queries) error {
		var err error
		rows, err = q.PruneAuditLog(ctx, w.opt.Now().UTC())
		return err
	})
	return rows, err
}

// Deliver sends each enabled stream its next records, in order, and
// returns how many records it delivered. A stream that failed waits,
// doubling from 10s up to 15 minutes, before it is tried again: the wait is
// kept in its row (00163), so every replica waits it out, and an owner
// changing the stream ends it. A stream
// carries the audit log if its classes have audit, and the signals of its
// other classes (as OCSF events, ocsf.go) from the signals database. A
// stream without audit still moves past each audit record, unsent, so
// retention doesn't wait on it.
func (w *Worker) Deliver(ctx context.Context) (int, error) {
	streams, err := db.New(w.pool).PendingAuditStreams(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, s := range streams {
		if w.opt.Now().Before(s.RetryAfter) {
			continue
		}
		err := w.lock(ctx, "stream:"+s.ID.String(), func(q *db.Queries) error {
			n, failed, err := w.deliverAudit(ctx, q, s)
			total += n
			if err != nil || failed {
				return err
			}
			n, err = w.deliverSignals(ctx, q, s)
			total += n
			if err != nil {
				return err
			}
			n, err = w.deliverFindings(ctx, q, s)
			total += n
			return err
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return total, errors.Join(errs...)
}

// deliverAudit sends s its next audit records. failed: they didn't go,
// and the stream waits (its last_error says why).
func (w *Worker) deliverAudit(ctx context.Context, q *db.Queries, s db.PendingAuditStreamsRow) (n int, failed bool, err error) {
	rows, err := q.AuditStreamBatch(ctx, db.AuditStreamBatchParams{ID: s.ID, Lim: int32(w.opt.Batch)}) // #nosec G115 -- Batch is set in code (default 500), never from a request
	if err != nil || len(rows) == 0 {
		return 0, false, err
	}
	now := w.opt.Now().UTC()
	through := rows[len(rows)-1].Seq
	if !slices.Contains(s.Classes, "audit") {
		return 0, false, q.AuditStreamResult(ctx, db.AuditStreamResultParams{ID: s.ID, Through: through, At: now})
	}
	recs := make([]Row, len(rows))
	for i, r := range rows {
		recs[i] = Row(r)
	}
	rv, err := RevealOr(ctx, w.opt.Keys, q, s.EnterpriseID, recs)
	if err != nil {
		return 0, false, err
	}
	if derr := w.sendAudit(ctx, s, recs, rv); derr != nil {
		slog.Warn("audit: stream delivery failed", "stream", s.ID, "enterprise", s.Slug, "err", derr)
		return 0, true, q.AuditStreamResult(ctx, db.AuditStreamResultParams{ID: s.ID, Err: derr.Error(), At: now})
	}
	return len(recs), false, q.AuditStreamResult(ctx, db.AuditStreamResultParams{ID: s.ID, Through: through, At: now})
}

// signalLag is how far behind now a stream reads signals: a batch is
// written in one short transaction, and recorded_at is its start.
const signalLag = time.Minute

func (w *Worker) deliverSignals(ctx context.Context, q *db.Queries, s db.PendingAuditStreamsRow) (int, error) {
	var classes []string
	for _, c := range s.Classes {
		if c != "audit" && c != findingClass {
			classes = append(classes, c)
		}
	}
	if len(classes) == 0 || w.opt.Signals == nil {
		return 0, nil
	}
	now := w.opt.Now().UTC()
	rows, err := w.opt.Signals.Recorded(ctx, s.EnterpriseID, classes, s.SignalsAt, s.SignalsID, now.Add(-signalLag), w.opt.Batch)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	names, err := w.names(ctx, q, rows)
	if err != nil {
		return 0, err
	}
	last := rows[len(rows)-1]
	if derr := w.sendSignals(ctx, s, rows, names); derr != nil {
		slog.Warn("audit: stream delivery of signals failed", "stream", s.ID, "enterprise", s.Slug, "err", derr)
		return 0, q.AuditStreamSignalsResult(ctx, db.AuditStreamSignalsResultParams{ID: s.ID, Err: derr.Error(), At: now,
			ThroughAt: s.SignalsAt, ThroughID: s.SignalsID})
	}
	return len(rows), q.AuditStreamSignalsResult(ctx, db.AuditStreamSignalsResultParams{ID: s.ID, ThroughAt: last.RecordedAt,
		ThroughID: last.ID, At: now})
}

func nonNil(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// findingClass is the stream class of security findings, which come from
// Hagane's database rather than the signals'.
const findingClass = "security.finding"

// deliverFindings sends s its next findings, as raised, if it carries them.
func (w *Worker) deliverFindings(ctx context.Context, q *db.Queries, s db.PendingAuditStreamsRow) (int, error) {
	if !slices.Contains(s.Classes, findingClass) {
		return 0, nil
	}
	now := w.opt.Now().UTC()
	rows, err := q.AuditStreamFindings(ctx, db.AuditStreamFindingsParams{ID: s.ID, Until: now.Add(-signalLag), Lim: int32(w.opt.Batch)}) // #nosec G115 -- Batch is set in code (default 500), never from a request
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	for _, r := range rows {
		var ev map[string]any
		_ = json.Unmarshal(r.Evidence, &ev)
		f := Finding{ID: r.ID, RaisedAt: r.RaisedAt, FirstAt: r.FirstAt, LastAt: r.LastAt, Rule: r.RuleID, Severity: r.Severity,
			Mode: r.Mode, State: r.State, Response: r.Response, GroupKey: r.GroupKey, Principal: r.PrincipalLogin,
			PrincipalKind: r.PrincipalKind, Human: r.OnBehalfLogin, PrincipalID: nonNil(r.PrincipalID), CredentialID: nonNil(r.CredentialID),
			Org: r.OrgLogin, Run: r.Run, SourceIP: r.SourceIp, Count: r.Count, Evidence: ev}
		e := FindingOCSF(f, s.Slug)
		switch s.Kind {
		case "splunk_hec":
			err = enc.Encode(map[string]any{"time": float64(r.RaisedAt.UnixMicro()) / 1e6, "source": "hagane",
				"sourcetype": "hagane:finding", "host": s.Slug, "event": e})
		default:
			err = enc.Encode(e)
		}
		if err != nil {
			return 0, err
		}
	}
	last := rows[len(rows)-1]
	if derr := w.post(ctx, s, body.Bytes(), map[string]string{"X-Hagane-Content": "findings"}); derr != nil {
		slog.Warn("audit: stream delivery of findings failed", "stream", s.ID, "enterprise", s.Slug, "err", derr)
		return 0, q.AuditStreamFindingsResult(ctx, db.AuditStreamFindingsResultParams{ID: s.ID, Err: derr.Error(), At: now,
			ThroughAt: s.FindingsAt, ThroughID: s.FindingsID})
	}
	return len(rows), q.AuditStreamFindingsResult(ctx, db.AuditStreamFindingsResultParams{ID: s.ID, ThroughAt: last.RaisedAt,
		ThroughID: last.ID, At: now})
}

func (w *Worker) names(ctx context.Context, q *db.Queries, rows []signals.Signal) (Names, error) {
	n := Names{Principals: map[uuid.UUID]string{}, Orgs: map[uuid.UUID]string{}, Repos: map[uuid.UUID]string{}}
	var ps, os, rs []uuid.UUID
	for _, g := range rows {
		for _, p := range []*uuid.UUID{g.PrincipalID, g.OnBehalfOf} {
			if p != nil {
				ps = append(ps, *p)
			}
		}
		if g.OrgID != nil {
			os = append(os, *g.OrgID)
		}
		if g.RepoID != nil {
			rs = append(rs, *g.RepoID)
		}
	}
	got, err := q.StreamSignalNames(ctx, db.StreamSignalNamesParams{Principals: ps, Orgs: os, Repos: rs})
	if err != nil {
		return n, err
	}
	for _, r := range got {
		switch r.Kind {
		case "principal":
			n.Principals[r.ID] = r.Name
		case "org":
			n.Orgs[r.ID] = r.Name
		case "repo":
			n.Repos[r.ID] = r.Name
		}
	}
	return n, nil
}

// streamEvent is a record as a stream carries it: the API's AuditEvent and
// its enterprise.
type streamEvent struct {
	Enterprise string `json:"enterprise"`
	Event      any    `json:"event"`
}

// Signature is the X-Hagane-Signature of body under secret.
func Signature(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (w *Worker) sendAudit(ctx context.Context, s db.PendingAuditStreamsRow, rows []Row, rv []Revealed) error {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	for i, r := range rows {
		e := EventOf(r, rv[i])
		var err error
		switch s.Kind {
		case "splunk_hec":
			err = enc.Encode(map[string]any{"time": float64(e.At.UnixMicro()) / 1e6, "source": "hagane",
				"sourcetype": "hagane:audit", "host": s.Slug, "event": streamEvent{Enterprise: s.Slug, Event: e}})
		default:
			err = enc.Encode(struct {
				Enterprise string `json:"enterprise"`
				api.AuditEvent
			}{s.Slug, e})
		}
		if err != nil {
			return err
		}
	}
	return w.post(ctx, s, body.Bytes(), map[string]string{"X-Hagane-Content": "audit",
		"X-Hagane-Seq-Range": fmt.Sprintf("%d-%d", rows[0].Seq, rows[len(rows)-1].Seq)})
}

func (w *Worker) sendSignals(ctx context.Context, s db.PendingAuditStreamsRow, rows []signals.Signal, n Names) error {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	for _, g := range rows {
		e := OCSF(g, s.Slug, n)
		var err error
		switch s.Kind {
		case "splunk_hec":
			err = enc.Encode(map[string]any{"time": float64(g.At.UnixMicro()) / 1e6, "source": "hagane",
				"sourcetype": "hagane:signal", "host": s.Slug, "event": e})
		default:
			err = enc.Encode(e)
		}
		if err != nil {
			return err
		}
	}
	return w.post(ctx, s, body.Bytes(), map[string]string{"X-Hagane-Content": "signals",
		"X-Hagane-Signal-Range": fmt.Sprintf("%d-%d", rows[0].ID, rows[len(rows)-1].ID)})
}

// post sends body to s, signed (https) or with the HEC token.
func (w *Worker) post(ctx context.Context, s db.PendingAuditStreamsRow, body []byte, headers map[string]string) error {
	secret, err := w.opt.Secrets.Open(ctx, s.Secret, secrets.AAD("audit_streams", "secret", s.ID.String()))
	if err != nil {
		return fmt.Errorf("the stream's secret doesn't open: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Hagane-Audit-Stream")
	switch s.Kind {
	case "splunk_hec":
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Splunk "+secret)
	default:
		req.Header.Set("Content-Type", "application/x-ndjson")
		req.Header.Set("X-Hagane-Signature", Signature(secret, body))
		req.Header.Set("X-Hagane-Enterprise", s.Slug)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
	}
	resp, err := w.opt.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}
