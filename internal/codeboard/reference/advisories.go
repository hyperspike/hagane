package reference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/advisory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
)

// Advisories (docs/decisions/dependency-advisories.md): the reference
// worker downloads each ecosystem's OSV bulk zip once a day, only when its
// ETag changed, and stores the records. A bulk download discloses nothing
// about any tenant, where per-package queries would disclose their
// dependency lists. The zip is untrusted: it goes to a temporary file under
// a size limit and is read entry by entry (advisory.ReadZip).

// DefaultOSV is OSV's bucket of bulk downloads.
const DefaultOSV = "https://osv-vulnerabilities.storage.googleapis.com"

const (
	maxOSVZip         = 2 << 30
	advisoryInterval  = 24 * time.Hour
	advisoryBatchSize = 500
)

// Advisories fetches OSV's bulk downloads.
type Advisories struct {
	// Base is the bucket URL (DefaultOSV, or a mirror of its layout).
	Base string
	// Ecosystems are ours (advisory.Eco*) to fetch.
	Ecosystems []string
	HTTP       *http.Client
	// TempDir holds the downloads while they are read; "" is os.TempDir.
	TempDir string
}

// AdvisoryImport is what one import stored.
type AdvisoryImport struct {
	Ecosystem string `json:"ecosystem"`
	Records   int    `json:"records"`
	Skipped   int    `json:"skipped"`
	// Unchanged means the download's ETag had not changed.
	Unchanged bool `json:"unchanged,omitempty"`
}

// AdvisoryConfigFromEnv reads CODEBOARD_ADVISORIES (off, or a comma list
// of ecosystems; default all six) and CODEBOARD_ADVISORIES_URL.
func AdvisoryConfigFromEnv() (*Advisories, error) {
	return AdvisoryConfigFrom(os.LookupEnv)
}

// AdvisoryConfigFrom is AdvisoryConfigFromEnv reading its settings
// through lookup, so another program can name them its own way.
func AdvisoryConfigFrom(lookup func(string) (string, bool)) (*Advisories, error) {
	a := &Advisories{Base: DefaultOSV, Ecosystems: advisory.Ecosystems(), HTTP: &http.Client{Timeout: 30 * time.Minute}}
	if v, ok := lookup("CODEBOARD_ADVISORIES"); ok {
		v = strings.TrimSpace(strings.ToLower(v))
		switch v {
		case "off", "false", "0":
			return nil, nil
		case "", "on", "true", "1":
		default:
			a.Ecosystems = nil
			for _, e := range strings.Split(v, ",") {
				e = strings.TrimSpace(e)
				if advisory.OSVEcosystem(e) == "" {
					return nil, fmt.Errorf("CODEBOARD_ADVISORIES: %q is not one of %s", e, strings.Join(advisory.Ecosystems(), ", "))
				}
				a.Ecosystems = append(a.Ecosystems, e)
			}
		}
	}
	if v, _ := lookup("CODEBOARD_ADVISORIES_URL"); strings.TrimSpace(v) != "" {
		v = strings.TrimSpace(v)
		u, err := registryURL(v)
		if err != nil {
			return nil, fmt.Errorf("CODEBOARD_ADVISORIES_URL: %w", err)
		}
		a.Base = u
	}
	return a, nil
}

