package advisory

import (
	"archive/zip"
	"bytes"
	"slices"
	"testing"
)

const goRecord = `{"id":"GO-2023-0001","modified":"2023-06-01T00:00:00Z","aliases":["CVE-2023-1234","GHSA-xxxx-yyyy-zzzz"],
 "summary":"Panic in Parse","affected":[{"package":{"ecosystem":"Go","name":"github.com/acme/lib"},
 "ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.4.2"}]}],
 "ecosystem_specific":{"imports":[{"path":"github.com/acme/lib/parse","symbols":["Parse","Parser.Run"]},{"path":"github.com/acme/lib","symbols":["New"]}]}},
 {"package":{"ecosystem":"Go","name":"stdlib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"}]}]},
 {"package":{"ecosystem":"Debian:12","name":"golang"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"}]}]}]}`

func TestParseAndAffects(t *testing.T) {
	a, err := Parse([]byte(goRecord))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Affected) != 1 || a.Affected[0].Package != "github.com/acme/lib" {
		t.Fatalf("affected %+v", a.Affected)
	}
	if want := []string{".::New", "parse::Parse", "parse::Parser.Run"}; !slices.Equal(a.Affected[0].Symbols, want) {
		t.Errorf("symbols %v, want %v", a.Affected[0].Symbols, want)
	}
	for v, want := range map[string]bool{"v1.4.1": true, "v1.4.2": false, "v0.1.0": true, "v2.0.0": false} {
		if got, ok := Affects(EcoGo, v, a.Affected[0].Ranges, nil); got != want || !ok {
			t.Errorf("%s: %v %v, want %v", v, got, ok, want)
		}
	}
	if f := Fixed(EcoGo, "v1.3.0", a.Affected[0].Ranges); f != "1.4.2" {
		t.Errorf("fixed %q", f)
	}
	// Two ranges, last_affected, and a Maven version.
	rs := []Range{{Type: "ECOSYSTEM", Events: []Event{{"introduced", "2.0-beta9"}, {"fixed", "2.15.0"}}},
		{Type: "ECOSYSTEM", Events: []Event{{"introduced", "2.16.0"}, {"last_affected", "2.16.0"}}}}
	for v, want := range map[string]bool{"2.14.1": true, "2.15.0": false, "2.16.0": true, "2.17.0": false, "1.2.17": false} {
		if got, _ := Affects(EcoMaven, v, rs, nil); got != want {
			t.Errorf("maven %s: %v, want %v", v, got, want)
		}
	}
	if got, ok := Affects(EcoPyPI, "bogus!", []Range{{Type: "ECOSYSTEM", Events: []Event{{"introduced", "0"}, {"fixed", "1.0"}}}}, nil); got || ok {
		t.Error("an unparsable version was judged")
	}
	if got, _ := Affects(EcoNPM, "1.0.5", nil, []string{"1.0.5"}); !got {
		t.Error("listed version")
	}
	for _, bad := range []string{`{"id":"","modified":"2023-01-01T00:00:00Z"}`, `{"id":"X-1","modified":"yesterday"}`, `not json`} {
		if _, err := Parse([]byte(bad)); err == nil || err == errNotOurs {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if n := NormalizeName(EcoPyPI, "PyYAML_Extra.lib"); n != "pyyaml-extra-lib" {
		t.Errorf("pypi name %q", n)
	}
}

func TestReadZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{"GO-2023-0001.json": goRecord, "bad.json": "{", "README": "x",
		"DEB.json": `{"id":"DEB-1","modified":"2023-01-01T00:00:00Z","affected":[{"package":{"ecosystem":"Debian","name":"x"},"versions":["1"]}]}`} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	var ids []string
	read, skipped, err := ReadZip(bytes.NewReader(buf.Bytes()), int64(buf.Len()), func(a *Advisory) error {
		ids = append(ids, a.ID)
		return nil
	})
	if err != nil || read != 1 || skipped != 1 || !slices.Equal(ids, []string{"GO-2023-0001"}) {
		t.Errorf("read %d skipped %d %v %v", read, skipped, ids, err)
	}
}
