// Package signals is Hagane's security signals (docs/design/security-signals.md
// §2): what was attempted or read, kept in a database of its own. A signal is
// not an audit record. It is written outside the request's transaction, in
// batches, and never makes a request wait; a full queue drops signals and
// counts them.
//
// The database is migrated by Migrate as its owner, and the server connects
// as hagane_app, which may insert and read its enterprise's rows. Partitions
// are by day; Maintain makes the next days' and drops the expired ones.
package signals

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/hyperspike/hagane/internal/metrics"
)

// Classes.
const (
	GitAccess       = "git.access"       // a clone, fetch or ref advertisement (gitdb)
	GitRefused      = "git.refused"      // refused at gitdb's door, or a pushed ref refused
	LFSDownload     = "lfs.download"     // Git LFS objects downloaded
	RegistryPull    = "registry.pull"    // an OCI manifest or blob pulled
	ArchiveDownload = "archive.download" // a source archive or release asset downloaded
	APIRefused      = "api.refused"      // an API request refused: 401, 403, 429, or a hidden repo's 404
	CredentialUse   = "credential.use"   // #nosec G101 -- a signal's name, not a credential: a credential used from a new place, or again an hour later (§3.1)
	// AuthGrant is a request for a token by a workload authorization grant
	// (wag.md §4): detail issuer, agent_id, workspace, scope, verified, and
	// the reason and code of a refusal.
	AuthGrant = "auth.grant"
	// BreakGlass is a break-glass owner's sign-in with their local account,
	// beside the enterprise's identity provider (local-accounts.md §4):
	// detail login, provider, and maintenance when during a window.
	BreakGlass = "auth.break_glass"
	// From the API's audit records, once the change commits (slice 3):
	RepoCreated       = "repo.created"       // a repo made
	RepoExposed       = "repo.exposed"       // a repo made public (detail.how visibility), or a transfer out begun (transfer)
	CredentialCreated = "credential.created" // #nosec G101 -- a signal's name, not a credential: a token or key added: detail.kind, and detail.created_id when it's a credential
	// From gitdb's ref stream, once a push commits:
	WorkflowChanged = "workflow.changed" // a workflow file added or changed: detail ref, path, blob, status, via
	TagMoved        = "tag.moved"        // a tag that existed set to another commit: detail ref, before, after, reachable, via
)

// OrgSighting is not a signal's class: a row of it in a batch is an org
// sighting (§7.2), a credential used on an org's resources, which Insert
// keeps in org_sightings and never writes as a signal. Its row is shaped
// as credential.use's, with the org.
const OrgSighting = "sighting.org"

// LeakedToken is a git.refused signal's detail.reason for a push refused
// for carrying a live Hagane token (detail.leaked_credential_id).
const LeakedToken = "leaked_token"

// LeakedSSFReceiver is the detail key naming the Shared Signals receiver
// whose token a leaked_token signal is about, instead of
// leaked_credential_id: it is revoked rather than frozen.
const LeakedSSFReceiver = "leaked_ssf_receiver_id"

// Outcomes.
const (
	Allowed = "allowed"
	Refused = "refused"
	Error   = "error"
)

// Signal is one row. ID is set when it is read back.
type Signal struct {
	ID            int64          `json:"id,omitempty"`
	At            time.Time      `json:"at"`
	EnterpriseID  uuid.UUID      `json:"enterprise_id"`
	OrgID         *uuid.UUID     `json:"org_id,omitempty"`
	RepoID        *uuid.UUID     `json:"repo_id,omitempty"`
	Class         string         `json:"class"`
	PrincipalID   *uuid.UUID     `json:"principal_id,omitempty"`
	PrincipalKind string         `json:"principal_kind,omitempty"`
	OnBehalfOf    *uuid.UUID     `json:"on_behalf_of,omitempty"`
	CredentialID  *uuid.UUID     `json:"credential_id,omitempty"`
	Run           string         `json:"run,omitempty"`
	SourceIP      string         `json:"source_ip,omitempty"`
	ASN           int64          `json:"asn,omitempty"`
	Country       string         `json:"country,omitempty"`
	City          string         `json:"city,omitempty"`
	UserAgent     string         `json:"user_agent,omitempty"`
	RequestID     string         `json:"request_id,omitempty"`
	Outcome       string         `json:"outcome,omitempty"`
	Detail        map[string]any `json:"detail,omitempty"`
	// RecordedAt is when the row was written (set by the database).
	RecordedAt time.Time `json:"-"`
}

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations are the signals database's migrations, for the upgrade check.
func Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// VersionTable is goose's table in the signals database.
const VersionTable = "signals_goose_version"

