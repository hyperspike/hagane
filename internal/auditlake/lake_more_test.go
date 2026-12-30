package auditlake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	icebergio "github.com/apache/iceberg-go/io"
	"github.com/apache/iceberg-go/table"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/signals/signalstest"
)

// tableAt opens table name as a reader would.
func (l *lake) tableAt(t *testing.T, name string) *table.Table {
	t.Helper()
	loc := auditlake.TableLocation(l.ware, name)
	f, err := icebergio.LoadFS(ctx, l.props, loc)
	if err != nil {
		t.Fatal(err)
	}
	hint, err := f.(icebergio.ReadFileIO).ReadFile(ctx, loc+"/metadata/version-hint.text")
	if err != nil {
		t.Fatal(err)
	}
	tbl, err := table.NewFromLocation(ctx, table.Identifier{"hagane", name},
		fmt.Sprintf("%s/metadata/v%s.metadata.json", loc, strings.TrimSpace(string(hint))), icebergio.LoadFSFunc(l.props, loc), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tbl
}

// strRows is each row of table name, its string and boolean columns by
// name; a null is "<nil>".
func (l *lake) strRows(t *testing.T, name string) []map[string]string {
	t.Helper()
	at, err := l.tableAt(t, name).Scan().ToArrowTable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer at.Release()
	var out []map[string]string
	tr := array.NewTableReader(at, 1024)
	defer tr.Release()
	for tr.Next() {
		rec := tr.RecordBatch()
		for i := range int(rec.NumRows()) {
			m := map[string]string{}
			for k, f := range rec.Schema().Fields() {
				c := rec.Column(k)
				switch {
				case c.IsNull(i):
					m[f.Name] = "<nil>"
				case f.Type.ID() == arrow.STRING:
					m[f.Name] = c.(*array.String).Value(i)
				default:
					m[f.Name] = c.ValueStr(i)
				}
			}
			out = append(out, m)
		}
	}
	return out
}

func (l *lake) exporterWith(now time.Time, opt auditlake.Options) *auditlake.Exporter {
	opt.Secrets, opt.Keys, opt.HTTP, opt.Now = l.seal, l.keys, http.DefaultClient, func() time.Time { return now }
	return auditlake.New(l.d.App, opt)
}

func runWith(t *testing.T, x *auditlake.Exporter) []auditlake.Result {
	t.Helper()
	rs, err := x.Run(ctx)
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

func shred(t *testing.T, l *lake, who string) {
	t.Helper()
	var status string
	if err := l.d.App.QueryRow(ctx, `SELECT status FROM hagane_audit_shred($1, $2, 'erasure', '', 'ops', '', '', now())`,
		acme, who).Scan(&status); err != nil || status != "shredded" {
		t.Fatalf("shred %q %v", status, err)
	}
}

// TestExportSignalsFindings: the signals and findings tables, each with
// its cursor; a shred rewrites the person's rows in both, and the person's
// signals exported after it go out blank.
func TestExportSignalsFindings(t *testing.T) {
	t.Parallel()
	l := setup(t)
	st, _ := signalstest.New(t)
	alice, bob := uuid.MustParse(fixture.Alice), uuid.MustParse(fixture.Bob)
	now := time.Now().UTC()
	if err := st.Insert(ctx, []signals.Signal{
		{At: now, EnterpriseID: acme, Class: signals.GitAccess, PrincipalID: &alice, PrincipalKind: "user", SourceIP: "192.0.2.7",
			UserAgent: "git/2.50", Country: "NL", City: "Amsterdam", Outcome: signals.Allowed, Detail: map[string]any{"service": "upload-pack"}},
		{At: now, EnterpriseID: acme, Class: signals.LFSDownload, PrincipalID: &bob, PrincipalKind: "user", SourceIP: "198.51.100.9",
			Outcome: signals.Allowed},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Super.Exec(ctx, `INSERT INTO security_findings (enterprise_id, rule_id, severity, group_key, mode, principal_id,
		source_ip, first_at, last_at, evidence, raised_at) VALUES ($1, 'mass_clone', 'high', 'principal:alice', 'notify', $2,
		'192.0.2.7', $3, $3, '{"summary": {"repos": 40}}', $3)`, acme, alice, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET tables = '{signals,security_findings}'`); err != nil {
		t.Fatal(err)
	}
	opt := auditlake.Options{Signals: st}
	rs := runWith(t, l.exporterWith(now.Add(2*time.Minute), opt))
	if len(rs) != 1 || rs[0].Signals != 2 || rs[0].Findings != 1 {
		t.Fatalf("first run %+v", rs)
	}
	sig := l.strRows(t, auditlake.SignalsTable)
	if len(sig) != 2 {
		t.Fatalf("signals %v", sig)
	}
	for _, r := range sig {
		if r["principal_id"] == fixture.Alice && (r["class"] != "git.access" || r["principal"] != "alice" || r["source_ip"] != "192.0.2.7" ||
			r["city"] != "Amsterdam" || !strings.Contains(r["detail"], "upload-pack") || r["shredded"] != "false") {
			t.Fatalf("alice's signal %v", r)
		}
	}
	fs := l.strRows(t, auditlake.FindingsTable)
	if len(fs) != 1 || fs[0]["rule_id"] != "mass_clone" || fs[0]["principal"] != "alice" || !strings.Contains(fs[0]["evidence"], "repos") {
		t.Fatalf("findings %v", fs)
	}
	// Each table's cursor is where its last row was.
	var n int
	if err := l.d.Super.QueryRow(ctx, `SELECT count(*) FROM audit_lake_tables WHERE generation = 1 AND metadata_location LIKE '%.metadata.json'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d tables recorded, %v", n, err)
	}
	// Nothing new: no snapshot, and nothing twice.
	snaps := len(l.tableAt(t, auditlake.SignalsTable).Metadata().Snapshots())
	if rs := runWith(t, l.exporterWith(now.Add(10*time.Minute), opt)); len(rs) != 1 || rs[0].Signals != 0 || rs[0].Findings != 0 {
		t.Fatalf("idle run %+v", rs)
	}
	if got := len(l.tableAt(t, auditlake.SignalsTable).Metadata().Snapshots()); got != snaps {
		t.Fatalf("an idle run made a snapshot")
	}

	shred(t, l, fixture.Alice)
	if rs := runWith(t, l.exporterWith(now.Add(20*time.Minute), opt)); len(rs) != 1 || rs[0].Rewritten != 1 {
		t.Fatalf("run after the shred %+v", rs)
	}
	for _, r := range l.strRows(t, auditlake.SignalsTable) {
		switch r["principal_id"] {
		case fixture.Alice:
			if r["principal"] != "<nil>" || r["source_ip"] != "<nil>" || r["city"] != "<nil>" || r["user_agent"] != "<nil>" ||
				r["detail"] != "<nil>" || r["shredded"] != "true" || r["class"] != "git.access" {
				t.Fatalf("alice's signal after the shred %v", r)
			}
		case fixture.Bob:
			if r["source_ip"] != "198.51.100.9" || r["shredded"] != "false" {
				t.Fatalf("bob's signal %v", r)
			}
		}
	}
	if fs := l.strRows(t, auditlake.FindingsTable); len(fs) != 1 || fs[0]["principal"] != "<nil>" || fs[0]["evidence"] != "<nil>" ||
		fs[0]["source_ip"] != "<nil>" || fs[0]["shredded"] != "true" {
		t.Fatalf("findings after the shred %v", fs)
	}
	if n := len(l.tableAt(t, auditlake.SignalsTable).Metadata().Snapshots()); n != 1 {
		t.Fatalf("%d signals snapshots after the shred", n)
	}

	// The signals database still has alice's (its own retention removes
	// them); what goes out after the shred goes out blank.
	later := time.Now().UTC()
	if err := st.Insert(ctx, []signals.Signal{{At: later, EnterpriseID: acme, Class: signals.GitAccess, PrincipalID: &alice,
		PrincipalKind: "user", SourceIP: "192.0.2.8", Outcome: signals.Allowed}}); err != nil {
		t.Fatal(err)
	}
	if rs := runWith(t, l.exporterWith(later.Add(30*time.Minute), opt)); len(rs) != 1 || rs[0].Signals != 1 {
		t.Fatalf("run after a new signal %+v", rs)
	}
	for _, r := range l.strRows(t, auditlake.SignalsTable) {
		if r["principal_id"] == fixture.Alice && (r["source_ip"] != "<nil>" || r["shredded"] != "true") {
			t.Fatalf("alice's signal after the shred %v", r)
		}
	}
}

// TestExportKMS: with kms_key, every object Hagane writes is under SSE-KMS
// with that key.
func TestExportKMS(t *testing.T) {
	t.Parallel()
	o, raw := miniotest.StartKMS(t)
	l := setupOn(t, o, raw)
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET kms_key = $1`, miniotest.KMSKey); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.one")
	l.run(t, fixture.Now.Add(time.Hour))
	u, _ := url.Parse(l.ware)
	out, err := raw.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(u.Host), Prefix: aws.String(strings.TrimPrefix(u.Path, "/"))})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Contents) < 3 {
		t.Fatalf("%d objects", len(out.Contents))
	}
	for _, obj := range out.Contents {
		h, err := raw.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(u.Host), Key: obj.Key})
		if err != nil {
			t.Fatal(err)
		}
		if h.ServerSideEncryption != "aws:kms" || h.SSEKMSKeyId == nil || !strings.HasSuffix(*h.SSEKMSKeyId, miniotest.KMSKey) {
			t.Fatalf("%s: encryption %q key %v", *obj.Key, h.ServerSideEncryption, h.SSEKMSKeyId)
		}
	}
	if n := len(l.rows(t)); n != count(t, l.d.Super) {
		t.Fatalf("%d rows", n)
	}
}

// fakeGlue is enough of AWS Glue's API: databases and tables in memory.
type fakeGlue struct {
	mu     sync.Mutex
	dbs    map[string]bool
	tables map[string]map[string]string // name: parameters
	calls  []string
}

func newFakeGlue(t *testing.T) (*fakeGlue, string) {
	g := &fakeGlue{dbs: map[string]bool{}, tables: map[string]map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "AWSGlue.")
		var in struct {
			DatabaseName  string
			Name          string
			DatabaseInput struct{ Name string }
			TableInput    struct {
				Name       string
				Parameters map[string]string
			}
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		g.mu.Lock()
		defer g.mu.Unlock()
		g.calls = append(g.calls, op)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		fail := func(typ string) {
			w.Header().Set("X-Amzn-Errortype", typ)
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"__type": %q, "Message": "no"}`, typ)
		}
		switch op {
		case "GetTable":
			p, ok := g.tables[in.Name]
			if !g.dbs[in.DatabaseName] || !ok {
				fail("EntityNotFoundException")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Table": map[string]any{"Name": in.Name, "DatabaseName": in.DatabaseName, "Parameters": p}})
		case "CreateDatabase":
			if g.dbs[in.DatabaseInput.Name] {
				fail("AlreadyExistsException")
				return
			}
			g.dbs[in.DatabaseInput.Name] = true
			fmt.Fprint(w, `{}`)
		case "CreateTable":
			if _, ok := g.tables[in.TableInput.Name]; ok {
				fail("AlreadyExistsException")
				return
			}
			g.tables[in.TableInput.Name] = in.TableInput.Parameters
			fmt.Fprint(w, `{}`)
		case "UpdateTable":
			if _, ok := g.tables[in.TableInput.Name]; !ok {
				fail("EntityNotFoundException")
				return
			}
			g.tables[in.TableInput.Name] = in.TableInput.Parameters
			fmt.Fprint(w, `{}`)
		default:
			fail("InvalidInputException")
		}
	}))
	t.Cleanup(srv.Close)
	return g, srv.URL
}

