// Package restore brings Hagane back after its databases were restored to
// a cut (docs/design/backup-restore.md §3–§7): save-tail keeps what the
// damaged databases recorded after the cut, reconcile settles every place
// where one store names another's data, and Gate keeps a server from
// serving a restored database before that.
package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Margin is how far before a cut save-tail starts: an audit record's at is
// its transaction's start, so one that committed after the point can say
// it happened a little before. Reconcile keeps only those past the
// restored chain's head.
const Margin = time.Hour

// Bucket is the anchor bucket, where cuts' manifests and saved tails are
// kept under object lock.
type Bucket interface {
	Put(ctx context.Context, key string, body []byte, retainUntil time.Time) (location string, err error)
	List(ctx context.Context, prefix string) ([]auditlog.Object, error)
	Get(ctx context.Context, key string) ([]byte, error)
}

// Tail is what the damaged databases recorded from Since on: the audit
// records and signals, and how far every counter had got.
type Tail struct {
	Version int       `json:"version"`
	Cut     string    `json:"cut"`
	CutAt   time.Time `json:"cut_at"`
	Since   time.Time `json:"since"`
	SavedAt time.Time `json:"saved_at"`
	// Audit is the audit records, every enterprise's, in chain order, as
	// hagane_restore_tail_audit gave them.
	Audit []json.RawMessage `json:"audit"`
	// Signals, from the signals database, if it could be read.
	Signals      []json.RawMessage `json:"signals,omitempty"`
	SignalsError string            `json:"signals_error,omitempty"`
	// Numbers are each repo's last issue or pull request number, by repo id.
	Numbers map[string]int64 `json:"numbers"`
	// Sequences are the last value of every sequence, by name.
	Sequences map[string]int64 `json:"sequences"`
}

// Record is the part of an audit record reconcile reads.
type Record struct {
	EnterpriseID string          `json:"enterprise_id"`
	Seq          int64           `json:"seq"`
	At           time.Time       `json:"at"`
	Event        string          `json:"event"`
	Operation    string          `json:"operation"`
	ActorID      *string         `json:"actor_id"`
	ActorLogin   string          `json:"actor_login"`
	ActorKind    string          `json:"actor_kind"`
	CredentialID *string         `json:"credential_id"`
	Resource     string          `json:"resource"`
	OrgID        *string         `json:"org_id"`
	Detail       json.RawMessage `json:"detail"`
	Hash         string          `json:"hash"`
}

// Records parses the tail's audit records.
func (t *Tail) Records() ([]Record, error) {
	out := make([]Record, 0, len(t.Audit))
	for i, raw := range t.Audit {
		var r Record
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("tail: audit record %d: %w", i, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// CutTime is when the cut named name was made: the damaged database's
// record of it, or the slot its name says.
func CutTime(ctx context.Context, pool *pgxpool.Pool, name string) (time.Time, error) {
	if pool != nil {
		rows, err := db.New(pool).BackupCuts(ctx, time.Unix(0, 0))
		if err == nil {
			for _, r := range rows {
				if r.Name == name {
					return r.CreatedAt, nil
				}
			}
		}
	}
	t, err := time.Parse("20060102T150405Z", strings.TrimPrefix(name, "hagane-"))
	if err != nil || !strings.HasPrefix(name, "hagane-") {
		return time.Time{}, fmt.Errorf("%q isn't a cut's name (hagane-YYYYMMDDTHHMMSSZ)", name)
	}
	return t, nil
}

// SaveTail reads the tail after cut from the damaged databases: Hagane's
// (pool) and, if it can, the signals database (sigs, nil for none).
func SaveTail(ctx context.Context, pool, sigs *pgxpool.Pool, cut string, now time.Time) (*Tail, error) {
	at, err := CutTime(ctx, pool, cut)
	if err != nil {
		return nil, err
	}
	t := &Tail{Version: 1, Cut: cut, CutAt: at, Since: at.Add(-Margin), SavedAt: now,
		Numbers: map[string]int64{}, Sequences: map[string]int64{}}
	rows, err := pool.Query(ctx, `SELECT r FROM hagane_restore_tail_audit($1) r`, t.Since)
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	t.Audit, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (json.RawMessage, error) {
		var b []byte
		err := r.Scan(&b)
		return json.RawMessage(b), err
	})
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	if err := collect(ctx, pool, `SELECT repo_id::text, last FROM hagane_restore_tail_numbers()`, t.Numbers); err != nil {
		return nil, fmt.Errorf("numbers: %w", err)
	}
	if err := collect(ctx, pool, `SELECT name, last FROM hagane_restore_tail_sequences()`, t.Sequences); err != nil {
		return nil, fmt.Errorf("sequences: %w", err)
	}
	if sigs != nil {
		if t.Signals, err = signalsTail(ctx, sigs, t.Since); err != nil {
			t.Signals, t.SignalsError = nil, err.Error()
		}
	}
	return t, nil
}

func collect(ctx context.Context, pool *pgxpool.Pool, q string, into map[string]int64) error {
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k string
			v int64
		)
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		into[k] = v
	}
	return rows.Err()
}

// signalsWorker runs fn in a transaction of the signals worker.
func signalsWorker(ctx context.Context, sigs *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, sigs, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.signals_worker', 'on', true)`); err != nil {
			return err
		}
		return fn(tx)
	})
}

func signalsTail(ctx context.Context, sigs *pgxpool.Pool, since time.Time) ([]json.RawMessage, error) {
	var out []json.RawMessage
	err := signalsWorker(ctx, sigs, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT r FROM signals_restore_tail($1) r`, since)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (json.RawMessage, error) {
			var b []byte
			err := r.Scan(&b)
			return json.RawMessage(b), err
		})
		return err
	})
	return out, err
}

// TailKey is where a tail saved at savedAt is kept in the bucket.
func TailKey(cut string, savedAt time.Time) string {
	return "backup/tails/" + cut + "/" + savedAt.UTC().Format("20060102T150405Z") + ".json"
}

// LatestTail is the newest tail the bucket holds for cut.
func LatestTail(ctx context.Context, b Bucket, cut string) (*Tail, string, error) {
	objs, err := b.List(ctx, "backup/tails/"+cut+"/")
	if err != nil {
		return nil, "", err
	}
	if len(objs) == 0 {
		return nil, "", ErrNoTail
	}
	key := objs[len(objs)-1].Key
	body, err := b.Get(ctx, key)
	if err != nil {
		return nil, "", err
	}
	t, err := ParseTail(body)
	return t, key, err
}

// ErrNoTail is LatestTail's when none was saved.
var ErrNoTail = errors.New("no tail was saved for this cut")

// ParseTail reads a saved tail.
func ParseTail(body []byte) (*Tail, error) {
	var t Tail
	if err := json.Unmarshal(body, &t); err != nil {
		return nil, fmt.Errorf("tail: %w", err)
	}
	if t.Version != 1 {
		return nil, fmt.Errorf("tail: version %d isn't one this Hagane reads", t.Version)
	}
	return &t, nil
}