// Migrate applies the signals database's migrations as the connecting role,
// under goose's session lock, so racing migrators apply each once. Its
// version table is its own (signals_goose_version), so pointing the signals
// URL at Hagane's own database by mistake can't confuse the two.
func Migrate(ctx context.Context, dsn string) (int64, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return 0, err
	}
	sqldb := stdlib.OpenDB(*cfg)
	defer func() { _ = sqldb.Close() }()
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 600))
	if err != nil {
		return 0, err
	}
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return 0, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqldb, sub, goose.WithSessionLocker(locker),
		goose.WithTableName("signals_goose_version"))
	if err != nil {
		return 0, err
	}
	if _, err := p.Up(ctx); err != nil {
		return 0, fmt.Errorf("signals: migrate: %w", err)
	}
	return p.GetDBVersion(ctx)
}

// Store reads and writes signals as hagane_app. A nil *Store records nothing
// and reads nothing, for a Hagane with no signals database.
type Store struct {
	Pool *pgxpool.Pool
}

var columns = []string{"at", "enterprise_id", "org_id", "repo_id", "class", "principal_id", "principal_kind", "on_behalf_of",
	"credential_id", "run", "source_ip", "asn", "country", "city", "user_agent", "request_id", "outcome", "detail"}

// Insert writes a batch through signals_insert, and its org sightings
// (class OrgSighting) through signals_insert_org_sightings.
func (s *Store) Insert(ctx context.Context, batch []Signal) error {
	if s == nil || len(batch) == 0 {
		return nil
	}
	var sigs, orgs []Signal
	for _, g := range batch {
		if g.Class == OrgSighting {
			orgs = append(orgs, g)
		} else {
			sigs = append(sigs, g)
		}
	}
	if len(orgs) == 0 {
		b, err := json.Marshal(sigs)
		if err != nil {
			return err
		}
		_, err = s.Pool.Exec(ctx, `SELECT signals_insert($1::jsonb)`, b)
		return err
	}
	// One transaction, so a batch is written or dropped whole.
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, part := range []struct {
			rows []Signal
			fn   string
		}{{sigs, "signals_insert"}, {orgs, "signals_insert_org_sightings"}} {
			if len(part.rows) == 0 {
				continue
			}
			b, err := json.Marshal(part.rows)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT `+part.fn+`($1::jsonb)`, b); err != nil {
				return fmt.Errorf("signals: %s: %w", part.fn, err)
			}
		}
		return nil
	})
}

// Query selects signals, newest first. EnterpriseID is required; the rest
// narrow.
type Query struct {
	EnterpriseID uuid.UUID
	OrgID        *uuid.UUID
	RepoID       *uuid.UUID
	PrincipalID  *uuid.UUID
	// OnBehalfOf: an agent's signals for this person.
	OnBehalfOf   *uuid.UUID
	CredentialID *uuid.UUID
	Classes      []string
	Outcome      string
	Since, Until time.Time
	// Before is a cursor: rows older than (BeforeAt, BeforeID).
	BeforeAt time.Time
	BeforeID int64
	Limit    int
}

// List reads q's signals in a transaction that names the enterprise, so
// row-level security confines it there whatever the filters say.
func (s *Store) List(ctx context.Context, q Query) ([]Signal, error) {
	if s == nil {
		return nil, nil
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	var out []Signal
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, q.EnterpriseID.String()); err != nil {
			return err
		}
		var where []string
		args := []any{q.EnterpriseID}
		add := func(cond string, v any) {
			args = append(args, v)
			where = append(where, fmt.Sprintf(cond, len(args)))
		}
		if q.OrgID != nil {
			add("org_id = $%d", *q.OrgID)
		}
		if q.RepoID != nil {
			add("repo_id = $%d", *q.RepoID)
		}
		if q.PrincipalID != nil {
			add("principal_id = $%d", *q.PrincipalID)
		}
		if q.OnBehalfOf != nil {
			add("on_behalf_of = $%d", *q.OnBehalfOf)
		}
		if q.CredentialID != nil {
			add("credential_id = $%d", *q.CredentialID)
		}
		if len(q.Classes) > 0 {
			add("class = ANY($%d)", q.Classes)
		}
		if q.Outcome != "" {
			add("outcome = $%d", q.Outcome)
		}
		if !q.Since.IsZero() {
			add("at >= $%d", q.Since)
		}
		if !q.Until.IsZero() {
			add("at < $%d", q.Until)
		}
		if !q.BeforeAt.IsZero() {
			args = append(args, q.BeforeAt, q.BeforeID)
			where = append(where, fmt.Sprintf("(at, id) < ($%d, $%d)", len(args)-1, len(args)))
		}
		args = append(args, q.Limit)
		sql := `SELECT id, ` + strings.Join(columns, ", ") + `, recorded_at FROM signals WHERE enterprise_id = $1`
		for _, w := range where {
			sql += " AND " + w
		}
		sql += fmt.Sprintf(" ORDER BY at DESC, id DESC LIMIT $%d", len(args))
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanSignal)
		return err
	})
	return out, err
}

// Recorded is an enterprise's signals of classes (nil: every class)
// recorded after (at, id) and before before, in the order they were
// recorded, for a stream or the audit lake to deliver: the next limit of
// them. before should trail now by a minute or so, as the hourly anchor
// does, so that a batch still being written isn't passed over.
func (s *Store) Recorded(ctx context.Context, eid uuid.UUID, classes []string, at time.Time, id int64, before time.Time,
	limit int) ([]Signal, error) {
	if s == nil {
		return nil, nil
	}
	var out []Signal
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, `+strings.Join(columns, ", ")+`, recorded_at FROM signals
			WHERE enterprise_id = $1 AND ($2::text[] IS NULL OR class = ANY($2)) AND (recorded_at, id) > ($3, $4) AND recorded_at < $5
			ORDER BY recorded_at, id LIMIT $6`, eid, classes, at, id, before, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanSignal)
		return err
	})
	return out, err
}

