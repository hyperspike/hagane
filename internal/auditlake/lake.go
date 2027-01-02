// Package auditlake writes each enterprise's audit log to an Apache
// Iceberg table in the enterprise's own bucket (00521;
// docs/design/audit-iceberg-and-shred.md, part 2), with apache/iceberg-go,
// so a warehouse or SIEM (Snowflake, Athena, Spark, Trino, DuckDB) reads
// it in place.
//
// Hagane's database is the table's catalog: audit_lakes holds the current
// metadata file, and each commit moves it by compare-and-set
// (hagane_audit_lake_commit), with how far the table has got. Metadata is
// written as metadata/vN.metadata.json beside metadata/version-hint.text,
// the Hadoop layout, so a reader given the table's location finds it.
// One run per enterprise at a time (a session advisory lock): a crash
// between writing files and moving the pointer leaves files nothing
// references, and the next run writes the batch again.
package auditlake

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/iceberg-go"
	icebergio "github.com/apache/iceberg-go/io"
	"github.com/apache/iceberg-go/table"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Table is the table's name under the warehouse.
const Table = "audit_events"

// Subject is the sub of the tokens Hagane signs for an enterprise's
// web-identity export: what the customer's trust policy pins.
func Subject(slug string) string { return "enterprise:" + slug + ":audit-lake" }

// Location is the table's location under warehouse.
func Location(warehouse string) string { return strings.TrimSuffix(warehouse, "/") + "/" + Table }

// TableLocation is table name's location under warehouse.
func TableLocation(warehouse, name string) string {
	return strings.TrimSuffix(warehouse, "/") + "/" + name
}

// Signer signs the web-identity tokens: the Actions OIDC issuer.
type Signer interface {
	Sign(ctx context.Context, t issuer.Token) (string, time.Time, error)
}

