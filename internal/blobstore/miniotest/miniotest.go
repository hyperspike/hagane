// Package miniotest runs MinIO for tests of what S3 does.
package miniotest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/internal/blobstore"
)

// Bucket is the bucket Start makes, and Prefix where its store keeps blobs.
const (
	Bucket = "blobs"
	Prefix = "hagane"
)

// Start runs MinIO with a bucket for t. It gives the options for a store
// there and a client that looks behind the store's back. It skips t
// without Docker.
func Start(t testing.TB) (blobstore.S3Options, *s3.Client) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	ctx := context.Background()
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
	raw := s3.New(s3.Options{Region: "us-east-1", UsePathStyle: true, BaseEndpoint: aws.String(ep),
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "hagane", SecretAccessKey: "hagane-secret"}, nil
		})})
	if _, err := raw.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(Bucket)}); err != nil {
		t.Fatal(err)
	}
	return blobstore.S3Options{URL: "s3://" + Bucket + "/" + Prefix, PathStyle: true, Endpoint: ep,
		AccessKey: "hagane", SecretKey: "hagane-secret", Region: "us-east-1"}, raw
}
