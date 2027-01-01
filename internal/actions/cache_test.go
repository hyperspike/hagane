package actions_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/fixture"
)

// cacheJob is a task as @actions/cache sees it: its runtime token, and
// the cache at ACTIONS_CACHE_URL.
type cacheJob struct {
	e     *env
	r     reg
	task  *runnerv1.Task
	token string
}

// cacheTask enqueues a run of trust (with event, ref and, for a pull
// request, its base), takes its task on r, and returns it.
func (e *env) cacheTask(r reg, class, trust, event, ref, base string) *cacheJob {
	e.t.Helper()
	run := actions.Run{Repo: uuid.MustParse(fixture.RepoWidgets), Workflow: ".github/workflows/ci.yml", Name: "CI",
		Event: event, Ref: ref, Sha: "abc123", Source: "abc123", Trust: trust,
		Jobs: []actions.Job{{Key: "build", Name: "build", Payload: []byte("jobs: {build: {runs-on: x, steps: [{run: echo}]}}"),
			RunsOn: []string{"hagane-test"}, Class: class}}}
	if base != "" {
		run.Payload = map[string]any{"pull_request": map[string]any{"number": 1, "base": map[string]any{"ref": base}}}
	}
	if _, _, err := e.svc.Enqueue(ctx, run); err != nil {
		e.t.Fatal(err)
	}
	task := r.fetch(e.t, 0).Task
	if task == nil {
		e.t.Fatalf("no task for the %s run", trust)
	}
	tok := task.Context.Fields["forgejo_runtime_token"].GetStringValue()
	if tok == "" {
		e.t.Fatal("no runtime token")
	}
	return &cacheJob{e: e, r: r, task: task, token: tok}
}

