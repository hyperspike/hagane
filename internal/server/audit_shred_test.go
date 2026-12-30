package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestAuditShred: an enterprise owner shreds a person's audit trail; the
// records keep their place in the chain, and the chain still verifies.
func TestAuditShred(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	b, err := h.as(fixture.TokenBob).CreateBranchWithResponse(ctx, "acme", "widgets", client.CreateBranch{Name: "shred", From: "main"})
	want(t, "bob creates a branch", b, err, 201)

	body := client.CreateAuditShred{Subject: "bob", Reason: "an erasure request", Reference: ptr("DSR-1")}
	s, err := dave.ShredAuditSubjectWithResponse(ctx, "acme", body)
	want(t, "a member shreds", s, err, 403)
	s, err = alice.ShredAuditSubjectWithResponse(ctx, "acme", client.CreateAuditShred{Subject: "bob", Reason: " "})
	want(t, "no reason", s, err, 400)
	s, err = alice.ShredAuditSubjectWithResponse(ctx, "acme", client.CreateAuditShred{Subject: "nobody-at-all", Reason: "x"})
	want(t, "no such person", s, err, 404)
	s, err = alice.ShredAuditSubjectWithResponse(ctx, "acme", body)
	want(t, "the owner shreds bob's trail", s, err, 201)
	if s.JSON201.Reference != "DSR-1" || s.JSON201.RequestedBy != "alice" || s.JSON201.Seq == 0 {
		t.Fatalf("shred %s", s.Body)
	}
	if a := h.srv.Last(t); a.Event != "audit.subject.shredded" || a.Detail["reason"] != "an erasure request" {
		t.Fatalf("audit %+v", a)
	}

	l, err := alice.ListEnterpriseAuditLogWithResponse(ctx, "acme", nil)
	want(t, "the log", l, err, 200)
	n := 0
	for _, e := range l.JSON200.Items {
		if e.Event == "branch.created" {
			n++
			if e.Actor != "" || e.SourceIp != "" || e.Shredded == nil || !slices.Contains(*e.Shredded, client.Actor) {
				t.Fatalf("bob's record after the shred %+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d branch records", n)
	}
	v, err := alice.VerifyEnterpriseAuditLogWithResponse(ctx, "acme", nil)
	want(t, "verify", v, err, 200)
	if !v.JSON200.Verified {
		t.Fatalf("the chain after a shred %s", v.Body)
	}
	ls, err := alice.ListAuditShredsWithResponse(ctx, "acme")
	want(t, "the shreds", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Id != s.JSON201.Id {
		t.Fatalf("shreds %s", ls.Body)
	}
}

func TestAuditLakeSettings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	g, err := alice.GetAuditLakeWithResponse(ctx, "acme")
	want(t, "no lake yet", g, err, 404)

	set := client.SetAuditLake{Warehouse: ptr("s3://acme-audit/hagane"), Auth: ptr(client.AuditLakeAuthStatic), AccessKeyId: ptr("AKIAEXAMPLE")}
	u, err := alice.UpdateAuditLakeWithResponse(ctx, "acme", set)
	want(t, "static without its secret", u, err, 400)
	set.SecretAccessKey = ptr("not-a-real-secret")
	u, err = dave.UpdateAuditLakeWithResponse(ctx, "acme", set)
	want(t, "a member sets it", u, err, 403)
	bad := set
	bad.Endpoint = ptr("ftp://minio.internal")
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", bad)
	want(t, "an endpoint that isn't http", u, err, 400)
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", set)
	want(t, "the owner sets it", u, err, 200)
	if l := u.JSON200; l.TableLocation != "s3://acme-audit/hagane/audit_events" || l.Subject != "enterprise:acme:audit-lake" ||
		!l.Enabled || l.IntervalMinutes != 5 || l.Region != "us-east-1" {
		t.Fatalf("lake %s", u.Body)
	}
	if a := h.srv.Last(t); a.Event != "audit.lake.updated" || a.Detail["secret_changed"] != true {
		t.Fatalf("audit %+v", a)
	}

	// To web identity: no secret, a role.
	wi := client.SetAuditLake{Warehouse: ptr("s3://acme-audit/hagane"), Auth: ptr(client.AuditLakeAuthWebIdentity)}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", wi)
	want(t, "web identity without a role", u, err, 400)
	wi.RoleArn = ptr("arn:aws:iam::123456789012:role/hagane-audit")
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", wi)
	want(t, "web identity", u, err, 200)
	if u.JSON200.Auth != client.AuditLakeAuthWebIdentity || u.JSON200.AccessKeyId != "" || u.JSON200.Audience != "sts.amazonaws.com" {
		t.Fatalf("lake %s", u.Body)
	}

	// Hosted needs this server's bucket, and it has none.
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", client.SetAuditLake{Mode: ptr(client.AuditLakeModeHosted)})
	want(t, "hosted, with no bucket for it", u, err, 503)

	// GCS: workload identity federation needs the provider.
	gcs := client.SetAuditLake{Warehouse: ptr("gs://acme-audit/hagane"), Auth: ptr(client.AuditLakeAuthWebIdentity)}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", gcs)
	want(t, "gcs without a provider", u, err, 400)
	gcs.Audience = ptr("//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/hagane/providers/acme")
	gcs.ServiceAccount = ptr("audit@acme.iam.gserviceaccount.com")
	gcs.KmsKey = ptr("projects/p/locations/eu/keyRings/r/cryptoKeys/k")
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", gcs)
	want(t, "gcs", u, err, 200)
	if l := u.JSON200; l.TableLocation != "gs://acme-audit/hagane/audit_events" || l.ServiceAccount != *gcs.ServiceAccount ||
		l.KmsKey != *gcs.KmsKey || l.Mode != client.AuditLakeModeCustomer {
		t.Fatalf("lake %s", u.Body)
	}

	// Azure: the app registration, in its tenant.
	az := client.SetAuditLake{Warehouse: ptr("abfss://audit@acme.dfs.core.windows.net/hagane"), Auth: ptr(client.AuditLakeAuthWebIdentity)}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", az)
	want(t, "azure without its app", u, err, 400)
	az.TenantId, az.ClientId = ptr("0b5d9a6c-0000-4000-8000-00000000000a"), ptr("0b5d9a6c-0000-4000-8000-00000000000b")
	az.Tables = &[]client.AuditLakeTableName{client.Signals, client.SecurityFindings}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", az)
	want(t, "azure", u, err, 200)
	if l := u.JSON200; l.Audience != "api://AzureADTokenExchange" || len(l.Tables) != 2 || len(l.TableStatus) != 3 {
		t.Fatalf("lake %s", u.Body)
	}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", client.SetAuditLake{Warehouse: ptr("https://acme.example/lake"),
		Auth: ptr(client.AuditLakeAuthStatic), SecretAccessKey: ptr("x")})
	want(t, "a warehouse that isn't a bucket", u, err, 400)

	// Catalogs: Glue is for S3, a REST catalog needs its URI, and the
	// catalog's secret is never shown.
	glue := wi
	glue.Catalog = &client.SetAuditLakeCatalog{Kind: client.Glue, Namespace: ptr("audit")}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", glue)
	want(t, "glue", u, err, 200)
	if c := u.JSON200.Catalog; c == nil || c.Kind != client.Glue || c.Namespace != "audit" {
		t.Fatalf("lake %s", u.Body)
	}
	gcsGlue := gcs
	gcsGlue.Catalog = glue.Catalog
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", gcsGlue)
	want(t, "glue for gcs", u, err, 400)
	rest := wi
	rest.Catalog = &client.SetAuditLakeCatalog{Kind: client.Rest, Auth: ptr(client.AuditLakeCatalogAuthToken), Secret: ptr("catalog-token")}
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", rest)
	want(t, "rest without a uri", u, err, 400)
	rest.Catalog.Uri = ptr("https://catalog.acme.example/api/catalog")
	u, err = alice.UpdateAuditLakeWithResponse(ctx, "acme", rest)
	want(t, "rest", u, err, 200)
	if strings.Contains(string(u.Body), "catalog-token") || u.JSON200.Catalog == nil || u.JSON200.Catalog.Uri != *rest.Catalog.Uri {
		t.Fatalf("lake %s", u.Body)
	}

	d, err := alice.DeleteAuditLakeWithResponse(ctx, "acme")
	want(t, "stop it", d, err, 204)
	d, err = alice.DeleteAuditLakeWithResponse(ctx, "acme")
	want(t, "stop it again", d, err, 404)
	if a := h.srv.Last(t); a.Event != "audit.lake.deleted" {
		t.Fatalf("audit %+v", a)
	}
}
