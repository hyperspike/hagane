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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/apache/iceberg-go"
	icebergio "github.com/apache/iceberg-go/io"
	_ "github.com/apache/iceberg-go/io/gocloud/s3" // s3:// for the table's files
	"github.com/apache/iceberg-go/table"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Table is the table's name under the warehouse.
const Table = "audit_events"

// Subject is the sub of the tokens Hagane signs for an enterprise's
// web-identity export: what the customer's trust policy pins.
func Subject(slug string) string { return "enterprise:" + slug + ":audit-lake" }

// Location is the table's location under warehouse.
func Location(warehouse string) string { return strings.TrimSuffix(warehouse, "/") + "/" + Table }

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
	// HTTP is for STS; http.DefaultClient if nil.
	HTTP *http.Client
	// Batch is the most records one snapshot carries (default 10,000).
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
		opt.HTTP = http.DefaultClient
	}
	return &Exporter{pool: pool, opt: opt}
}

// Result is what one enterprise's run did.
type Result struct {
	Enterprise uuid.UUID
	Records    int
	Rewritten  int
	Err        error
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
		r.Records, r.Rewritten, r.Err = x.export(ctx, d)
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

func (x *Exporter) export(ctx context.Context, d db.AuditLakesDueRow) (records, rewritten int, err error) {
	conn, err := x.pool.Acquire(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Release()
	key := "hagane_audit_lake:" + d.EnterpriseID.String()
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&ok); err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, nil // another replica has it
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
	}()
	q := db.New(conn)

	props, err := x.props(ctx, d)
	if err != nil {
		return 0, 0, err
	}
	c := &catalog{q: q, d: d, props: props, now: x.opt.Now}
	tbl, err := c.open(ctx)
	if err != nil {
		return 0, 0, err
	}

	rws, err := q.AuditLakeRewrites(ctx, db.AuditLakeRewritesParams{EnterpriseID: d.EnterpriseID, Generation: d.Generation})
	if err != nil {
		return 0, 0, err
	}
	for _, w := range rws {
		if tbl, err = rewrite(ctx, tbl, w.SubjectID, w.ShredID); err != nil {
			return records, rewritten, fmt.Errorf("rewrite for shred %s: %w", w.ShredID, err)
		}
		if err := q.AuditLakeRewritten(ctx, db.AuditLakeRewrittenParams{EnterpriseID: d.EnterpriseID, ShredID: w.ShredID,
			At: x.opt.Now().UTC()}); err != nil {
			return records, rewritten, err
		}
		rewritten++
	}

	through := c.through
	for range 10 { // catch up, a snapshot per batch, but not forever
		batch, err := q.AuditLakeBatch(ctx, db.AuditLakeBatchParams{EnterpriseID: d.EnterpriseID, AfterSeq: through,
			Lim: int32(x.opt.Batch)})
		if err != nil {
			return records, rewritten, err
		}
		if len(batch) == 0 {
			break
		}
		rs, err := x.rows(ctx, q, d, batch)
		if err != nil {
			return records, rewritten, err
		}
		sc, err := arrowSchema(tbl)
		if err != nil {
			return records, rewritten, err
		}
		rec, err := record(sc, rs)
		if err != nil {
			return records, rewritten, err
		}
		last := batch[len(batch)-1]
		tx := tbl.NewTransaction()
		rdr, err := readerOf(rec)
		if err != nil {
			return records, rewritten, err
		}
		err = tx.Append(ctx, rdr, iceberg.Properties{"hagane.through-seq": strconv.FormatInt(last.Seq, 10),
			"hagane.hash": hex.EncodeToString(last.Hash)})
		rdr.Release()
		rec.Release()
		if err != nil {
			return records, rewritten, err
		}
		c.next = last.Seq
		if tbl, err = tx.Commit(ctx); err != nil {
			return records, rewritten, err
		}
		through = last.Seq
		records += len(batch)
		if len(batch) < x.opt.Batch {
			break
		}
	}
	if records == 0 {
		return 0, rewritten, q.AuditLakeResult(ctx, db.AuditLakeResultParams{EnterpriseID: d.EnterpriseID,
			Generation: d.Generation, Err: "", At: x.opt.Now().UTC()})
	}
	return records, rewritten, nil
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

// props are the table's IO settings: where, and with which credentials.
func (x *Exporter) props(ctx context.Context, d db.AuditLakesDueRow) (iceberg.Properties, error) {
	p := iceberg.Properties{icebergio.S3Region: d.Region,
		icebergio.S3ForceVirtualAddressing: strconv.FormatBool(!d.PathStyle)}
	if d.Endpoint != "" {
		p[icebergio.S3EndpointURL] = d.Endpoint
	}
	switch d.Auth {
	case "static":
		secret, err := x.opt.Secrets.Open(ctx, d.Secret, secrets.AAD("audit_lakes", "secret", d.EnterpriseID.String()))
		if err != nil {
			return nil, fmt.Errorf("the secret access key doesn't open: %w", err)
		}
		p[icebergio.S3AccessKeyID], p[icebergio.S3SecretAccessKey] = d.AccessKeyID, secret
	case "web_identity":
		creds, err := x.assume(ctx, d)
		if err != nil {
			return nil, err
		}
		p[icebergio.S3AccessKeyID], p[icebergio.S3SecretAccessKey] = creds.AccessKeyID, creds.SecretAccessKey
		p[icebergio.S3SessionToken] = creds.SessionToken
	default:
		return nil, fmt.Errorf("unknown auth %q", d.Auth)
	}
	return p, nil
}

// Token signs the web-identity token for enterprise slug.
func Token(ctx context.Context, s Signer, slug, audience string) (string, error) {
	tok, _, err := s.Sign(ctx, issuer.Token{Subject: Subject(slug), Audience: audience, TTL: 15 * time.Minute,
		Claims: map[string]any{"enterprise": slug, "purpose": "audit-lake"}})
	return tok, err
}

// assume exchanges a token Hagane signs for d's role's credentials.
func (x *Exporter) assume(ctx context.Context, d db.AuditLakesDueRow) (aws.Credentials, error) {
	if x.opt.Tokens == nil {
		return aws.Credentials{}, errors.New("web identity needs Hagane's Actions OIDC issuer, and this server has none")
	}
	tok, err := Token(ctx, x.opt.Tokens, d.Slug, d.Audience)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("sign the web-identity token: %w", err)
	}
	o := sts.Options{Region: d.Region, HTTPClient: x.opt.HTTP}
	if d.StsEndpoint != "" {
		o.BaseEndpoint = aws.String(d.StsEndpoint)
	}
	out, err := sts.New(o).AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn: aws.String(d.RoleArn), RoleSessionName: aws.String("hagane-audit-lake-" + d.Slug),
		WebIdentityToken: aws.String(tok), DurationSeconds: aws.Int32(3600)})
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("AssumeRoleWithWebIdentity: %w", err)
	}
	c := out.Credentials
	if c == nil || c.AccessKeyId == nil || c.SecretAccessKey == nil || c.SessionToken == nil {
		return aws.Credentials{}, errors.New("AssumeRoleWithWebIdentity gave no credentials")
	}
	return aws.Credentials{AccessKeyID: *c.AccessKeyId, SecretAccessKey: *c.SecretAccessKey, SessionToken: *c.SessionToken}, nil
}

