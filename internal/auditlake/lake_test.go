package auditlake_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/iceberg-go"
	icebergio "github.com/apache/iceberg-go/io"
	_ "github.com/apache/iceberg-go/io/gocloud/s3" // the tests read tables as a reader would
	"github.com/apache/iceberg-go/table"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

var ctx = context.Background()

var acme = uuid.MustParse(fixture.EnterpriseAcme)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

func seeded(t *testing.T) *pgtest.DB {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	return d
}

func person(t *testing.T, su *pgxpool.Pool, event string) {
	t.Helper()
	alice, bob := uuid.MustParse(fixture.Alice), uuid.MustParse(fixture.Bob)
	if err := db.New(su).InsertAudit(ctx, db.InsertAuditParams{EnterpriseID: acme, At: fixture.Now, Event: event,
		Operation: "test", ActorID: &alice, ActorLogin: "alice", ActorKind: "user", Resource: "test:1",
		ApprovedBy: &bob, ApprovedByLogin: "bob", SourceIp: "192.0.2.7", UserAgent: "curl/8"}); err != nil {
		t.Fatal(err)
	}
}

type lake struct {
	d     *pgtest.DB
	seal  secrets.Sealer
	keys  *auditlog.Keys
	raw   *s3.Client
	props iceberg.Properties
	ware  string
}

// setup is an enterprise exporting to MinIO with static credentials.
func setup(t *testing.T) *lake {
	t.Helper()
	o, raw := miniotest.Start(t)
	return setupOn(t, o, raw)
}

// setupOn is setup on the MinIO o is.
func setupOn(t *testing.T, o blobstore.S3Options, raw *s3.Client) *lake {
	t.Helper()
	d := seeded(t)
	seal := secrets.RandomKey()
	l := &lake{d: d, seal: seal, keys: auditlog.NewKeys(auditlog.SealerWrapper(seal)), raw: raw,
		ware: "s3://" + miniotest.Bucket + "/lake/" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-")),
		props: iceberg.Properties{icebergio.S3Region: o.Region, icebergio.S3EndpointURL: o.Endpoint,
			icebergio.S3AccessKeyID: o.AccessKey, icebergio.S3SecretAccessKey: o.SecretKey,
			icebergio.S3ForceVirtualAddressing: "false"}}
	sealed, err := seal.Seal(ctx, o.SecretKey, secrets.AAD("audit_lakes", "secret", fixture.EnterpriseAcme))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Super.Exec(ctx, `INSERT INTO audit_lakes (enterprise_id, warehouse, region, endpoint, path_style, auth,
		access_key_id, secret, created_at, updated_at) VALUES ($1, $2, $3, $4, true, 'static', $5, $6, now(), now())`,
		fixture.EnterpriseAcme, l.ware, o.Region, o.Endpoint, o.AccessKey, sealed); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *lake) exporter(now time.Time) *auditlake.Exporter {
	return auditlake.New(l.d.App, auditlake.Options{Secrets: l.seal, Keys: l.keys, HTTP: http.DefaultClient, Now: func() time.Time { return now }})
}

func (l *lake) run(t *testing.T, now time.Time) []auditlake.Result {
	t.Helper()
	rs, err := l.exporter(now).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Err != nil {
			t.Fatalf("export: %v", r.Err)
		}
	}
	return rs
}