// Kept says whether the signal recorded at (at, id) is still in the
// database: once retention has dropped its day, what came after it that
// day has gone too.
func (s *Store) Kept(ctx context.Context, eid uuid.UUID, at time.Time, id int64) (bool, error) {
	if s == nil {
		return false, nil
	}
	var ok bool
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM signals WHERE enterprise_id = $1 AND recorded_at = $2 AND id = $3)`,
			eid, at, id).Scan(&ok)
	})
	return ok, err
}

// Stream is every enterprise's signals recorded after (at, id), in the
// order they were recorded, as the detector reads them: the next limit of
// those recorded lag or longer ago by the database's clock, so that a
// batch still committing isn't passed over.
func (s *Store) Stream(ctx context.Context, at time.Time, id int64, lag time.Duration, limit int) ([]Signal, error) {
	if s == nil {
		return nil, nil
	}
	var out []Signal
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.signals_worker', 'on', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, `+strings.Join(columns, ", ")+`, recorded_at FROM signals
			WHERE (recorded_at, id) > ($1, $2) AND recorded_at < now() - make_interval(secs => $3)
			ORDER BY recorded_at, id LIMIT $4`, at, id, lag.Seconds(), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanSignal)
		return err
	})
	return out, err
}

// SeenBefore says whether credential was sighted before at from asn (when
// not 0) or else network: what a first_seen rule compares (§4.3).
func (s *Store) SeenBefore(ctx context.Context, eid, credential uuid.UUID, asn int64, network string, at time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	var seen bool
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sightings WHERE enterprise_id = $1 AND credential_id = $2
			AND CASE WHEN $3::bigint <> 0 THEN asn = $3 ELSE network = $4 END AND first_seen < $5)`,
			eid, credential, asn, network, at).Scan(&seen)
	})
	return seen, err
}

// GrantSeen says whether a principal (or, with issuer set, an issuer) was
// granted a token before at, and whether from workspace: what the
// grant-new-workspace rule compares (wag.md §4). It reads the auth.grant
// signals the enterprise's retention keeps.
func (s *Store) GrantSeen(ctx context.Context, eid uuid.UUID, principal *uuid.UUID, issuer, workspace string, at time.Time) (prior, seen bool, err error) {
	if s == nil {
		return false, false, nil
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) > 0, coalesce(bool_or(detail->>'workspace' = $4), false) FROM (
			SELECT detail FROM signals WHERE enterprise_id = $1 AND class = 'auth.grant' AND outcome = 'allowed' AND at < $5
			  AND ($2::uuid IS NULL OR principal_id = $2) AND ($3 = '' OR detail->>'issuer' = $3)
			ORDER BY detail->>'workspace' = $4 DESC LIMIT 1) x`,
			eid, principal, issuer, workspace, at).Scan(&prior, &seen)
	})
	return prior, seen, err
}

