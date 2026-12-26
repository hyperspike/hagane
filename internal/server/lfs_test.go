package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store/db"
)

// lfsRig speaks git-lfs's protocol to the harness's server.
type lfsRig struct {
	*harness
	t   *testing.T
	url string
}

func newLFS(t *testing.T, h *harness) lfsRig {
	ts := httptest.NewServer(h.srv.LFS())
	t.Cleanup(ts.Close)
	return lfsRig{h, t, ts.URL}
}

func oidOf(s string) string { b := sha256.Sum256([]byte(s)); return hex.EncodeToString(b[:]) }

func pointerTo(s string) string {
	return fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oidOf(s), len(s))
}

// do sends body (a string as it is, anything else as JSON) with token as the password.
func (l lfsRig) do(token, method, repo, path string, body any) (int, []byte, http.Header) {
	l.t.Helper()
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r, _ := http.NewRequest(method, l.url+"/"+repo+".git/info/lfs/"+path, rd)
	if token != "" {
		r.SetBasicAuth("x", token)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		l.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		l.t.Fatal(err)
	}
	return res.StatusCode, b, res.Header
}

// batch is what the server says of one file: its action, "" when there's nothing to do, or "error CODE".
func (l lfsRig) batch(token, repo, op, content string, code int) string {
	l.t.Helper()
	st, b, _ := l.do(token, "POST", repo, "objects/batch", map[string]any{"operation": op, "transfers": []string{"basic"},
		"objects": []any{map[string]any{"oid": oidOf(content), "size": len(content)}}})
	if st != code {
		l.t.Fatalf("%s %s: %d %s, want %d", op, repo, st, b, code)
	}
	if code != 200 {
		return ""
	}
	var out struct {
		Objects []struct {
			Actions map[string]struct{ Href string }
			Error   *struct{ Code int }
		}
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Objects) != 1 {
		l.t.Fatalf("batch: %v %s", err, b)
	}
	o := out.Objects[0]
	if o.Error != nil {
		return fmt.Sprint("error ", o.Error.Code)
	}
	for k, a := range o.Actions {
		if !strings.HasPrefix(a.Href, "https://hagane.test/"+repo+".git/info/lfs/objects/") {
			l.t.Errorf("href %s", a.Href)
		}
		return k
	}
	return ""
}

func (l lfsRig) put(token, repo, oid, body string, code int) {
	l.t.Helper()
	if st, b, _ := l.do(token, "PUT", repo, "objects/"+oid, body); st != code {
		l.t.Fatalf("put to %s: %d %s, want %d", repo, st, b, code)
	}
}

func (l lfsRig) is(what, got, want string) {
	l.t.Helper()
	if got != want {
		l.t.Fatalf("%s: %q, want %q", what, got, want)
	}
}

func (l lfsRig) count(query string, args ...any) (n int) {
	l.t.Helper()
	if err := l.srv.DB.Super.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		l.t.Fatal(err)
	}
	return n
}

