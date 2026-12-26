package blobstore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
)

var ctx = context.Background()

// exercise is what every store must do.
func exercise(t *testing.T, s blobstore.Store) {
	t.Helper()
	put := func(key, body string) error { return s.Put(ctx, key, strings.NewReader(body), int64(len(body))) }
	get := func(key string) (string, error) {
		r, err := s.Get(ctx, key)
		if err != nil {
			return "", err
		}
		defer r.Close()
		b, err := io.ReadAll(r)
		return string(b), err
	}
	if err := put("artifacts/r1/7/block-a", "hello"); err != nil {
		t.Fatal(err)
	}
	if b, err := get("artifacts/r1/7/block-a"); err != nil || b != "hello" {
		t.Fatalf("get: %q %v", b, err)
	}
	if err := put("artifacts/r1/7/block-a", "replaced"); err != nil {
		t.Fatal(err)
	}
	if b, _ := get("artifacts/r1/7/block-a"); b != "replaced" {
		t.Fatalf("replaced: %q", b)
	}
	if _, err := get("artifacts/r1/7/missing"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := s.Put(ctx, "artifacts/short", strings.NewReader("abc"), 5); err == nil {
		t.Error("a short body was kept")
	}
	if _, err := get("artifacts/short"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("a failed put left a blob: %v", err)
	}
	for _, bad := range []string{"../x", "a/../b", "/abs", "a//b", "a/b/", "a b", ""} {
		if err := put(bad, "x"); err == nil {
			t.Errorf("key %q was taken", bad)
		}
	}
	if err := s.Delete(ctx, "artifacts/r1/7/block-a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "artifacts/r1/7/block-a"); err != nil {
		t.Fatalf("deleting a missing blob: %v", err)
	}
	if _, err := get("artifacts/r1/7/block-a"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	big := bytes.Repeat([]byte("x"), 1<<20)
	if err := s.Put(ctx, "big", bytes.NewReader(big), int64(len(big))); err != nil {
		t.Fatal(err)
	}
	if b, _ := get("big"); len(b) != len(big) {
		t.Fatalf("big: %d", len(b))
	}
}

func TestDir(t *testing.T) {
	d, err := blobstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exercise(t, d)
	listed := func() map[string]bool {
		got := map[string]bool{}
		if err := d.List(ctx, func(o blobstore.Object) error {
			if o.Modified.IsZero() {
				t.Errorf("%s has no time", o.Key)
			}
			got[o.Key] = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for k := range listed() {
		if err := d.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"a/b/one", "two"} {
		if err := d.Put(ctx, k, strings.NewReader("x"), 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := listed(); len(got) != 2 || !got["a/b/one"] || !got["two"] {
		t.Errorf("listed %v", got)
	}
	if _, err := blobstore.NewDir("relative"); err == nil {
		t.Error("a relative directory was taken")
	}
}

// TestS3 runs against MinIO.
func TestS3(t *testing.T) {
	o, raw := miniotest.Start(t)
	s, err := blobstore.NewS3(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	exercise(t, s)
	large(t, s, raw)
	direct(t, s, o)
	// Under the prefix.
	if _, err := raw.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("blobs"), Key: aws.String("hagane/big")}); err != nil {
		t.Fatalf("not under the prefix: %v", err)
	}
}

// pattern is n bytes that differ from one part of an upload to the next.
func pattern(n int64) io.Reader { return io.LimitReader(rand.NewChaCha8([32]byte{1}), n) }

// brokenReader fails once r is read.
type brokenReader struct{ r io.Reader }

func (b brokenReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		err = errors.New("the client went away")
	}
	return n, err
}

// large is a blob sent to S3 in parts: whole and in order, or not at all.
func large(t *testing.T, s *blobstore.S3, raw *s3.Client) {
	t.Helper()
	const mib = 1 << 20
	// Whole parts exactly, a byte either side of one, and more than 64 MiB.
	for _, size := range []int64{16 * mib, 16*mib + 1, 32 * mib, 70*mib + 5} {
		if err := s.Put(ctx, "large/ok", pattern(size), size); err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		r, err := s.Get(ctx, "large/ok")
		if err != nil {
			t.Fatal(err)
		}
		got, want := sha256.New(), sha256.New()
		n, err := io.Copy(got, r)
		_ = r.Close()
		if _, werr := io.Copy(want, pattern(size)); err != nil || werr != nil {
			t.Fatal(err, werr)
		}
		if n != size || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
			t.Fatalf("%d bytes came back as %d, or changed", size, n)
		}
	}
	// A body that's short, long or cut off leaves neither a blob nor parts.
	const size = 40 * mib
	for name, body := range map[string]io.Reader{
		"short":  pattern(size - 1),
		"long":   pattern(size + 1),
		"broken": brokenReader{pattern(20 * mib)},
	} {
		if err := s.Put(ctx, "large/"+name, body, size); err == nil {
			t.Errorf("a %s body was kept", name)
		}
		if _, err := s.Get(ctx, "large/"+name); !errors.Is(err, blobstore.ErrNotFound) {
			t.Errorf("a %s body left a blob: %v", name, err)
		}
		// MinIO lists uploads by the exact key only.
		ups, err := raw.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String("blobs"),
			Prefix: aws.String("hagane/large/" + name)})
		if err != nil {
			t.Fatal(err)
		}
		if len(ups.Uploads) != 0 {
			t.Errorf("a %s body left its parts", name)
		}
	}
}

// send does what a client does with a signed URL.
func send(t *testing.T, method, url string, h map[string]string, body string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b), res.Header
}

// direct is what clients do by themselves: send the bytes a URL was signed
// for and no others, and fetch.
func direct(t *testing.T, s *blobstore.S3, o blobstore.S3Options) {
	t.Helper()
	const body = "the file"
	sum := sha256.Sum256([]byte(body))
	href, h, err := s.PresignPut(ctx, "lfs/a", sum[:], int64(len(body)), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	h["Content-Type"] = "application/octet-stream" // as git-lfs sends, unsigned
	for what, c := range map[string]struct {
		h    map[string]string
		body string
	}{
		"wrong bytes":             {h, "the fire"},
		"too few":                 {h, "the"},
		"no checksum":             {nil, "the fire"},
		"right, with no checksum": {nil, body},
		"public":                  {map[string]string{"x-amz-checksum-sha256": h["x-amz-checksum-sha256"], "x-amz-acl": "public-read"}, body},
	} {
		if st, _, _ := send(t, http.MethodPut, href, c.h, c.body); st < 400 {
			t.Errorf("%s: %d", what, st)
		}
	}
	if _, _, err := s.Stat(ctx, "lfs/a"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Fatalf("something was kept: %v", err)
	}
	if st, b, _ := send(t, http.MethodPut, href, h, body); st != 200 {
		t.Fatalf("put: %d %s", st, b)
	}
	if n, got, err := s.Stat(ctx, "lfs/a"); err != nil || n != int64(len(body)) || got != nil && !bytes.Equal(got, sum[:]) {
		t.Errorf("stat: %d %x %v", n, got, err)
	}
	get, err := s.PresignGet(ctx, "lfs/a", "a b.bin", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if st, b, hd := send(t, http.MethodGet, get, nil, ""); st != 200 || b != body || hd.Get("Content-Disposition") != "attachment; filename*=UTF-8''a%20b.bin" {
		t.Errorf("get: %d %q %v", st, b, hd)
	}
	if st, b, _ := send(t, http.MethodGet, get, map[string]string{"Range": "bytes=4-7"}, ""); st != 206 || b != "file" {
		t.Errorf("resumed: %d %q", st, b)
	}
	if st, _, _ := send(t, http.MethodGet, strings.Replace(get, "lfs/a", "large/ok", 1), nil, ""); st != 403 {
		t.Errorf("another key by that URL: %d", st)
	}
	for _, size := range []int64{0, blobstore.MaxDirectPut + 1} {
		if _, _, err := s.PresignPut(ctx, "lfs/a", sum[:], size, time.Minute); err == nil {
			t.Errorf("signed for %d bytes", size)
		}
	}
	if err := s.CheckDirect(ctx); err != nil {
		t.Errorf("MinIO: %v", err)
	}

	o.PublicEndpoint = "https://files.example.com"
	pub, err := blobstore.NewS3(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if href, _, err := pub.PresignPut(ctx, "lfs/a", sum[:], 8, time.Minute); err != nil || !strings.HasPrefix(href, "https://files.example.com/blobs/hagane/lfs/a?") {
		t.Errorf("for clients: %s %v", href, err)
	}
	if err := pub.CheckDirect(ctx); err != nil {
		t.Errorf("the check goes by Hagane's own address: %v", err)
	}
	if s.MaybePrivate() == pub.MaybePrivate() {
		t.Error("a public endpoint makes no difference")
	}
}

// TestCheckDirect: a store that takes what it shouldn't, or nothing, is
// found out, and one that's down isn't judged.
func TestCheckDirect(t *testing.T) {
	for what, c := range map[string]struct {
		put       func(r *http.Request) int
		unchecked bool
	}{
		"takes anything": {func(*http.Request) int { return 200 }, true},
		"ignores no checksum": {func(r *http.Request) int {
			return map[bool]int{true: 200, false: 400}[r.Header.Get("X-Amz-Checksum-Sha256") == ""]
		}, true},
		"refuses the header": {func(*http.Request) int { return 400 }, true},
		"is down":            {func(*http.Request) int { return 503 }, false},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				w.WriteHeader(c.put(r))
			}
		}))
		s, err := blobstore.NewS3(ctx, blobstore.S3Options{URL: "s3://b", PathStyle: true, Endpoint: ts.URL, AccessKey: "a", SecretKey: "b", Region: "us-east-1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CheckDirect(ctx); err == nil || errors.Is(err, blobstore.ErrUnchecked) != c.unchecked {
			t.Errorf("a store that %s: %v", what, err)
		}
		ts.Close()
	}
}