func (j *cacheJob) do(method, path, token string, body []byte, hd map[string]string) (int, []byte) {
	j.e.t.Helper()
	req, _ := http.NewRequest(method, actions.CacheURL(j.e.url)+"_apis/artifactcache/"+path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hd {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		j.e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

// find is restoreCache's lookup: the key it found and the archive's URL.
func (j *cacheJob) find(version string, keys ...string) (string, string) {
	j.e.t.Helper()
	c, b := j.do("GET", "cache?"+url.Values{"keys": {strings.Join(keys, ",")}, "version": {version}}.Encode(), j.token, nil, nil)
	if c == 204 {
		return "", ""
	}
	var out struct{ CacheKey, ArchiveLocation string }
	if c != 200 || json.Unmarshal(b, &out) != nil {
		j.e.t.Fatalf("find %v: %d %s", keys, c, b)
	}
	return out.CacheKey, out.ArchiveLocation
}

// restore is find, then the archive's bytes.
func (j *cacheJob) restore(version string, keys ...string) (string, string) {
	j.e.t.Helper()
	k, loc := j.find(version, keys...)
	if loc == "" {
		return "", ""
	}
	c, b, _ := get(j.e.t, "GET", loc, "")
	if c != 200 {
		j.e.t.Fatalf("download %s: %d %s", k, c, b)
	}
	return k, string(b)
}

func get(t *testing.T, method, u, rng string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

// reserve is saveCache's reservation: the entry's id, or the status.
func (j *cacheJob) reserve(key, version string, size int) (int64, int) {
	j.e.t.Helper()
	body, _ := json.Marshal(map[string]any{"key": key, "version": version, "cacheSize": size})
	c, b := j.do("POST", "caches", j.token, body, nil)
	var out struct{ CacheID int64 }
	if c == 200 {
		if err := json.Unmarshal(b, &out); err != nil {
			j.e.t.Fatal(err)
		}
	}
	return out.CacheID, c
}

func (j *cacheJob) chunk(id int64, start int, data string) int {
	j.e.t.Helper()
	c, _ := j.do("PATCH", fmt.Sprintf("caches/%d", id), j.token, []byte(data),
		map[string]string{"Content-Type": "application/octet-stream", "Content-Range": fmt.Sprintf("bytes %d-%d/*", start, start+len(data)-1)})
	return c
}

func (j *cacheJob) commit(id int64, size int) int {
	j.e.t.Helper()
	c, _ := j.do("POST", fmt.Sprintf("caches/%d", id), j.token, fmt.Appendf(nil, `{"size": %d}`, size), nil)
	return c
}

// save is saveCache: reserve, the chunks (last first, as the client's
// run concurrently), commit. The reservation's status when it's refused.
func (j *cacheJob) save(key, version string, chunks ...string) int {
	j.e.t.Helper()
	size := 0
	for _, c := range chunks {
		size += len(c)
	}
	id, c := j.reserve(key, version, size)
	if c != 200 {
		return c
	}
	at := size
	for i := len(chunks) - 1; i >= 0; i-- {
		at -= len(chunks[i])
		if c := j.chunk(id, at, chunks[i]); c != 204 {
			j.e.t.Fatalf("chunk %d of %s: %d", i, key, c)
		}
	}
	if c := j.commit(id, size); c != 204 {
		j.e.t.Fatalf("commit %s: %d", key, c)
	}
	return 200
}

func (j *cacheJob) finish() {
	j.e.t.Helper()
	req := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: j.task.Id, Result: runnerv1.Result_RESULT_SUCCESS}})
	j.r.call(req)
	if _, err := j.r.c.UpdateTask(ctx, req); err != nil {
		j.e.t.Fatal(err)
	}
}

// TestActionsCache (S4 A9, design §8.1): the cache's scopes. A trusted run
// writes at its ref; a fork's pull request reads the default branch's,
// and writes only its own, which no trusted run restores; nor does one
// restore an agent's, even at the same ref. Entries don't change; the
// download takes Range and ends with its task; and the refusals.
func TestActionsCache(t *testing.T) {
	root := t.TempDir()
	blobs, err := blobstore.NewDir(root)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, actions.Options{Blobs: blobs, CacheQuota: 100})
	widgets := uuid.MustParse(fixture.RepoWidgets)
	stdTok, err := e.token(fixture.Alice, nil, &widgets, "standard")
	if err != nil {
		t.Fatal(err)
	}
	agentTok, err := e.token(fixture.Alice, nil, &widgets, "agent")
	if err != nil {
		t.Fatal(err)
	}
	std := e.register(stdTok, "standard", []string{"hagane-test:host"}, false)
	agent := e.register(agentTok, "agent", []string{"hagane-test:host"}, false)
	const v = "v1"

	// A trusted push to main saves deps-1, in two chunks.
	main := e.cacheTask(std, "standard", "trusted", "push", "refs/heads/main", "")
	if c := main.save("deps-1", v, "main-", "deps"); c != 200 {
		t.Fatalf("main's save: %d", c)
	}
	if k, b := main.restore(v, "deps-1"); k != "deps-1" || b != "main-deps" {
		t.Fatalf("main restores %q %q", k, b)
	}
	// Ranges, across the chunks, as the client downloads in parallel.
	_, loc := main.find(v, "deps-1")
	if c, b, _ := get(t, "GET", loc, "bytes=3-6"); c != 206 || b != "n-de" {
		t.Errorf("a range: %d %q", c, b)
	}
	if c, _, hd := get(t, "HEAD", loc, ""); c != 200 || hd.Get("Content-Length") != "9" {
		t.Errorf("HEAD: %d %s", c, hd.Get("Content-Length"))
	}
	// A chunk whose blob is short ends the download, rather than hanging it.
	if c := main.save("short", v, "abc", "def"); c != 200 {
		t.Fatalf("short: %d", c)
	}
	var blobKey string
	if err := e.d.Super.QueryRow(ctx, `SELECT h.blob_key FROM cache_chunks h JOIN actions_caches c ON c.id = h.cache_id
		WHERE c.key = 'short' AND h.start = 0`).Scan(&blobKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(root, blobKey), 1); err != nil {
		t.Fatal(err)
	}
	_, shortLoc := main.find(v, "short")
	hc := &http.Client{Timeout: 10 * time.Second}
	if res, err := hc.Get(shortLoc); err == nil {
		b, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err == nil && string(b) == "abcdef" {
			t.Errorf("a short chunk's entry: %q", b)
		}
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			t.Errorf("a short chunk hangs the download: %v", err)
		}
	}
	// Entries don't change.
	if c := main.save("deps-1", v, "other"); c != 409 {
		t.Errorf("saving deps-1 again: %d", c)
	}

	// A fork's pull request restores main's, by prefix too, and writes
	// its own: its later runs see it; main's runs don't.
	fork := e.cacheTask(std, "standard", "fork", "pull_request", "refs/pull/1/head", "main")
	if k, b := fork.restore(v, "deps-2", "deps-"); k != "deps-1" || b != "main-deps" {
		t.Fatalf("the fork restores %q %q", k, b)
	}
	if c := fork.save("deps-1", v, "poison"); c != 200 {
		t.Fatalf("the fork's save at its own ref: %d", c)
	}
	if c := fork.save("tools", v, "poison"); c != 200 {
		t.Fatalf("the fork's tools: %d", c)
	}
	if k, b := fork.restore(v, "deps-1"); b != "poison" {
		t.Errorf("the fork restores its own first: %q %q", k, b)
	}
	main2 := e.cacheTask(std, "standard", "trusted", "push", "refs/heads/main", "")
	if k, _ := main2.find(v, "tools"); k != "" {
		t.Errorf("main restores the fork's tools: %q", k)
	}
	if k, b := main2.restore(v, "deps-"); b != "main-deps" {
		t.Errorf("main restores %q %q", k, b)
	}

	// An agent's push to main writes isolated: main's runs never see it,
	// though the agent reads main's.
	ag := e.cacheTask(agent, "agent", "agent", "push", "refs/heads/main", "")
	if k, b := ag.restore(v, "deps-1"); b != "main-deps" {
		t.Errorf("the agent restores %q %q", k, b)
	}
	if c := ag.save("tools", v, "agent"); c != 200 {
		t.Fatalf("the agent's save: %d", c)
	}
	if c := ag.save("deps-1", v, "agent"); c != 200 {
		t.Fatalf("the agent's deps-1: %d", c)
	}
	if k, b := main2.restore(v, "tools", "deps-1"); k != "deps-1" || b != "main-deps" {
		t.Errorf("main after the agent: %q %q", k, b)
	}
	// Another branch reads the default branch's, not main's own pushes'.
	feat := e.cacheTask(std, "standard", "trusted", "push", "refs/heads/feature", "")
	if k, b := feat.restore(v, "deps-1"); b != "main-deps" {
		t.Errorf("a branch restores %q %q", k, b)
	}
	if k, _ := feat.find("v2", "deps-1"); k != "" {
		t.Errorf("another version: %q", k)
	}

	// Refused.
	bad := func(what string, want, got int) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %d, want %d", what, got, want)
		}
	}
	c, _ := feat.do("GET", "cache?keys=a&version=v", "", nil, nil)
	bad("no token", 401, c)
	c, _ = feat.do("GET", "cache?keys=a&version=v", feat.task.Secrets["GITHUB_TOKEN"], nil, nil)
	bad("the job token", 401, c)
	c, _ = feat.do("GET", "cache?keys=a", feat.token, nil, nil)
	bad("no version", 400, c)
	_, c = feat.reserve("big", v, 101)
	bad("past the quota", 413, c)
	id, c := feat.reserve("gappy", v, 6)
	bad("a reservation", 200, c)
	bad("a chunk past its size", 416, feat.chunk(id, 4, "xyz"))
	bad("another task's chunk", 404, main2.chunk(id, 0, "ab"))
	bad("a chunk", 204, feat.chunk(id, 0, "ab"))
	bad("a chunk", 204, feat.chunk(id, 3, "abc"))
	bad("a commit with a gap", 400, feat.commit(id, 6))
	bad("a commit of another size", 400, feat.commit(id, 5))
	bad("the gap filled", 204, feat.chunk(id, 2, "c"))
	bad("another task's commit", 404, main2.commit(id, 6))
	bad("the commit", 204, feat.commit(id, 6))
	bad("a committed entry's chunk", 404, feat.chunk(id, 0, "zz"))
	c, _ = feat.do("PATCH", fmt.Sprintf("caches/%d", id), feat.token, []byte("x"), nil)
	bad("no Content-Range", 400, c)
	if c, _, _ := get(t, "GET", strings.Replace(loc, "sig=", "sig=A", 1), ""); c != 403 {
		t.Errorf("a tampered URL: %d", c)
	}
	// A pending entry whose task ended is taken over by the next.
	pid, c := main2.reserve("abandoned", v, 3)
	bad("a reservation", 200, c)
	bad("a chunk", 204, main2.chunk(pid, 0, "abc"))

	// The URL and the token end with the task.
	main.finish()
	if c, _, _ := get(t, "GET", loc, ""); c != 403 {
		t.Errorf("a finished task's URL: %d", c)
	}
	c, _ = main.do("GET", "cache?keys=a&version=v", main.token, nil, nil)
	bad("a finished task's token", 401, c)
	main2.finish()
	main3 := e.cacheTask(std, "standard", "trusted", "push", "refs/heads/main", "")
	if k, _ := main3.find(v, "abandoned"); k != "" {
		t.Errorf("an uncommitted entry is restored: %q", k)
	}
	if c := main3.save("abandoned", v, "new"); c != 200 {
		t.Errorf("taking over an abandoned reservation: %d", c)
	}
	if _, b := main3.restore(v, "abandoned"); b != "new" {
		t.Errorf("the taken-over entry: %q", b)
	}

	// The quota (100 bytes) holds at each commit: the repo's least
	// recently used entries go until the new one fits.
	big := strings.Repeat("x", 60)
	if c := main3.save("big-1", v, big); c != 200 {
		t.Fatalf("big-1: %d", c)
	}
	main3.restore(v, "deps-1") // used: kept over big-1
	if c := main3.save("big-2", v, big); c != 200 {
		t.Fatalf("big-2: %d", c)
	}
	// Uploads in progress are held to it too, across the repo's pending
	// entries.
	p1, _ := main3.reserve("p1", v, 0)
	bad("a pending chunk", 204, main3.chunk(p1, 0, strings.Repeat("y", 80)))
	p2, _ := main3.reserve("p2", v, 0)
	bad("pending chunks past the quota", 413, main3.chunk(p2, 0, strings.Repeat("y", 30)))
	bad("a pending chunk replaced", 204, main3.chunk(p1, 0, strings.Repeat("y", 50)))
	bad("pending chunks within it", 204, main3.chunk(p2, 0, strings.Repeat("y", 30)))
	// Housekeeping drops the pending entries whose task has ended.
	main3.finish()
	n, err := e.svc.Housekeep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n.Cache.Abandoned != 2 || n.Cache.Evicted != 0 {
		t.Errorf("housekept %+v", n.Cache)
	}
	var keys []string
	rows, err := e.d.Super.Query(ctx, `SELECT key || '@' || tier FROM actions_caches WHERE ref = 'refs/heads/main' ORDER BY key, tier`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		keys = append(keys, k)
	}
	if strings.Join(keys, " ") != "big-2@trusted deps-1@trusted" {
		t.Errorf("main's entries after housekeeping: %v", keys)
	}
}