// DidBefore says whether principal had a signal of class about repo
// before at: for a first_seen rule over repos (workflow-first-write).
func (s *Store) DidBefore(ctx context.Context, eid, principal, repo uuid.UUID, class string, at time.Time) (bool, error) {
	if s == nil {
		return false, nil
	}
	var seen bool
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM signals WHERE enterprise_id = $1 AND principal_id = $2 AND repo_id = $3
			AND class = $4 AND at < $5)`, eid, principal, repo, class, at).Scan(&seen)
	})
	return seen, err
}

// Use is how one credential of a principal's was used, a day at a time:
// the hours it was seen in (its credential.use signals, one an hour), for
// each of the days since since, oldest first.
type Use struct {
	CredentialID uuid.UUID
	Hours        []int
}

// Uses is principal's credentials' use for each of days days from since
// (a day's start, UTC).
func (s *Store) Uses(ctx context.Context, eid, principal uuid.UUID, since time.Time, days int) ([]Use, error) {
	return s.uses(ctx, eid, principal, nil, since, days)
}

// OrgUses is Uses of the uses on org's resources: the credential.use
// signals that name the org, which are SSH keys' over git (a token's or
// session's names none: authenticate writes it before there is an org).
func (s *Store) OrgUses(ctx context.Context, eid, principal, org uuid.UUID, since time.Time, days int) ([]Use, error) {
	return s.uses(ctx, eid, principal, &org, since, days)
}

func (s *Store) uses(ctx context.Context, eid, principal uuid.UUID, org *uuid.UUID, since time.Time, days int) ([]Use, error) {
	if s == nil {
		return nil, nil
	}
	since = since.UTC().Truncate(24 * time.Hour)
	byCred := map[uuid.UUID][]int{}
	var order []uuid.UUID
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT credential_id, date_trunc('day', at AT TIME ZONE 'UTC') AS day, count(*)
			FROM signals WHERE enterprise_id = $1 AND principal_id = $2 AND class = $3 AND at >= $4 AND credential_id IS NOT NULL
			  AND ($5::uuid IS NULL OR org_id = $5)
			GROUP BY 1, 2 ORDER BY 1, 2`, eid, principal, CredentialUse, since, org)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c uuid.UUID
			var day time.Time
			var n int
			if err := rows.Scan(&c, &day, &n); err != nil {
				return err
			}
			h, ok := byCred[c]
			if !ok {
				h = make([]int, days)
				byCred[c] = h
				order = append(order, c)
			}
			if i := int(day.UTC().Sub(since) / (24 * time.Hour)); i >= 0 && i < days {
				h[i] += n
			}
		}
		return rows.Err()
	})
	out := make([]Use, 0, len(order))
	for _, c := range order {
		out = append(out, Use{CredentialID: c, Hours: byCred[c]})
	}
	return out, err
}

// Count is how many of a principal's signals of a class and outcome there
// were.
type Count struct {
	Class, Outcome string
	N              int64
}

