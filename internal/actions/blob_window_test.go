package actions_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/fixture"
)

// A deleted blob stays in the store for the restore window, so a database
// restored to any point inside it finds the blobs it names
// (docs/design/backup-restore.md §4); the Actions cache's go at once.
func TestBlobWindow(t *testing.T) {
	blobs, err := blobstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := fixture.Now
	e := newEnvWith(t, actions.Options{Blobs: blobs, BlobWindow: 14 * 24 * time.Hour, Now: func() time.Time { return at }})
	keys := []string{"attachments/r/old", "attachments/r/new", "caches/r/1/0-ab"}
	for _, k := range keys {
		if err := blobs.Put(ctx, k, bytes.NewReader([]byte("x")), 1); err != nil {
			t.Fatal(err)
		}
	}
	for k, when := range map[string]time.Time{keys[0]: at.Add(-15 * 24 * time.Hour), keys[1]: at.Add(-time.Hour), keys[2]: at} {
		if _, err := e.d.Super.Exec(ctx, `INSERT INTO blob_garbage (key, at) VALUES ($1, $2)`, k, when); err != nil {
			t.Fatal(err)
		}
	}
	has := func(k string) bool {
		r, err := blobs.Get(ctx, k)
		if err == nil {
			_ = r.Close()
		}
		return err == nil
	}
	if _, err := e.svc.Housekeep(ctx); err != nil {
		t.Fatal(err)
	}
	if has(keys[0]) || !has(keys[1]) || has(keys[2]) {
		t.Errorf("now: older than the window %v, inside it %v, cache %v; want false, true, false", has(keys[0]), has(keys[1]), has(keys[2]))
	}
	var left []string
	if err := e.d.Super.QueryRow(ctx, `SELECT coalesce(array_agg(key ORDER BY key), '{}') FROM blob_garbage`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != keys[1] {
		t.Errorf("garbage left: %v", left)
	}
	at = at.Add(14 * 24 * time.Hour)
	if _, err := e.svc.Housekeep(ctx); err != nil {
		t.Fatal(err)
	}
	if has(keys[1]) {
		t.Error("kept past the window")
	}
}