// runAdvisories imports at most one ecosystem's download per pass, the
// one checked longest ago, when a day has passed since.
func (w *Worker) runAdvisories(ctx context.Context, tier Tier, pass *Pass) error {
	a := w.Advisories
	if a == nil || len(a.Ecosystems) == 0 {
		return nil
	}
	var due string
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		oldest := time.Now()
		for _, eco := range a.Ecosystems {
			var checked *time.Time
			err := tx.QueryRow(ctx, `SELECT checked_at FROM advisory_sources WHERE ecosystem = $1`, eco).Scan(&checked)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && checked == nil {
				due = eco
				return nil
			}
			if err != nil {
				return err
			}
			if time.Since(*checked) >= advisoryInterval && checked.Before(oldest) {
				due, oldest = eco, *checked
			}
		}
		return nil
	}); err != nil || due == "" {
		return err
	}
	res, err := a.Fetch(ctx, w.Pool, tier, due)
	if err != nil {
		msg := err.Error()
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		_ = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO advisory_sources (ecosystem, checked_at, last_error) VALUES ($1, now(), $2)
				ON CONFLICT (ecosystem) DO UPDATE SET checked_at = now(), last_error = EXCLUDED.last_error`, due, strings.ToValidUTF8(msg, ""))
			return err
		})
		w.logger().Warn("advisory import failed", "ecosystem", due, "err", err)
		pass.Failed++
		return nil
	}
	pass.Advisories += res.Records
	w.logger().Info("advisories imported", "ecosystem", due, "records", res.Records, "skipped", res.Skipped, "unchanged", res.Unchanged)
	return nil
}

// Fetch downloads ecosystem eco's bulk zip, unless its ETag is unchanged,
// and imports it.
func (a *Advisories) Fetch(ctx context.Context, pool *pgxpool.Pool, tier Tier, eco string) (AdvisoryImport, error) {
	osvEco := advisory.OSVEcosystem(eco)
	if osvEco == "" {
		return AdvisoryImport{}, fmt.Errorf("advisory: unknown ecosystem %q", eco)
	}
	var etag string
	if err := postgres.WithTx(ctx, pool, tier.PrincipalID, func(tx postgres.Tx) error {
		err := tx.QueryRow(ctx, `SELECT coalesce(etag, '') FROM advisory_sources WHERE ecosystem = $1`, eco).Scan(&etag)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}); err != nil {
		return AdvisoryImport{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Base+"/"+osvEco+"/all.zip", nil)
	if err != nil {
		return AdvisoryImport{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	c := a.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return AdvisoryImport{}, fmt.Errorf("advisory: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	res := AdvisoryImport{Ecosystem: eco}
	switch resp.StatusCode {
	case http.StatusNotModified:
		res.Unchanged = true
		return res, postgres.WithTx(ctx, pool, tier.PrincipalID, func(tx postgres.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE advisory_sources SET checked_at = now(), last_error = NULL WHERE ecosystem = $1`, eco)
			return err
		})
	case http.StatusOK:
	default:
		return res, fmt.Errorf("advisory: %s: %s", req.URL, resp.Status)
	}
	f, err := os.CreateTemp(a.TempDir, "osv-*.zip")
	if err != nil {
		return res, err
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxOSVZip+1))
	if err != nil {
		return res, fmt.Errorf("advisory: download: %w", err)
	}
	if n > maxOSVZip {
		return res, fmt.Errorf("%w: the %s download is over %d bytes", ErrTooLarge, osvEco, int64(maxOSVZip))
	}
	res, err = ImportAdvisories(ctx, pool, tier, eco, f, n)
	if err != nil {
		return res, err
	}
	newTag := resp.Header.Get("ETag")
	if len(newTag) > 256 {
		newTag = ""
	}
	return res, postgres.WithTx(ctx, pool, tier.PrincipalID, func(tx postgres.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE advisory_sources SET etag = $2 WHERE ecosystem = $1`, eco, newTag)
		return err
	})
}

// ImportAdvisories stores the records of an OSV zip (r, size bytes) for
// ecosystem eco: a record replaces the stored one when it is newer by
// modified time, with its affected packages. Records of other ecosystems
// in it are stored too; eco names the source whose state is recorded.
func ImportAdvisories(ctx context.Context, pool *pgxpool.Pool, tier Tier, eco string, r io.ReaderAt, size int64) (AdvisoryImport, error) {
	res := AdvisoryImport{Ecosystem: eco}
	var batch []*advisory.Advisory
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := postgres.WithTx(ctx, pool, tier.PrincipalID, func(tx postgres.Tx) error { return storeAdvisories(ctx, tx, batch) })
		batch = batch[:0]
		return err
	}
	read, skipped, err := advisory.ReadZip(r, size, func(a *advisory.Advisory) error {
		batch = append(batch, a)
		if len(batch) >= advisoryBatchSize {
			return flush()
		}
		return ctx.Err()
	})
	if err == nil {
		err = flush()
	}
	res.Records, res.Skipped = read, skipped
	if err != nil {
		return res, err
	}
	return res, postgres.WithTx(ctx, pool, tier.PrincipalID, func(tx postgres.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO advisory_sources (ecosystem, checked_at, imported_at, records, skipped)
			VALUES ($1, now(), now(), $2, $3)
			ON CONFLICT (ecosystem) DO UPDATE SET checked_at = now(), imported_at = now(), records = EXCLUDED.records,
				skipped = EXCLUDED.skipped, last_error = NULL`, eco, read, skipped)
		return err
	})
}

func storeAdvisories(ctx context.Context, tx postgres.Tx, as []*advisory.Advisory) error {
	b := &pgx.Batch{}
	for _, a := range as {
		sev, _ := json.Marshal(a.Severity)
		if a.Severity == nil {
			sev = []byte("[]")
		}
		aliases := a.Aliases
		if aliases == nil {
			aliases = []string{}
		}
		b.Queue(`INSERT INTO advisories (id, modified, published, withdrawn, aliases, summary, details, severity, database_severity, raw)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (id) DO UPDATE SET modified = EXCLUDED.modified, published = EXCLUDED.published,
				withdrawn = EXCLUDED.withdrawn, aliases = EXCLUDED.aliases, summary = EXCLUDED.summary, details = EXCLUDED.details,
				severity = EXCLUDED.severity, database_severity = EXCLUDED.database_severity, raw = EXCLUDED.raw, imported_at = now()
			WHERE advisories.modified < EXCLUDED.modified`,
			a.ID, a.Modified, a.Published, a.Withdrawn, aliases, a.Summary, a.Details, sev, a.DatabaseSeverity, a.Raw)
		// Replace the affected packages only when the row is this record.
		b.Queue(`DELETE FROM advisory_affected WHERE advisory_id = $1
			AND EXISTS (SELECT 1 FROM advisories WHERE id = $1 AND modified = $2 AND imported_at = now())`, a.ID, a.Modified)
		for i, af := range a.Affected {
			ranges, _ := json.Marshal(af.Ranges)
			if af.Ranges == nil {
				ranges = []byte("[]")
			}
			b.Queue(`INSERT INTO advisory_affected (advisory_id, ord, ecosystem, package, ranges, versions, symbols)
				SELECT $1, $3, $4, $5, $6, $7, $8
				WHERE EXISTS (SELECT 1 FROM advisories WHERE id = $1 AND modified = $2 AND imported_at = now())`,
				a.ID, a.Modified, i, af.Ecosystem, af.Package, ranges, nonNil(af.Versions), nonNil(af.Symbols))
		}
	}
	return tx.SendBatch(ctx, b).Close()
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
