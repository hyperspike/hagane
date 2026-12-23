package main

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/blobstore"
)

// TestLFSDirect: git-lfs is sent to the bucket by itself only where its
// address is one clients can be expected to reach.
func TestLFSDirect(t *testing.T) {
	t.Setenv("AWS_ENDPOINT_URL", "")
	t.Setenv("AWS_ENDPOINT_URL_S3", "")
	s3 := func(endpoint, public string) blobstore.Store {
		s, err := blobstore.NewS3(context.Background(), blobstore.S3Options{URL: "s3://b", Region: "us-east-1", Endpoint: endpoint, PublicEndpoint: public})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	dir, err := blobstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	aws, own, public := s3("", ""), s3("http://minio:9000", ""), s3("http://minio:9000", "https://files.example.com")
	for _, c := range []struct {
		name, v  string
		store    blobstore.Store
		want, ok bool
	}{
		{"AWS", "", aws, true, true},
		{"AWS, off", "off", aws, false, true},
		{"its own endpoint", "", own, false, true},
		{"its own endpoint, on", "on", own, true, true},
		{"a public endpoint", "", public, true, true},
		{"a directory", "", dir, false, true},
		{"a directory, on", "on", dir, false, false},
		{"none", "", nil, false, true},
		{"nonsense", "yes", aws, false, false},
	} {
		if got, err := lfsDirect(c.v, c.store); got != c.want || (err == nil) != c.ok {
			t.Errorf("%s: %v %v", c.name, got, err)
		}
	}
}