// rewrite takes subject's personal data out of every row and expires the
// snapshots that still hold it, deleting their files.
func rewrite(ctx context.Context, tbl *table.Table, subject, shred uuid.UUID) (*table.Table, error) {
	s := subject.String()
	filter := iceberg.NewOr(iceberg.EqualTo(iceberg.Reference("actor_subject"), s),
		iceberg.EqualTo(iceberg.Reference("on_behalf_subject"), s), iceberg.EqualTo(iceberg.Reference("approver_subject"), s))
	at, err := tbl.Scan(table.WithRowFilter(filter)).ToArrowTable(ctx)
	if err != nil {
		return nil, err
	}
	rs, err := fromTable(at)
	at.Release()
	if err != nil {
		return nil, err
	}
	if len(rs) > 0 {
		for i := range rs {
			rs[i].forget(s)
		}
		sc, err := arrowSchema(tbl)
		if err != nil {
			return nil, err
		}
		rec, err := record(sc, rs)
		if err != nil {
			return nil, err
		}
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
	// Every snapshot before this one may hold the person: expire them, and
	// with them the files only they reference.
	tx := tbl.NewTransaction()
	if err := tx.ExpireSnapshots(table.WithOlderThan(0), table.WithRetainLast(1)); err != nil {
		return nil, err
	}
	return tx.Commit(ctx)
}