// TestLFS: who may send and fetch files, and that nobody gets a file by
// knowing its hash.
func TestLFS(t *testing.T) {
	t.Parallel()
	l := newLFS(t, newHarness(t))
	const w, s = "acme/widgets", "acme/site" // private, public
	alice, bob, carol, dave := fixture.TokenAlice, fixture.TokenBob, fixture.TokenCarol, fixture.TokenDave
	secret := strings.Repeat("secret ", 1000)

	l.is("a new file", l.batch(bob, w, "upload", secret, 200), "upload")
	l.is("not there yet", l.batch(bob, w, "download", secret, 200), "error 404")
	// Wrong bytes, too few, too many: nothing's kept.
	l.put(bob, w, oidOf(secret), strings.Repeat("SECRET ", 1000), 422)
	l.put(bob, w, oidOf(secret), secret[:10], 422)
	l.is("still not there", l.batch(bob, w, "download", secret, 200), "error 404")
	l.put(bob, w, oidOf(secret), secret, 200)
	l.put(bob, w, oidOf(secret), secret, 200) // again does no harm
	l.is("there", l.batch(bob, w, "download", secret, 200), "download")
	l.is("nothing to send", l.batch(bob, w, "upload", secret, 200), "")
	st, b, hd := l.do(bob, "GET", w, "objects/"+oidOf(secret), nil)
	if st != 200 || string(b) != secret || !strings.Contains(hd.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("get: %d, %d bytes, %v", st, len(b), hd)
	}

	// Others.
	if st, _, hd := l.do("", "POST", w, "objects/batch", map[string]any{"operation": "download"}); st != 401 || hd.Get("LFS-Authenticate") == "" {
		t.Errorf("no one, a private repo: %d %v", st, hd)
	}
	l.batch("nonsense", w, "download", secret, 401)
	l.batch("gdb_xyz", w, "download", secret, 403)
	l.batch(carol, w, "download", secret, 404)
	l.batch(fixture.TokenBobReadOnly, w, "upload", secret, 403)
	l.is("a read-only token", l.batch(fixture.TokenBobReadOnly, w, "download", secret, 200), "download")
	l.put(fixture.TokenBobReadOnly, w, oidOf("x"), "x", 403)
	l.put(carol, w, oidOf("x"), "x", 404)
	l.batch(dave, s, "upload", "x", 403)
	l.is("no one, a public repo", l.batch("", s, "download", "x", 200), "error 404")
	l.batch("", s, "upload", "x", 401)

	// Knowing the hash isn't having the file: the other repo is asked for
	// the bytes though Hagane holds them, and wrong ones don't get it.
	l.is("another repo", l.batch(alice, s, "upload", secret, 200), "upload")
	l.is("another repo", l.batch(alice, s, "download", secret, 200), "error 404")
	l.put(alice, s, oidOf(secret), strings.Repeat("0", len(secret)), 422)
	if st, _, _ := l.do(alice, "GET", s, "objects/"+oidOf(secret), nil); st != 404 {
		t.Fatalf("another repo's file: %d", st)
	}
	l.put(alice, s, oidOf(secret), secret, 200)
	if n := l.count(`SELECT count(*) FROM lfs_objects`); n != 1 {
		t.Errorf("%d objects for one content", n)
	}
	l.put(bob, w, oidOf(""), "", 200) // an empty file

	// The API, for the code view.
	g, err := l.as(bob).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf(secret), nil)
	want(t, "the file", g, err, 200)
	if g.JSON200.Size != int64(len(secret)) {
		t.Errorf("%+v", g.JSON200)
	}
	d, err := l.as(bob).DownloadLfsObjectWithResponse(ctx, "acme", "widgets", oidOf(secret), &client.DownloadLfsObjectParams{Name: ptr("a b.txt")})
	want(t, "download", d, err, 200)
	if string(d.Body) != secret || d.HTTPResponse.Header.Get("Content-Disposition") != "attachment; filename*=UTF-8''a%20b.txt" {
		t.Errorf("download %d bytes, %v", len(d.Body), d.HTTPResponse.Header)
	}
	g, err = l.as(bob).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf("nope"), nil)
	want(t, "no file", g, err, 404)
	g, err = l.as(carol).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf(secret), nil)
	want(t, "carol", g, err, 404)

	// Full, and archived.
	if _, err := l.srv.DB.Super.Exec(ctx, `UPDATE lfs_objects SET size = 50::bigint << 30 WHERE oid = $1`, oidOf(secret)); err != nil {
		t.Fatal(err)
	}
	l.is("full", l.batch(bob, w, "upload", "more", 200), "error 507")
	l.put(bob, w, oidOf("more"), "more", 507)
	if _, err := l.srv.DB.Super.Exec(ctx, `UPDATE repos SET archived = true WHERE id = $1`, fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	l.batch(alice, s, "upload", "x", 403)
	if a := l.srv.Last(t); a.Event != "lfs.object.uploaded" || a.Actor != "bob" {
		t.Errorf("audit %+v", a)
	}
}

