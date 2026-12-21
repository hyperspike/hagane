package auditlog_test

import (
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

	"github.com/hyperspike/hagane/internal/auditlog"
)

// TestS3ObjectLock: an anchor written to a bucket with Object Lock can't be
// deleted or overwritten before its retention ends, by the very
// credentials that wrote it.
func TestS3ObjectLock(t *testing.T) {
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
	for _, b := range []string{"anchors", "plain"} {
		if _, err := raw.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(b),
			ObjectLockEnabledForBucket: aws.Bool(b == "anchors")}); err != nil {
			t.Fatal(err)
		}
	}

	opts := auditlog.S3Options{PathStyle: true, Endpoint: ep, AccessKey: "hagane", SecretKey: "hagane-secret", Region: "us-east-1"}
	opts.URL = "s3://plain/x"
	plain, err := auditlog.NewS3(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.Check(ctx); err == nil {
		t.Error("a bucket without Object Lock passed the check")
	}
	opts.URL = "s3://anchors/audit"
	st, err := auditlog.NewS3(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Check(ctx); err != nil {
		t.Fatal(err)
	}
	loc, err := st.Put(ctx, "e/00000000000000000003.json", []byte(`{"seq":3}`), time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	key, version, ok := strings.Cut(strings.TrimPrefix(loc, "s3://anchors/"), "?versionId=")
	if !ok || key != "audit/e/00000000000000000003.json" || version == "" {
		t.Fatalf("location %s", loc)
	}
	if _, err := raw.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("anchors"), Key: aws.String(key),
		VersionId: aws.String(version)}); err == nil {
		t.Fatal("deleted a locked anchor")
	}
	if _, err := raw.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("anchors"), Key: aws.String(key),
		VersionId: aws.String(version), BypassGovernanceRetention: aws.Bool(true)}); err == nil {
		t.Fatal("deleted a locked anchor bypassing governance: it isn't in compliance mode")
	}
	got, err := raw.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("anchors"), Key: aws.String(key), VersionId: aws.String(version)})
	if err != nil {
		t.Fatal(err)
	}
	_ = got.Body.Close()
	if got.ObjectLockMode != "COMPLIANCE" {
		t.Fatalf("lock mode %q", got.ObjectLockMode)
	}
}