// Counts is principal's signals since since, and its agents' for it, by
// class and outcome.
func (s *Store) Counts(ctx context.Context, eid, principal uuid.UUID, since time.Time) ([]Count, error) {
	if s == nil {
		return nil, nil
	}
	var out []Count
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT class, outcome, count(*) FROM signals
			WHERE enterprise_id = $1 AND (principal_id = $2 OR on_behalf_of = $2) AND at >= $3 GROUP BY 1, 2 ORDER BY 1, 2`,
			eid, principal, since)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Count, error) {
			var c Count
			return c, r.Scan(&c.Class, &c.Outcome, &c.N)
		})
		return err
	})
	return out, err
}

func scanSignal(row pgx.CollectableRow) (Signal, error) {
	var g Signal
	var d []byte
	err := row.Scan(&g.ID, &g.At, &g.EnterpriseID, &g.OrgID, &g.RepoID, &g.Class, &g.PrincipalID, &g.PrincipalKind,
		&g.OnBehalfOf, &g.CredentialID, &g.Run, &g.SourceIP, &g.ASN, &g.Country, &g.City, &g.UserAgent, &g.RequestID,
		&g.Outcome, &d, &g.RecordedAt)
	if err == nil && len(d) > 0 {
		err = json.Unmarshal(d, &g.Detail)
	}
	g.At, g.RecordedAt = g.At.UTC(), g.RecordedAt.UTC()
	return g, err
}

// Digest is an hour of one enterprise's signals, for the audit chain (§2.5):
// the rows recorded in the hour, whenever they happened.
type Digest struct {
	EnterpriseID uuid.UUID      `json:"-"`
	From, To     time.Time      `json:"-"`
	Rows         int64          `json:"rows"`
	Classes      map[string]int `json:"classes"`
	SHA256       string         `json:"sha256"`
}

// Digests computes the digest of the rows recorded in [from, to), for
// every enterprise with any: the row count per class, and a SHA-256 over the rows in id
// order (each row's canonical encoding, as rowHash gives it). Verify
// recomputes one.
func (s *Store) Digests(ctx context.Context, from, to time.Time) ([]Digest, error) {
	if s == nil {
		return nil, nil
	}
	var out []Digest
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.signals_worker', 'on', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, `+strings.Join(columns, ", ")+
			`, recorded_at FROM signals WHERE recorded_at >= $1 AND recorded_at < $2 ORDER BY enterprise_id, id`, from, to)
		if err != nil {
			return err
		}
		defer rows.Close()
		var cur *Digest
		var h hashState
		flush := func() {
			if cur != nil {
				cur.SHA256 = h.sum()
				out = append(out, *cur)
			}
		}
		for rows.Next() {
			g, err := scanSignal(rows)
			if err != nil {
				return err
			}
			if cur == nil || cur.EnterpriseID != g.EnterpriseID {
				flush()
				cur = &Digest{EnterpriseID: g.EnterpriseID, From: from, To: to, Classes: map[string]int{}}
				h = newHashState()
			}
			cur.Rows++
			cur.Classes[g.Class]++
			h.add(g)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		flush()
		return nil
	})
	return out, err
}