// TestLFSGarbage: a file goes with the last repo that has it, never with a
// legal hold on, and not while another repo takes it up.
func TestLFSGarbage(t *testing.T) {
	t.Parallel()
	l := newLFS(t, newHarness(t))
	bob := fixture.TokenBob
	l.put(bob, "acme/widgets", oidOf("one"), "one", 200)
	l.put(fixture.TokenAlice, "acme/site", oidOf("one"), "one", 200)
	unlink := func(repo string) error {
		_, err := l.srv.DB.Super.Exec(ctx, `DELETE FROM lfs_links WHERE repo_id = $1`, repo)
		return err
	}
	if err := unlink(fixture.RepoSite); err != nil {
		t.Fatal(err)
	}
	l.is("the other still has it", l.batch(bob, "acme/widgets", "download", "one", 200), "download")
	hold, err := l.as(fixture.TokenAlice).CreateLegalHoldWithResponse(ctx, "acme", client.CreateLegalHold{Scope: client.LegalHoldScopeRepo,
		Org: ptr("acme"), Repo: ptr("widgets"), Reason: "Matter"})
	want(t, "hold", hold, err, 201)
	if err := unlink(fixture.RepoWidgets); err == nil {
		t.Fatal("a held file went")
	}
	free, err := l.as(fixture.TokenAlice).ReleaseLegalHoldWithResponse(ctx, "acme", hold.JSON201.Id)
	want(t, "let go", free, err, 200)

	// One repo drops it as another adds it, many times over: whoever has a
	// link has an object, and no live object's blob is garbage.
	for i := range 30 {
		var wg sync.WaitGroup
		wg.Go(func() { _ = unlink(fixture.RepoWidgets) })
		wg.Go(func() { l.put(fixture.TokenAlice, "acme/site", oidOf("one"), "one", 200) })
		wg.Wait()
		if n := l.count(`SELECT count(*) FROM lfs_objects o JOIN blob_garbage g ON g.key = o.blob_key`); n != 0 {
			t.Fatalf("round %d: a live file's blob is garbage", i)
		}
		if st, b, _ := l.do(fixture.TokenAlice, "GET", "acme/site", "objects/"+oidOf("one"), nil); st != 200 || string(b) != "one" {
			t.Fatalf("round %d: %d %s", i, st, b)
		}
		l.put(bob, "acme/widgets", oidOf("one"), "one", 200)
		if err := unlink(fixture.RepoSite); err != nil {
			t.Fatal(err)
		}
	}
	if err := unlink(fixture.RepoWidgets); err != nil {
		t.Fatal(err)
	}
	if n := l.count(`SELECT count(*) FROM lfs_objects`); n != 0 {
		t.Errorf("%d objects left", n)
	}
}