// TestActionsCacheBuildKit: the cache as BuildKit's type=gha exporter
// (go-actions-cache's v1 client) uses it. It reads the runtime token's
// claims and refuses one without ac, nbf and exp; it saves its index with
// SaveMutable, under key#1, key#2, and so on, finding the last by prefix;
// it takes a 409 as a blob saved already only by GitHub's typeKey or
// message; its chunks have no Content-Length, nor its reservations a
// size; and it reads an entry at ranges from an offset to the end.
func TestActionsCacheBuildKit(t *testing.T) {
	t.Parallel()
	blobs, err := blobstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, actions.Options{Blobs: blobs})
	widgets := uuid.MustParse(fixture.RepoWidgets)
	tok, err := e.token(fixture.Alice, nil, &widgets, "standard")
	if err != nil {
		t.Fatal(err)
	}
	r := e.register(tok, "runner", []string{"hagane-test:host"}, false)
	j := e.cacheTask(r, "standard", "trusted", "push", "refs/heads/main", "")

	// The token's claims, as go-actions-cache's New reads them.
	parts := strings.Split(j.token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %s", j.token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	exp, _ := claims["exp"].(float64)
	nbf, _ := claims["nbf"].(float64)
	if nbf == 0 || exp < nbf+float64((actions.MaxTimeout*time.Minute).Seconds()) {
		t.Errorf("nbf %v, exp %v: the token must outlast the longest task", claims["nbf"], claims["exp"])
	}
	var scopes []struct {
		Scope      string
		Permission int
	}
	if ac, _ := claims["ac"].(string); json.Unmarshal([]byte(ac), &scopes) != nil || len(scopes) != 1 ||
		scopes[0].Scope != "acme/widgets" || scopes[0].Permission&2 == 0 {
		t.Errorf("ac %v", claims["ac"])
	}

	// version() of go-actions-cache: the same for every key.
	const v = "693bb7016429d80366022f036f84856888c9f13e00145f5f6f4dce303a38d6f2"
	reserve := func(key string) (int64, int, []byte) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"key": key, "version": v})
		c, b := j.do("POST", "caches", j.token, body, map[string]string{"Content-Type": "application/json",
			"Accept": "application/json;api-version=6.0-preview.1"})
		var out struct {
			CacheID int64 `json:"cacheID"` // its spelling; Go's JSON takes either
		}
		if c == 200 {
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out.CacheID, c, b
	}
	// A chunk sent as the client sends it: chunked, no Content-Length.
	chunk := func(id int64, start int, data string) int {
		t.Helper()
		req, _ := http.NewRequest("PATCH", fmt.Sprintf("%s_apis/artifactcache/caches/%d", actions.CacheURL(e.url), id),
			io.MultiReader(strings.NewReader(data)))
		req.Header.Set("Authorization", "Bearer "+j.token)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/*", start, start+len(data)-1))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	save := func(key, data string) {
		t.Helper()
		id, c, b := reserve(key)
		if c != 200 {
			t.Fatalf("reserve %s: %d %s", key, c, b)
		}
		if c := chunk(id, 0, data); c != 204 {
			t.Fatalf("chunk %s: %d", key, c)
		}
		if c := j.commit(id, len(data)); c != 204 {
			t.Fatalf("commit %s: %d", key, c)
		}
	}

	// A layer blob, then saving it again: GitHub's AlreadyExists.
	const blob = "buildkit-blob-1-sha256:0123"
	save(blob, "layer-bytes")
	_, c, b := reserve(blob)
	var gae struct{ Message, TypeKey string }
	if err := json.Unmarshal(b, &gae); c != 409 || err != nil || gae.TypeKey != "ArtifactCacheItemAlreadyExistsException" ||
		!strings.Contains(gae.Message, "already exists") {
		t.Errorf("a second save of a blob: %d %s", c, b)
	}

	// The index, twice, as SaveMutable saves it: Load(key#) finds the
	// newest; the importer's Load(key) does too.
	const index = "index-buildkit-1-abcd1234"
	if k, _ := j.find(v, index+"#"); k != "" {
		t.Fatalf("an index before any: %q", k)
	}
	save(index+"#1", "one")
	if k, _ := j.find(v, index+"#"); k != index+"#1" {
		t.Fatalf("the first index: %q", k)
	}
	save(index+"#2", "two")
	if k, body := j.restore(v, index); k != index+"#2" || body != "two" {
		t.Errorf("the newest index: %q %q", k, body)
	}

	// Its reads: from an offset to the end, checking Content-Range.
	_, loc := j.find(v, blob)
	if c, body, hd := get(t, "GET", loc, "bytes=6-"); c != 206 || body != "bytes" ||
		!strings.HasPrefix(hd.Get("Content-Range"), "bytes 6-") {
		t.Errorf("a read from 6: %d %q %q", c, body, hd.Get("Content-Range"))
	}
	j.finish()
}