// Verify recomputes one enterprise's digest of the rows recorded in
// [from, to).
func (s *Store) Verify(ctx context.Context, eid uuid.UUID, from, to time.Time) (Digest, error) {
	d := Digest{EnterpriseID: eid, From: from, To: to, Classes: map[string]int{}}
	if s == nil {
		return d, errors.New("signals: no signals database")
	}
	h := newHashState()
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, eid.String()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, `+strings.Join(columns, ", ")+
			`, recorded_at FROM signals WHERE enterprise_id = $1 AND recorded_at >= $2 AND recorded_at < $3 ORDER BY id`, eid, from, to)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			g, err := scanSignal(rows)
			if err != nil {
				return err
			}
			d.Rows++
			d.Classes[g.Class]++
			h.add(g)
		}
		return rows.Err()
	})
	d.SHA256 = h.sum()
	return d, err
}

// hashState is the running SHA-256 of a digest. Each row adds its own
// SHA-256 over a fixed, length-prefixed encoding of every column, so no two
// different rows encode alike.
type hashState struct{ h []byte }

func newHashState() hashState { return hashState{h: make([]byte, 0, 32*64)} }

func (s *hashState) add(g Signal) {
	r := rowHash(g)
	s.h = append(s.h, r[:]...)
	if len(s.h) >= 32*64 { // fold, so memory stays bounded
		f := sha256.Sum256(s.h)
		s.h = append(s.h[:0], f[:]...)
	}
}

func (s *hashState) sum() string {
	f := sha256.Sum256(s.h)
	return hex.EncodeToString(f[:])
}

func rowHash(g Signal) [32]byte {
	h := sha256.New()
	field := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	id := func(u *uuid.UUID) string {
		if u == nil {
			return ""
		}
		return u.String()
	}
	d, _ := json.Marshal(g.Detail) // map keys marshal sorted
	field(fmt.Sprint(g.ID))
	field(g.At.UTC().Format(time.RFC3339Nano))
	field(g.RecordedAt.UTC().Format(time.RFC3339Nano))
	field(g.EnterpriseID.String())
	for _, u := range []*uuid.UUID{g.OrgID, g.RepoID, g.PrincipalID, g.OnBehalfOf, g.CredentialID} {
		field(id(u))
	}
	for _, s := range []string{g.Class, g.PrincipalKind, g.Run, g.SourceIP, fmt.Sprint(g.ASN), g.Country, g.City,
		g.UserAgent, g.RequestID, g.Outcome, string(d)} {
		field(s)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// Maintain makes partitions for the next three days, drops whole days past
// the longest retention (maxDays), and deletes each enterprise's rows past
// its own. retention gives each enterprise's days; held enterprises keep
// everything.
func (s *Store) Maintain(ctx context.Context, now time.Time, retention map[uuid.UUID]int, held map[uuid.UUID]bool) error {
	if s == nil {
		return nil
	}
	day := now.UTC().Truncate(24 * time.Hour)
	if _, err := s.Pool.Exec(ctx, `SELECT signals_ensure_partitions($1::date, 4)`, day); err != nil {
		return fmt.Errorf("signals: partitions: %w", err)
	}
	longest := 0
	anyHeld := len(held) > 0
	for _, d := range retention {
		longest = max(longest, d)
	}
	if longest > 0 && !anyHeld {
		if _, err := s.Pool.Exec(ctx, `SELECT signals_drop_before($1)`, day.AddDate(0, 0, -longest)); err != nil {
			return fmt.Errorf("signals: drop: %w", err)
		}
	}
	for eid, d := range retention {
		if held[eid] {
			continue
		}
		// A sighting outlives its signals; its full address doesn't.
		if _, err := s.Pool.Exec(ctx, `SELECT signals_clear_sightings($1, $2)`, eid, day.AddDate(0, 0, -d)); err != nil {
			return fmt.Errorf("signals: sightings: %w", err)
		}
		if _, err := s.Pool.Exec(ctx, `SELECT signals_clear_org_sightings($1, $2)`, eid, day.AddDate(0, 0, -d)); err != nil {
			return fmt.Errorf("signals: org sightings: %w", err)
		}
		if d >= longest && !anyHeld {
			continue
		}
		if _, err := s.Pool.Exec(ctx, `SELECT signals_delete_before($1, $2)`, eid, day.AddDate(0, 0, -d)); err != nil {
			return fmt.Errorf("signals: delete: %w", err)
		}
	}
	return nil
}

// Sighting is one place a credential was used from (§3.1).
type Sighting struct {
	CredentialID uuid.UUID
	PrincipalID  *uuid.UUID
	Network      string
	ASN          int64
	UAFamily     string
	FirstSeen    time.Time
	LastSeen     time.Time
	// Seen counts the hours it was seen in, not every use.
	Seen    int64
	LastIP  string // "" once the signal retention has passed
	Country string
	// City and its location, with the enterprise's geo at city; gone
	// with LastIP.
	City     string
	Lat, Lon *float32
}

// SightingQuery picks an enterprise's sightings: a principal's, or one
// credential's, or all of them; newest first. With OrgID, the org's
// sightings (§7.2) instead: only those of credentials used on its
// resources.
type SightingQuery struct {
	EnterpriseID uuid.UUID
	OrgID        *uuid.UUID
	PrincipalID  *uuid.UUID
	CredentialID *uuid.UUID
	Limit        int
}

// Sightings reads sightings as q names them.
func (s *Store) Sightings(ctx context.Context, q SightingQuery) ([]Sighting, error) {
	if s == nil {
		return nil, nil
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	var out []Sighting
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.enterprise_id', $1, true)`, q.EnterpriseID.String()); err != nil {
			return err
		}
		sql := `SELECT credential_id, principal_id, network, asn, ua_family, first_seen, last_seen, seen,
			coalesce(last_ip, ''), country, city, lat, lon
			FROM sightings WHERE enterprise_id = $1 AND ($2::uuid IS NULL OR principal_id = $2) AND ($3::uuid IS NULL OR credential_id = $3)
			ORDER BY last_seen DESC LIMIT $4`
		args := []any{q.EnterpriseID, q.PrincipalID, q.CredentialID, q.Limit}
		if q.OrgID != nil {
			sql = `SELECT credential_id, principal_id, network, asn, ua_family, first_seen, last_seen, seen,
			coalesce(last_ip, ''), country, city, lat, lon
			FROM org_sightings WHERE enterprise_id = $1 AND org_id = $5 AND ($2::uuid IS NULL OR principal_id = $2)
			  AND ($3::uuid IS NULL OR credential_id = $3)
			ORDER BY last_seen DESC LIMIT $4`
			args = append(args, *q.OrgID)
		}
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Sighting, error) {
			var g Sighting
			err := r.Scan(&g.CredentialID, &g.PrincipalID, &g.Network, &g.ASN, &g.UAFamily, &g.FirstSeen, &g.LastSeen, &g.Seen,
				&g.LastIP, &g.Country, &g.City, &g.Lat, &g.Lon)
			return g, err
		})
		return err
	})
	return out, err
}

