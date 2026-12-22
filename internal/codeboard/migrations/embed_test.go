package migrations

import (
	"testing"
	"testing/fstest"
)

func TestLatest(t *testing.T) {
	got, err := Latest()
	if err != nil || got < 27 {
		t.Fatalf("Latest() = %d, %v; want at least 27", got, err)
	}
	for name, tc := range map[string]struct {
		fs   fstest.MapFS
		want int64
		bad  bool
	}{
		"highest wins": {fs: fstest.MapFS{"00001_a.sql": {}, "00012_b.sql": {}, "00003_c.sql": {}}, want: 12},
		"no prefix":    {fs: fstest.MapFS{"init.sql": {}}, bad: true},
		"not numeric":  {fs: fstest.MapFS{"v1_init.sql": {}}, bad: true},
		"empty":        {fs: fstest.MapFS{}, bad: true},
	} {
		got, err := latest(tc.fs)
		if tc.bad {
			if err == nil {
				t.Errorf("%s: latest() = %d, want an error", name, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: latest() = %d, %v; want %d", name, got, err, tc.want)
		}
	}
}
