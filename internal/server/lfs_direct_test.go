package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
)

type directRig struct {
	lfsRig
	blobs *blobstore.S3
}

type directAction struct {
	Href      string
	Header    map[string]string
	ExpiresIn int `json:"expires_in"`
}

type directObject struct {
	Authenticated bool
	Actions       map[string]directAction
	Error         *struct{ Code int }
}

// newDirect is the harness's server with its files in MinIO.
func newDirect(t *testing.T, opts server.Options) directRig {
	o, _ := miniotest.Start(t)
	s3, err := blobstore.NewS3(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	opts.Blobs, opts.BaseURL, opts.Now = s3, "https://hagane.test", func() time.Time { return fixture.Now }
	h.srv.Server = server.NewServer(&store.Store{Pool: h.srv.DB.App}, h.srv.Git, opts)
	return directRig{newLFS(t, h), s3}
}

// ask is what a batch says of one file.
func (d directRig) ask(token, repo, op, content string) directObject {
	d.t.Helper()
	st, b, _ := d.do(token, "POST", repo, "objects/batch", map[string]any{"operation": op, "transfers": []string{"basic"},
		"objects": []any{map[string]any{"oid": oidOf(content), "size": len(content)}}})
	var out struct{ Objects []directObject }
	if err := json.Unmarshal(b, &out); err != nil || st != 200 || len(out.Objects) != 1 {
		d.t.Fatalf("%s %s: %d %s", op, repo, st, b)
	}
	return out.Objects[0]
}

func (d directRig) send(method string, a directAction, body string, code int) string {
	d.t.Helper()
	r, err := http.NewRequest(method, a.Href, strings.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	for k, v := range a.Header {
		r.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		d.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != code {
		d.t.Fatalf("%s %s: %d %s, want %d", method, a.Href, res.StatusCode, b, code)
	}
	return string(b)
}

// verify says the file has arrived, as git-lfs does: with the action's
// headers and no credential.
func (d directRig) verify(a directAction, content string, code int) {
	d.t.Helper()
	a.Href = strings.Replace(a.Href, "https://hagane.test", d.url, 1)
	b, _ := json.Marshal(map[string]any{"oid": oidOf(content), "size": len(content)})
	d.send("POST", a, string(b), code)
}

func (d directRig) isDirect(what string, o directObject, want bool) {
	d.t.Helper()
	if o.Error != nil || len(o.Actions) == 0 {
		d.t.Fatalf("%s: %+v", what, o)
	}
	for name, a := range o.Actions {
		got := !strings.HasPrefix(a.Href, "https://hagane.test/")
		if name != "verify" && got != want || o.Authenticated != want {
			d.t.Fatalf("%s: %s is at %s, authenticated %v", what, name, a.Href, o.Authenticated)
		}
	}
}

// TestLFSDirect: files go to the store and back by themselves, and a repo
// still gets only what was sent for it.
func TestLFSDirect(t *testing.T) {
	t.Parallel()
	d := newDirect(t, server.Options{LFSDirect: true})
	const w, s = "acme/widgets", "acme/site" // private, public
	alice, bob := fixture.TokenAlice, fixture.TokenBob
	d.isDirect("before the store is checked", d.ask(bob, w, "upload", "one"), false)
	d.srv.CheckLFSUploads(ctx, time.Hour)

	up := d.ask(bob, w, "upload", "one")
	d.isDirect("upload", up, true)
	put, verify := up.Actions["upload"], up.Actions["verify"]
	if put.ExpiresIn != 900 || verify.ExpiresIn != 0 || put.Header["Authorization"] != "" {
		t.Errorf("%+v", up)
	}
	d.verify(verify, "one", 404) // nothing's there
	d.send("PUT", put, "two", 400)
	d.verify(verify, "one", 404)
	d.is("wrong bytes", d.batch(bob, w, "download", "one", 200), "error 404")
	d.send("PUT", put, "one", 200)
	d.is("not yet verified", d.batch(bob, w, "download", "one", 200), "error 404")

	// Only its own repo, file and secret.
	other := verify
	other.Href = strings.Replace(verify.Href, w, s, 1)
	d.verify(other, "one", 403) // bob can't push there
	alices := d.ask(alice, w, "upload", "one").Actions["verify"]
	alices.Href = strings.Replace(alices.Href, w, s, 1)
	d.verify(alices, "one", 404) // nothing's there
	d.verify(verify, "two", 422)
	other = verify
	other.Header = map[string]string{"Hagane-Upload": "x"}
	d.verify(other, "one", 404)
	d.verify(verify, "one", 200)
	d.verify(verify, "one", 200) // again does no harm
	if n := d.count(`SELECT count(*) FROM audit_log WHERE event = 'lfs.object.uploaded' AND actor_login = 'bob'`); n != 1 {
		t.Errorf("audited %d times", n)
	}
	if o := d.ask(bob, w, "upload", "one"); o.Actions != nil || o.Error != nil {
		t.Errorf("sent again: %+v", o)
	}
	down := d.ask(bob, w, "download", "one")
	d.isDirect("download", down, true)
	if got := d.send("GET", down.Actions["download"], "", 200); got != "one" {
		t.Errorf("got %q", got)
	}
	if st, b, _ := d.do(bob, "GET", w, "objects/"+oidOf("one"), nil); st != 200 || string(b) != "one" {
		t.Errorf("through Hagane: %d %q", st, b)
	}

	// Another repo's file is no use without its bytes; sent, it's kept once.
	up = d.ask(alice, s, "upload", "one")
	d.isDirect("another repo", up, true)
	d.verify(up.Actions["verify"], "one", 404)
	d.is("another repo", d.batch(alice, s, "download", "one", 200), "error 404")
	d.send("PUT", up.Actions["upload"], "one", 200)
	other = up.Actions["verify"]
	other.Href = strings.Replace(other.Href, s, w, 1)
	d.verify(other, "one", 404) // alice may push to both
	d.verify(up.Actions["verify"], "one", 200)
	if n := d.count(`SELECT count(*) FROM lfs_objects`); n != 1 {
		t.Errorf("%d objects for one content", n)
	}
	d.isDirect("no one, a public repo", d.ask("", s, "download", "one"), true)

	d.isDirect("an empty file", d.ask(bob, w, "upload", ""), false)

	// The same credential, still good, that may still push.
	up = d.ask(bob, w, "upload", "late")
	d.send("PUT", up.Actions["upload"], "late", 200)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := d.srv.DB.Super.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE repos SET archived = true WHERE id = $1`, fixture.RepoWidgets)
	d.verify(up.Actions["verify"], "late", 403)
	exec(`UPDATE repos SET archived = false WHERE id = $1`, fixture.RepoWidgets)
	exec(`UPDATE credentials SET revoked_at = $1 WHERE id = (SELECT credential_id FROM lfs_uploads WHERE oid = $2)`, fixture.Now.Add(-time.Minute), oidOf("late"))
	d.verify(up.Actions["verify"], "late", 401)
	if n := d.count(`SELECT count(*) FROM lfs_objects`); n != 1 {
		t.Errorf("%d objects", n)
	}
}

// TestLFSDirectOff: with the setting off everything goes through Hagane.
func TestLFSDirectOff(t *testing.T) {
	t.Parallel()
	d := newDirect(t, server.Options{})
	d.srv.CheckLFSUploads(ctx, time.Hour)
	d.isDirect("upload", d.ask(fixture.TokenBob, "acme/widgets", "upload", "one"), false)
	d.put(fixture.TokenBob, "acme/widgets", oidOf("one"), "one", 200)
	d.isDirect("download", d.ask(fixture.TokenBob, "acme/widgets", "download", "one"), false)
}

// TestLFSDirectQuota: uploads under way count, each file once.
func TestLFSDirectQuota(t *testing.T) {
	t.Parallel()
	d := newDirect(t, server.Options{LFSDirect: true, LFSQuota: 100})
	d.srv.CheckLFSUploads(ctx, time.Hour)
	const w = "acme/widgets"
	bob := fixture.TokenBob
	sixty, fifty, forty := strings.Repeat("6", 60), strings.Repeat("5", 50), strings.Repeat("4", 40)
	first := d.ask(bob, w, "upload", sixty)
	d.isDirect("room", first, true)
	d.isDirect("the same again", d.ask(bob, w, "upload", sixty), true)
	if o := d.ask(bob, w, "upload", fifty); o.Error == nil || o.Error.Code != 507 {
		t.Errorf("over it: %+v", o)
	}
	d.isDirect("the rest", d.ask(bob, w, "upload", forty), true)

	// Another way in took the room: refused at the end, and again.
	d.put(bob, w, oidOf(fifty), fifty, 200)
	d.send("PUT", first.Actions["upload"], sixty, 200)
	d.verify(first.Actions["verify"], sixty, 507)
	d.verify(first.Actions["verify"], sixty, 507)
	d.is("refused", d.batch(bob, w, "download", sixty, 200), "error 404")

	// Batches at once don't both take the last of it.
	if _, err := d.srv.DB.Super.Exec(ctx, `DELETE FROM lfs_uploads`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	took := 0
	for i := range 8 {
		wg.Go(func() {
			o := d.ask(bob, w, "upload", strings.Repeat(string(rune('a'+i)), 40))
			mu.Lock()
			defer mu.Unlock()
			if o.Error == nil {
				took++
			}
		})
	}
	wg.Wait()
	if took != 1 {
		t.Errorf("%d uploads of 40 bytes in the last 50", took)
	}

	// A file sent over and over goes through Hagane in the end.
	for range 10 {
		d.isDirect("again", d.ask(fixture.TokenAlice, "acme/site", "upload", "x"), true)
	}
	d.isDirect("too often", d.ask(fixture.TokenAlice, "acme/site", "upload", "x"), false)
}

// TestLFSDirectCleanup: a day later the store has the repos' files and
// nothing else.
func TestLFSDirectCleanup(t *testing.T) {
	t.Parallel()
	d := newDirect(t, server.Options{LFSDirect: true})
	d.srv.CheckLFSUploads(ctx, time.Hour)
	bob, alice := fixture.TokenBob, fixture.TokenAlice
	upload := func(token, repo, content string, verify bool) (directObject, string) {
		t.Helper()
		o := d.ask(token, repo, "upload", content)
		d.send("PUT", o.Actions["upload"], content, 200)
		if verify {
			d.verify(o.Actions["verify"], content, 200)
		}
		var key string
		_, id, _ := strings.Cut(o.Actions["verify"].Href, "upload=")
		if err := d.srv.DB.Super.QueryRow(ctx, `SELECT blob_key FROM lfs_uploads WHERE id = $1`, id).Scan(&key); err != nil {
			t.Fatal(err)
		}
		return o, key
	}
	_, kept := upload(bob, "acme/widgets", "kept", true)
	_, twin := upload(alice, "acme/site", "kept", true)
	left, abandoned := upload(bob, "acme/widgets", "abandoned", false)
	dropped, gone := upload(bob, "acme/widgets", "dropped", true)

	at := fixture.Now
	keep := actions.NewService(&store.Store{Pool: d.srv.DB.App}, actions.Options{Blobs: d.blobs, Now: func() time.Time { return at }})
	sweep := func() {
		t.Helper()
		if _, err := keep.Housekeep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	has := func(key string) bool {
		t.Helper()
		_, _, err := d.blobs.Stat(ctx, key)
		return err == nil
	}
	if _, err := d.srv.DB.Super.Exec(ctx, `DELETE FROM lfs_links WHERE object_id = (SELECT id FROM lfs_objects WHERE oid = $1)`, oidOf("dropped")); err != nil {
		t.Fatal(err)
	}
	sweep()
	if !has(kept) || !has(abandoned) || has(gone) {
		t.Fatalf("at once: kept %v, abandoned %v, dropped %v", has(kept), has(abandoned), has(gone))
	}
	// Its URL still works, and can't bring the file back for long.
	d.send("PUT", dropped.Actions["upload"], "dropped", 200)
	d.verify(dropped.Actions["verify"], "dropped", 200)
	d.is("a finished upload's blob isn't linked again", d.batch(bob, "acme/widgets", "download", "dropped", 200), "error 404")
	at = at.Add(25 * time.Hour)
	sweep()
	for what, key := range map[string]string{"a second copy": twin, "an abandoned upload": abandoned, "a late one": gone} {
		if has(key) {
			t.Errorf("%s is still there", what)
		}
	}
	if !has(kept) {
		t.Error("the file itself went")
	}
	if n := d.count(`SELECT count(*) FROM lfs_uploads`); n != 0 {
		t.Errorf("%d uploads remembered", n)
	}
	d.verify(left.Actions["verify"], "abandoned", 404)
}