// Writer queues signals and writes them in batches. Record never blocks.
type Writer struct {
	store *Store
	ch    chan Signal
	// Flush and Batch bound a batch's age and size.
	Flush time.Duration
	Batch int
}

// NewWriter returns a writer with a queue of size signals. A nil store
// records nothing.
func NewWriter(st *Store, size int) *Writer {
	metrics.SignalsEnabled(st != nil)
	return &Writer{store: st, ch: make(chan Signal, size), Flush: time.Second, Batch: 1000}
}

// Record queues g, dropping it (and counting it) if the queue is full.
func (w *Writer) Record(g Signal) {
	if w == nil || w.store == nil {
		return
	}
	if g.At.IsZero() {
		g.At = time.Now()
	}
	select {
	case w.ch <- g:
	default:
		metrics.SignalsDropped(g.Class, 1)
	}
}

// Run writes queued signals until ctx ends, then writes what is left.
func (w *Writer) Run(ctx context.Context) {
	if w == nil || w.store == nil {
		<-ctx.Done()
		return
	}
	batch := make([]Signal, 0, w.Batch)
	t := time.NewTicker(w.Flush)
	defer t.Stop()
	write := func(ctx context.Context) {
		if len(batch) == 0 {
			return
		}
		counts := map[string]int{}
		for _, g := range batch {
			counts[g.Class]++
		}
		if err := w.store.Insert(ctx, batch); err != nil {
			slog.Warn("signals: write failed; dropping the batch", "rows", len(batch), "err", err)
			for c, n := range counts {
				metrics.SignalsDropped(c, n)
			}
		} else {
			for c, n := range counts {
				metrics.SignalsWritten(c, n)
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case <-ctx.Done():
			for {
				select {
				case g := <-w.ch:
					batch = append(batch, g)
					if len(batch) == w.Batch {
						write(context.WithoutCancel(ctx))
					}
					continue
				default:
				}
				break
			}
			write(context.WithoutCancel(ctx))
			return
		case g := <-w.ch:
			batch = append(batch, g)
			if len(batch) >= w.Batch && ctx.Err() == nil {
				write(ctx)
			}
		case <-t.C:
			// Once ctx has ended, the batch waits for the drain above, which
			// writes it past the cancel: written with ctx, it would be dropped.
			if ctx.Err() == nil {
				write(ctx)
			}
		}
	}
}

// Drain writes everything queued now, for tests.
func (w *Writer) Drain(ctx context.Context) error {
	if w == nil || w.store == nil {
		return nil
	}
	var batch []Signal
	for {
		select {
		case g := <-w.ch:
			batch = append(batch, g)
			continue
		default:
		}
		break
	}
	return w.store.Insert(ctx, batch)
}
