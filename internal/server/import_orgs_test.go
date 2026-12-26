package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/githubtest"
)

// TestImportOrg cuts over an org of 50 repos, some of whose issues name
// another's, and syncs it: only what changed is written again.
func TestImportOrg(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	at := time.Date(2019, 3, 1, 12, 0, 0, 0, time.UTC)
	zoe := githubtest.Account{ID: 502, Login: "zoe"}
	const n = 50
	var repos []*githubtest.Repo
	remotes := map[string]map[string]string{}
	create := client.CreateImport{}
	for i := range n {
		name := fmt.Sprintf("r%02d", i)
		body := fmt.Sprintf("see Old-Acme/r%02d#1 and other/r01#1", (i+1)%n)
		repos = append(repos, &githubtest.Repo{ID: int64(100 + i), FullName: "old-acme/" + name, Branches: []string{"main"}, Issues: []*githubtest.Issue{
			{ID: int64(1000 + i), Number: 1, Title: "In " + name, Body: body, By: zoe, At: at, Updated: at,
				Comments: []*githubtest.Comment{{ID: int64(2000 + i), Body: "a comment", By: zoe, At: at}}}}})
		create.Repos = append(create.Repos, client.CreateImportRepo{Source: "old-acme/" + name, Name: ptr("new-" + name)})
	}
	gh := h.github(repos...)
	for _, r := range repos {
		remotes[gh.URL+"/"+r.FullName+".git"] = map[string]string{"refs/heads/main": "# " + r.FullName + "\n"}
	}
	h.srv.Git.Remotes = remotes
	create.ConnectionId = h.connect(gh, "acme")
	c, err := alice.CreateImportWithResponse(ctx, "acme", create)
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	get := func(state client.ImportState) *client.Import {
		t.Helper()
		h.work()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		if g.JSON200.State != state || len(*g.JSON200.Repos) != n {
			t.Fatalf("%s with %d repos, want %s", g.JSON200.State, len(*g.JSON200.Repos), state)
		}
		return g.JSON200
	}
	get(client.ImportStatePlanned)
	s, err := alice.StartImportWithResponse(ctx, "acme", id)
	want(t, "start", s, err, 200)
	if i := get(client.ImportStateImported); i.DoneCount != n {
		t.Fatalf("%d of %d arrived", i.DoneCount, n)
	}
	body := func(repo string) string {
		t.Helper()
		i, err := alice.GetIssueWithResponse(ctx, "acme", repo, 1, nil)
		want(t, "issue", i, err, 200)
		return i.JSON200.Body
	}
	if got, want := body("new-r49"), "see acme/new-r00#1 and [other/r01#1]("+gh.URL+"/other/r01/issues/1)"; got != want {
		t.Errorf("body %q, want %q", got, want)
	}

	// One repo has a push, and another an edited issue. xmin tells which
	// rows were written since.
	written := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		rows, err := h.srv.DB.Super.Query(ctx, `SELECT r.name || ' ' || w.what, w.x FROM repos r JOIN (
			SELECT repo_id, 'issue' AS what, xmin::text AS x FROM issues
			UNION ALL SELECT i.repo_id, 'comment', c.xmin::text FROM issue_comments c JOIN issues i ON i.id = c.issue_id) w ON w.repo_id = r.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(k, "new-") {
				out[k] = v
			}
		}
		return out
	}
	before := written()
	if len(before) != 2*n {
		t.Fatalf("%d rows", len(before))
	}
	h.srv.Advance(time.Hour)
	gh.With(func() {
		remotes[gh.URL+"/old-acme/r03.git"]["refs/heads/main"] = "# pushed\n"
		x := repos[7].Issues[0]
		x.Body, x.Updated = "edited", at.Add(24*time.Hour)
	})
	y, err := alice.SyncImportWithResponse(ctx, "acme", id)
	want(t, "sync", y, err, 200)
	get(client.ImportStateImported)
	var changed []string
	for k, v := range written() {
		if before[k] != v {
			changed = append(changed, k)
		}
	}
	if len(changed) != 1 || changed[0] != "new-r07 issue" || body("new-r07") != "edited" {
		t.Errorf("the sync wrote %v", changed)
	}
	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	if f.JSON200.State != client.ImportStateFinished {
		t.Errorf("state %s", f.JSON200.State)
	}
}

func lfsFile(path, body string) importer.File {
	sum := sha256.Sum256([]byte(body))
	return importer.File{OID: hex.EncodeToString(sum[:]), Size: int64(len(body)), Path: path}
}

// TestImportLFSFiles brings a repo's Git LFS files: checked, each once,
// resumed after a kill, and none missing unless that is accepted.
func TestImportLFSFiles(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/art", Branches: []string{"main"}, Files: map[string]string{".gitattributes": "*.psd filter=lfs"}, LFS: map[string]string{}}
	var files []importer.File
	add := func(path, body string) importer.File {
		x := lfsFile(path, body)
		files, repo.LFS[x.OID] = append(files, x), body
		return x
	}
	for i := range 60 { // more than one batch
		add(fmt.Sprintf("art/%02d.psd", i), fmt.Sprintf("picture %d", i))
	}
	gh := h.github(repo)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/art.git": {"refs/heads/main": "# art\n"}}
	list := func() { h.srv.Git.Files = map[string][]importer.File{"art": files} }
	list()
	conn := h.connect(gh, "acme")
	c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/art"}}})
	want(t, "plan", c, err, 201)
	id := c.JSON201.Id
	h.work()
	get := func() client.ImportRepo {
		t.Helper()
		g, err := alice.GetImportWithResponse(ctx, "acme", id)
		want(t, "get", g, err, 200)
		return (*g.JSON200.Repos)[0]
	}
	start := func() {
		t.Helper()
		s, err := alice.StartImportWithResponse(ctx, "acme", id)
		want(t, "start", s, err, 200)
	}
	arrived := func(what string, source, arrived int) {
		t.Helper()
		r := get()
		if x := r.Report.Lfs; r.State != client.ImportRepoStateImported || x == nil || x.Source != source || x.Arrived != arrived || len(x.Missing) != source-arrived {
			t.Fatalf("%s: %s in %s, %q, %+v", what, r.State, r.Phase, r.Problem, x)
		}
	}
	downloads := func(x importer.File) (n int) {
		gh.With(func() { n = gh.Downloads[x.OID] })
		return n
	}

	// The worker loses its lease in the second batch, one link has run out,
	// and one download breaks off: another worker brings the rest.
	broken, expired := files[3], files[4]
	killed := false
	gh.With(func() {
		gh.Download = func(w http.ResponseWriter, oid string, nth int) bool {
			switch {
			case oid == broken.OID && nth == 1:
				_, _ = io.WriteString(w, "pict")
				return true
			case oid == expired.OID && nth == 1:
				w.WriteHeader(http.StatusForbidden)
				return true
			case oid == files[55].OID && !killed:
				killed = true
				if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE import_repos SET lease = gen_random_uuid(), leased_until = NULL`); err != nil {
					t.Error(err)
				}
			}
			return false
		}
	})
	start()
	h.work()
	arrived("the first time", 60, 60)
	if !killed || downloads(broken) != 2 || downloads(expired) != 2 || downloads(files[10]) != 1 {
		t.Errorf("killed %v; downloads %d, %d, %d", killed, downloads(broken), downloads(expired), downloads(files[10]))
	}
	rd, err := h.srv.Blobs.Get(ctx, blobKey(t, h, broken.OID))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rd)
	_ = rd.Close()
	if err != nil || string(b) != "picture 3" {
		t.Errorf("the file is %q, %v", b, err)
	}

	// A sync brings the new one alone. One gone from there, and one whose
	// bytes are wrong, fail the repo.
	sync := func() {
		t.Helper()
		y, err := alice.SyncImportWithResponse(ctx, "acme", id)
		want(t, "sync", y, err, 200)
		h.work()
	}
	fresh := add("new.psd", "new")
	list()
	sync()
	arrived("a sync", 61, 61)
	if downloads(fresh) != 1 || downloads(files[10]) != 1 {
		t.Errorf("the sync downloaded %d of the new and %d of the old", downloads(fresh), downloads(files[10]))
	}
	gone, wrong, last := add("gone.psd", "gone"), add("wrong.psd", "wrong"), add("last.psd", "last")
	gh.With(func() {
		delete(repo.LFS, gone.OID)
		repo.LFS[wrong.OID] = "wr0ng"
	})
	list()
	sync()
	if r := get(); r.State != client.ImportRepoStateFailed || !strings.Contains(r.Problem, "gone.psd") || !strings.Contains(r.Problem, "one of 2") {
		t.Fatalf("files missing: %s %q", r.State, r.Problem)
	}
	// Accepted after the start, which changes nothing else then.
	u, err := alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{Repos: &[]client.ImportRepoChange{{Id: get().Id, Name: ptr("other")}}})
	want(t, "rename it now", u, err, 409)
	u, err = alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{AcceptMissingLfs: ptr(true)})
	want(t, "accept", u, err, 200)
	start()
	h.work()
	arrived("without them", 64, 62)
	for _, m := range get().Report.Lfs.Missing {
		if m.Oid == gone.OID && !strings.Contains(m.Why, "doesn't have it") || m.Oid == wrong.OID && !strings.Contains(m.Why, "isn't the file") {
			t.Errorf("missing %+v", m)
		}
	}
	if downloads(last) != 1 || downloads(wrong) != 6 {
		t.Errorf("downloads: %d of the last, %d of the wrong one", downloads(last), downloads(wrong))
	}
	// Git LFS is off there now: what is here stays.
	gh.With(func() { repo.LFS = nil })
	sync()
	arrived("with it off", 64, 62)
	f, err := alice.FinishImportWithResponse(ctx, "acme", id)
	want(t, "finish", f, err, 200)
	u, err = alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{AcceptMissingLfs: ptr(false)})
	want(t, "change it once over", u, err, 409)
}