// TestLFSForks: a fork has its source's files; the base gets a fork's only
// for a pull request, and only those its commits name.
func TestLFSForks(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	l := newLFS(t, r.h)
	bob, alice, git := fixture.TokenBob, fixture.TokenAlice, l.srv.Git
	const W = fixture.RepoWidgets
	if _, err := l.srv.DB.Super.Exec(ctx, `INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org)
		VALUES ('88888888-8888-4888-8888-888888888888', $1, 'bobs', 'Bob''s', 'bobs')`, fixture.EnterpriseAcme); err != nil {
		t.Fatal(err)
	}
	if _, err := l.srv.DB.Super.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, role_id)
		SELECT '88888888-8888-4888-8888-888888888888', $1, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'`,
		fixture.Bob); err != nil {
		t.Fatal(err)
	}
	l.put(bob, "acme/widgets", oidOf("old"), "old", 200)
	fk, err := l.as(bob).CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("bobs")})
	want(t, "fork", fk, err, 202)
	F := fk.JSON202.Id.String()
	l.is("the source's file", l.batch(bob, "bobs/widgets", "download", "old", 200), "download")

	for _, c := range []string{"v1", "v2", "v3", "private"} {
		l.put(bob, "bobs/widgets", oidOf(c), c, 200)
	}
	r.drain(t) // pushes are read from here on
	br, err := l.as(bob).CreateBranchWithResponse(ctx, "bobs", "widgets", client.CreateBranch{Name: "fix", From: "main"})
	want(t, "branch", br, err, 201)
	git.Push(F, "fix", "One", map[string]string{"a.bin": pointerTo("v1")})
	git.Push(F, "fix", "Two", map[string]string{"a.bin": pointerTo("v2")})
	cr, err := l.as(bob).CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Fix", Head: "fix", Base: "main", HeadRepo: ptr("bobs/widgets")})
	want(t, "pull request", cr, err, 201)
	has := func(what string, wants map[string]string) {
		t.Helper()
		for c, w := range wants {
			l.is(what+": "+c, l.batch(alice, "acme/widgets", "download", c, 200), w)
		}
	}
	// Its head's, and what an earlier commit had; not what it doesn't name.
	has("opened", map[string]string{"v1": "download", "v2": "download", "v3": "error 404", "private": "error 404"})
	// A push brings its files before anything can run for it.
	git.Push(F, "fix", "Three", map[string]string{"a.bin": pointerTo("v3")})
	r.drain(t)
	has("pushed", map[string]string{"v1": "download", "v3": "download", "private": "error 404"})
	if n := l.count(`SELECT count(*) FROM lfs_links WHERE repo_id = $1 AND NOT inherited`, W); n != 1 {
		t.Errorf("%d of the base's own", n)
	}

	expire := func() {
		t.Helper()
		if _, err := db.New(l.srv.DB.App).LFSExpire(ctx, db.LFSExpireParams{Now: fixture.Now.Add(40 * 24 * time.Hour), Lim: 100}); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	has("open for a month", map[string]string{"v3": "download"})
	up, err := l.as(bob).UpdatePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, client.UpdatePull{State: ptr(client.Closed)})
	want(t, "close", up, err, 200)
	expire()
	has("closed a month ago", map[string]string{"v1": "error 404", "v3": "error 404"})

	// A second pull request, merged: they're the base's for good.
	cr, err = l.as(bob).CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Again", Head: "fix", Base: "main", HeadRepo: ptr("bobs/widgets")})
	want(t, "again", cr, err, 201)
	has("again", map[string]string{"v1": "download", "v3": "download"})
	mg, err := l.as(alice).MergePullWithResponse(ctx, "acme", "widgets", cr.JSON201.Number, nil, client.MergePull{})
	want(t, "merge", mg, err, 200)
	expire()
	if _, err := l.srv.DB.Super.Exec(ctx, `DELETE FROM lfs_links WHERE repo_id = $1`, F); err != nil {
		t.Fatal(err)
	}
	has("merged, and the fork gone", map[string]string{"v1": "download", "v3": "download", "private": "error 404"})

	// And the fork gets the base's when it's synced.
	l.put(bob, "acme/widgets", oidOf("new"), "new", 200)
	git.Push(W, "main", "New", map[string]string{"b.bin": pointerTo("new")})
	sy, err := l.as(bob).SyncForkBranchWithResponse(ctx, "bobs", "widgets", "main")
	want(t, "sync", sy, err, 200)
	l.is("synced", l.batch(bob, "bobs/widgets", "download", "new", 200), "download")
}

