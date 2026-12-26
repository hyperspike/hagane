package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	resultsv1 "github.com/hyperspike/hagane/internal/actions/gen/results/v1"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

const artifactCI = `name: Build
on: push
jobs:
  build:
    runs-on: linux
    steps: [{run: make}]
  use:
    runs-on: linux
    needs: build
    steps: [{run: use}]
`

// artifactJob is a task as upload-artifact@v4 and download-artifact@v4
// see it: its runtime token, and the run and job its scp names.
type artifactJob struct {
	r        *actionsRig
	token    string
	run, job string
}

func newArtifactJob(t *testing.T, r *actionsRig, task *runnerv1.Task) *artifactJob {
	t.Helper()
	tok := task.Context.Fields["gitea_runtime_token"].GetStringValue()
	if tok == "" || task.Context.Fields["forgejo_runtime_token"].GetStringValue() != tok {
		t.Fatalf("the runtime token: %v", task.Context.Fields)
	}
	// What @actions/artifact's getBackendIdsFromToken does.
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("the runtime token isn't a JWT: %s", tok)
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var cl struct {
		Scp string `json:"scp"`
		Ac  string `json:"ac"`
	}
	if err := json.Unmarshal(b, &cl); err != nil {
		t.Fatal(err)
	}
	f := strings.Split(cl.Scp, ":")
	if len(f) != 3 || f[0] != "Actions.Results" || f[1] != task.Context.Fields["run_id"].GetStringValue() {
		t.Fatalf("scp %q", cl.Scp)
	}
	if !strings.Contains(cl.Ac, "acme/widgets") {
		t.Errorf("ac %q", cl.Ac)
	}
	return &artifactJob{r: r, token: tok, run: f[1], job: f[2]}
}

// call is a Twirp call with token; resp is filled on 200.
func (j *artifactJob) call(t *testing.T, token, method string, req, resp proto.Message) int {
	t.Helper()
	body, _ := protojson.Marshal(req)
	hr, _ := http.NewRequest("POST", j.r.url+actions.ArtifactPath+method, bytes.NewReader(body))
	hr.Header.Set("Content-Type", "application/json")
	if token != "" {
		hr.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	if res.StatusCode == 200 {
		if err := protojson.Unmarshal(out, resp); err != nil {
			t.Fatalf("%s: %v: %s", method, err, out)
		}
	}
	return res.StatusCode
}

// do is a request to a signed URL, as Azure's blob SDK makes it.
func do(t *testing.T, method, url string, body []byte) (int, []byte, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, res.Header
}

// upload is upload-artifact@v4: create, the blocks (out of order), the
// block list, finalize.
func (j *artifactJob) upload(t *testing.T, name string, blocks ...string) int64 {
	t.Helper()
	var cr resultsv1.CreateArtifactResponse
	if c := j.call(t, j.token, "CreateArtifact", &resultsv1.CreateArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: name, Version: 4}, &cr); c != 200 || !cr.Ok {
		t.Fatalf("create %s: %d", name, c)
	}
	var list strings.Builder
	list.WriteString(`<?xml version="1.0" encoding="utf-8"?><BlockList>`)
	size := 0
	for i := len(blocks) - 1; i >= 0; i-- {
		id := base64.StdEncoding.EncodeToString([]byte("block-" + strconv.Itoa(i)))
		if c, _, _ := do(t, "PUT", cr.SignedUploadUrl+"&comp=block&blockid="+id, []byte(blocks[i])); c != 201 {
			t.Fatalf("block %d: %d", i, c)
		}
		size += len(blocks[i])
	}
	for i := range blocks {
		list.WriteString("<Latest>" + base64.StdEncoding.EncodeToString([]byte("block-"+strconv.Itoa(i))) + "</Latest>")
	}
	list.WriteString("</BlockList>")
	if c, _, _ := do(t, "PUT", cr.SignedUploadUrl+"&comp=blocklist", []byte(list.String())); c != 201 {
		t.Fatalf("block list: %d", c)
	}
	var fr resultsv1.FinalizeArtifactResponse
	if c := j.call(t, j.token, "FinalizeArtifact", &resultsv1.FinalizeArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: name, Size: int64(size), Hash: wrapperspb.String("sha256:abc")}, &fr); c != 200 || !fr.Ok {
		t.Fatalf("finalize %s: %d", name, c)
	}
	return fr.ArtifactId
}

// download is download-artifact@v4: the signed URL, then its bytes.
func (j *artifactJob) download(t *testing.T, name string) (int, string, string) {
	t.Helper()
	var sr resultsv1.GetSignedArtifactURLResponse
	if c := j.call(t, j.token, "GetSignedArtifactURL", &resultsv1.GetSignedArtifactURLRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: name}, &sr); c != 200 {
		return c, "", ""
	}
	c, b, hd := do(t, "GET", sr.SignedUrl, nil)
	return c, string(b), sr.SignedUrl + "|" + hd.Get("Content-Type")
}