func blobKey(t *testing.T, h *harness, oid string) (key string) {
	t.Helper()
	if err := h.srv.DB.Super.QueryRow(context.Background(), `SELECT blob_key FROM lfs_objects WHERE oid = $1`, oid).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

// TestImportLFSRoom: files too large, or too many, stop a repo before
// anything is downloaded, unless it may do without them.
func TestImportLFSRoom(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	small := lfsFile("small.psd", "small")
	repo := &githubtest.Repo{ID: 7, FullName: "old-acme/art", Branches: []string{"main"}, LFS: map[string]string{small.OID: "small"}}
	gh := h.github(repo)
	h.srv.Git.Remotes = map[string]map[string]string{gh.URL + "/old-acme/art.git": {"refs/heads/main": "# art\n"}}
	conn := h.connect(gh, "acme")
	huge := importer.File{OID: strings.Repeat("a", 64), Size: 11 << 30, Path: "huge.psd"}
	var many []importer.File
	for i := range 6 {
		many = append(many, importer.File{OID: strings.Repeat(fmt.Sprint(i), 64), Size: 9 << 30, Path: "many.psd"})
	}
	for what, x := range map[string]struct {
		files   []importer.File
		problem string
		missing int
	}{
		"huge": {[]importer.File{huge, small}, "It is 11 GiB, and a file here is at most 10 GiB.", 1},
		"many": {append(many, small), "take 54 GiB, and a repository here has room for 50 GiB", 6},
	} {
		h.srv.Git.Files = map[string][]importer.File{what: x.files}
		gh.With(func() { clear(gh.Downloads) })
		c, err := alice.CreateImportWithResponse(ctx, "acme", client.CreateImport{ConnectionId: conn, Repos: []client.CreateImportRepo{{Source: "old-acme/art", Name: &what}}})
		want(t, "plan", c, err, 201)
		id := c.JSON201.Id
		h.work()
		for _, accept := range []bool{false, true} {
			u, err := alice.UpdateImportWithResponse(ctx, "acme", id, client.UpdateImport{AcceptMissingLfs: &accept})
			want(t, "accept", u, err, 200)
			s, err := alice.StartImportWithResponse(ctx, "acme", id)
			want(t, "start", s, err, 200)
			h.work()
			g, err := alice.GetImportWithResponse(ctx, "acme", id)
			want(t, "get", g, err, 200)
			r := (*g.JSON200.Repos)[0]
			switch {
			case !accept && (r.State != client.ImportRepoStateFailed || !strings.Contains(r.Problem, x.problem) || len(gh.Downloads) != 0):
				t.Errorf("%s: %s %q", what, r.State, r.Problem)
			case accept && (r.State != client.ImportRepoStateImported || r.Report.Lfs.Arrived != 1 || len(r.Report.Lfs.Missing) != x.missing || r.Report.Lfs.Bytes != 5):
				t.Errorf("%s: %s %q %+v", what, r.State, r.Problem, r.Report.Lfs)
			}
		}
	}
}
