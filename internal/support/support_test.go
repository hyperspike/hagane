package support

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRedact(t *testing.T) {
	t.Parallel()
	r := NewRedactor([]string{"alice", "acme", "widgets", "bo"})
	in := strings.Join([]string{
		`level=INFO msg="push" repo=acme/widgets actor=Alice`,
		`Authorization: Bearer abcdefghijklmnopqrstuvwxyz0123`,
		`token hagane_pat_AbCdEfGhIjKlMnOpQrStUv01 used`,
		`jwt eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJ4In0.c2lnbmF0dXJlLWJ5dGVz`,
		`dsn postgres://hagane:s3cretpass@db:5432/hagane`,
		`aws AKIAABCDEFGHIJKLMNOP`,
		`client_secret=supersecretvalue other=fine`,
		"-----BEGIN PRIVATE KEY-----\nMIIabc\n-----END PRIVATE KEY-----",
		`bo is too short to hide`,
	}, "\n")
	out := r.Redact(in)
	for _, leak := range []string{"Alice", "acme", "widgets", "abcdefghijklmnop", "hagane_pat_", "eyJhbGci", "s3cretpass", "AKIAABCD", "supersecretvalue", "MIIabc"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked:\n%s", leak, out)
		}
	}
	for _, kept := range []string{"level=INFO", "postgres://hagane:REDACTED@db:5432/hagane", "other=fine", "bo is too short", "Bearer REDACTED", "client_secret=REDACTED"} {
		if !strings.Contains(out, kept) {
			t.Errorf("%q lost:\n%s", kept, out)
		}
	}
	// A name is the same throughout one bundle.
	if r.Name("Alice") != r.Name("alice") || !strings.Contains(out, r.Name("acme")+"/"+r.Name("widgets")) {
		t.Errorf("names: %s", out)
	}
	if NewRedactor(nil).Redact("repo=acme/widgets") != "repo=acme/widgets" {
		t.Error("--names didn't keep names")
	}
	if !strings.Contains(r.Report(), "JWTs") {
		t.Error(r.Report())
	}
}

func TestConfig(t *testing.T) {
	t.Parallel()
	got := Config([]string{
		"HAGANE_DATABASE_URL=postgres://hagane_app:pw@db:5432/hagane?sslmode=require",
		"HAGANE_GITDB_TOKEN=abc",
		"HAGANE_BASE_URL=https://forge.example",
		"HAGANE_BACKUP_CUT_INTERVAL=1h",
		"HAGANE_SMTP_URL=smtp://user:pw@mail:587",
		"HAGANE_SOMETHING_NEW=value",
		"HOME=/root",
	})
	want := strings.Join([]string{
		"HAGANE_BACKUP_CUT_INTERVAL=1h",
		"HAGANE_BASE_URL=https://forge.example",
		"HAGANE_DATABASE_URL=postgres://db:5432/hagane",
		"HAGANE_GITDB_TOKEN=(set)",
		"HAGANE_SMTP_URL=smtp://mail:587",
		"HAGANE_SOMETHING_NEW=(set)",
	}, "\n") + "\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()
	b := New(NewRedactor(nil))
	b.Add("config.txt", "settings", "HAGANE_X=1\n")
	b.AddJSON("licence.json", "the licence", map[string]any{"state": "valid"})
	var buf bytes.Buffer
	if err := b.Write(&buf, time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	var manifest string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if strings.HasSuffix(h.Name, "MANIFEST.txt") {
			m, _ := io.ReadAll(tr)
			manifest = string(m)
		}
	}
	if len(names) != 3 || names[0] != "hagane-support-20270102T030405Z/MANIFEST.txt" || !strings.Contains(manifest, "licence.json") {
		t.Fatalf("%v\n%s", names, manifest)
	}
}
