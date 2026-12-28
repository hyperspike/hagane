package server_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/store/db"
)

// usage is acme's storage by category, as alice (an owner) sees it.
func (h *harness) usage(t *testing.T) (client.OrgStorage, map[string]int64) {
	t.Helper()
	r, err := h.as(fixture.TokenAlice).GetOrgStorageWithResponse(ctx, "acme")
	want(t, "acme's storage", r, err, 200)
	by := map[string]int64{}
	for _, c := range r.JSON200.Categories {
		by[string(c.Category)] = c.Bytes
	}
	return *r.JSON200, by
}

// storageNotices are alice's inbox entries about storage.
func (h *harness) storageNotices(t *testing.T) []client.Notification {
	t.Helper()
	r, err := h.as(fixture.TokenAlice).ListNotificationsWithResponse(ctx, &client.ListNotificationsParams{})
	want(t, "alice's inbox", r, err, 200)
	var out []client.Notification
	for _, n := range r.JSON200.Items {
		if n.AccessKind != nil && *n.AccessKind == client.AccessStorage {
			out = append(out, n)
		}
	}
	return out
}

// TestOrgStorage: an org's owners see what it stores; the enterprise's
// owners set its limit; at the limit uploads are refused and reads still
// work; owners are told; the job reconciles what drifted.
func TestOrgStorage(t *testing.T) {
	t.Parallel()
	h := attachHarness{newHarness(t), t}
	alice, bob, dave := h.as(tAlice), h.as(tBob), h.as(tDave)

	pic := h.upload(bob, "widgets", "a.png", pngBytes, 201)
	n := int64(len(pngBytes))
	st, by := h.usage(t)
	if st.Used != n || by["attachments"] != n || st.Quota != 0 || st.QuotaFrom != client.QuotaFromInstance || st.Level != client.StorageOK {
		t.Fatalf("after one upload: %+v %v", st, by)
	}
	if len(by) != 8 {
		t.Errorf("categories: %v", by)
	}
	r, err := dave.GetOrgStorageWithResponse(ctx, "acme")
	want(t, "a member reads acme's storage", r, err, 403)

	// The enterprise's default: room for the picture and a little more.
	limit := n + 10
	set, err := alice.SetEnterpriseStorageWithResponse(ctx, "acme", client.SetEnterpriseStorage{DefaultQuota: &limit, WarnPercent: 50})
	want(t, "set the default", set, err, 200)
	if d := set.JSON200.DefaultQuota; d == nil || *d != limit || set.JSON200.WarnPercent != 50 || set.JSON200.InstanceQuota != 0 {
		t.Fatalf("set: %+v", set.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "enterprise.storage.updated" {
		t.Errorf("audited: %+v", a)
	}
	ds, err := dave.SetEnterpriseStorageWithResponse(ctx, "acme", client.SetEnterpriseStorage{WarnPercent: 50})
	want(t, "a member sets the default", ds, err, 403)
	st, _ = h.usage(t)
	if st.Quota != limit || st.QuotaFrom != client.QuotaFromEnterprise || st.Level != client.StorageWarning || st.WarnAt != limit/2 {
		t.Fatalf("under the default: %+v", st)
	}

	// Past it: refused, with the org's message; the picture still reads.
	h.upload(bob, "widgets", "b.png", pngBytes, 409)
	rr, err := bob.CreateAttachmentWithBodyWithResponse(ctx, "acme", "widgets", &client.CreateAttachmentParams{Name: "c.png"},
		"application/octet-stream", strings.NewReader(pngBytes))
	if err != nil || rr.StatusCode() != 409 || code(t, rr.Body) != "quota" || !strings.Contains(string(rr.Body), "organization's storage is full") {
		t.Fatalf("over the limit: %v %d %s", err, rr.StatusCode(), rr.Body)
	}
	if c, _, _ := h.get(tBob, "widgets", pic.Id, ""); c != 404 && c != 200 {
		t.Errorf("reading: %d", c)
	}

	// The org's own: none, then one it's over; then back to the default.
	none := int64(0)
	o, err := alice.SetOrgStorageQuotaWithResponse(ctx, "acme", "acme", client.SetOrgStorageQuota{Quota: none})
	want(t, "no limit for acme", o, err, 200)
	if o.JSON200.Quota != 0 || o.JSON200.QuotaFrom != client.LimitFromOrg || o.JSON200.Override == nil || *o.JSON200.Override != 0 {
		t.Fatalf("override: %+v", o.JSON200)
	}
	h.upload(bob, "widgets", "b.png", pngBytes, 201)
	o, err = alice.SetOrgStorageQuotaWithResponse(ctx, "acme", "acme", client.SetOrgStorageQuota{Quota: 1})
	want(t, "a byte for acme", o, err, 200)
	if o.JSON200.Level != client.LimitFull {
		t.Errorf("a byte: %+v", o.JSON200)
	}
	h.upload(bob, "widgets", "c.png", pngBytes, 409)
	nf, err := alice.SetOrgStorageQuotaWithResponse(ctx, "acme", "nope", client.SetOrgStorageQuota{Quota: 1})
	want(t, "no such org", nf, err, 404)

	// The job tells alice (an owner) once, and takes it away when there's room.
	if err := h.srv.StorageOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ns := h.storageNotices(t)
	if len(ns) != 1 || ns[0].Event != "storage.full" || ns[0].AccessName == nil || *ns[0].AccessName != "acme" || ns[0].State != "unread" {
		t.Fatalf("alice's storage notices: %+v", ns)
	}
	l, err := alice.ListEnterpriseStorageOrgsWithResponse(ctx, "acme", &client.ListEnterpriseStorageOrgsParams{})
	want(t, "the orgs", l, err, 200)
	if len(l.JSON200.Orgs) != 1 || l.JSON200.Orgs[0].Org != "acme" || l.JSON200.Orgs[0].Used != 2*n || l.JSON200.Orgs[0].ReconciledAt == nil {
		t.Fatalf("orgs: %+v", l.JSON200)
	}
	d, err := alice.DeleteOrgStorageQuotaWithResponse(ctx, "acme", "acme")
	want(t, "acme's limit removed", d, err, 200)
	if d.JSON200.QuotaFrom != client.LimitFromEnterprise || d.JSON200.Override != nil {
		t.Errorf("removed: %+v", d.JSON200)
	}
	clear := int64(0)
	set, err = alice.SetEnterpriseStorageWithResponse(ctx, "acme", client.SetEnterpriseStorage{DefaultQuota: &clear, WarnPercent: 80})
	want(t, "no default limit", set, err, 200)
	if err := h.srv.StorageOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if ns := h.storageNotices(t); len(ns) != 0 {
		t.Errorf("after room: %+v", ns)
	}

	// Drift is put right by the reconcile; git comes from gitdb's sizes.
	su := h.srv.DB.Super
	if _, err := su.Exec(ctx, `UPDATE org_storage_usage SET bytes = bytes + 999 WHERE org_id = $1 AND category = 'attachments'`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE repos SET gitdb_id = 4242 WHERE id = $1`, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE org_storage SET reconciled_at = NULL WHERE org_id = $1`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.Sizes = map[int64]int64{4242: 5000}
	if err := h.srv.StorageOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, by = h.usage(t)
	if by["attachments"] != 2*n || by["git"] != 5000 {
		t.Errorf("reconciled: %v", by)
	}
	var drift int64
	if err := su.QueryRow(ctx, `SELECT drift FROM org_storage WHERE org_id = $1`, fixture.OrgAcme).Scan(&drift); err != nil || drift != 999+5000 {
		t.Errorf("drift: %d %v", drift, err)
	}
}

// TestOrgStorageLimitFrom: the org's own limit, else the enterprise's,
// else the instance's.
func TestOrgStorageLimitFrom(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	q := db.New(h.srv.DB.App)
	acme := uuid.MustParse(fixture.OrgAcme)
	st, err := q.OrgStorageState(ctx, db.OrgStorageStateParams{Org: acme, InstanceQuota: 1000})
	if err != nil || st.Quota != 1000 || st.QuotaFrom != "instance" || st.WarnPercent != 80 {
		t.Fatalf("the instance's: %+v %v", st, err)
	}
	su := h.srv.DB.Super
	if _, err := su.Exec(ctx, `INSERT INTO storage_settings (enterprise_id, default_quota, warn_percent, updated_at) VALUES ($1, 500, 90, now())`,
		fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if st, err = q.OrgStorageState(ctx, db.OrgStorageStateParams{Org: acme, InstanceQuota: 1000}); err != nil || st.Quota != 500 || st.QuotaFrom != "enterprise" || st.WarnPercent != 90 {
		t.Fatalf("the enterprise's: %+v %v", st, err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO org_storage (org_id, quota) VALUES ($1, 0) ON CONFLICT (org_id) DO UPDATE SET quota = 0`, fixture.OrgAcme); err != nil {
		t.Fatal(err)
	}
	if st, err = q.OrgStorageState(ctx, db.OrgStorageStateParams{Org: acme, InstanceQuota: 1000}); err != nil || st.Quota != 0 || st.QuotaFrom != "org" {
		t.Fatalf("the org's: %+v %v", st, err)
	}
}

// TestOrgStorageTriggers: the counters follow every kind of row as it's
// written, moved and deleted, so a reconcile afterwards finds nothing to
// correct.
func TestOrgStorageTriggers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	su := h.srv.DB.Super
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := su.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	bytes := func(org, cat string) int64 {
		t.Helper()
		var n int64
		_ = su.QueryRow(ctx, `SELECT coalesce((SELECT bytes FROM org_storage_usage WHERE org_id = $1 AND category = $2), 0)`, org, cat).Scan(&n)
		return n
	}
	w := fixture.RepoWidgets
	// LFS: a repo's own link counts, an inherited one doesn't.
	exec(`INSERT INTO lfs_objects (id, enterprise_id, oid, size, blob_key, created_at)
		VALUES ('aaaaaaaa-0000-4000-8000-000000000001', $1, repeat('a', 64), 100, 'k1', now()),
		       ('aaaaaaaa-0000-4000-8000-000000000002', $1, repeat('b', 64), 7, 'k2', now())`, fixture.EnterpriseAcme)
	exec(`INSERT INTO lfs_links (repo_id, object_id, created_at) VALUES ($1, 'aaaaaaaa-0000-4000-8000-000000000001', now())`, w)
	exec(`INSERT INTO lfs_links (repo_id, object_id, inherited, created_at) VALUES ($1, 'aaaaaaaa-0000-4000-8000-000000000002', true, now())`, w)
	// Packages: layers until freed, and manifests.
	exec(`INSERT INTO package_blobs (repo_id, digest, size, created_at) VALUES ($1, 'sha256:' || repeat('1', 64), 40, now()),
		($1, 'sha256:' || repeat('2', 64), 2, now())`, w)
	exec(`UPDATE package_blobs SET freed_at = now() WHERE digest = 'sha256:' || repeat('2', 64)`)
	exec(`INSERT INTO packages (id, repo_id, image, created_at) VALUES ('bbbbbbbb-0000-4000-8000-000000000001', $1, '', now())`, w)
	exec(`INSERT INTO package_manifests (package_id, digest, media_type, size, created_at)
		VALUES ('bbbbbbbb-0000-4000-8000-000000000001', 'sha256:' || repeat('3', 64), 'application/vnd.oci.image.manifest.v1+json', 5, now())`)
	// Release files.
	exec(`INSERT INTO releases (id, repo_id, tag, draft, author_id, created_at, updated_at)
		VALUES ('cccccccc-0000-4000-8000-000000000001', $1, 'v1', true, $2, now(), now())`, w, fixture.Alice)
	exec(`INSERT INTO release_assets (release_id, repo_id, uploader_id, name, size, sha256, blob_key, created_at)
		VALUES ('cccccccc-0000-4000-8000-000000000001', $1, $2, 'a.tgz', 30, repeat('c', 64), 'r1', now())`, w, fixture.Alice)

	acme := fixture.OrgAcme
	if l, p, r := bytes(acme, "lfs"), bytes(acme, "packages"), bytes(acme, "releases"); l != 100 || p != 45 || r != 30 {
		t.Fatalf("counted: lfs %d, packages %d, releases %d", l, p, r)
	}
	reconcile := func(org string) int64 {
		t.Helper()
		var d int64
		if err := su.QueryRow(ctx, `SELECT hagane_org_storage_reconcile($1, NULL, now())`, org).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := reconcile(acme); d != 0 {
		t.Errorf("the reconcile corrected %d bytes", d)
	}

	// A transfer moves the repo's bytes; the reconcile agrees.
	other := "77777777-0000-4000-8000-000000000001"
	exec(`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, 'other', 'Other', 'other')`, other, fixture.EnterpriseAcme)
	exec(`UPDATE repos SET org_id = $1 WHERE id = $2`, other, w)
	if bytes(acme, "lfs") != 0 || bytes(other, "lfs") != 100 || bytes(other, "packages") != 45 || bytes(other, "releases") != 30 {
		t.Fatalf("moved: acme lfs %d; other lfs %d packages %d releases %d", bytes(acme, "lfs"), bytes(other, "lfs"), bytes(other, "packages"), bytes(other, "releases"))
	}
	if d := reconcile(other) + reconcile(acme); d != 0 {
		t.Errorf("after the move, the reconcile corrected %d bytes", d)
	}
	// Deleting rows takes their bytes away.
	exec(`DELETE FROM lfs_links WHERE repo_id = $1`, w)
	exec(`DELETE FROM release_assets WHERE repo_id = $1`, w)
	exec(`DELETE FROM package_blobs WHERE repo_id = $1`, w)
	if l, p, r := bytes(other, "lfs"), bytes(other, "packages"), bytes(other, "releases"); l != 0 || p != 5 || r != 0 {
		t.Fatalf("deleted: lfs %d, packages %d, releases %d", l, p, r)
	}
	if d := reconcile(other); d != 0 {
		t.Errorf("after deletes, the reconcile corrected %d bytes", d)
	}
}

// TestEnterpriseHealth: owners see the cell's health; members don't.
func TestEnterpriseHealth(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r, err := h.as(fixture.TokenAlice).GetEnterpriseHealthWithResponse(ctx, "acme")
	want(t, "an owner", r, err, 200)
	g := r.JSON200
	d := g.Database
	if !d.Up || d.MigrationApplied == nil || *d.MigrationApplied != d.MigrationBuilt || d.SizeBytes == nil || *d.SizeBytes == 0 ||
		d.Connections == nil || *d.Connections == 0 || d.MaxConnections == nil || *d.MaxConnections == 0 {
		t.Errorf("database: %+v", g.Database)
	}
	if g.Counts.Users != 3 || g.Counts.Orgs != 1 || g.Counts.Repos != 3 || g.Counts.Agents != 1 {
		t.Errorf("counts: %+v", g.Counts)
	}
	if g.Licence.State != "trial" || len(g.Storage) != 8 || g.Process == "" || g.Gitdb.Configured || g.Gitdb.NodesReported {
		t.Errorf("health: %+v", g)
	}
	var queues int
	for _, q := range g.Queues {
		if q.Queue == "actions_jobs" || q.Queue == "emails" || q.Queue == "webhook_deliveries" {
			queues++
		}
	}
	if queues < 3 || len(g.Runners) != 2 {
		t.Errorf("queues %+v, runners %+v", g.Queues, g.Runners)
	}
	m, err := h.as(fixture.TokenDave).GetEnterpriseHealthWithResponse(ctx, "acme")
	want(t, "a member", m, err, 403)
}
