package blobstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// Direct is a store clients can reach by themselves, with URLs Hagane
// signs (docs/design/lfs.md §3, §4).
type Direct interface {
	Store
	// PresignPut is where to PUT key's blob, and the headers to send: only
	// size bytes with the SHA-256 sum are taken, if CheckDirect passes.
	PresignPut(ctx context.Context, key string, sum []byte, size int64, ttl time.Duration) (string, map[string]string, error)
	// PresignGet is where to GET key's blob, as an attachment called name.
	PresignGet(ctx context.Context, key, name string, ttl time.Duration) (string, error)
	// Stat is key's blob's size, and its SHA-256 when the store says;
	// ErrNotFound without one.
	Stat(ctx context.Context, key string) (size int64, sum []byte, err error)
	// CheckDirect tries whether the store holds an upload to its hash:
	// ErrUnchecked when it doesn't, any other error when it couldn't tell.
	CheckDirect(ctx context.Context) error
}

// MaxDirectPut is the most S3 takes in one PUT.
const MaxDirectPut = 5_000_000_000

// ErrUnchecked means a store can't be trusted to check what clients send.
var ErrUnchecked = errors.New("blobstore: the store doesn't check uploads")

// The headers that hold an upload to its bytes. They must be signed as
// headers: S3 ignores a checksum in the query.
const (
	checksumHeader = "x-amz-checksum-sha256"
	lengthHeader   = "content-length"
)

// PresignPut implements Direct.
func (s *S3) PresignPut(ctx context.Context, key string, sum []byte, size int64, ttl time.Duration) (string, map[string]string, error) {
	return s.presignPut(ctx, s.public, key, sum, size, ttl)
}

func (s *S3) presignPut(ctx context.Context, c *s3.PresignClient, key string, sum []byte, size int64, ttl time.Duration) (string, map[string]string, error) {
	k, err := s.key(key)
	if err != nil {
		return "", nil, err
	}
	if len(sum) != sha256.Size || size <= 0 || size > MaxDirectPut {
		return "", nil, fmt.Errorf("blobstore: %s: can't sign an upload of %d bytes", key, size)
	}
	b64 := base64.StdEncoding.EncodeToString(sum)
	req, err := c.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k),
		ContentLength: aws.Int64(size), ChecksumSHA256: aws.String(b64)}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", nil, err
	}
	// Were either left out, the URL would take any bytes.
	u, err := url.Parse(req.URL)
	if err != nil {
		return "", nil, err
	}
	signed := strings.Split(strings.ToLower(u.Query().Get("X-Amz-SignedHeaders")), ";")
	if !slices.Contains(signed, checksumHeader) || !slices.Contains(signed, lengthHeader) {
		return "", nil, fmt.Errorf("%w: the SDK signed only %v", ErrUnchecked, signed)
	}
	return req.URL, map[string]string{checksumHeader: b64}, nil
}

// PresignGet implements Direct.
func (s *S3) PresignGet(ctx context.Context, key, name string, ttl time.Duration) (string, error) {
	k, err := s.key(key)
	if err != nil {
		return "", err
	}
	req, err := s.public.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k),
		ResponseContentType:        aws.String("application/octet-stream"),
		ResponseContentDisposition: aws.String("attachment; filename*=UTF-8''" + url.PathEscape(name))}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// Stat implements Direct.
func (s *S3) Stat(ctx context.Context, key string) (int64, []byte, error) {
	k, err := s.key(key)
	if err != nil {
		return 0, nil, err
	}
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k), ChecksumMode: types.ChecksumModeEnabled})
	var re *smithyhttp.ResponseError
	if errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound {
		return 0, nil, ErrNotFound
	}
	if err != nil {
		return 0, nil, err
	}
	var sum []byte
	// A multipart upload's is a hash of hashes, "…-N", and says nothing here.
	if b, err := base64.StdEncoding.DecodeString(aws.ToString(out.ChecksumSHA256)); err == nil && len(b) == sha256.Size {
		sum = b
	}
	return aws.ToInt64(out.ContentLength), sum, nil
}

// PublicHost is where clients are sent, for logs.
func (s *S3) PublicHost(ctx context.Context) string {
	u, err := s.PresignGet(ctx, "host", "host", time.Minute)
	if err != nil {
		return ""
	}
	if p, err := url.Parse(u); err == nil {
		return p.Host
	}
	return ""
}

// CheckDirect implements Direct, by the address Hagane itself uses.
func (s *S3) CheckDirect(ctx context.Context) error {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	key := "lfs/check/" + hex.EncodeToString(id)
	right, wrong := []byte("the right bytes"), []byte("the wrong bytes")
	sum, other := sha256.Sum256(right), sha256.Sum256(wrong)
	href, header, err := s.presignPut(ctx, s3.NewPresignClient(s.client), key, sum[:], int64(len(right)), 5*time.Minute)
	if err != nil {
		return err
	}
	defer func() { _ = s.Delete(context.WithoutCancel(ctx), key) }()
	put := func(body []byte, h map[string]string) (taken bool, err error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, href, bytes.NewReader(body))
		if err != nil {
			return false, err
		}
		for k, v := range h {
			req.Header.Set(k, v)
		}
		res, err := s.http.Do(req)
		if err != nil {
			return false, err
		}
		defer func() { _ = res.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusRequestTimeout {
			return false, fmt.Errorf("blobstore: %s: the store answered %d", key, res.StatusCode)
		}
		return res.StatusCode < 300, nil
	}
	// The ways to send other bytes: as they are, with no checksum, and with
	// their own.
	for _, a := range []struct {
		what string
		h    map[string]string
	}{
		{"under the right bytes' checksum", header},
		{"with no checksum", nil},
		{"under a checksum of their own", map[string]string{checksumHeader: base64.StdEncoding.EncodeToString(other[:])}},
	} {
		taken, err := put(wrong, a.h)
		if err != nil {
			return err
		}
		if taken {
			return fmt.Errorf("%w: it took wrong bytes %s", ErrUnchecked, a.what)
		}
	}
	taken, err := put(right, header)
	if err != nil {
		return err
	}
	if !taken {
		return fmt.Errorf("%w: it refused the right bytes", ErrUnchecked)
	}
	size, got, err := s.Stat(ctx, key)
	if err != nil {
		return err
	}
	if size != int64(len(right)) || got != nil && !bytes.Equal(got, sum[:]) {
		return fmt.Errorf("%w: it kept something else", ErrUnchecked)
	}
	return nil
}
