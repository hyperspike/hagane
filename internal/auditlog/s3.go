package auditlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// S3 keeps anchors in an S3 bucket with Object Lock, in compliance mode:
// until an object's retain-until date nobody, the bucket's owner and AWS's
// root user included, can overwrite or delete that version. The bucket
// must have been created with Object Lock enabled.
type S3 struct {
	client *s3.Client
	bucket string
	prefix string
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
	// Credentials, for tests; unset uses the default AWS chain.
	AccessKey, SecretKey, Region string
}

// NewS3 returns the store at o.URL.
func NewS3(ctx context.Context, o S3Options) (*S3, error) {
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "s3" || u.Host == "" {
		return nil, fmt.Errorf("auditlog: %q is not s3://bucket/prefix", o.URL)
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
	return &S3{client: client, bucket: u.Host, prefix: strings.Trim(u.Path, "/")}, nil
}

// Check says whether the bucket has Object Lock on, so a misconfigured
// bucket is found at startup rather than at the first anchor.
func (s *S3) Check(ctx context.Context) error {
	out, err := s.client.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: aws.String(s.bucket)})
	if err != nil {
		return fmt.Errorf("auditlog: bucket %s: %w", s.bucket, err)
	}
	if out.ObjectLockConfiguration == nil || out.ObjectLockConfiguration.ObjectLockEnabled != types.ObjectLockEnabledEnabled {
		return errors.New("auditlog: bucket " + s.bucket + " doesn't have Object Lock enabled")
	}
	return nil
}

// Put implements Store.
func (s *S3) Put(ctx context.Context, key string, body []byte, retainUntil time.Time) (string, error) {
	if s.prefix != "" {
		key = s.prefix + "/" + key
	}
	out, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader(body),
		ContentType:               aws.String("application/json"),
		ChecksumAlgorithm:         types.ChecksumAlgorithmSha256,
		ObjectLockMode:            types.ObjectLockModeCompliance,
		ObjectLockRetainUntilDate: aws.Time(retainUntil),
	})
	if err != nil {
		return "", err
	}
	loc := "s3://" + s.bucket + "/" + key
	if out.VersionId != nil {
		loc += "?versionId=" + url.QueryEscape(*out.VersionId)
	}
	return loc, nil
}

// Object is one object in the bucket, its key without the store's prefix.
type Object struct {
	Key      string
	Modified time.Time
}

// List is every object under prefix (a key's start, after the store's
// own prefix), in key order.
func (s *S3) List(ctx context.Context, prefix string) ([]Object, error) {
	full := prefix
	if s.prefix != "" {
		full = s.prefix + "/" + prefix
	}
	var out []Object
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(full)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			k := aws.ToString(o.Key)
			if s.prefix != "" {
				k = strings.TrimPrefix(k, s.prefix+"/")
			}
			out = append(out, Object{Key: k, Modified: aws.ToTime(o.LastModified)})
		}
	}
	return out, nil
}

// Get is the newest version of key's object.
func (s *S3) Get(ctx context.Context, key string) ([]byte, error) {
	if s.prefix != "" {
		key = s.prefix + "/" + key
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
}
