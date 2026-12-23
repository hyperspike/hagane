package blobstore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/blobstore"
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
	if _, err := blobstore.NewDir("relative"); err == nil {
		t.Error("a relative directory was taken")
	}
}

// TestS3 runs against MinIO.
func TestS3(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	image := os.Getenv("HAGANE_TEST_MINIO_IMAGE")
	if image == "" {
		image = "chainguard/minio:latest"
	}
	ctr, err := testcontainers.Run(ctx, image,
		testcontainers.WithCmd("server", "/data"),
		testcontainers.WithEnv(map[string]string{"MINIO_ROOT_USER": "hagane", "MINIO_ROOT_PASSWORD": "hagane-secret"}),
		testcontainers.WithExposedPorts("9000/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/minio/health/live").WithPort("9000/tcp").WithStartupTimeout(2*time.Minute)))
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Skipf("no MinIO: %v", err)
	}
	ep, err := ctr.PortEndpoint(ctx, "9000/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("hagane", "hagane-secret", "")))
	if err != nil {
		t.Fatal(err)
	}
	raw := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true; o.BaseEndpoint = aws.String(ep) })
	if _, err := raw.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("blobs")}); err != nil {
		t.Fatal(err)
	}
	s, err := blobstore.NewS3(ctx, blobstore.S3Options{URL: "s3://blobs/hagane", PathStyle: true, Endpoint: ep,
		AccessKey: "hagane", SecretKey: "hagane-secret", Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	exercise(t, s)
	large(t, s, raw)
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
