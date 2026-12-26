package server_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestArchive: the source at a ref as tar.gz and zip, for those who read
// the code; one that breaks partway fails to download.
func TestArchive(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob := h.as(fixture.TokenBob)
	sha := h.srv.Git.PushAs(fixture.RepoWidgets, "feat/x", "Add", map[string]string{"src/a.txt": "hello"}, 42)
	get := func(c *client.ClientWithResponses, p client.GetArchiveParams, code int) *client.GetArchiveResponse {
		t.Helper()
		r, err := c.GetArchiveWithResponse(ctx, "acme", "widgets", &p)
		want(t, "archive", r, err, code)
		return r
	}
	ref, zipped := "feat/x", client.Zip
	r := get(bob, client.GetArchiveParams{Ref: &ref}, 200)
	gz, err := gzip.NewReader(bytes.NewReader(r.Body))
	if err != nil {
		t.Fatal(err)
	}
	found, tr := map[string]string{}, tar.NewReader(gz)
	for hd, err := tr.Next(); err == nil; hd, err = tr.Next() {
		b, _ := io.ReadAll(tr)
		found[hd.Name] = string(b)
	}
	if found["widgets-feat-x/src/a.txt"] != "hello" {
		t.Fatalf("tar.gz: %v", found)
	}
	if hd := r.HTTPResponse.Header; hd.Get("Content-Disposition") != "attachment; filename*=UTF-8''widgets-feat-x.tar.gz" ||
		!strings.Contains(hd.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("headers %v", hd)
	}
	etag := r.HTTPResponse.Header.Get("ETag")
	get(bob, client.GetArchiveParams{Ref: &ref, IfNoneMatch: &etag}, 304)

	r = get(bob, client.GetArchiveParams{Ref: &sha, Format: &zipped}, 200)
	zr, err := zip.NewReader(bytes.NewReader(r.Body), int64(len(r.Body)))
	if err != nil || !slices.ContainsFunc(zr.File, func(f *zip.File) bool { return f.Name == "widgets-"+sha+"/src/a.txt" }) {
		t.Fatalf("zip: %v", err)
	}
	get(bob, client.GetArchiveParams{}, 200)
	none := "nope"
	get(bob, client.GetArchiveParams{Ref: &none}, 404)
	get(h.as(fixture.TokenDave), client.GetArchiveParams{}, 404)

	h.srv.Git.ArchiveBreaks = true
	if r, err := bob.GetArchiveWithResponse(ctx, "acme", "widgets", &client.GetArchiveParams{Ref: &ref}); err == nil {
		t.Fatalf("half an archive passed for one: %d, %d bytes", r.StatusCode(), len(r.Body))
	}
}
