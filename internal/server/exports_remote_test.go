package server_test

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
	"github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/fixture"
)

// remoteHarness has acme's finished export, in parts, and an empty org to
// bring it into.
type remoteHarness struct {
	exportHarness
	x     client.OrgExport
	parts [][]byte
}

func newRemoteHarness(t *testing.T, into string) remoteHarness {
	h := newExportHarness(t, 1) // a part per unit
	alice := h.as(fixture.TokenAlice)
	h.seed()
	r, err := alice.CreateOrgExportWithResponse(ctx, "acme", client.CreateOrgExport{})
	want(t, "export", r, err, 202)
	h.run()
	x := h.get(alice, r.JSON202.Id)
	var parts [][]byte
	for _, p := range x.Parts {
		req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/api/v1/orgs/acme/exports/"+x.Id.String()+"/parts/"+strconv.Itoa(p.N), nil)
		req.Header.Set("Authorization", "Bearer "+fixture.TokenAlice)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		parts = append(parts, b)
	}
	if len(parts) < 3 {
		t.Fatalf("%d parts", len(parts))
	}
	co, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: into})
	want(t, "new org", co, err, 201)
	return remoteHarness{h, x, parts}
}

// importAll runs the importer, which fetches from elsewhere, until it stops.
func (h remoteHarness) importAll() {
	h.t.Helper()
	im := export.NewImporter(export.ImportOptions{Pool: h.srv.DB.App, Blobs: h.srv.Blobs, Repos: h.srv.ExportRepos(), TempDir: h.t.TempDir(),
		Now: func() time.Time { return fixture.Now }, HTTP: http.DefaultClient, Seal: h.srv.Secrets, Insecure: true})
	for range 20 {
		if worked, err := im.Once(ctx); err != nil {
			h.t.Fatal(err)
		} else if !worked {
			return
		}
	}
}