// Options configure an Exporter.
type Options struct {
	// Secrets opens static credentials' secrets.
	Secrets secrets.Sealer
	// Keys reveals sealed records' people; nil exports them as stored.
	Keys *auditlog.Keys
	// Tokens signs web-identity tokens; nil refuses web_identity.
	Tokens Signer
	// Signals is the signals database, for the signals table; nil leaves
	// that table empty.
	Signals *signals.Store
	// Hosted is Hagane's own bucket, for hosted tables.
	Hosted HostedOptions
	// HTTP reaches the warehouses, their token exchanges and catalogs. It
	// must not reach private addresses but those the operator allows
	// (internal/egress); egress.Client(false, HTTPTimeout) if nil.
	HTTP *http.Client
	// Batch is the most rows one snapshot carries (default 10,000).
	Batch int
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Exporter runs the enterprises' exports, as the worker (no principal).
type Exporter struct {
	pool *pgxpool.Pool
	opt  Options
}

// New returns an exporter on pool, connected as hagane_app.
func New(pool *pgxpool.Pool, opt Options) *Exporter {
	if opt.Secrets == nil {
		opt.Secrets = secrets.None{}
	}
	if opt.Batch <= 0 {
		opt.Batch = 10000
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.HTTP == nil {
		opt.HTTP = egress.Client(false, HTTPTimeout)
	}
	return &Exporter{pool: pool, opt: opt}
}

// Result is what one enterprise's run did.
type Result struct {
	Enterprise uuid.UUID
	Records    int // audit records
	Signals    int
	Findings   int
	Rewritten  int // shreds
	// Catalog is why the customer's catalog isn't at Hagane's pointer;
	// empty when it is, or there is none.
	Catalog string
	Err     error
}

// Run exports every enterprise that is due, and returns what each did.
func (x *Exporter) Run(ctx context.Context) ([]Result, error) {
	due, err := db.New(x.pool).AuditLakesDue(ctx, x.opt.Now().UTC())
	if err != nil {
		return nil, err
	}
	var out []Result
	for _, d := range due {
		r := Result{Enterprise: d.EnterpriseID}
		r.Err = x.export(ctx, d, &r)
		if r.Err != nil {
			slog.Warn("audit lake: export failed", "enterprise", d.Slug, "err", r.Err)
			if err := db.New(x.pool).AuditLakeResult(ctx, db.AuditLakeResultParams{EnterpriseID: d.EnterpriseID,
				Generation: d.Generation, Err: r.Err.Error(), At: x.opt.Now().UTC()}); err != nil {
				return out, err
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// run is one enterprise's export.
type run struct {
	x        *Exporter
	q        *db.Queries
	d        db.AuditLakesDueRow
	st       *Storage
	fio      icebergio.IO
	mirror   Mirror
	shredded map[string]bool // subjects whose trail was shredded
}

func (x *Exporter) export(ctx context.Context, d db.AuditLakesDueRow, res *Result) error {
	conn, err := x.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	key := "hagane_audit_lake:" + d.EnterpriseID.String()
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return nil // another replica has it
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
	}()
	// d was read before the lock, and another replica may have run since:
	// read it again. With the old pointer this run would write the version
	// that replica committed, over it, then fail its commit and remove the
	// file, leaving the pointer at nothing. Gone from the due list, the
	// other replica has just done this run.
	due, err := db.New(conn).AuditLakesDue(ctx, x.opt.Now().UTC())
	if err != nil {
		return err
	}
	i := slices.IndexFunc(due, func(f db.AuditLakesDueRow) bool { return f.EnterpriseID == d.EnterpriseID })
	if i < 0 {
		return nil
	}
	d = due[i]
	r := &run{x: x, q: db.New(conn), d: d, shredded: map[string]bool{}}
	if r.st, err = x.open(ctx, d); err != nil {
		return err
	}
	defer func() { _ = r.st.Close() }()
	r.fio = r.st.IO(ctx)
	subs, err := r.q.AuditShreddedSubjects(ctx, d.EnterpriseID)
	if err != nil {
		return err
	}
	for _, s := range subs {
		r.shredded[s.String()] = true
	}
	catErr := ""
	if d.Catalog != "" {
		if r.mirror, err = x.mirrorFor(ctx, d, r.st); err != nil {
			catErr = err.Error()
		}
	}

	// audit_events: the chain, and what retention waits for.
	at, err := r.openAudit(ctx)
	if err != nil {
		return err
	}
	// The other tables, as the export names them.
	others := map[string]*other{}
	for _, name := range d.Tables {
		o, err := r.openOther(ctx, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		others[name] = o
	}

	if r.mirror != nil {
		cats := []*catalog{at.cat}
		for _, name := range d.Tables {
			cats = append(cats, others[name].cat)
		}
		if err := r.whereMirror(ctx, cats); err != nil {
			catErr = err.Error()
		}
	}

	rws, err := r.q.AuditLakeRewrites(ctx, db.AuditLakeRewritesParams{EnterpriseID: d.EnterpriseID, Generation: d.Generation})
	if err != nil {
		return err
	}
	for _, w := range rws {
		if at.tbl, err = rewriteAudit(ctx, at.tbl, w.SubjectID, w.ShredID); err != nil {
			return fmt.Errorf("rewrite for shred %s: %w", w.ShredID, err)
		}
		for _, name := range d.Tables {
			o := others[name]
			if o.tbl, err = o.rewrite(ctx, o.tbl, w.SubjectID, w.ShredID); err != nil {
				return fmt.Errorf("rewrite %s for shred %s: %w", name, w.ShredID, err)
			}
		}
		r.shredded[w.SubjectID.String()] = true
		if err := r.q.AuditLakeRewritten(ctx, db.AuditLakeRewrittenParams{EnterpriseID: d.EnterpriseID, ShredID: w.ShredID,
			At: x.opt.Now().UTC()}); err != nil {
			return err
		}
		res.Rewritten++
	}

	if res.Records, err = r.appendAudit(ctx, at); err != nil {
		return err
	}
	for _, name := range d.Tables {
		o := others[name]
		n, err := o.append(ctx, r, o)
		switch name {
		case SignalsTable:
			res.Signals = n
		case FindingsTable:
			res.Findings = n
		}
		if err != nil {
			_ = r.q.AuditLakeTableResult(ctx, db.AuditLakeTableResultParams{EnterpriseID: d.EnterpriseID,
				Generation: d.Generation, Name: name, Err: err.Error()})
			return fmt.Errorf("%s: %w", name, err)
		}
		if o.gap != "" {
			if err := r.q.AuditLakeTableResult(ctx, db.AuditLakeTableResultParams{EnterpriseID: d.EnterpriseID,
				Generation: d.Generation, Name: name, Err: o.gap}); err != nil {
				return err
			}
		}
	}

	// The customer's catalog: where Hagane is, for every table.
	if r.mirror != nil {
		cats := []*catalog{at.cat}
		for _, name := range d.Tables {
			cats = append(cats, others[name].cat)
		}
		catErr = r.syncMirror(ctx, cats)
	}
	if d.Catalog != "" {
		res.Catalog = catErr
		synced := d.CatalogSynced
		if at.cat.inSync() {
			synced = at.cat.current
		}
		if err := r.q.AuditLakeCatalogResult(ctx, db.AuditLakeCatalogResultParams{EnterpriseID: d.EnterpriseID,
			Generation: d.Generation, Synced: synced, Err: catErr}); err != nil {
			return err
		}
	}
	if res.Records == 0 {
		return r.q.AuditLakeResult(ctx, db.AuditLakeResultParams{EnterpriseID: d.EnterpriseID,
			Generation: d.Generation, Err: "", At: x.opt.Now().UTC()})
	}
	return nil
}

// props are a new table's properties.
func (r *run) props() iceberg.Properties {
	return iceberg.Properties{table.PropertyFormatVersion: "2", table.ParquetCompressionKey: "zstd",
		"hagane.enterprise": r.d.Slug}
}

func (r *run) catalog(name string) *catalog {
	return &catalog{name: name, loc: TableLocation(r.d.Warehouse, name), fio: r.fio, props: r.props(), mirror: r.mirror}
}

// auditTable is audit_events in a run.
type auditTable struct {
	cat           *catalog
	tbl           *table.Table
	through, next int64
}

func (r *run) openAudit(ctx context.Context) (*auditTable, error) {
	a := &auditTable{cat: r.catalog(Table), through: r.d.ThroughSeq}
	a.cat.props["hagane.chain"] = "sha256(prev_hash || canonical)"
	a.cat.commit = func(ctx context.Context, old, new string) (bool, error) {
		through := max(a.next, a.through)
		ok, err := r.q.AuditLakeCommit(ctx, db.AuditLakeCommitParams{EnterpriseID: r.d.EnterpriseID, Generation: r.d.Generation,
			Old: old, New: new, Through: through, At: r.x.opt.Now().UTC()})
		if ok {
			a.through, a.next = through, 0
		}
		return ok, err
	}
	sc := Schema()
	spec, err := Spec(sc)
	if err != nil {
		return nil, err
	}
	if a.tbl, err = a.cat.open(ctx, r.d.MetadataLocation, sc, spec); err != nil {
		return nil, err
	}
	// The snapshot says how far it got, with the pointer: they move
	// together, so they agree.
	if s := a.tbl.CurrentSnapshot(); s != nil && s.Summary != nil {
		if v, ok := s.Summary.Properties["hagane.through-seq"]; ok {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > a.through {
				return nil, fmt.Errorf("the table is through %d, Hagane's record of it %d", n, a.through)
			}
		}
	}
	return a, nil
}

func (r *run) appendAudit(ctx context.Context, a *auditTable) (records int, err error) {
	for range 10 { // catch up, a snapshot per batch, but not forever
		batch, err := r.q.AuditLakeBatch(ctx, db.AuditLakeBatchParams{EnterpriseID: r.d.EnterpriseID, AfterSeq: a.through,
			Lim: int32(r.x.opt.Batch)}) // #nosec G115 -- Batch is set in code (default 10,000), never from a request
		if err != nil {
			return records, err
		}
		if len(batch) == 0 {
			break
		}
		rs, err := r.x.rows(ctx, r.q, r.d, batch)
		if err != nil {
			return records, err
		}
		sc, err := arrowSchema(a.tbl)
		if err != nil {
			return records, err
		}
		rec, err := record(sc, rs)
		if err != nil {
			return records, err
		}
		last := batch[len(batch)-1]
		if a.tbl, err = appendRecord(ctx, a.tbl, rec, iceberg.Properties{"hagane.through-seq": strconv.FormatInt(last.Seq, 10),
			"hagane.hash": hex.EncodeToString(last.Hash)}, func() { a.next = last.Seq }); err != nil {
			return records, err
		}
		records += len(batch)
		if len(batch) < r.x.opt.Batch {
			break
		}
	}
	return records, nil
}

// appendRecord appends rec as one snapshot with summary props; ready
// readies what the commit moves with the pointer.
func appendRecord(ctx context.Context, tbl *table.Table, rec arrow.RecordBatch, props iceberg.Properties, ready func()) (*table.Table, error) {
	defer rec.Release()
	tx := tbl.NewTransaction()
	rdr, err := readerOf(rec)
	if err != nil {
		return tbl, err
	}
	err = tx.Append(ctx, rdr, props)
	rdr.Release()
	if err != nil {
		return tbl, err
	}
	ready()
	return tx.Commit(ctx)
}

// rows are batch's records as the table holds them, their people revealed.
func (x *Exporter) rows(ctx context.Context, q *db.Queries, d db.AuditLakesDueRow, batch []db.AuditLakeBatchRow) ([]row, error) {
	recs := make([]auditlog.Row, len(batch))
	for i, b := range batch {
		recs[i] = auditlog.Row{Seq: b.Seq, ActorLogin: b.ActorLogin, OnBehalfLogin: b.OnBehalfLogin,
			ApprovedByLogin: b.ApprovedByLogin, SourceIp: b.SourceIp, UserAgent: b.UserAgent, PiiVersion: b.PiiVersion,
			PiiShredded: b.PiiShredded, PiiSalts: b.PiiSalts, PiiCommits: b.PiiCommits}
	}
	rv, err := auditlog.RevealOr(ctx, x.opt.Keys, q, d.EnterpriseID, recs)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(batch))
	for i, b := range batch {
		r, v := recs[i], rv[i]
		out[i] = row{Seq: b.Seq, At: b.At, EnterpriseID: d.EnterpriseID.String(), Enterprise: d.Slug, OrgID: idString(b.OrgID),
			Org: b.OrgLogin, Event: b.Event, Operation: b.Operation, Resource: b.Resource, Run: b.Run, Detail: string(b.Detail),
			ActorID: idString(b.ActorID), ActorKind: b.ActorKind, OnBehalfOf: idString(b.OnBehalfOf),
			CredentialID: idString(b.CredentialID), ApprovalID: idString(b.ApprovalID), ApprovedByID: idString(b.ApprovedBy),
			PIIVersion: int32(b.PiiVersion), Canonical: b.Canonical, PrevHash: hex.EncodeToString(b.PrevHash),
			Hash: hex.EncodeToString(b.Hash), Shredded: strings.Join(v.Shredded, ",")}
		people := [3][]**string{{&out[i].Actor, &out[i].SourceIP, &out[i].UserAgent}, {&out[i].OnBehalf}, {&out[i].ApprovedBy}}
		vals := [3][]string{{r.ActorLogin, r.SourceIp, r.UserAgent}, {r.OnBehalfLogin}, {r.ApprovedByLogin}}
		for j := range 3 {
			if j < len(b.PiiSubjects) {
				out[i].Subjects[j] = idString(b.PiiSubjects[j])
			}
			if v.Salts[j] != nil {
				salt := hex.EncodeToString(v.Salts[j])
				out[i].Salts[j] = &salt
			}
			if r.PiiShredded&(1<<j) != 0 {
				continue
			}
			for k, p := range people[j] {
				*p = &vals[j][k]
			}
		}
	}
	return out, nil
}

func idString(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// Token signs the web-identity token for enterprise slug.
func Token(ctx context.Context, s Signer, slug, audience string) (string, error) {
	tok, _, err := s.Sign(ctx, issuer.Token{Subject: Subject(slug), Audience: audience, TTL: 15 * time.Minute,
		Claims: map[string]any{"enterprise": slug, "purpose": "audit-lake"}})
	return tok, err
}

// rewriteAudit takes subject's personal data out of every row of
// audit_events and expires the snapshots that still hold it.
func rewriteAudit(ctx context.Context, tbl *table.Table, subject, shred uuid.UUID) (*table.Table, error) {
	s := subject.String()
	filter := iceberg.NewOr(iceberg.EqualTo(iceberg.Reference("actor_subject"), s),
		iceberg.EqualTo(iceberg.Reference("on_behalf_subject"), s), iceberg.EqualTo(iceberg.Reference("approver_subject"), s))
	return rewriteWith(ctx, tbl, filter, shred, func(at arrow.Table, sc *arrow.Schema) (arrow.RecordBatch, int, error) {
		rs, err := fromTable(at)
		if err != nil || len(rs) == 0 {
			return nil, 0, err
		}
		for i := range rs {
			rs[i].forget(s)
		}
		rec, err := record(sc, rs)
		return rec, len(rs), err
	})
}

// rewriteWith overwrites the rows filter picks with what redo makes of
// them, then expires every earlier snapshot, which may hold the person,
// and with them the files only they reference.
func rewriteWith(ctx context.Context, tbl *table.Table, filter iceberg.BooleanExpression, shred uuid.UUID,
	redo func(at arrow.Table, sc *arrow.Schema) (arrow.RecordBatch, int, error)) (*table.Table, error) {
	at, err := tbl.Scan(table.WithRowFilter(filter)).ToArrowTable(ctx)
	if err != nil {
		return nil, err
	}
	sc, err := arrowSchema(tbl)
	if err != nil {
		at.Release()
		return nil, err
	}
	rec, n, err := redo(at, sc)
	at.Release()
	if err != nil {
		return nil, err
	}
	if n > 0 {
		rdr, err := readerOf(rec)
		if err != nil {
			rec.Release()
			return nil, err
		}
		tx := tbl.NewTransaction()
		err = tx.Overwrite(ctx, rdr, iceberg.Properties{"hagane.shred": shred.String()}, table.WithOverwriteFilter(filter))
		rdr.Release()
		rec.Release()
		if err != nil {
			return nil, err
		}
		if tbl, err = tx.Commit(ctx); err != nil {
			return nil, err
		}
	}
	tx := tbl.NewTransaction()
	if err := tx.ExpireSnapshots(table.WithOlderThan(0), table.WithRetainLast(1)); err != nil {
		return nil, err
	}
	return tx.Commit(ctx)
}