// TestLFSLocks: one lock a path; others' go only by force, by an admin.
func TestLFSLocks(t *testing.T) {
	t.Parallel()
	l := newLFS(t, newHarness(t))
	bob, alice := fixture.TokenBob, fixture.TokenAlice
	const w = "acme/widgets"
	type lock struct {
		ID, Path string
		Owner    struct{ Name string }
	}
	call := func(token, method, path string, body any, code int) (out struct {
		Lock         lock
		Locks        []lock
		Ours, Theirs []lock
	}) {
		t.Helper()
		st, b, _ := l.do(token, method, w, path, body)
		if st != code {
			t.Fatalf("%s %s: %d %s, want %d", method, path, st, b, code)
		}
		_ = json.Unmarshal(b, &out)
		return out
	}
	path := map[string]any{"path": "art/logo.psd"}
	k := call(bob, "POST", "locks", path, 201).Lock
	if k.Path != "art/logo.psd" || k.Owner.Name != "bob" {
		t.Fatalf("lock %+v", k)
	}
	if c := call(alice, "POST", "locks", path, 409).Lock; c.ID != k.ID {
		t.Errorf("the conflict %+v", c)
	}
	call(bob, "POST", "locks", map[string]any{"path": "../x"}, 422)
	call(fixture.TokenBobReadOnly, "POST", "locks", map[string]any{"path": "y"}, 403)
	if got := call(fixture.TokenBobReadOnly, "GET", "locks?path="+url.QueryEscape("art/logo.psd"), nil, 200).Locks; len(got) != 1 {
		t.Errorf("listed %v", got)
	}
	if v := call(alice, "POST", "locks/verify", map[string]any{}, 200); len(v.Ours) != 0 || len(v.Theirs) != 1 {
		t.Errorf("alice's view %+v", v)
	}
	if v := call(bob, "POST", "locks/verify", map[string]any{}, 200); len(v.Ours) != 1 || len(v.Theirs) != 0 {
		t.Errorf("bob's view %+v", v)
	}
	g, err := l.as(bob).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf("x"), &client.GetLfsObjectParams{Path: ptr("art/logo.psd")})
	want(t, "no file", g, err, 404)
	l.put(bob, w, oidOf("x"), "x", 200)
	g, err = l.as(bob).GetLfsObjectWithResponse(ctx, "acme", "widgets", oidOf("x"), &client.GetLfsObjectParams{Path: ptr("art/logo.psd")})
	want(t, "with its lock", g, err, 200)
	if g.JSON200.Lock == nil || g.JSON200.Lock.Owner != "bob" {
		t.Errorf("%s", g.Body)
	}
	call(alice, "POST", "locks/"+k.ID+"/unlock", map[string]any{}, 403)
	call(alice, "POST", "locks/"+k.ID+"/unlock", map[string]any{"force": true}, 200)
	if a := l.srv.Last(t); a.Event != "lfs.lock.deleted" || a.Actor != "alice" {
		t.Errorf("audit %+v", a)
	}
	call(bob, "POST", "locks/"+k.ID+"/unlock", map[string]any{}, 404)
	a := call(alice, "POST", "locks", path, 201).Lock
	call(bob, "POST", "locks/"+a.ID+"/unlock", map[string]any{"force": true}, 403)
	call(alice, "POST", "locks/"+a.ID+"/unlock", nil, 200)
}

// TestImportLFS: only for a repo being imported, and only the right bytes.
func TestImportLFS(t *testing.T) {
	t.Parallel()
	l := newLFS(t, newHarness(t))
	rid, eid := uuid.MustParse(fixture.RepoWidgets), uuid.MustParse(fixture.EnterpriseAcme)
	put := func(oid, body string) (bool, error) {
		return l.srv.Server.ImportLFS(ctx, rid, eid, oid, int64(len(body)), strings.NewReader(body))
	}
	if _, err := put(oidOf("a"), "a"); err == nil {
		t.Fatal("stored in a repo that isn't being imported")
	}
	if _, err := l.srv.DB.Super.Exec(ctx, `UPDATE repos SET importing = true WHERE id = $1`, rid); err != nil {
		t.Fatal(err)
	}
	if _, err := put(oidOf("a"), "b"); !errors.Is(err, server.ErrLFSBytes) {
		t.Fatalf("wrong bytes: %v", err)
	}
	if ok, err := put(oidOf("a"), "a"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := l.srv.DB.Super.Exec(ctx, `UPDATE repos SET importing = false WHERE id = $1`, rid); err != nil {
		t.Fatal(err)
	}
	l.is("imported", l.batch(fixture.TokenBob, "acme/widgets", "download", "a", 200), "download")
}
