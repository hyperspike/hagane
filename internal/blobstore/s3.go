package blobstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// S3 keeps blobs in an S3 bucket, under a prefix.
type S3 struct {
	client         *s3.Client
	public         *s3.PresignClient // for the address clients use
	http           *http.Client
	custom         bool
	bucket, prefix string
}

// S3Options configure NewS3.
type S3Options struct {
	// URL is s3://bucket/prefix.
	URL string
	// PathStyle addresses the bucket in the path (MinIO and most other
	// S3-compatible stores).
	PathStyle bool
	// Endpoint overrides the S3 endpoint (AWS_ENDPOINT_URL_S3 does too).
	Endpoint string
	// PublicEndpoint is the endpoint clients reach the bucket by, for the
	// URLs Hagane signs for them; Endpoint by default.
	PublicEndpoint string
	// Credentials, for tests; unset uses the default AWS chain.
	AccessKey, SecretKey, Region string
	// HTTP is the client S3 is reached with, such as an egress one for a
	// bucket a user named; the SDK's own if nil.
	HTTP *http.Client
}

// NewS3 is the store at o.URL.
func NewS3(ctx context.Context, o S3Options) (*S3, error) {
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "s3" || u.Host == "" {
		return nil, fmt.Errorf("blobstore: %q is not s3://bucket/prefix", o.URL)
	}
	var opts []func(*config.LoadOptions) error
	if o.AccessKey != "" {
		opts = append(opts, config.WithCredentialsProvider(aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: o.AccessKey, SecretAccessKey: o.SecretKey}, nil
		})))
	}
	if o.Region != "" {
		opts = append(opts, config.WithRegion(o.Region))
	}
	if o.HTTP != nil {
		opts = append(opts, config.WithHTTPClient(o.HTTP))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(cfg, func(so *s3.Options) {
		so.UsePathStyle = o.PathStyle
		if o.Endpoint != "" {
			so.BaseEndpoint = aws.String(o.Endpoint)
		}
	})
	public := client
	if o.PublicEndpoint != "" {
		if e, err := url.Parse(o.PublicEndpoint); err != nil || e.Scheme != "https" && e.Scheme != "http" || e.Host == "" {
			return nil, fmt.Errorf("blobstore: %q is not an S3 endpoint's URL", o.PublicEndpoint)
		}
		public = s3.NewFromConfig(cfg, func(so *s3.Options) {
			so.UsePathStyle = o.PathStyle
			so.BaseEndpoint = aws.String(o.PublicEndpoint)
		})
	}
	return &S3{client: client, public: s3.NewPresignClient(public), http: &http.Client{Timeout: 30 * time.Second},
		custom: client.Options().BaseEndpoint != nil && o.PublicEndpoint == "", bucket: u.Host, prefix: strings.Trim(u.Path, "/")}, nil
}

// MaybePrivate says whether the bucket is at an endpoint of the install's
// own that nobody has said clients can reach.
func (s *S3) MaybePrivate() bool { return s.custom }

// Name implements Store.
func (s *S3) Name() string { return "s3://" + s.bucket + "/" + s.prefix }

func (s *S3) key(key string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	if s.prefix == "" {
		return key, nil
	}
	return s.prefix + "/" + key, nil
}

const (
	// partSize is how much of a blob Put holds in memory at once, so the
	// SDK can sign it over plain HTTP too. A larger blob goes up in parts
	// of this size (S3 takes no less than 5 MiB).
	partSize = 16 << 20
	// maxParts is the most parts S3 takes.
	maxParts = 10000
	// abortTimeout bounds dropping a failed upload's parts.
	abortTimeout = 30 * time.Second
)

// Put implements Store.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	k, err := s.key(key)
	if err != nil {
		return err
	}
	if size < 0 || size > partSize*maxParts {
		return fmt.Errorf("blobstore: %s: can't put %d bytes", key, size)
	}
	if size > partSize {
		if err := s.putParts(ctx, k, r, size); err != nil {
			return fmt.Errorf("blobstore: %s: %w", key, err)
		}
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return err
	}
	if int64(len(b)) != size {
		return fmt.Errorf("blobstore: %s: got %d bytes, want %d", key, len(b), size)
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k), Body: bytes.NewReader(b),
		ContentLength: aws.Int64(size)})
	return err
}

// putParts is Put for a blob over partSize. The blob appears at k only once
// every part has arrived; on failure the parts are dropped.
func (s *S3) putParts(ctx context.Context, k string, r io.Reader, size int64) (err error) {
	up, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(k),
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32})
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		// The caller may have gone, and S3 bills for parts left behind.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
		defer cancel()
		if _, aerr := s.client.AbortMultipartUpload(actx, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.bucket),
			Key: aws.String(k), UploadId: up.UploadId}); aerr != nil {
			err = errors.Join(err, fmt.Errorf("dropping its parts: %w", aerr))
		}
	}()
	var parts []types.CompletedPart
	buf := make([]byte, partSize)
	for sent := int64(0); sent < size; {
		b := buf[:min(partSize, size-sent)]
		if n, err := io.ReadFull(r, b); err != nil {
			return fmt.Errorf("got %d bytes, want %d: %w", sent+int64(n), size, err)
		}
		num := aws.Int32(int32(len(parts) + 1)) // #nosec G115 -- at most maxParts (10,000) parts: Put checks size against partSize*maxParts
		out, err := s.client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(s.bucket), Key: aws.String(k),
			UploadId: up.UploadId, PartNumber: num, Body: bytes.NewReader(b), ContentLength: aws.Int64(int64(len(b))),
			ChecksumAlgorithm: types.ChecksumAlgorithmCrc32})
		if err != nil {
			return err
		}
		parts = append(parts, types.CompletedPart{PartNumber: num, ETag: out.ETag, ChecksumCRC32: out.ChecksumCRC32})
		sent += int64(len(b))
	}
	switch n, err := io.ReadFull(r, buf[:1]); {
	case n > 0:
		return fmt.Errorf("more than the %d bytes promised", size)
	case err != io.EOF:
		return err
	}
	_, err = s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(k),
		UploadId: up.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
	return err
}

// Get implements Store.
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	k, err := s.key(key)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)})
	var nk *types.NoSuchKey
	if errors.As(err, &nk) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return out.Body, nil
}

// Delete implements Store.
func (s *S3) Delete(ctx context.Context, key string) error {
	k, err := s.key(key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)})
	return err
}
