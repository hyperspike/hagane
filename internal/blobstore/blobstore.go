// Package blobstore keeps Hagane's large blobs (Actions artifacts, later
// finished logs) outside Postgres (docs/design/s4-actions.md §1.3): in S3,
// or a plain directory for small installs and tests. Keys are slash-
// separated paths of [A-Za-z0-9._-] segments, chosen by Hagane.
package blobstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// Store keeps blobs by key.
type Store interface {
	// Put stores size bytes from r at key, replacing what was there.
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Get opens key's blob.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Delete removes key's blob; a missing one is no error.
	Delete(ctx context.Context, key string) error
	// Name names the store, for logs.
	Name() string
}

// ErrNotFound is Get's for a key with no blob.
var ErrNotFound = errors.New("blobstore: no such blob")

var segment = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// checkKey refuses a key that isn't Hagane's shape (no "..", no "/"
// at either end).
func checkKey(key string) error {
	parts := strings.Split(key, "/")
	if len(parts) > 16 {
		return fmt.Errorf("blobstore: key %q is too deep", key)
	}
	for _, p := range parts {
		if !segment.MatchString(p) || p == "." || p == ".." {
			return fmt.Errorf("blobstore: %q isn't a key", key)
		}
	}
	return nil
}

// FromEnv is the store HAGANE_BLOB_URL names: s3://bucket/prefix (with
// HAGANE_BLOB_S3_ENDPOINT and HAGANE_BLOB_S3_PATH_STYLE=1 for MinIO and
// the like, HAGANE_BLOB_S3_PUBLIC_ENDPOINT where clients reach it by another
// address; credentials from the AWS chain), or file:///a/directory. Nil
// when it's unset.
func FromEnv(ctx context.Context) (Store, error) {
	u := os.Getenv("HAGANE_BLOB_URL")
	switch {
	case u == "":
		return nil, nil
	case strings.HasPrefix(u, "s3://"):
		return NewS3(ctx, S3Options{URL: u, Endpoint: os.Getenv("HAGANE_BLOB_S3_ENDPOINT"),
			PublicEndpoint: os.Getenv("HAGANE_BLOB_S3_PUBLIC_ENDPOINT"),
			PathStyle:      os.Getenv("HAGANE_BLOB_S3_PATH_STYLE") == "1"})
	case strings.HasPrefix(u, "file://"):
		return NewDir(strings.TrimPrefix(u, "file://"))
	}
	return nil, fmt.Errorf("blobstore: HAGANE_BLOB_URL %q is neither s3:// nor file://", u)
}
