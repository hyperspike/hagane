package blobstore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/blobstore/miniotest"
)

// keys is one DEK, given to contexts that ask for it.
type keys struct {
	id  uuid.UUID
	key []byte
}

type keyedKey struct{}

func keyed(ctx context.Context) context.Context { return context.WithValue(ctx, keyedKey{}, true) }

func (k keys) BlobKey(ctx context.Context) (uuid.UUID, []byte, bool, error) {
	if ctx.Value(keyedKey{}) == nil {
		return uuid.Nil, nil, false, nil
	}
	return k.id, k.key, true, nil
}

func (k keys) BlobKeyByID(_ context.Context, id uuid.UUID) ([]byte, error) {
	if id != k.id {
		return nil, errors.New("no such key")
	}
	return k.key, nil
}

func newKeys() keys {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return keys{id: uuid.New(), key: k}
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func readAll(t *testing.T, s blobstore.Store, key string) ([]byte, error) {
	t.Helper()
	r, err := s.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

// Encrypted round-trips every size around the chunk's, keeps only
// ciphertext of the size it says, and still reads blobs stored as they
// are.
func TestEncrypted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	raw, err := blobstore.NewDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := blobstore.NewEncrypted(raw, newKeys())
	exercise(t, s) // with no key: as it is
	for _, n := range []int{0, 1, 100, 64<<10 - 1, 64 << 10, 64<<10 + 1, 3*64<<10 + 7} {
		body := random(n)
		if err := s.Put(keyed(ctx), "e/blob", bytes.NewReader(body), int64(n)); err != nil {
			t.Fatalf("%d: %v", n, err)
		}
		got, err := readAll(t, s, "e/blob")
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("%d: %d bytes, %v", n, len(got), err)
		}
		stored, _ := os.ReadFile(filepath.Join(dir, "e", "blob"))
		if int64(len(stored)) != blobstore.EncryptedSize(int64(n)) || string(stored[:4]) != "HGE1" {
			t.Fatalf("%d: stored %d bytes, want %d", n, len(stored), blobstore.EncryptedSize(int64(n)))
		}
		if n >= 16 && bytes.Contains(stored, body[:16]) {
			t.Fatalf("%d: the plaintext is stored", n)
		}
	}
	// Stored as it is, before a key.
	if err := s.Put(ctx, "plain", bytes.NewReader([]byte("as it is")), 8); err != nil {
		t.Fatal(err)
	}
	if got, err := readAll(t, s, "plain"); err != nil || string(got) != "as it is" {
		t.Fatalf("plain: %q %v", got, err)
	}
	// More or fewer bytes than promised.
	if err := s.Put(keyed(ctx), "short", bytes.NewReader([]byte("abc")), 4); err == nil {
		t.Fatal("took fewer bytes")
	}
	if err := s.Put(keyed(ctx), "long", bytes.NewReader([]byte("abcde")), 4); err == nil {
		t.Fatal("took more bytes")
	}
}

// A blob changed, cut short at a chunk's end, moved to another key or
// under another DEK doesn't open.
func TestEncryptedTamper(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	raw, _ := blobstore.NewDir(dir)
	k := newKeys()
	s := blobstore.NewEncrypted(raw, k)
	body := random(2 * 64 << 10)
	if err := s.Put(keyed(ctx), "a/blob", bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	stored, _ := os.ReadFile(filepath.Join(dir, "a", "blob"))
	put := func(key string, b []byte) {
		t.Helper()
		if err := raw.Put(ctx, key, bytes.NewReader(b), int64(len(b))); err != nil {
			t.Fatal(err)
		}
	}
	flipped := bytes.Clone(stored)
	flipped[len(flipped)/2] ^= 1
	put("a/flipped", flipped)
	// The first chunk alone: a whole chunk, not marked the last.
	put("a/cut", stored[:53+64<<10+16])
	put("a/moved", stored)
	for _, key := range []string{"a/flipped", "a/cut", "a/moved"} {
		if _, err := readAll(t, s, key); !errors.Is(err, blobstore.ErrCorrupt) {
			t.Errorf("%s: %v", key, err)
		}
	}
	other := blobstore.NewEncrypted(raw, newKeys())
	if _, err := readAll(t, other, "a/blob"); err == nil {
		t.Fatal("opened under another DEK")
	}
}

// TestEncryptedS3 runs against MinIO, with a blob large enough to go up in
// parts.
func TestEncryptedS3(t *testing.T) {
	t.Parallel()
	o, rawc := miniotest.Start(t)
	raw, err := blobstore.NewS3(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	s := blobstore.NewEncrypted(raw, newKeys())
	body := random(17 << 20)
	if err := s.Put(keyed(ctx), "lfs/e/big", bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	got, err := readAll(t, s, "lfs/e/big")
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	u, _ := blobstoreURL(o.URL)
	head, err := rawc.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(u.bucket), Key: aws.String(u.key("lfs/e/big"))})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToInt64(head.ContentLength) != blobstore.EncryptedSize(int64(len(body))) {
		t.Fatalf("stored %d bytes", aws.ToInt64(head.ContentLength))
	}
}

type bucketURL struct{ bucket, prefix string }

func (b bucketURL) key(k string) string {
	if b.prefix == "" {
		return k
	}
	return b.prefix + "/" + k
}

func blobstoreURL(u string) (bucketURL, error) {
	rest := u[len("s3://"):]
	bucket, prefix, _ := bytes.Cut([]byte(rest), []byte("/"))
	return bucketURL{bucket: string(bucket), prefix: string(bytes.Trim(prefix, "/"))}, nil
}