// finished checks the import ended well, its people kept as names, and
// that its credential is forgotten and was never written down plainly.
func (h remoteHarness) finished(org string, id uuid.UUID, secret string) client.OrgExportImport {
	h.t.Helper()
	g, err := h.as(fixture.TokenAlice).GetOrgExportImportWithResponse(ctx, org, id)
	want(h.t, "import", g, err, 200)
	v := g.JSON200
	if v.State != client.ExportImportFinished || v.PartsHere != len(h.parts) || v.People["same"] != 0 || v.People["unmapped"] == 0 {
		h.t.Fatalf("import: %+v", v)
	}
	var kept int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM org_import_sources WHERE import_id = $1 AND (secret <> '' OR access_key <> '')`, id).Scan(&kept); err != nil {
		h.t.Fatal(err)
	}
	if kept != 0 {
		h.t.Error("the credential is still held")
	}
	var plain int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE position($1 IN detail::text) > 0`, secret).Scan(&plain); err != nil {
		h.t.Fatal(err)
	}
	if plain != 0 {
		h.t.Error("the credential is in the audit log")
	}
	var repos int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM repos r JOIN orgs o ON o.id = r.org_id WHERE o.login = $1`, org).Scan(&repos); err != nil {
		h.t.Fatal(err)
	}
	if repos == 0 {
		h.t.Error("no repositories were brought in")
	}
	return *v
}

// TestOrgExportImportFromHagane brings an export in from another Hagane's
// API: here, the test server's own, as another would serve it.
func TestOrgExportImportFromHagane(t *testing.T) {
	t.Parallel()
	h := newRemoteHarness(t, "acme-far")
	alice := h.as(fixture.TokenAlice)
	from := func(url, token string, id uuid.UUID) client.CreateOrgExportImport {
		return client.CreateOrgExportImport{FromHagane: &client.ExportImportFromHagane{Url: url, Org: "acme", ExportId: id, Token: &token}}
	}

	// Said when asked: a refused token, an export that isn't there, an
	// address that isn't one, and more than one source.
	for name, c := range map[string]struct {
		body client.CreateOrgExportImport
		code int
	}{
		"bad token":   {from(h.ts.URL, "tok-nobody", h.x.Id), 422},
		"no export":   {from(h.ts.URL, fixture.TokenAlice, uuid.New()), 422},
		"not a URL":   {from("ftp://hagane.example", fixture.TokenAlice, h.x.Id), 422},
		"two sources": {client.CreateOrgExportImport{FromHagane: from(h.ts.URL, fixture.TokenAlice, h.x.Id).FromHagane, Parts: new(1)}, 400},
	} {
		r, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-far", c.body)
		want(t, name, r, err, c.code)
	}

	c, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-far", from(h.ts.URL+"/", fixture.TokenAlice, h.x.Id))
	want(t, "import", c, err, 202)
	x := c.JSON202
	if x.State != client.ExportImportQueued || x.Parts != len(h.parts) || x.PartsHere != 0 ||
		x.Source == nil || x.Source.Kind != client.Hagane || x.Source.Url != h.ts.URL || x.Source.ExportId == nil || *x.Source.ExportId != h.x.Id.String() {
		t.Fatalf("import: %+v", x)
	}
	var sealed string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT secret FROM org_import_sources WHERE import_id = $1`, x.Id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed == "" || strings.Contains(sealed, fixture.TokenAlice) {
		t.Errorf("the token is held as %q", sealed)
	}
	h.importAll()
	got := h.finished("acme-far", x.Id, fixture.TokenAlice)
	if got.Source == nil || got.Source.Url != h.ts.URL {
		t.Errorf("source: %+v", got.Source)
	}
	// Each part was downloaded through the API, so the other Hagane's
	// audit log has every one.
	var downloads int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'org.export.downloaded' AND resource LIKE '%' || $1 || '%'`,
		h.x.Id.String()).Scan(&downloads); err != nil {
		t.Fatal(err)
	}
	if downloads < 2*len(h.parts) { // the harness's own downloads, then the import's
		t.Errorf("%d downloads recorded for %d parts", downloads, len(h.parts))
	}
}

// TestOrgExportImportFromBucket brings an export in from the bucket its
// parts are in, with credentials for that bucket.
func TestOrgExportImportFromBucket(t *testing.T) {
	t.Parallel()
	o, raw := miniotest.Start(t)
	h := newRemoteHarness(t, "acme-cold")
	alice := h.as(fixture.TokenAlice)
	// As the old Hagane's bucket had them: its prefix, then
	// exports/<enterprise>/<export>/, the parts named by number. Something
	// in a folder below isn't a part.
	folder := "old/exports/" + uuid.NewString() + "/" + h.x.Id.String()
	put := func(key string, b []byte) {
		t.Helper()
		if _, err := raw.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(miniotest.Bucket), Key: aws.String(key), Body: bytes.NewReader(b)}); err != nil {
			t.Fatal(err)
		}
	}
	for i, b := range h.parts {
		put(folder+"/acme-20261227T000000Z-"+leftPad(i+1)+".tar", b)
	}
	put(folder+"/stray/acme-20261227T000000Z-0009.tar", []byte("not a part"))
	from := func(url, secret string) client.CreateOrgExportImport {
		return client.CreateOrgExportImport{FromBucket: &client.ExportImportFromBucket{Url: url, Endpoint: &o.Endpoint, PathStyle: new(true),
			Region: &o.Region, AccessKeyId: o.AccessKey, SecretAccessKey: &secret}}
	}
	for name, c := range map[string]struct {
		body client.CreateOrgExportImport
		code int
	}{
		"bad secret":    {from("s3://"+miniotest.Bucket+"/"+folder, "wrong"), 422},
		"empty folder":  {from("s3://"+miniotest.Bucket+"/nothing/here", o.SecretKey), 422},
		"not s3":        {from("https://"+miniotest.Bucket+"/"+folder, o.SecretKey), 422},
		"no credential": {client.CreateOrgExportImport{FromBucket: &client.ExportImportFromBucket{Url: "s3://" + miniotest.Bucket + "/" + folder}}, 400},
	} {
		r, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-cold", c.body)
		want(t, name, r, err, c.code)
	}
	c, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-cold", from("s3://"+miniotest.Bucket+"/"+folder+"/", o.SecretKey))
	want(t, "import", c, err, 202)
	x := c.JSON202
	if x.Parts != len(h.parts) || x.Source == nil || x.Source.Kind != client.Bucket {
		t.Fatalf("import: %+v", x)
	}
	h.importAll()
	h.finished("acme-cold", x.Id, o.SecretKey)
}

func leftPad(n int) string {
	s := strconv.Itoa(n)
	return strings.Repeat("0", max(0, 4-len(s))) + s
}
