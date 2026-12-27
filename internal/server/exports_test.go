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
	return h.get2(c, "acme", id)
}

func (h exportHarness) get2(c *client.ClientWithResponses, org string, id uuid.UUID) client.OrgExport {
	h.t.Helper()
	r, err := c.GetOrgExportWithResponse(ctx, org, id)
	want(h.t, "get the export", r, err, 200)
	return *r.JSON200
}

// download fetches every part as token and unpacks them, checking each
// part's hash against the one listed.
func (h exportHarness) download(token string, x client.OrgExport) unpacked {
	h.t.Helper()
	return h.download2(token, "acme", x)
}

func (h exportHarness) download2(token, org string, x client.OrgExport) unpacked {
	h.t.Helper()
	out := unpacked{}
	for _, p := range x.Parts {
		req, _ := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/api/v1/orgs/"+org+"/exports/"+x.Id.String()+"/parts/"+strconv.Itoa(p.N), nil)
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

// TestOrgExportRoundTrip exports an org, brings the export into an empty
// org, and exports that: the two are the same but for ids, the org's name
// and what E3 doesn't bring yet (docs/design/org-export.md).
func TestOrgExportRoundTrip(t *testing.T) {
	t.Parallel()
	h := newExportHarness(t, 0)
	alice := h.as(fixture.TokenAlice)
	secret, _ := h.seed()
	roundTripSeed(t, h, secret)
	first := h.exported(alice, "acme")

	co, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "acme-copy"})
	want(t, "new org", co, err, 201)
	im := export.NewImporter(export.ImportOptions{Pool: h.srv.DB.App, Blobs: h.srv.Blobs, Repos: h.srv.ExportRepos(), TempDir: t.TempDir(),
		Now: func() time.Time { return fixture.Now }})
	r, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-copy", client.CreateOrgExportImport{FromExport: &first.id})
	want(t, "import", r, err, 202)
	for range 10 {
		if worked, err := im.Once(ctx); err != nil {
			t.Fatal(err)
		} else if !worked {
			break
		}
	}
	g, err := alice.GetOrgExportImportWithResponse(ctx, "acme-copy", r.JSON202.Id)
	want(t, "import", g, err, 200)
	if x := g.JSON200; x.State != client.ExportImportFinished || x.Error != "" || x.People["same"] == 0 || x.People["unmapped"] != 0 || x.UnitsDone != x.Units {
		t.Fatalf("import: %+v", x)
	}
	second := h.exported(alice, "acme-copy")

	// A conversation's messages are in a directory named by its id: the
	// two exports list their conversations in the same order.
	convs := func(u unpacked) []string {
		var ids []string
		for _, c := range u.lines(t, "chat/conversations.jsonl") {
			ids = append(ids, fmt.Sprint(c["id"]))
		}
		return ids
	}
	there, back := map[string]string{}, map[string]string{}
	if a, b := convs(first.u), convs(second.u); len(a) == len(b) {
		for i := range a {
			there["chat/"+a[i]+"/messages.jsonl"], back["chat/"+b[i]+"/messages.jsonl"] = "chat/"+b[i]+"/messages.jsonl", "chat/"+a[i]+"/messages.jsonl"
		}
	} else {
		t.Errorf("conversations: %d, then %d", len(a), len(b))
	}
	at := func(m map[string]string, p string) string {
		if q, ok := m[p]; ok {
			return q
		}
		return p
	}

	compared := 0
	for p, b := range first.u {
		if !roundTrips(p) {
			continue
		}
		compared++
		a, c := normal(t, p, unsaid(t, p, b), "acme"), normal(t, p, unsaid(t, p, second.u[at(there, p)]), "acme-copy")
		if a != c {
			t.Errorf("%s differs after a round trip:\n%s", p, lineDiff(a, c))
		}
	}
	for p := range second.u {
		if _, ok := first.u[at(back, p)]; !ok && roundTrips(p) {
			t.Errorf("%s is new after a round trip", p)
		}
	}
	// Three repos' files, the org's settings, a project, chat and the
	// blobs: not a vacuous comparison.
	// A repo's own settings are exported: their org_id is NULL.
	for f, want := range map[string]string{"repos/widgets/rulesets.jsonl": `"no force"`, "repos/widgets/webhooks.jsonl": "hooks.example.com/widgets"} {
		if !strings.Contains(string(first.u[f]), want) || !strings.Contains(string(second.u[f]), want) {
			t.Errorf("%s: %s, then %s", f, first.u[f], second.u[f])
		}
	}
	if compared < 50 || len(first.u["repos/widgets/issues.jsonl"]) == 0 || len(first.u["repos/widgets/git.bundle"]) == 0 {
		t.Errorf("compared %d files", compared)
	}
	for _, p := range []string{"variables.jsonl", "rulesets.jsonl", "avatar", "projects/1/items.jsonl", "projects/1/views.jsonl",
		"chat/attachments.jsonl", "security/findings.jsonl", "repos/widgets/variables.jsonl", "repos/widgets/environments.jsonl",
		"repos/widgets/statuses.jsonl", "repos/widgets/checks.jsonl", "repos/widgets/workflows.jsonl", "repos/widgets/trusted.jsonl"} {
		if len(bytes.TrimSpace(first.u[p])) == 0 {
			t.Errorf("%s: nothing to compare", p)
		}
	}
	if n := len(first.u.lines(t, "chat/conversations.jsonl")); n < 2 {
		t.Errorf("%d conversations", n)
	}

	// A webhook's secret didn't come, so it came inactive.
	if w := second.u.lines(t, "webhooks.jsonl"); len(w) != 1 || w[0]["active"] != false || w[0]["url"] != "https://hooks.example.com/acme" {
		t.Errorf("webhooks after a round trip: %v", w)
	}

	// What has no home here is said, with why.
	left := map[string]int64{}
	for _, l := range g.JSON200.LeftOut {
		left[l.Kind] = l.Count
		if l.Why == "" {
			t.Errorf("left out without a reason: %+v", l)
		}
	}
	for k, n := range map[string]int64{"secrets": 2, "runners": 1, "webhooks": 2, "deploy_keys": 1, "schedules": 1, "freezes": 1} {
		if left[k] != n {
			t.Errorf("left out %d %s, want %d (%v)", left[k], k, n, g.JSON200.LeftOut)
		}
	}

	// The audit log came as evidence, each record as it was, and its chain;
	// none of it is the new org's own log.
	records := first.u.lines(t, "audit/records.jsonl")
	var seqs []int64
	var chain []byte
	var mine int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT coalesce(array_agg(seq ORDER BY seq), '{}'),
			(SELECT chain FROM org_imported_audit_chains WHERE import_id = $1),
			(SELECT count(*) FROM audit_log a JOIN orgs o ON o.id = a.org_id WHERE o.login = 'acme-copy' AND a.seq IN (SELECT seq FROM org_imported_audit WHERE import_id = $1))
		FROM org_imported_audit WHERE import_id = $1`, r.JSON202.Id).Scan(&seqs, &chain, &mine); err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 || len(seqs) != len(records) || mine != 0 {
		t.Errorf("audit evidence: %d records of %d, %d in the org's own log", len(seqs), len(records), mine)
	}
	for i, rec := range records {
		if i < len(seqs) && rec["seq"] != float64(seqs[i]) {
			t.Errorf("audit evidence %d: seq %d, the export's %v", i, seqs[i], rec["seq"])
		}
	}
	var c1, c2 map[string]any
	first.u.json(t, "audit/chain.json", &c1)
	if err := json.Unmarshal(chain, &c2); err != nil || fmt.Sprint(c1) != fmt.Sprint(c2) {
		t.Errorf("audit chain: %s, the export's %v (%v)", chain, c1, err)
	}
}

// roundTripSeed gives acme more of what E3 brings back than seed does:
// a team, settings of the org's and widgets', a project's fields, items
// and views, chat with a reply, an edit, a reaction, a file and an issue's
// thread, a finding with a freeze, and the org's avatar.
func roundTripSeed(t *testing.T, h exportHarness, issue int64) {
	t.Helper()
	at := fixture.Now
	file := "chat file bytes"
	key := "attachments/chat/seeded/" + uuid.NewString()
	if err := h.srv.Blobs.Put(ctx, key, strings.NewReader(file), int64(len(file))); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`WITH t AS (INSERT INTO teams (enterprise_id, org_id, slug, name, description, created_at, updated_at)
			VALUES ($1, $2, 'core', 'Core', 'the core team', $4, $4) RETURNING id)
		INSERT INTO team_members (team_id, principal_id, role) SELECT id, $6, 'member' FROM t`,
		`INSERT INTO actions_variables (enterprise_id, org_id, repo_id, name, value, created_at, updated_at, updated_by)
		VALUES ($1, $2, $3, 'STAGE', 'prod', $4, $4, $5)`,
		`INSERT INTO rulesets (enterprise_id, org_id, name, target, enforcement, ref_include, rules, bypass, created_by, created_at, updated_at)
		VALUES ($1, $2, 'protect main', 'branch', 'active', '{refs/heads/main}', '[{"type": "deletion"}]', '[{"kind": "role", "name": "owner"}]', $5, $4, $4)`,
		// A repo's own ruleset and webhook, whose org_id is NULL.
		`INSERT INTO rulesets (enterprise_id, repo_id, name, target, enforcement, ref_include, rules, bypass, created_by, created_at, updated_at)
		VALUES ($1, $3, 'no force', 'branch', 'evaluate', '{refs/heads/main}', '[{"type": "non_fast_forward"}]', '[]', $5, $4, $4)`,
		`INSERT INTO webhooks (enterprise_id, repo_id, url, secret, events, active, format, created_by, created_at, updated_at)
		VALUES ($1, $3, 'https://hooks.example.com/widgets', 'hgs1:', '{push}', true, 'hagane', $5, $4, $4)`,
		`INSERT INTO environment_reviewers (environment_id, principal_id) SELECT id, $5 FROM environments WHERE repo_id = $3 AND name = 'production'`,
		`INSERT INTO environment_reviewers (environment_id, team_id) SELECT e.id, t.id FROM environments e, teams t
		WHERE e.repo_id = $3 AND e.name = 'production' AND t.org_id = $2 AND t.slug = 'core'`,
		`INSERT INTO environment_inputs (environment_id, kind, name, value, created_at, updated_at, updated_by)
		SELECT id, 'variable', 'URL', 'https://example.com', $4, $4, $5 FROM environments WHERE repo_id = $3 AND name = 'production'`,
		`INSERT INTO deploy_keys (enterprise_id, repo_id, title, public_key, fingerprint, gitdb_id, created_by, created_at)
		VALUES ($1, $3, 'ci', 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExport', 'SHA256:export-round-trip', 990001, $5, $4)`,
		`INSERT INTO commit_statuses (repo_id, sha, context, state, description, creator_id, created_at)
		VALUES ($3, repeat('a', 40), 'ci/test', 'success', 'passed', $6, $4), ($3, repeat('a', 40), 'ci/lint', 'failure', '', $6, $4 + interval '1 second')`,
		`INSERT INTO check_runs (repo_id, head_sha, name, status, conclusion, title, creator_id, started_at, completed_at, created_at, updated_at)
		VALUES ($3, repeat('a', 40), 'build', 'completed', 'success', 'Built', $6, $4, $4, $4, $4),
			($3, repeat('b', 40), 'deploy', 'queued', '', '', $6, NULL, NULL, $4, $4)`,
		`INSERT INTO workflow_settings (repo_id, workflow, disabled_at, disabled_by) VALUES ($3, '.hagane/workflows/nightly.yml', $4, $5)`,
		`INSERT INTO workflow_schedules (enterprise_id, repo_id, workflow, cron, sha, actor_id, next_at)
		VALUES ($1, $3, '.hagane/workflows/ci.yml', '0 3 * * *', repeat('a', 40), $5, $4)`,
		`INSERT INTO actions_trust (repo_id, principal_id, granted_by, created_at) VALUES ($3, $6, $5, $4)`,
		// The project: a text field and an iteration's, an item of each
		// kind of value, each with one, and a view's rank and limits.
		`UPDATE project_workflows SET enabled = false WHERE kind = 'item_added' AND project_id = (SELECT id FROM projects WHERE org_id = $2 AND number = 1)`,
		`INSERT INTO project_fields (project_id, name, kind, position, created_at, updated_at)
		SELECT id, 'Notes', 'text', 1, $4, $4 FROM projects WHERE org_id = $2 AND number = 1`,
		`INSERT INTO project_fields (project_id, name, kind, iteration, position, created_at, updated_at)
		SELECT id, 'Sprint', 'iteration', jsonb_build_object('duration', 14, 'iterations',
			jsonb_build_array(jsonb_build_object('id', gen_random_uuid(), 'title', 'Sprint 1', 'start_date', '2026-12-14', 'duration', 14))), 2, $4, $4
		FROM projects WHERE org_id = $2 AND number = 1`,
		`INSERT INTO project_repos (project_id, repo_id, linked_by, linked_at) SELECT id, $3, $5, $4 FROM projects WHERE org_id = $2 AND number = 1`,
		`INSERT INTO project_teams (project_id, team_id, role, created_at) SELECT p.id, t.id, 'write', $4 FROM projects p, teams t
		WHERE p.org_id = $2 AND p.number = 1 AND t.org_id = $2 AND t.slug = 'core'`,
		`WITH p AS (SELECT id FROM projects WHERE org_id = $2 AND number = 1),
		it AS (INSERT INTO project_items (project_id, draft_title, draft_body, rank, creator_id, created_at, updated_at)
			SELECT id, 'Plan', 'the details', 1024, $5, $4, $4 FROM p RETURNING id, project_id)
		INSERT INTO project_item_values (item_id, field_id, project_id, option_id, updated_at)
		SELECT it.id, f.id, it.project_id, (f.options->0->>'id')::uuid, $4 FROM it JOIN project_fields f ON f.project_id = it.project_id AND f.name = 'Status'`,
		`WITH p AS (SELECT id FROM projects WHERE org_id = $2 AND number = 1),
		it AS (INSERT INTO project_items (project_id, issue_id, rank, creator_id, created_at, updated_at)
			SELECT p.id, i.id, 2048, $5, $4, $4 FROM p, issues i WHERE i.repo_id = $3 AND i.number = $7 RETURNING id, project_id)
		INSERT INTO project_item_values (item_id, field_id, project_id, text_value, updated_at)
		SELECT it.id, f.id, it.project_id, 'later', $4 FROM it JOIN project_fields f ON f.project_id = it.project_id AND f.name = 'Notes'`,
		`WITH p AS (SELECT id FROM projects WHERE org_id = $2 AND number = 1),
		it AS (INSERT INTO project_items (project_id, draft_title, rank, created_at, updated_at)
			SELECT id, 'Sprint work', 3072, $4, $4 FROM p RETURNING id, project_id)
		INSERT INTO project_item_values (item_id, field_id, project_id, iteration_id, updated_at)
		SELECT it.id, f.id, it.project_id, (f.iteration->'iterations'->0->>'id')::uuid, $4 FROM it JOIN project_fields f ON f.project_id = it.project_id AND f.name = 'Sprint'`,
		`INSERT INTO project_view_ranks (view_id, item_id, project_id, rank)
		SELECT v.id, it.id, v.project_id, 10 FROM project_views v JOIN projects p ON p.id = v.project_id JOIN project_items it ON it.project_id = p.id
		WHERE p.org_id = $2 AND p.number = 1 AND v.number = 1 AND it.draft_title = 'Plan'`,
		`UPDATE project_views v SET column_limits = jsonb_build_object(f.options->0->>'id', 5), hidden_columns = ARRAY[f.options->2->>'id']
		FROM project_fields f, projects p WHERE p.org_id = $2 AND p.number = 1 AND v.project_id = p.id AND v.number = 1 AND f.project_id = p.id AND f.name = 'Status'`,
		// Chat: bob's reply to general's message, edited, with a file and
		// alice's reaction; and a thread on the issue.
		`WITH c AS (UPDATE conversations SET last_pos = last_pos + 1 WHERE org_id = $2 AND kind = 'channel' AND name = 'general' RETURNING id, last_pos),
		m AS (INSERT INTO chat_messages (conversation_id, author_id, body, reply_to, pos, created_at, edited_at)
			SELECT c.id, $6, 'see [it](/attachments/' || $8::uuid || ')', (SELECT x.id FROM chat_messages x WHERE x.conversation_id = c.id AND x.pos = 1),
				c.last_pos, $4 + interval '1 minute', $4 + interval '2 minutes' FROM c RETURNING id, conversation_id),
		e AS (INSERT INTO chat_message_edits (message_id, body, replaced_at) SELECT id, 'see it', $4 + interval '2 minutes' FROM m),
		a AS (INSERT INTO attachments (id, conversation_id, uploader_id, name, content_type, size, blob_key, created_at)
			SELECT $8, conversation_id, $6, 'notes.bin', 'application/octet-stream', $10, $9, $4 FROM m)
		INSERT INTO attachment_links (attachment_id, chat_message_id) SELECT $8, id FROM m`,
		`INSERT INTO chat_reactions (message_id, principal_id, content, created_at)
		SELECT m.id, $5, '+1', $4 FROM chat_messages m JOIN conversations c ON c.id = m.conversation_id WHERE c.org_id = $2 AND c.name = 'general' AND m.pos = 1`,
		`WITH i AS (SELECT id FROM issues WHERE repo_id = $3 AND number = $7),
		c AS (INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, issue_id, last_pos, created_at)
			SELECT id, 'thread', $1, $2, $3, id, 1, $4 + interval '1 hour' FROM i RETURNING id),
		m AS (INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at) SELECT id, $6, 'member', $4 + interval '1 hour' FROM c)
		INSERT INTO chat_messages (conversation_id, author_id, body, pos, created_at) SELECT id, $6, 'on the issue', 1, $4 + interval '1 hour' FROM c`,
		`DELETE FROM chat_notify_queue`,
		`WITH f AS (INSERT INTO security_findings (enterprise_id, org_id, rule_id, severity, group_key, mode, principal_id, first_at, last_at, count,
			evidence, response, state, note, raised_at)
			VALUES ($1, $2, 'impossible_travel', 'high', 'bob', 'notify', $6, $4, $4, 2, '{"from": "Oslo", "to": "Lima"}', 'notified', 'confirmed', 'seen', $4)
			RETURNING id)
		INSERT INTO org_freezes (enterprise_id, org_id, principal_id, frozen_at, frozen_by, finding_id, reason) SELECT $1, $2, $6, $4, $5, id, 'travel' FROM f`,
		`INSERT INTO avatars (org_id, enterprise_id, hash, image) VALUES ($2, $1, encode(sha256('\x89504e47'::bytea), 'hex'), '\x89504e47'::bytea)`,
	} {
		// Every statement is given every parameter, typed once here.
		params := `params AS (SELECT $1::uuid, $2::uuid, $3::uuid, $4::timestamptz, $5::uuid, $6::uuid, $7::bigint, $8::uuid, $9::text, $10::int)`
		if rest, ok := strings.CutPrefix(q, "WITH "); ok {
			q = "WITH " + params + ", " + rest
		} else {
			q = "WITH " + params + " " + q
		}
		if _, err := h.srv.DB.Super.Exec(ctx, q, fixture.EnterpriseAcme, fixture.OrgAcme, fixture.RepoWidgets, at, fixture.Alice, fixture.Bob, issue,
			uuid.New(), key, len(file)); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
}

// unsaid is an export's file without what doesn't come back, by design:
// an environment's secrets are named, and a workflow's schedules read from
// its file, only where they are set. Its records are written again, both
// exports' alike.
func unsaid(t *testing.T, p string, b []byte) []byte {
	t.Helper()
	if !strings.HasSuffix(p, "/environments.jsonl") && !strings.HasSuffix(p, "/workflows.jsonl") {
		return b
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		delete(m, "secrets")
		if _, ok := m["schedules"]; ok {
			delete(m, "schedules")
			if _, off := m["disabled_at"]; !off {
				continue
			}
		}
		j, _ := json.Marshal(m)
		out.Write(append(j, '\n'))
	}
	return out.Bytes()
}

type exportedOrg struct {
	id uuid.UUID
	u  unpacked
}

// exported exports org, and unpacks it.
func (h exportHarness) exported(c *client.ClientWithResponses, org string) exportedOrg {
	h.t.Helper()
	r, err := c.CreateOrgExportWithResponse(ctx, org, client.CreateOrgExport{})
	want(h.t, "export "+org, r, err, 202)
	h.run()
	x := h.get2(c, org, r.JSON202.Id)
	if x.State != client.ExportFinished {
		h.t.Fatalf("export of %s: %+v", org, x)
	}
	return exportedOrg{x.Id, h.download2(fixture.TokenAlice, org, x)}
}

// roundTrips says whether E3 brings a file back as it was. Not:
//   - org.json and manifest.json, which name the org and the export;
//   - secrets, whose values never leave, so none come back;
//   - runners, which register again with a token of the new Hagane's;
//   - webhooks, each of which has a secret, so each comes back inactive;
//   - deploy keys, registered with gitdb, and a key opens one repo;
//   - agent tasks, which ran where they were asked for, and aren't run again;
//   - freezes, decided here, not brought in;
//   - the audit log and its chain, kept as evidence and not the new org's
//     own log (TestOrgExportRoundTrip checks the evidence);
//   - the opt-ins, runs with their logs, artifacts and packages.
//
// An environment's secrets and a workflow's schedules are left out of the
// files that do come back (unsaid).
func roundTrips(p string) bool {
	switch p {
	case "roles.jsonl", "members.jsonl", "teams.jsonl", "variables.jsonl", "rulesets.jsonl", "avatar",
		"chat/conversations.jsonl", "chat/attachments.jsonl", "security/findings.jsonl":
		return true
	}
	if strings.HasPrefix(p, "projects/") || (strings.HasPrefix(p, "chat/") && strings.HasSuffix(p, "/messages.jsonl")) {
		return true
	}
	rest, ok := strings.CutPrefix(p, "repos/")
	if !ok {
		return strings.HasPrefix(p, "blobs/")
	}
	_, f, _ := strings.Cut(rest, "/")
	switch f {
	case "repo.json", "git.bundle", "labels.jsonl", "milestones.jsonl", "issues.jsonl", "comments.jsonl", "events.jsonl", "refs.jsonl",
		"reactions.jsonl", "reviews.jsonl", "review_comments.jsonl", "releases.jsonl", "assets.jsonl", "attachments.jsonl", "lfs.jsonl",
		"variables.jsonl", "rulesets.jsonl", "environments.jsonl", "statuses.jsonl", "checks.jsonl", "workflows.jsonl", "trusted.jsonl":
		return true
	}
	return false
}

var uuidRE = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// normal is a file with its ids numbered by where they first appear, and
// the org's login as one.
func normal(t *testing.T, p string, b []byte, org string) string {
	t.Helper()
	s := strings.ReplaceAll(string(b), `"`+org+`/`, `"ORG/`)
	s = strings.ReplaceAll(s, `/`+org+`/`, `/ORG/`)
	seen := map[string]string{}
	return uuidRE.ReplaceAllStringFunc(s, func(id string) string {
		if n, ok := seen[id]; ok {
			return n
		}
		seen[id] = fmt.Sprintf("ID%d", len(seen)+1)
		return seen[id]
	})
}

func lineDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	var out []string
	for i := 0; i < max(len(al), len(bl)); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			out = append(out, "- "+x, "+ "+y)
		}
	}
	return strings.Join(out, "\n")
}

