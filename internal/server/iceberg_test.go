package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apache/iceberg-go/catalog/rest"
	_ "github.com/apache/iceberg-go/io/gocloud/s3" // the reader reads S3
	"github.com/apache/iceberg-go/table"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestIcebergCatalog: a hosted export, read through Hagane's REST catalog
// by iceberg-go's own client with the credentials the catalog vends: they
// read the enterprise's tables and nothing else in the bucket.
func TestIcebergCatalog(t *testing.T) {
	t.Parallel()
	o, raw := miniotest.Start(t)
	ho := auditlake.HostedOptions{Warehouse: "s3://" + miniotest.Bucket + "/hosted", Region: o.Region, Endpoint: o.Endpoint,
		PathStyle: true, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: http.DefaultClient,
		ReaderRole: "arn:aws:iam::000000000000:role/hagane-audit-reader", STSEndpoint: o.Endpoint}
	hosted, err := auditlake.OpenHosted(ctx, ho)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hosted.Close() })
	f := servertest.NewWithHosted(t, hosted)
	ts := httptest.NewServer(server.New(f.Server))
	t.Cleanup(ts.Close)
	ic := httptest.NewServer(f.Iceberg())
	t.Cleanup(ic.Close)
	h := &harness{t: t, srv: f, ts: ts}
	alice := h.as(fixture.TokenAlice)

	get := func(token, path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ic.URL+server.IcebergPrefix+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if st, _ := get("", "/v1/config?warehouse=acme"); st != 401 {
		t.Fatalf("no token: %d", st)
	}
	if st, b := get(fixture.TokenAlice, "/v1/config?warehouse=acme"); st != 404 || !strings.Contains(b, "NoSuchWarehouseException") {
		t.Fatalf("no lake yet: %d %s", st, b)
	}

	u, err := alice.UpdateAuditLakeWithResponse(ctx, "acme", client.SetAuditLake{Mode: ptr(client.AuditLakeModeHosted),
		Warehouse: ptr("s3://elsewhere/x")})
	want(t, "hosted, with a warehouse of its own", u, err, 400)
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", client.SetAuditLake{Mode: ptr(client.AuditLakeModeHosted),
		Tables: &[]client.AuditLakeTableName{client.SecurityFindings}})
	want(t, "hosted", u, err, 200)
	if l := u.JSON200; l.Auth != client.AuditLakeAuthHosted || l.Warehouse != "s3://"+miniotest.Bucket+"/hosted/"+fixture.EnterpriseAcme ||
		l.RestCatalog != servertest.BaseURL+server.IcebergPrefix {
		t.Fatalf("lake %s", u.Body)
	}
	// Something in the bucket that isn't acme's.
	if _, err := raw.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(miniotest.Bucket), Key: aws.String("hosted/" + fixture.EnterpriseOther + "/secret"),
		Body: strings.NewReader("not acme's")}); err != nil {
		t.Fatal(err)
	}

	x := auditlake.New(f.DB.App, auditlake.Options{Secrets: f.Secrets, Hosted: ho, HTTP: http.DefaultClient,
		Now: func() time.Time { return time.Now().Add(time.Hour) }})
	rs, err := x.Run(ctx)
	if err != nil || len(rs) != 1 || rs[0].Err != nil || rs[0].Records == 0 {
		t.Fatalf("export %+v %v", rs, err)
	}

	if st, b := get(fixture.TokenDave, "/v1/config?warehouse=acme"); st != 403 {
		t.Fatalf("a member: %d %s", st, b)
	}
	if st, b := get(fixture.TokenAgentBob, "/v1/config?warehouse=acme"); st != 403 {
		t.Fatalf("an agent: %d %s", st, b)
	}
	var tables struct{ Identifiers []struct{ Name string } }
	st, b := get(fixture.TokenAlice, "/v1/acme/namespaces/hagane/tables")
	if err := json.Unmarshal([]byte(b), &tables); st != 200 || err != nil || len(tables.Identifiers) != 2 {
		t.Fatalf("tables: %d %s", st, b)
	}

	cat, err := rest.NewCatalog(ctx, "hagane", ic.URL+server.IcebergPrefix, rest.WithOAuthToken(fixture.TokenAlice),
		rest.WithWarehouseLocation("acme"))
	if err != nil {
		t.Fatal(err)
	}
	tbl, err := cat.LoadTable(ctx, table.Identifier{"hagane", auditlake.Table})
	if err != nil {
		t.Fatal(err)
	}
	at, err := tbl.Scan().ToArrowTable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer at.Release()
	if int(at.NumRows()) != rs[0].Records {
		t.Fatalf("read %d rows, exported %d", at.NumRows(), rs[0].Records)
	}
	if a := f.Last(t); a.Event != "audit.lake.credentials_vended" || a.Actor != "alice" {
		t.Fatalf("audit %+v", a)
	}

	// The vended keys read acme's prefix, and nothing else.
	var load struct {
		Config map[string]string `json:"config"`
	}
	st, b = get(fixture.TokenAlice, "/v1/acme/namespaces/hagane/tables/audit_events")
	if err := json.Unmarshal([]byte(b), &load); st != 200 || err != nil {
		t.Fatalf("load: %d %s", st, b)
	}
	req, _ := http.NewRequest(http.MethodGet, ic.URL+server.IcebergPrefix+"/v1/acme/namespaces/hagane/tables/audit_events", nil)
	req.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
	req.Header.Set("X-Iceberg-Access-Delegation", "vended-credentials")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	err = json.NewDecoder(res.Body).Decode(&load)
	_ = res.Body.Close()
	if err != nil || load.Config["s3.session-token"] == "" {
		t.Fatalf("no vended credentials: %v %v", load.Config, err)
	}
	vended := s3.New(s3.Options{Region: o.Region, BaseEndpoint: aws.String(o.Endpoint), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(load.Config["s3.access-key-id"], load.Config["s3.secret-access-key"],
			load.Config["s3.session-token"])})
	if _, err := vended.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(miniotest.Bucket),
		Key: aws.String("hosted/" + fixture.EnterpriseAcme + "/audit_events/metadata/version-hint.text")}); err != nil {
		t.Fatalf("the vended keys don't read acme's table: %v", err)
	}
	if _, err := vended.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(miniotest.Bucket),
		Key: aws.String("hosted/" + fixture.EnterpriseOther + "/secret")}); err == nil {
		t.Fatal("the vended keys read another enterprise's object")
	}
	if _, err := vended.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(miniotest.Bucket),
		Key: aws.String("hosted/" + fixture.EnterpriseAcme + "/x"), Body: strings.NewReader("x")}); err == nil {
		t.Fatal("the vended keys write")
	}

	// A write to the catalog is refused.
	req, _ = http.NewRequest(http.MethodPost, ic.URL+server.IcebergPrefix+"/v1/acme/namespaces/hagane/tables/audit_events",
		strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 405 {
		t.Fatalf("a commit: %v %v", res, err)
	}
}