// table opens the table as a reader would: from its location, by the
// version hint, with iceberg-go's own reader.
func (l *lake) table(t *testing.T) *table.Table {
	t.Helper()
	loc := auditlake.Location(l.ware)
	f, err := icebergio.LoadFS(ctx, l.props, loc)
	if err != nil {
		t.Fatal(err)
	}
	hint, err := f.(icebergio.ReadFileIO).ReadFile(ctx, loc+"/metadata/version-hint.text")
	if err != nil {
		t.Fatal(err)
	}
	tbl, err := table.NewFromLocation(ctx, table.Identifier{"hagane", "audit_events"},
		fmt.Sprintf("%s/metadata/v%s.metadata.json", loc, strings.TrimSpace(string(hint))), icebergio.LoadFSFunc(l.props, loc), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tbl
}

type readRow struct {
	seq                                                int64
	event, actor, sourceIP, approvedBy, shredded, salt string
	actorNull                                          bool
	canonical, prev, hash                              string
}

func (l *lake) rows(t *testing.T) []readRow {
	t.Helper()
	at, err := l.table(t).Scan().ToArrowTable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer at.Release()
	var out []readRow
	tr := array.NewTableReader(at, 1024)
	defer tr.Release()
	for tr.Next() {
		rec := tr.RecordBatch()
		col := func(name string) int {
			idx := rec.Schema().FieldIndices(name)
			if len(idx) != 1 {
				t.Fatalf("no column %s", name)
			}
			return idx[0]
		}
		str := func(name string, i int) string { return rec.Column(col(name)).(*array.String).Value(i) }
		for i := range int(rec.NumRows()) {
			out = append(out, readRow{seq: rec.Column(col("seq")).(*array.Int64).Value(i), event: str("event", i),
				actor: str("actor", i), actorNull: rec.Column(col("actor")).IsNull(i), sourceIP: str("source_ip", i),
				approvedBy: str("approved_by", i), shredded: str("shredded", i), salt: str("actor_salt", i),
				canonical: str("canonical", i), prev: str("prev_hash", i), hash: str("hash", i)})
		}
	}
	return out
}

// duckdb reads the table with DuckDB's iceberg extension, a reader that
// isn't iceberg-go, when HAGANE_TEST_DUCKDB_PYTHON names a Python with the
// duckdb package (its iceberg and httpfs extensions installed). It
// returns the rows, and those of lake.* events that still name an actor.
func (l *lake) duckdb(t *testing.T) (rows, actors int) {
	t.Helper()
	py := os.Getenv("HAGANE_TEST_DUCKDB_PYTHON")
	if py == "" {
		t.Log("HAGANE_TEST_DUCKDB_PYTHON is unset: not read with DuckDB")
		return -1, -1
	}
	ep, err := url.Parse(l.props[icebergio.S3EndpointURL])
	if err != nil {
		t.Fatal(err)
	}
	script := `import duckdb, sys
c = duckdb.connect()
c.execute("LOAD iceberg; LOAD httpfs")
c.execute("CREATE SECRET (TYPE s3, KEY_ID ?, SECRET ?, ENDPOINT ?, URL_STYLE 'path', USE_SSL false, REGION 'us-east-1')".replace("?", "'%s'") % tuple(sys.argv[1:4]))
r = c.execute("SELECT count(*), count(*) FILTER (WHERE event LIKE 'lake.%%' AND actor IS NOT NULL) FROM iceberg_scan('%s')" % sys.argv[4]).fetchone()
print(r[0], r[1])
`
	out, err := exec.CommandContext(ctx, py, "-I", "-c", script, l.props[icebergio.S3AccessKeyID], l.props[icebergio.S3SecretAccessKey],
		ep.Host, auditlake.Location(l.ware)).CombinedOutput()
	if err != nil {
		t.Fatalf("duckdb: %v: %s", err, out)
	}
	if _, err := fmt.Sscan(string(out), &rows, &actors); err != nil {
		t.Fatalf("duckdb said %q", out)
	}
	return rows, actors
}

func count(t *testing.T, su *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE enterprise_id = $1`, acme).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// chained checks every row's hash is of its canonical text, as a verifier
// with only the table would.
func chained(t *testing.T, rows []readRow) {
	t.Helper()
	for _, r := range rows {
		prev, _ := hex.DecodeString(r.prev)
		sum := sha256.Sum256(append(prev, r.canonical...))
		if hex.EncodeToString(sum[:]) != r.hash {
			t.Fatalf("row %d: its hash isn't of its canonical text", r.seq)
		}
	}
}

func TestExport(t *testing.T) {
	t.Parallel()
	l := setup(t)
	for _, e := range []string{"lake.one", "lake.two"} {
		person(t, l.d.Super, e)
	}
	if _, err := l.keys.Seal(ctx, db.New(l.d.App), 100, fixture.Now); err != nil {
		t.Fatal(err)
	}
	now := fixture.Now.Add(time.Hour)
	if rs := l.run(t, now); len(rs) != 1 || rs[0].Records != count(t, l.d.Super) {
		t.Fatalf("first run %+v", rs)
	}
	rows := l.rows(t)
	if len(rows) != count(t, l.d.Super) {
		t.Fatalf("%d rows, %d records", len(rows), count(t, l.d.Super))
	}
	chained(t, rows)
	for _, r := range rows {
		if strings.HasPrefix(r.event, "lake.") && (r.actor != "alice" || r.sourceIP != "192.0.2.7" || r.approvedBy != "bob" || r.salt == "") {
			t.Fatalf("row %+v", r)
		}
	}

	// Not due again until the interval passes; then nothing new to write.
	if rs := l.run(t, now.Add(time.Minute)); len(rs) != 0 {
		t.Fatalf("ran early: %+v", rs)
	}
	snaps := len(l.table(t).Metadata().Snapshots())
	if rs := l.run(t, now.Add(10*time.Minute)); len(rs) != 1 || rs[0].Records != 0 {
		t.Fatalf("idle run %+v", rs)
	}
	if got := len(l.table(t).Metadata().Snapshots()); got != snaps {
		t.Fatalf("an idle run made a snapshot: %d, was %d", got, snaps)
	}

	// Two replicas at once write each record once.
	for i := range 3 {
		person(t, l.d.Super, fmt.Sprintf("lake.more%d", i))
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := l.exporter(now.Add(20 * time.Minute)).Run(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	l.run(t, now.Add(30*time.Minute))
	rows = l.rows(t)
	seen := map[int64]bool{}
	for _, r := range rows {
		if seen[r.seq] {
			t.Fatalf("record %d twice", r.seq)
		}
		seen[r.seq] = true
	}
	if len(rows) != count(t, l.d.Super) {
		t.Fatalf("%d rows, %d records", len(rows), count(t, l.d.Super))
	}
	var through int64
	var loc string
	if err := l.d.Super.QueryRow(ctx, `SELECT through_seq, metadata_location FROM audit_lakes`).Scan(&through, &loc); err != nil {
		t.Fatal(err)
	}
	if through != int64(count(t, l.d.Super)) || !strings.HasSuffix(loc, ".metadata.json") {
		t.Fatalf("through %d at %s", through, loc)
	}
	sum := l.table(t).CurrentSnapshot().Summary.Properties
	if sum["hagane.through-seq"] != fmt.Sprint(through) {
		t.Fatalf("snapshot summary %v", sum)
	}
	if n, actors := l.duckdb(t); n >= 0 && (n != count(t, l.d.Super) || actors != 5) {
		t.Fatalf("DuckDB read %d rows, %d with actors", n, actors)
	}
}

// TestExportShred: a shred rewrites the person's rows, and the files that
// held them are gone.
func TestExportShred(t *testing.T) {
	t.Parallel()
	l := setup(t)
	person(t, l.d.Super, "lake.one")
	if _, err := l.keys.Seal(ctx, db.New(l.d.App), 100, fixture.Now); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.unsealed")
	now := fixture.Now.Add(time.Hour)
	l.run(t, now)
	person(t, l.d.Super, "lake.two")
	l.run(t, now.Add(10*time.Minute))
	if n := len(l.table(t).Metadata().Snapshots()); n < 2 {
		t.Fatalf("%d snapshots", n)
	}

	var status string
	if err := l.d.App.QueryRow(ctx, `SELECT status FROM hagane_audit_shred($1, $2, 'erasure', '', 'ops', '', '', now())`,
		acme, fixture.Alice).Scan(&status); err != nil || status != "shredded" {
		t.Fatalf("shred %q %v", status, err)
	}
	if rs := l.run(t, now.Add(11*time.Minute)); len(rs) != 1 || rs[0].Rewritten != 1 || rs[0].Records != 1 {
		t.Fatalf("run after the shred %+v", rs)
	}
	rows := l.rows(t)
	if len(rows) != count(t, l.d.Super) {
		t.Fatalf("%d rows, %d records", len(rows), count(t, l.d.Super))
	}
	chained(t, rows)
	for _, r := range rows {
		if strings.HasPrefix(r.event, "lake.") && (!r.actorNull || r.sourceIP != "" || r.salt != "" || r.shredded != "actor" ||
			r.approvedBy != "bob") {
			t.Fatalf("after the shred %+v", r)
		}
	}
	tbl := l.table(t)
	if n := len(tbl.Metadata().Snapshots()); n != 2 {
		t.Fatalf("%d snapshots after the shred: the rewrite and the last append", n)
	}
	// Every data file left is one the table still reads.
	tasks, err := tbl.Scan().PlanFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]bool{}
	for _, task := range tasks {
		live[task.File.FilePath()] = true
	}
	u, _ := url.Parse(auditlake.Location(l.ware))
	out, err := l.raw.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(u.Host),
		Prefix: aws.String(strings.TrimPrefix(u.Path, "/") + "/data/")})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range out.Contents {
		if p := "s3://" + u.Host + "/" + *o.Key; !live[p] {
			t.Fatalf("%s is left in the bucket, and nothing reads it", p)
		}
	}
	if len(out.Contents) != len(live) {
		t.Fatalf("%d files in the bucket, %d read", len(out.Contents), len(live))
	}
	if n, actors := l.duckdb(t); n >= 0 && (n != count(t, l.d.Super) || actors != 0) {
		t.Fatalf("DuckDB read %d rows, %d with actors after the shred", n, actors)
	}
}

type signer struct{}

func (signer) Sign(_ context.Context, tk issuer.Token) (string, time.Time, error) {
	return "token-for:" + tk.Subject + ":" + tk.Audience, time.Now().Add(tk.TTL), nil
}

// TestExportWebIdentity: the token Hagane signs is exchanged at STS for the
// credentials that write the table.
func TestExportWebIdentity(t *testing.T) {
	t.Parallel()
	l := setup(t)
	var got url.Values
	var mu sync.Mutex
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, _ = url.ParseQuery(string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
<AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>%s</AccessKeyId><SecretAccessKey>%s</SecretAccessKey>
<SessionToken></SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`, l.props[icebergio.S3AccessKeyID], l.props[icebergio.S3SecretAccessKey])
	}))
	t.Cleanup(sts.Close)
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET auth = 'web_identity', access_key_id = '', secret = '',
		role_arn = 'arn:aws:iam::123456789012:role/hagane-audit', sts_endpoint = $1`, sts.URL); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.one")
	x := auditlake.New(l.d.App, auditlake.Options{Secrets: l.seal, Keys: l.keys, Tokens: signer{}, HTTP: http.DefaultClient,
		Now: func() time.Time { return fixture.Now.Add(time.Hour) }})
	rs, err := x.Run(ctx)
	if err != nil || len(rs) != 1 || rs[0].Err != nil || rs[0].Records == 0 {
		t.Fatalf("run %+v %v", rs, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got.Get("Action") != "AssumeRoleWithWebIdentity" || got.Get("RoleArn") != "arn:aws:iam::123456789012:role/hagane-audit" ||
		got.Get("WebIdentityToken") != "token-for:enterprise:acme:audit-lake:sts.amazonaws.com" {
		t.Fatalf("STS was asked %v", got)
	}
	if n := len(l.rows(t)); n != count(t, l.d.Super) {
		t.Fatalf("%d rows", n)
	}
}
