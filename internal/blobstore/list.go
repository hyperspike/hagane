package blobstore

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Object is one blob as a listing finds it.
type Object struct {
	Key      string
	Modified time.Time
	Size     int64
}

// Lister lists a store's blobs, for hagane restore reconcile.
type Lister interface {
	// List calls fn with every blob, in no particular order, until fn
	// returns an error.
	List(ctx context.Context, fn func(Object) error) error
}

// List implements Lister. Temporary files of a Put in progress aren't
// keys, and are skipped.
func (d *Dir) List(ctx context.Context, fn func(Object) error) error {
	return filepath.WalkDir(d.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if checkKey(key) != nil || strings.HasPrefix(e.Name(), ".") {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		return fn(Object{Key: key, Modified: info.ModTime(), Size: info.Size()})
	})
}

// List implements Lister.
func (s *S3) List(ctx context.Context, fn func(Object) error) error {
	in := &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket)}
	if s.prefix != "" {
		in.Prefix = aws.String(s.prefix + "/")
	}
	p := s3.NewListObjectsV2Paginator(s.client, in)
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			key := aws.ToString(o.Key)
			if s.prefix != "" {
				key = strings.TrimPrefix(key, s.prefix+"/")
			}
			if err := fn(Object{Key: key, Modified: aws.ToTime(o.LastModified), Size: aws.ToInt64(o.Size)}); err != nil {
				return err
			}
		}
	}
	return nil
}

var (
	_ Lister = (*Dir)(nil)
	_ Lister = (*S3)(nil)
)
