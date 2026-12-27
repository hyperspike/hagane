package server_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/fixture"
)

// unpacked is an export's archive: its files, by path.
type unpacked map[string][]byte

// write puts the export's files in a directory, as tar would.
func (u unpacked) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for p, b := range u {
		f := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// lines is a JSON Lines file's records.
func (u unpacked) lines(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, ok := u[path]
	if !ok {
		t.Fatalf("the export has no %s", path)
	}
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, m)
	}
	return out
}

func (u unpacked) json(t *testing.T, path string, v any) {
	t.Helper()
	if err := json.Unmarshal(u[path], v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

type exportHarness struct {
	*harness
	t *testing.T
	w *export.Worker
}

func newExportHarness(t *testing.T, partSize int64) exportHarness {
	h := newHarness(t)
	w := export.New(export.Options{Pool: h.srv.DB.App, Blobs: h.srv.Blobs, Bundles: h.srv.Git, PartSize: partSize,
		TempDir: t.TempDir(), Now: func() time.Time { return fixture.Now }})
	return exportHarness{h, t, w}
}

// run works until there is nothing left to do.
func (h exportHarness) run() {
	h.t.Helper()
	for range 100 {
		worked, err := h.w.Once(ctx)
		if err != nil {
			h.t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	h.t.Fatal("the export worker didn't stop")
}

func (h exportHarness) get(c *client.ClientWithResponses, id uuid.UUID) client.OrgExport {
	h.t.Helper()
	r, err := c.GetOrgExportWithResponse(ctx, "acme", id)
	want(h.t, "get the export", r, err, 200)
	return *r.JSON200
}

// download fetches every part as token and unpacks them, checking each
// part's hash against the one listed.
func (h exportHarness) download(token string, x client.OrgExport) unpacked {
	h.t.Helper()
	out := unpacked{}
	for _, p := range x.Parts {
		req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/api/v1/orgs/acme/exports/"+x.Id.String()+"/parts/"+strconv.Itoa(p.N), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			h.t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != 200 {
			h.t.Fatalf("part %d: %d %s", p.N, res.StatusCode, b)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != p.Sha256 || int64(len(b)) != p.Size || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment;") {
			h.t.Fatalf("part %d: %d bytes, %x; listed %+v; %v", p.N, len(b), sum, p, res.Header)
		}
		tr := tar.NewReader(bytes.NewReader(b))
		for {
			hd, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				h.t.Fatalf("part %d: %v", p.N, err)
			}
			if _, dup := out[hd.Name]; dup {
				h.t.Errorf("%s is in the export twice", hd.Name)
			}
			out[hd.Name], _ = io.ReadAll(tr)
		}
	}
	return out
}

// seed gives widgets something of every kind E1 exports.
func (h exportHarness) seed() (secretIssue int64, lfs string) {
	t := h.t
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	yes, body := true, "the "+secretWord+" plan"
	is, err := bob.CreateIssueWithResponse(ctx, "acme", "widgets", client.CreateIssue{Title: "Hidden", Body: &body, Confidential: &yes})
	want(t, "confidential issue", is, err, 201)
	secretIssue = is.JSON201.Number
	pic := attachHarness{h.harness, t}.upload(bob, "widgets", "shot.png", pngBytes, 201)
	c, err := bob.CreateIssueCommentWithResponse(ctx, "acme", "widgets", secretIssue, client.IssueCommentBody{Body: "see " + pic.Markdown})
	want(t, "comment", c, err, 201)
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Frob", Head: "feature/x", Base: "main"})
	want(t, "pull", pr, err, 201)
	note := "fine"
	rv, err := alice.CreatePullReviewWithResponse(ctx, "acme", "widgets", pr.JSON201.Number, client.CreatePullReview{Event: client.ReviewEventApprove, Body: &note})
	want(t, "review", rv, err, 201)
	rh := releaseHarness{h.harness, t}
	rel := rh.create(alice, client.CreateRelease{Tag: "v1.0"}, 201)
	rh.upload(alice, rel.Id, "widgets.tgz", "a tarball", 201)
	// A Git LFS file, as an upload leaves it.
	content := "large file"
	sum := sha256.Sum256([]byte(content))
	lfs = hex.EncodeToString(sum[:])
	key := "lfs/" + fixture.EnterpriseAcme + "/" + uuid.NewString()
	if err := h.srv.Blobs.Put(ctx, key, strings.NewReader(content), int64(len(content))); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `WITH o AS (INSERT INTO lfs_objects (enterprise_id, oid, size, blob_key, created_at)
		VALUES ($1, $2, $3, $4, $5) RETURNING id)
		INSERT INTO lfs_links (repo_id, object_id, created_at) SELECT $6, id, $5 FROM o`,
		fixture.EnterpriseAcme, lfs, len(content), key, fixture.Now, fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	// A secret, which must not leave.
	sec, err := alice.PutOrgSecretWithResponse(ctx, "acme", "DEPLOY_KEY", client.PutActionsSecret{Value: "hunter2-" + secretWord})
	if err != nil || sec.StatusCode() >= 300 {
		t.Fatalf("org secret: %v %v", sec.StatusCode(), err)
	}
	h.seedMore()
	return secretIssue, lfs
}

// seedMore gives the org what E2 exports: settings, a project, a channel,
// an environment, and a run with its log.
func (h exportHarness) seedMore() {
	t := h.t
	alice := h.as(fixture.TokenAlice)
	ok := func(what string, code int, err error) {
		t.Helper()
		if err != nil || code >= 300 {
			t.Fatalf("%s: %d %v", what, code, err)
		}
	}
	v, err := alice.PutOrgVariableWithResponse(ctx, "acme", "REGION", client.PutActionsVariable{Value: "eu-west"})
	ok("variable", v.StatusCode(), err)
	w, err := alice.CreateOrgWebhookWithResponse(ctx, "acme", client.CreateWebhook{Url: "https://hooks.example.com/acme", Events: []string{"push"},
		Secret: ptr("hunter2-hook-secret-value")})
	if err == nil && w.StatusCode() >= 300 {
		t.Logf("webhook: %s", w.Body)
	}
	ok("webhook", w.StatusCode(), err)
	e, err := alice.PutRepoEnvironmentWithResponse(ctx, "acme", "widgets", "production", client.PutEnvironment{RefPatterns: &[]string{"main"}})
	ok("environment", e.StatusCode(), err)
	es, err := alice.PutRepoEnvironmentSecretWithResponse(ctx, "acme", "widgets", "production", "TOKEN", client.PutActionsSecret{Value: "hunter2-env"})
	ok("environment secret", es.StatusCode(), err)
	pr, err := alice.CreateOrgProjectWithResponse(ctx, "acme", client.CreateProject{Title: "Roadmap"})
	ok("project", pr.StatusCode(), err)
	ch, err := alice.CreateOrgChannelWithResponse(ctx, "acme", client.CreateChannel{Name: "general"})
	ok("channel", ch.StatusCode(), err)
	m, err := alice.CreateConversationMessageWithResponse(ctx, ch.JSON201.Id, nil, client.CreateChatMessage{Body: "hello, general"})
	ok("message", m.StatusCode(), err)
	// A finished run whose one job's try logged two lines.
	if _, err := h.srv.DB.Super.Exec(ctx, `
		WITH rn AS (INSERT INTO runners (enterprise_id, org_id, class, name, token_hash, created_at)
			VALUES ($1, $2, 'standard', 'r1', decode(repeat('00', 32), 'hex'), $4) RETURNING id),
		r AS (INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, trust, status, created_at, finished_at)
			VALUES ($1, $3, 1, '.hagane/workflows/ci.yml', 'CI', 'push', 'refs/heads/main', repeat('a', 40), repeat('a', 40), 'trusted', 'success', $4, $4)
			RETURNING id),
		j AS (INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, status, created_at)
			SELECT r.id, $1, $3, 'test', 'test', '{}', '{ubuntu}', 'standard', 'success', $4 FROM r RETURNING id),
		k AS (INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, status, log_lines, started_at, stopped_at, updated_at)
			SELECT j.id, $1, $3, 1, rn.id, 'success', 2, $4, $4, $4 FROM j, rn RETURNING id)
		INSERT INTO job_log_lines (task_id, idx, at, content) SELECT k.id, i, $4, 'line ' || i FROM k, generate_series(0, 1) i`,
		fixture.EnterpriseAcme, fixture.OrgAcme, fixture.RepoWidgets, fixture.Now); err != nil {
		t.Fatal(err)
	}
}

func TestOrgExport(t *testing.T) {
	t.Parallel()
	h := newExportHarness(t, 0)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	secret, lfs := h.seed()

	// Owners only, and not agents.
	r, err := bob.CreateOrgExportWithResponse(ctx, "acme", client.CreateOrgExport{})
	want(t, "bob exports", r, err, 403)
	r, err = alice.CreateOrgExportWithResponse(ctx, "acme", client.CreateOrgExport{})
	want(t, "alice exports", r, err, 202)
	x := *r.JSON202
	if x.State != client.ExportQueued || len(x.Parts) != 0 {
		t.Errorf("queued: %+v", x)
	}
	again, err := alice.CreateOrgExportWithResponse(ctx, "acme", client.CreateOrgExport{})
	want(t, "a second at once", again, err, 409)

	h.run()
	x = h.get(alice, x.Id)
	if x.State != client.ExportFinished || x.Error != "" || len(x.Parts) != 1 || x.Units != 8 || x.UnitsDone != 8 || x.ExpiresAt == nil ||
		!x.ExpiresAt.Equal(fixture.Now.Add(export.DefaultKeep)) {
		t.Fatalf("finished: %+v", x)
	}
	u := h.download(fixture.TokenAlice, x)

	// The manifest lists every file, with its hash.
	var m export.Manifest
	u.json(t, "manifest.json", &m)
	if m.Format != export.Format || m.Version != export.Version || m.Org != "acme" || m.Parts != 1 || m.ID != x.Id {
		t.Errorf("manifest: %+v", m)
	}
	listed := map[string]bool{}
	for _, f := range m.Files {
		listed[f.Path] = true
		sum := sha256.Sum256(u[f.Path])
		if hex.EncodeToString(sum[:]) != f.SHA256 || int64(len(u[f.Path])) != f.Size {
			t.Errorf("%s: not as listed", f.Path)
		}
	}
	for p := range u {
		if !listed[p] && p != "manifest.json" {
			t.Errorf("%s isn't in the manifest", p)
		}
	}
	if m.Counts["repos"] != 3 || m.Counts["issues"] < 2 || m.Counts["blobs"] != 3 || len(m.Missing) != 0 {
		t.Errorf("counts: %v, missing %v", m.Counts, m.Missing)
	}

	// Every field written is described in the reference.
	described(t, u)

	// The org and its people.
	var org map[string]any
	u.json(t, "org.json", &org)
	if org["login"] != "acme" {
		t.Errorf("org.json: %v", org)
	}
	logins := map[string]map[string]any{}
	for _, p := range u.lines(t, "members.jsonl") {
		logins[p["login"].(string)] = p
	}
	if logins["alice"]["role"] != "owner" || logins["bob"] == nil {
		t.Errorf("members: %v", logins)
	}

	// Each repo, with its history and what's said about it.
	for _, name := range []string{"widgets", "site", "handbook"} {
		var repo map[string]any
		u.json(t, "repos/"+name+"/repo.json", &repo)
		if repo["name"] != name {
			t.Errorf("%s: %v", name, repo)
		}
	}
	if b := string(u["repos/widgets/git.bundle"]); !strings.HasPrefix(b, "# v2 git bundle") || !strings.Contains(b, "refs/heads/feature/x") {
		t.Errorf("bundle: %q", b)
	}
	var hidden, pull map[string]any
	for _, i := range u.lines(t, "repos/widgets/issues.jsonl") {
		switch {
		case i["number"] == float64(secret):
			hidden = i
		case i["kind"] == "pull":
			pull = i
		}
	}
	if hidden == nil || hidden["confidential"] != true || !strings.Contains(hidden["body"].(string), secretWord) || hidden["author"] != "bob" {
		t.Errorf("the confidential issue: %v", hidden)
	}
	if p, _ := pull["pull"].(map[string]any); p == nil || p["head_ref"] != "feature/x" || p["base_ref"] != "main" {
		t.Errorf("the pull request: %v", pull)
	}
	if c := u.lines(t, "repos/widgets/comments.jsonl"); len(c) != 1 || c[0]["issue"] != float64(secret) || c[0]["author"] != "bob" {
		t.Errorf("comments: %v", c)
	}
	if rv := u.lines(t, "repos/widgets/reviews.jsonl"); len(rv) != 1 || rv[0]["state"] != "approved" || rv[0]["author"] != "alice" {
		t.Errorf("reviews: %v", rv)
	}
	if rl := u.lines(t, "repos/widgets/releases.jsonl"); len(rl) != 1 || rl[0]["tag"] != "v1.0" {
		t.Errorf("releases: %v", rl)
	}

	// Files: each record names its blob, there once.
	blob := func(kind, field, want string) {
		t.Helper()
		recs := u.lines(t, "repos/widgets/"+kind+".jsonl")
		if len(recs) != 1 {
			t.Fatalf("%s: %v", kind, recs)
		}
		sum, _ := recs[0][field].(string)
		if got := string(u["blobs/sha256/"+sum]); got != want {
			t.Errorf("%s's blob %s: %q", kind, sum, got)
		}
	}
	blob("assets", "sha256", "a tarball")
	blob("attachments", "sha256", pngBytes)
	blob("lfs", "oid", "large file")
	if _, ok := u["blobs/sha256/"+lfs]; !ok {
		t.Errorf("no LFS blob")
	}

	// E2: settings, projects, chat, a run and the audit log.
	if v := u.lines(t, "variables.jsonl"); len(v) != 1 || v[0]["name"] != "REGION" || v[0]["value"] != "eu-west" {
		t.Errorf("variables: %v", v)
	}
	if s := u.lines(t, "secrets.jsonl"); len(s) != 1 || s[0]["name"] != "DEPLOY_KEY" || s[0]["value"] != nil {
		t.Errorf("secrets: %v", s)
	}
	if w := u.lines(t, "webhooks.jsonl"); len(w) != 1 || w[0]["has_secret"] != true || w[0]["url"] != "https://hooks.example.com/acme" {
		t.Errorf("webhooks: %v", w)
	}
	if e := u.lines(t, "repos/widgets/environments.jsonl"); len(e) != 1 || e[0]["name"] != "production" || fmt.Sprint(e[0]["secrets"]) != "[TOKEN]" {
		t.Errorf("environments: %v", e)
	}
	var proj map[string]any
	u.json(t, "projects/1/project.json", &proj)
	if proj["title"] != "Roadmap" {
		t.Errorf("project: %v", proj)
	}
	var general string
	for _, c := range u.lines(t, "chat/conversations.jsonl") {
		if c["kind"] == "direct" {
			t.Errorf("a direct conversation was exported: %v", c)
		}
		if c["name"] == "general" {
			general, _ = c["id"].(string)
		}
	}
	if msgs := u.lines(t, "chat/"+general+"/messages.jsonl"); len(msgs) != 1 || msgs[0]["body"] != "hello, general" || msgs[0]["author"] != "alice" {
		t.Errorf("messages: %v", msgs)
	}
	if _, ok := u["repos/widgets/runs.jsonl"]; ok {
		t.Errorf("runs exported without being asked for")
	}
	if rs := u.lines(t, "audit/records.jsonl"); len(rs) == 0 {
		t.Errorf("no audit records")
	}

	// The audit log checks without Hagane, and tampering shows.
	dir := u.write(t)
	ver, err := export.Verify(dir)
	if err != nil || len(ver.Problems) != 0 || ver.Records == 0 || ver.Chain.Enterprise == "" {
		t.Fatalf("verify: %+v %v", ver, err)
	}
	tamper := func(what string, change func(r map[string]any)) {
		t.Helper()
		recs := u.lines(t, "audit/records.jsonl")
		change(recs[len(recs)-1])
		var b bytes.Buffer
		for _, r := range recs {
			j, _ := json.Marshal(r)
			b.Write(append(j, '\n'))
		}
		d := u.write(t)
		if err := os.WriteFile(filepath.Join(d, "audit", "records.jsonl"), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if v, err := export.Verify(d); err != nil || len(v.Problems) == 0 {
			t.Errorf("%s: verified anyway (%v)", what, err)
		}
	}
	tamper("an event changed", func(r map[string]any) { r["event"] = "org.nothing" })
	tamper("the text changed", func(r map[string]any) {
		r["canonical"] = strings.Replace(r["canonical"].(string), "alice", "mallory", 1)
	})
	tamper("the hash changed", func(r map[string]any) { r["hash"] = strings.Repeat("0", 64) })

	// Secrets' values never leave, nor credentials.
	for p, b := range u {
		if bytes.Contains(b, []byte("hunter2")) || bytes.Contains(b, []byte(fixture.TokenAlice)) {
			t.Errorf("%s holds a secret", p)
		}
	}

	// Every step is audited, downloads too.
	var events []string
	for _, a := range h.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "org.export.") {
			events = append(events, a.Event)
			if a.Resource != "export:"+x.Id.String() || a.Actor != "alice" {
				t.Errorf("audited: %+v", a)
			}
		}
	}
	if strings.Join(events, " ") != "org.export.created org.export.downloaded" {
		t.Errorf("audit: %v", events)
	}
	l, err := alice.ListOrgExportsWithResponse(ctx, "acme", nil)
	want(t, "list", l, err, 200)
	if len(l.JSON200.Items) != 1 || l.JSON200.Items[0].Id != x.Id {
		t.Errorf("list: %+v", l.JSON200.Items)
	}
	if l, err := bob.ListOrgExportsWithResponse(ctx, "acme", nil); err != nil || l.StatusCode() != 403 {
		t.Errorf("bob lists: %v %v", l.StatusCode(), err)
	}

	// Deleted, its parts go from storage, and it can't be downloaded.
	d, err := alice.DeleteOrgExportWithResponse(ctx, "acme", x.Id)
	want(t, "delete", d, err, 204)
	h.run()
	if x := h.get(alice, x.Id); x.State != client.ExportDeleted || x.DeletedAt == nil || len(x.Parts) != 0 {
		t.Errorf("deleted: %+v", x)
	}
	var left int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM org_export_blobs`).Scan(&left); err != nil || left != 0 {
		t.Errorf("blobs recorded: %d %v", left, err)
	}
	part, err := alice.DownloadOrgExportPartWithResponse(ctx, "acme", x.Id, 1)
	if err != nil || part.StatusCode() != 404 {
		t.Errorf("a deleted part: %v %v", part.StatusCode(), err)
	}
}

// flaky fails the nth bundle asked for, once.
type flaky struct {
	export.Bundles
	n, calls int
}

func (f *flaky) Bundle(ctx context.Context, repo string, gid int64) (io.ReadCloser, error) {
	f.calls++
	if f.calls == f.n {
		return nil, errors.New("gitdb went away")
	}
	return f.Bundles.Bundle(ctx, repo, gid)
}

// An export in small parts, stopped partway, carries on from the part
// after the last it finished, and writes each blob once.
func TestOrgExportParts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	eh := exportHarness{h, t, nil}
	eh.seed()
	// An artifact in two blocks, and an image the registry doesn't have:
	// this server has none.
	for i, b := range []string{"half ", "and half"} {
		if err := h.srv.Blobs.Put(ctx, "artifacts/test/"+strconv.Itoa(i), strings.NewReader(b), int64(len(b))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `
		WITH a AS (INSERT INTO workflow_artifacts (enterprise_id, org_id, repo_id, run_id, job_id, attempt, name, status, content_type, size, blocks, created_at, expires_at)
			SELECT r.enterprise_id, $1, r.repo_id, r.id, j.id, 1, 'coverage', 'uploaded', 'text/plain', 13, '{b0,b1}', $3::timestamptz, $3::timestamptz + interval '90 days'
			FROM workflow_runs r JOIN workflow_jobs j ON j.run_id = r.id WHERE r.repo_id = $2 AND r.number = 1 RETURNING id)
		INSERT INTO artifact_blocks (artifact_id, block_id, size, blob_key)
		SELECT a.id, 'b' || i, CASE i WHEN 0 THEN 5 ELSE 8 END, 'artifacts/test/' || i FROM a, generate_series(0, 1) i`,
		fixture.OrgAcme, fixture.RepoWidgets, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `
		WITH p AS (INSERT INTO packages (repo_id, image, created_at) VALUES ($1, 'app', $2) RETURNING id)
		INSERT INTO package_manifests (package_id, digest, media_type, size, created_at)
		SELECT p.id, 'sha256:' || repeat('b', 64), 'application/vnd.oci.image.manifest.v1+json', 100, $2 FROM p`,
		fixture.RepoWidgets, fixture.Now); err != nil {
		t.Fatal(err)
	}
	now := fixture.Now
	git := &flaky{Bundles: h.srv.Git, n: 3}
	eh.w = export.New(export.Options{Pool: h.srv.DB.App, Blobs: h.srv.Blobs, Bundles: git, PartSize: 1, TempDir: t.TempDir(),
		Now: func() time.Time { return now }})
	r, err := alice.CreateOrgExportWithResponse(ctx, "acme", client.CreateOrgExport{Include: &[]client.ExportInclude{client.ExportIncludeRuns, client.ExportIncludeArtifacts, client.ExportIncludePackages}})
	want(t, "export", r, err, 202)
	id := r.JSON202.Id

	eh.run()
	x := eh.get(alice, id)
	if x.State != client.ExportRunning || x.UnitsDone != 3 || x.Error == "" || len(x.Parts) != 0 {
		t.Fatalf("after the failure: %+v", x)
	}
	var before []string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT array_agg(key || ' ' || sha256 ORDER BY n) FROM org_export_parts WHERE export_id = $1`, id).
		Scan(&before); err != nil || len(before) != 3 {
		t.Fatalf("parts before: %v %v", before, err)
	}

	now = now.Add(time.Hour)
	eh.run()
	x = eh.get(alice, id)
	if x.State != client.ExportFinished || len(x.Parts) != 8 || x.Error != "" {
		t.Fatalf("finished: %+v", x)
	}
	var after []string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT array_agg(key || ' ' || sha256 ORDER BY n) FROM org_export_parts WHERE export_id = $1`, id).
		Scan(&after); err != nil || strings.Join(after[:3], ",") != strings.Join(before, ",") {
		t.Errorf("the parts done before were written again: %v, then %v", before, after)
	}
	u := eh.download(fixture.TokenAlice, x)
	var m export.Manifest
	u.json(t, "manifest.json", &m)
	if m.Parts != 8 || m.Counts["repos"] != 3 || m.Counts["blobs"] != 4 || m.Counts["issues"] < 2 || len(m.Files) != len(u)-1 {
		t.Errorf("manifest: parts %d, counts %v, %d files of %d", m.Parts, m.Counts, len(m.Files), len(u))
	}
	parts := map[int]bool{}
	for _, f := range m.Files {
		parts[f.Part] = true
	}
	if len(parts) != 8 {
		t.Errorf("files in parts %v", parts)
	}
	// The opt-in: the run, and its log beside it.
	runs := u.lines(t, "repos/widgets/runs.jsonl")
	if len(runs) != 1 || runs[0]["name"] != "CI" {
		t.Fatalf("runs: %v", runs)
	}
	tries := runs[0]["jobs"].([]any)[0].(map[string]any)["tries"].([]any)
	log, _ := tries[0].(map[string]any)["log"].(string)
	if got := string(u["repos/widgets/"+log]); !strings.Contains(got, " line 0\n") || !strings.HasSuffix(got, " line 1\n") {
		t.Errorf("log %s: %q", log, got)
	}
	arts := u.lines(t, "repos/widgets/artifacts.jsonl")
	if len(arts) != 1 || string(u["blobs/sha256/"+fmt.Sprint(arts[0]["sha256"])]) != "half and half" {
		t.Errorf("artifacts: %v", arts)
	}
	if pk := u.lines(t, "repos/widgets/packages.jsonl"); len(pk) != 1 || pk[0]["image"] != "app" {
		t.Errorf("packages: %v", pk)
	}
	if len(m.Missing) != 1 || m.Missing[0].Kind != "packages" || m.Missing[0].Name != "app@sha256:"+strings.Repeat("b", 64) {
		t.Errorf("missing: %+v", m.Missing)
	}
	described(t, u)
}

// described checks that each record's fields, and a pull request's, are in
// its file's section of docs/reference/export-format.md.
func described(t *testing.T, u unpacked) {
	t.Helper()
	ref, err := os.ReadFile("../../docs/reference/export-format.md")
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]map[string]bool{}
	var section string
	heading, cell := regexp.MustCompile("^## `([^`]+)`"), regexp.MustCompile("^\\| `([a-z0-9_]+)` \\|")
	for _, l := range strings.Split(string(ref), "\n") {
		if m := heading.FindStringSubmatch(l); m != nil {
			section = m[1]
			fields[section] = map[string]bool{}
		} else if m := cell.FindStringSubmatch(l); m != nil && section != "" {
			fields[section][m[1]] = true
		}
	}
	repo, project, chat := regexp.MustCompile(`^repos/[^/]+/`), regexp.MustCompile(`^projects/[0-9]+/`), regexp.MustCompile(`^chat/[0-9a-f-]{36}/`)
	for path := range u {
		if strings.HasPrefix(path, "blobs/") || strings.HasSuffix(path, ".bundle") || strings.HasSuffix(path, ".log") || path == "avatar" {
			continue
		}
		key := repo.ReplaceAllString(path, "repos/<name>/")
		key = project.ReplaceAllString(key, "projects/<number>/")
		key = chat.ReplaceAllString(key, "chat/<id>/")
		want, ok := fields[key]
		if !ok {
			t.Errorf("%s isn't in the reference", key)
			continue
		}
		var recs []map[string]any
		if strings.HasSuffix(path, ".jsonl") {
			recs = u.lines(t, path)
		} else {
			var m map[string]any
			u.json(t, path, &m)
			recs = []map[string]any{m}
		}
		for _, r := range recs {
			if p, ok := r["pull"].(map[string]any); ok {
				for k := range p {
					r["pull."+k] = true
				}
			}
			for k := range r {
				if k, sub := strings.CutPrefix(k, "pull."); sub {
					if !want[k] {
						t.Errorf("%s: pull.%s isn't described", key, k)
					}
					continue
				}
				if !want[k] {
					t.Errorf("%s: %s isn't described", key, k)
				}
			}
		}
	}
}