// TestActionsArtifacts (S4 A6): a job uploads an artifact as
// upload-artifact@v4 does, a later job of its run downloads it, people
// list, download and delete it; and the refusals.
func TestActionsArtifacts(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	git.PushAs(fixture.RepoWidgets, "main", "Build", map[string]string{".github/workflows/build.yml": artifactCI}, 42)
	r.drain(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	build := run.next(t, "push")
	if build == nil || jobOf(build) != "build" {
		t.Fatalf("build: %v", build)
	}
	j := newArtifactJob(t, r, build)
	// Re-creating a pending artifact starts it again; a block that isn't
	// in the list is dropped at finalize.
	var cr resultsv1.CreateArtifactResponse
	if c := j.call(t, j.token, "CreateArtifact", &resultsv1.CreateArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: "dist", Version: 4}, &cr); c != 200 {
		t.Fatalf("create: %d", c)
	}
	uploadURL := cr.SignedUploadUrl
	if c, _, _ := do(t, "PUT", uploadURL+"&comp=block&blockid=c3RhbGU=", []byte("stale")); c != 201 {
		t.Fatalf("a block: %d", c)
	}
	id := j.upload(t, "dist", "hello ", "world")
	if c, b, ct := j.download(t, "dist"); c != 200 || b != "hello world" || !strings.HasSuffix(ct, "|application/zip") {
		t.Fatalf("download: %d %q %s", c, b, ct)
	}
	var blocks int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM artifact_blocks WHERE artifact_id = $1`, id).Scan(&blocks); err != nil ||
		blocks != 2 {
		t.Fatalf("blocks kept: %d %v", blocks, err)
	}
	var lr resultsv1.ListArtifactsResponse
	if c := j.call(t, j.token, "ListArtifacts", &resultsv1.ListArtifactsRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job}, &lr); c != 200 || len(lr.Artifacts) != 1 || lr.Artifacts[0].Name != "dist" ||
		lr.Artifacts[0].Size != 11 || lr.Artifacts[0].DatabaseId != id {
		t.Fatalf("list: %d %v", c, lr.Artifacts)
	}

	// Refused.
	bad := func(what string, want, got int) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %d, want %d", what, got, want)
		}
	}
	list := &resultsv1.ListArtifactsRequest{WorkflowRunBackendId: j.run, WorkflowJobRunBackendId: j.job}
	bad("no token", 401, j.call(t, "", "ListArtifacts", list, &lr))
	bad("the job token", 401, j.call(t, build.Secrets["GITHUB_TOKEN"], "ListArtifacts", list, &lr))
	bad("another run", 403, j.call(t, j.token, "ListArtifacts", &resultsv1.ListArtifactsRequest{WorkflowRunBackendId: j.run + "0",
		WorkflowJobRunBackendId: j.job}, &lr))
	bad("an uploaded name", 409, j.call(t, j.token, "CreateArtifact", &resultsv1.CreateArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: "dist", Version: 4}, &cr))
	bad("a bad name", 400, j.call(t, j.token, "CreateArtifact", &resultsv1.CreateArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: "a/b", Version: 4}, &cr))
	bad("finalizing nothing", 404, j.call(t, j.token, "FinalizeArtifact", &resultsv1.FinalizeArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: "missing"}, &resultsv1.FinalizeArtifactResponse{}))
	bad("a missing artifact's URL", 404, j.call(t, j.token, "GetSignedArtifactURL", &resultsv1.GetSignedArtifactURLRequest{
		WorkflowRunBackendId: j.run, WorkflowJobRunBackendId: j.job, Name: "missing"}, &resultsv1.GetSignedArtifactURLResponse{}))
	_, _, su := j.download(t, "dist")
	signed, _, _ := strings.Cut(su, "|")
	bad("a tampered URL", 403, func() int {
		c, _, _ := do(t, "GET", strings.Replace(signed, "artifactID=", "artifactID=1", 1), nil)
		return c
	}())
	bad("a download URL for upload", 403, func() int {
		c, _, _ := do(t, "PUT", strings.Replace(signed, "DownloadArtifact", "UploadArtifact", 1)+"&comp=block&blockid=eA==", []byte("x"))
		return c
	}())
	bad("an uploaded artifact's block", 404, func() int {
		c, _, _ := do(t, "PUT", uploadURL+"&comp=block&blockid=eA==", []byte("x"))
		return c
	}())
	// The quota: the org's bytes.
	if c := j.call(t, j.token, "CreateArtifact", &resultsv1.CreateArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: "big", Version: 4, MimeType: wrapperspb.String("text/plain; charset=utf-8")}, &cr); c != 200 {
		t.Fatalf("create big: %d", c)
	}
	bad("past the quota", 413, func() int {
		c, _, _ := do(t, "PUT", cr.SignedUploadUrl+"&comp=block&blockid=YQ==", make([]byte, rigQuota))
		return c
	}())
	if c, _, _ := do(t, "PUT", cr.SignedUploadUrl+"&comp=appendBlock", []byte("small")); c != 201 {
		t.Fatalf("an appended block: %d", c)
	}
	if c := j.call(t, j.token, "FinalizeArtifact", &resultsv1.FinalizeArtifactRequest{WorkflowRunBackendId: j.run,
		WorkflowJobRunBackendId: j.job, Name: "big", Size: 5}, &resultsv1.FinalizeArtifactResponse{}); c != 200 {
		t.Fatalf("finalize big: %d", c)
	}
	if c, b, ct := j.download(t, "big"); c != 200 || b != "small" || !strings.HasSuffix(ct, "|text/plain") {
		t.Fatalf("big: %d %q %s", c, b, ct)
	}

	// The next job of the run downloads it; build's URLs and token end
	// with its task.
	run.finish(t, build)
	bad("an ended task's URL", 403, func() int { c, _, _ := do(t, "GET", signed, nil); return c }())
	bad("an ended task's token", 401, j.call(t, j.token, "ListArtifacts", list, &lr))
	use := run.next(t, "push")
	if use == nil || jobOf(use) != "use" {
		t.Fatalf("use: %v", use)
	}
	u := newArtifactJob(t, r, use)
	if u.job == j.job || u.token == j.token {
		t.Fatal("use has build's token")
	}
	if c, b, _ := u.download(t, "dist"); c != 200 || b != "hello world" {
		t.Fatalf("use's download: %d %q", c, b)
	}
	if c := u.call(t, u.token, "DeleteArtifact", &resultsv1.DeleteArtifactRequest{WorkflowRunBackendId: u.run,
		WorkflowJobRunBackendId: u.job, Name: "big"}, &resultsv1.DeleteArtifactResponse{}); c != 200 {
		t.Fatalf("use deletes big: %d", c)
	}
	run.finish(t, use)

	// People: list, download, delete.
	number, _ := strconv.ParseInt(use.Context.Fields["run_number"].GetStringValue(), 10, 64)
	ls, err := h.as(fixture.TokenBob).ListRunArtifactsWithResponse(ctx, "acme", "widgets", number)
	want(t, "list", ls, err, 200)
	if len(ls.JSON200.Items) != 1 || ls.JSON200.Items[0].Name != "dist" || ls.JSON200.Items[0].Size != 11 ||
		ls.JSON200.Items[0].Digest == nil || *ls.JSON200.Items[0].Digest != "sha256:abc" || ls.JSON200.Items[0].Attempt != 1 {
		t.Fatalf("listed: %+v", ls.JSON200.Items)
	}
	dl, err := h.as(fixture.TokenBob).DownloadArtifactWithResponse(ctx, "acme", "widgets", id)
	want(t, "download", dl, err, 200)
	if string(dl.Body) != "hello world" || dl.HTTPResponse.Header.Get("Content-Type") != "application/octet-stream" ||
		dl.HTTPResponse.Header.Get("Content-Disposition") != "attachment; filename*=UTF-8''dist.zip" ||
		!strings.HasPrefix(dl.HTTPResponse.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("downloaded: %q %v", dl.Body, dl.HTTPResponse.Header)
	}
	dd, err := h.as(fixture.TokenDave).DownloadArtifactWithResponse(ctx, "acme", "widgets", id)
	want(t, "dave's download", dd, err, 404)
	ro, err := h.as(fixture.TokenBobReadOnly).DeleteArtifactWithResponse(ctx, "acme", "widgets", id)
	want(t, "a read-only delete", ro, err, 403)
	var keys []string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT array_agg(blob_key) FROM artifact_blocks WHERE artifact_id = $1`, id).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	del, err := h.as(fixture.TokenBob).DeleteArtifactWithResponse(ctx, "acme", "widgets", id)
	want(t, "delete", del, err, 204)
	again, err := h.as(fixture.TokenBob).DownloadArtifactWithResponse(ctx, "acme", "widgets", id)
	want(t, "a deleted artifact", again, err, 404)
	// Its blobs go at the next housekeeping round.
	if _, err := r.svc.Housekeep(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if _, err := h.srv.Blobs.Get(ctx, k); err == nil {
			t.Errorf("blob %s outlived its artifact", k)
		}
	}
	var left int
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT count(*) FROM artifact_blocks`).Scan(&left); err != nil || left != 0 {
		t.Errorf("blocks left: %d %v", left, err)
	}
	if !slices.ContainsFunc(h.srv.Audit(t), func(a server.AuditRecord) bool {
		return a.Event == "workflow.artifact.deleted" && a.Actor == "bob" && a.Resource == "workflow_artifact:"+strconv.FormatInt(id, 10)
	}) {
		t.Error("no audit record of the delete")
	}
}
