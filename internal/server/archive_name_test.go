package server

import "testing"

func TestArchiveName(t *testing.T) {
	t.Parallel()
	for ref, want := range map[string]string{
		"main": "site-main", "refs/heads/main": "site-main", "refs/tags/v1.2": "site-1.2", "v1.2": "site-1.2",
		"vendor": "site-vendor", "feat/a b": "site-feat-a-b", "../../x": "site-..-..-x",
	} {
		if got := archiveName("site", ref); got != want {
			t.Errorf("%s: %s, want %s", ref, got, want)
		}
	}
}
