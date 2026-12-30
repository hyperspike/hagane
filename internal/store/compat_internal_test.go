package store

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

// TestMigrationAnnotations: every embedded migration's `-- hagane:` lines
// are ones Migrations knows, so a typo can't hide a contract migration.
func TestMigrationAnnotations(t *testing.T) {
	t.Parallel()
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if got := ms[len(ms)-1].Version; got != Latest() || ms[0].Version != 1 || ms[0].Name != "00001_baseline.sql" {
		t.Fatalf("Latest = %d, last = %d", Latest(), got)
	}
}

func TestReadMigrations(t *testing.T) {
	t.Parallel()
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	ms, err := readMigrations(fstest.MapFS{
		"00002_b.sql": file("-- hagane:contract\n-- hagane:rewrites issues\n-- +goose Up\nSELECT 1;\n"),
		"00001_a.sql": file("-- +goose Up\n-- a hagane:contract mention in prose is no annotation\n"),
		"00003_c.sql": file("--hagane:offline\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 3 || ms[0].Version != 1 || ms[0].Contract || !ms[1].Contract || ms[1].Offline ||
		len(ms[1].Rewrites) != 1 || ms[1].Rewrites[0] != "issues" || !ms[2].Offline {
		t.Fatalf("got %+v", ms)
	}
	if got := minBinary(ms, 1); got != 0 {
		t.Errorf("minBinary(1) = %d, want 0", got)
	}
	if got := minBinary(ms, 3); got != 2 {
		t.Errorf("minBinary(3) = %d, want 2", got)
	}
	for name, body := range map[string]string{
		"a typo":             "-- hagane:contracts\n",
		"an argument":        "-- hagane:offline now\n",
		"no table":           "-- hagane:rewrites\n",
		"a table that isn't": "-- hagane:rewrites issues; DROP\n",
	} {
		if _, err := readMigrations(fstest.MapFS{"00001_a.sql": file(body)}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := readMigrations(fstest.MapFS{"00001_a.sql": file(""), "00001_b.sql": file("")}); err == nil {
		t.Error("two migrations with one number: no error")
	}
	if _, err := readMigrations(fstest.MapFS{"1_a.sql": file("")}); err == nil {
		t.Error("a misnamed migration: no error")
	}
}

func TestCheckSchema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		s      Schema
		built  int64
		want   error
		phrase string
	}{
		{"the same", Schema{Version: 240, MinBinary: 230}, 240, nil, ""},
		{"ahead by expands: an old replica in a roll", Schema{Version: 245, MinBinary: 230}, 240, nil, ""},
		{"behind", Schema{Version: 239}, 240, ErrSchemaBehind, "hagane migrate"},
		{"a contract past the binary", Schema{Version: 245, MinBinary: 242}, 240, ErrBinaryTooOld, "00242"},
	} {
		err := checkSchema(tc.s, tc.built)
		if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if err != nil && !strings.Contains(err.Error(), tc.phrase) {
			t.Errorf("%s: %q doesn't say %q", tc.name, err, tc.phrase)
		}
	}
}