// TestOrgExportImportUpload brings an export in by uploading its parts.
// Its manifest names this enterprise, but nobody is matched by login: an
// uploaded export's people are whoever its maker wrote.
func TestOrgExportImportUpload(t *testing.T) {
	t.Parallel()
	h := newExportHarness(t, 1) // a part per unit
	alice := h.as(fixture.TokenAlice)
	h.seed()
	r, err := alice.CreateOrgExportWithResponse(ctx, "acme", client.CreateOrgExport{})
	want(t, "export", r, err, 202)
	h.run()
	x := h.get(alice, r.JSON202.Id)
	// The list has a finished export's parts, to download from it.
	if l, _ := alice.ListOrgExportsWithResponse(ctx, "acme", nil); l.JSON200 == nil || len(l.JSON200.Items) == 0 || len(l.JSON200.Items[0].Parts) != len(x.Parts) {
		t.Errorf("acme's exports: %s", l.Body)
	}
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

	// Into an org with repos, never; and from_export or parts, one of them.
	busy, err := alice.CreateOrgExportImportWithResponse(ctx, "acme", client.CreateOrgExportImport{Parts: new(1)})
	want(t, "into acme", busy, err, 409)
	co, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "acme-up"})
	want(t, "new org", co, err, 201)
	none, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-up", client.CreateOrgExportImport{})
	want(t, "neither", none, err, 400)
	both, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-up", client.CreateOrgExportImport{Parts: new(1), FromExport: &x.Id})
	want(t, "both", both, err, 400)

	// Only those who may export an org bring its export in: bob owns an
	// empty org of his own, but can't export acme.
	bob := h.as(fixture.TokenBob)
	bo, err := alice.CreateOrganizationWithResponse(ctx, "acme", client.CreateOrganization{Login: "bobs"})
	want(t, "bob's org", bo, err, 201)
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT o.id, $1, r.id FROM orgs o, roles r WHERE o.login = 'bobs' AND r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Bob); err != nil {
		t.Fatal(err)
	}
	stolen, err := bob.CreateOrgExportImportWithResponse(ctx, "bobs", client.CreateOrgExportImport{FromExport: &x.Id})
	want(t, "acme's export into bob's org", stolen, err, 404)
	c, err := alice.CreateOrgExportImportWithResponse(ctx, "acme-up", client.CreateOrgExportImport{Parts: new(len(parts))})
	want(t, "import", c, err, 202)
	id := c.JSON202.Id
	if c.JSON202.State != client.ExportImportUploading {
		t.Fatalf("import: %+v", c.JSON202)
	}
	put := func(n int, b []byte) int {
		t.Helper()
		u, err := alice.UploadOrgExportImportPartWithBodyWithResponse(ctx, "acme-up", id, n, "application/x-tar", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		return u.StatusCode()
	}
	if got := put(len(parts)+1, parts[0]); got != 400 {
		t.Errorf("a part past the last: %d", got)
	}
	if len(parts) < 3 {
		t.Fatalf("%d parts", len(parts))
	}
	// A part sent twice keeps the second.
	if got := put(1, []byte("not a tar")); got != 204 {
		t.Errorf("part 1: %d", got)
	}
	for i, b := range parts {
		if got := put(i+1, b); got != 204 {
			t.Fatalf("part %d: %d", i+1, got)
		}
	}
	if got := put(1, parts[0]); got != 409 {
		t.Errorf("a part after the last: %d", got)
	}
	im := export.NewImporter(export.ImportOptions{Pool: h.srv.DB.App, Blobs: h.srv.Blobs, Repos: h.srv.ExportRepos(), TempDir: t.TempDir(),
		Now: func() time.Time { return fixture.Now }})
	for range 20 {
		if worked, err := im.Once(ctx); err != nil {
			t.Fatal(err)
		} else if !worked {
			break
		}
	}
	g, err := alice.GetOrgExportImportWithResponse(ctx, "acme-up", id)
	want(t, "import", g, err, 200)
	if v := g.JSON200; v.State != client.ExportImportFinished || v.People["same"] != 0 || v.People["unmapped"] == 0 {
		t.Fatalf("import: %+v", v)
	}
	// Issues' authors are import identities, not the accounts of the same logins.
	var named, accounts int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE i.import_author_id IS NOT NULL), count(*) FILTER (WHERE i.author_id IS NOT NULL)
		FROM issues i JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id WHERE o.login = 'acme-up'`).Scan(&named, &accounts); err != nil {
		t.Fatal(err)
	}
	if named == 0 || accounts != 0 {
		t.Errorf("issues: %d by import identities, %d by accounts", named, accounts)
	}
}