func (g *fakeGlue) at(name string) map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tables[name]
}

func lakePointer(t *testing.T, l *lake) (loc, synced, catErr string) {
	t.Helper()
	if err := l.d.Super.QueryRow(ctx, `SELECT metadata_location, catalog_synced, catalog_error FROM audit_lakes`).Scan(&loc, &synced, &catErr); err != nil {
		t.Fatal(err)
	}
	return loc, synced, catErr
}

// TestExportGlue: the customer's Glue catalog has each table at Hagane's
// pointer: made, then moved on each commit, and put back when it fell
// behind.
func TestExportGlue(t *testing.T) {
	t.Parallel()
	l := setup(t)
	g, ep := newFakeGlue(t)
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET catalog = 'glue', catalog_uri = $1, catalog_namespace = 'audit',
		tables = '{security_findings}'`, ep); err != nil {
		t.Fatal(err)
	}
	person(t, l.d.Super, "lake.one")
	now := fixture.Now.Add(time.Hour)
	if rs := l.run(t, now); rs[0].Catalog != "" {
		t.Fatalf("catalog: %s", rs[0].Catalog)
	}
	loc, synced, catErr := lakePointer(t, l)
	if p := g.at("audit_events"); p["metadata_location"] != loc || p["table_type"] != "ICEBERG" || synced != loc || catErr != "" {
		t.Fatalf("glue has %v, synced %q (%s), Hagane %s", p, synced, catErr, loc)
	}
	if p := g.at("security_findings"); !strings.HasSuffix(p["metadata_location"], ".metadata.json") {
		t.Fatalf("glue's findings table %v", p)
	}

	// A commit moves it, from where it was.
	person(t, l.d.Super, "lake.two")
	l.run(t, now.Add(10*time.Minute))
	loc2, synced, _ := lakePointer(t, l)
	if p := g.at("audit_events"); loc2 == loc || p["metadata_location"] != loc2 || p["previous_metadata_location"] != loc || synced != loc2 {
		t.Fatalf("after a commit glue has %v, Hagane %s (was %s)", p, loc2, loc)
	}

	// Someone moved it: the next run puts it back.
	g.mu.Lock()
	g.tables["audit_events"]["metadata_location"] = "s3://elsewhere/x.metadata.json"
	g.mu.Unlock()
	person(t, l.d.Super, "lake.three")
	l.run(t, now.Add(20*time.Minute))
	loc3, synced, _ := lakePointer(t, l)
	if p := g.at("audit_events"); p["metadata_location"] != loc3 || synced != loc3 {
		t.Fatalf("after a sync glue has %v, Hagane %s", p, loc3)
	}
}

// fakeREST is enough of an Iceberg REST catalog: it registers tables,
// applies commits with iceberg-go's own metadata updates, writing metadata
// files of its own as a real catalog does, and drops them.
type fakeREST struct {
	mu      sync.Mutex
	props   map[string]string
	ns      map[string]bool
	tables  map[string]table.Metadata
	locs    map[string]string
	calls   []string
	token   string
	failing bool
}

func newFakeREST(t *testing.T, props map[string]string) (*fakeREST, string) {
	f := &fakeREST{props: props, ns: map[string]bool{}, tables: map[string]table.Metadata{}, locs: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, typ string) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error": {"message": "no", "type": %q, "code": %d}}`, typ, status)
		}
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			fail(401, "NotAuthorizedException")
			return
		}
		if f.failing {
			fail(503, "ServiceUnavailableException")
			return
		}
		result := func(name string) {
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata-location": f.locs[name], "metadata": f.tables[name], "config": map[string]string{}})
		}
		p := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/"), "/")
		switch {
		case r.URL.Path == "/v1/config":
			fmt.Fprint(w, `{"defaults": {}, "overrides": {}}`)
		case r.Method == http.MethodPost && len(p) == 1 && p[0] == "namespaces":
			var in struct{ Namespace []string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			if f.ns[in.Namespace[0]] {
				fail(409, "AlreadyExistsException")
				return
			}
			f.ns[in.Namespace[0]] = true
			fmt.Fprintf(w, `{"namespace": [%q], "properties": {}}`, in.Namespace[0])
		case r.Method == http.MethodPost && len(p) == 3 && p[2] == "register":
			var in struct {
				Name string `json:"name"`
				Loc  string `json:"metadata-location"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if _, ok := f.tables[in.Name]; ok {
				fail(409, "AlreadyExistsException")
				return
			}
			fsys, err := icebergio.LoadFS(ctx, f.props, in.Loc)
			if err != nil {
				fail(500, "ServiceFailureException")
				return
			}
			tbl, err := table.NewFromLocation(ctx, table.Identifier{p[1], in.Name}, in.Loc, func(context.Context) (icebergio.IO, error) { return fsys, nil }, nil)
			if err != nil {
				fail(400, "BadRequestException")
				return
			}
			f.tables[in.Name], f.locs[in.Name] = tbl.Metadata(), in.Loc
			result(in.Name)
		case len(p) == 4 && p[2] == "tables":
			name := p[3]
			if _, ok := f.tables[name]; !ok {
				fail(404, "NoSuchTableException")
				return
			}
			switch r.Method {
			case http.MethodGet:
				result(name)
			case http.MethodDelete:
				delete(f.tables, name)
				delete(f.locs, name)
				w.WriteHeader(204)
			case http.MethodPost:
				var in struct {
					Requirements table.Requirements `json:"requirements"`
					Updates      table.Updates      `json:"updates"`
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					fail(400, "BadRequestException")
					return
				}
				for _, req := range in.Requirements {
					if err := req.Validate(f.tables[name]); err != nil {
						fail(409, "CommitFailedException")
						return
					}
				}
				meta, err := table.UpdateTableMetadata(f.tables[name], in.Updates, f.locs[name])
				if err != nil {
					fail(400, "BadRequestException")
					return
				}
				loc := meta.Location() + "/metadata/" + uuid.NewString() + ".metadata.json"
				f.tables[name], f.locs[name] = meta, loc
				result(name)
			}
		default:
			fail(404, "NoSuchEndpointException")
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// TestExportREST: a REST catalog follows each commit Hagane makes, and is
// registered again when it falls behind.
func TestExportREST(t *testing.T) {
	t.Parallel()
	l := setup(t)
	f, uri := newFakeREST(t, l.props)
	f.token = "catalog-token"
	sealed, err := l.seal.Seal(ctx, f.token, secrets.AAD("audit_lakes", "catalog_secret", fixture.EnterpriseAcme))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Super.Exec(ctx, `UPDATE audit_lakes SET catalog = 'rest', catalog_uri = $1, catalog_auth = 'token',
		catalog_secret = $2`, uri, sealed); err != nil {
		t.Fatal(err)
	}
	snapshot := func(name string) int64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		m := f.tables[name]
		if m == nil || m.CurrentSnapshot() == nil {
			return 0
		}
		return m.CurrentSnapshot().SnapshotID
	}
	person(t, l.d.Super, "lake.one")
	now := fixture.Now.Add(time.Hour)
	if rs := l.run(t, now); rs[0].Catalog != "" {
		t.Fatalf("catalog: %s", rs[0].Catalog)
	}
	if got, want := snapshot("audit_events"), l.table(t).CurrentSnapshot().SnapshotID; got != want {
		t.Fatalf("the catalog's snapshot %d, Hagane's %d", got, want)
	}

	// A commit is forwarded: the catalog applies it, and writes its own
	// metadata file.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	person(t, l.d.Super, "lake.two")
	l.run(t, now.Add(10*time.Minute))
	if got, want := snapshot("audit_events"), l.table(t).CurrentSnapshot().SnapshotID; got != want {
		t.Fatalf("after a commit the catalog's snapshot %d, Hagane's %d", got, want)
	}
	f.mu.Lock()
	calls := strings.Join(f.calls, ", ")
	f.mu.Unlock()
	if !strings.Contains(calls, "POST /v1/namespaces/hagane/tables/audit_events") || strings.Contains(calls, "register") {
		t.Fatalf("calls %s", calls)
	}
	_, synced, catErr := lakePointer(t, l)
	if loc, _, _ := lakePointer(t, l); synced != loc || catErr != "" {
		t.Fatalf("synced %q (%s), at %s", synced, catErr, loc)
	}

	// Forwarding fails: the catalog falls behind, and the run after
	// registers it again.
	f.mu.Lock()
	f.failing = true
	f.mu.Unlock()
	person(t, l.d.Super, "lake.three")
	rs := l.run(t, now.Add(20*time.Minute))
	if rs[0].Catalog == "" {
		t.Fatal("a failing catalog said nothing")
	}
	f.mu.Lock()
	f.failing = false
	f.mu.Unlock()
	person(t, l.d.Super, "lake.four")
	if rs := l.run(t, now.Add(30*time.Minute)); rs[0].Catalog != "" {
		t.Fatalf("catalog: %s", rs[0].Catalog)
	}
	if got, want := snapshot("audit_events"), l.table(t).CurrentSnapshot().SnapshotID; got != want {
		t.Fatalf("after a sync the catalog's snapshot %d, Hagane's %d", got, want)
	}
}
