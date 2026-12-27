package sbom

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPURL(t *testing.T) {
	for _, c := range []struct{ eco, name, v, want string }{
		{"go", "github.com/spf13/cobra", "v1.8.1", "pkg:golang/github.com/spf13/cobra@v1.8.1"},
		{"go", "golang.org/x/net", "v0.0.0-20240101000000-abcdef123456", "pkg:golang/golang.org/x/net@v0.0.0-20240101000000-abcdef123456"},
		{"cargo", "serde", "1.0.200", "pkg:cargo/serde@1.0.200"},
		{"npm", "@vue/runtime-core", "3.5.0", "pkg:npm/%40vue/runtime-core@3.5.0"},
		{"npm", "lodash", "", "pkg:npm/lodash"},
		{"pypi", "Django_Rest.Framework", "3.15.1", "pkg:pypi/django-rest-framework@3.15.1"},
		{"maven", "org.apache.logging.log4j:log4j-core", "2.17.1", "pkg:maven/org.apache.logging.log4j/log4j-core@2.17.1"},
		{"nuget", "Newtonsoft.Json", "13.0.3", "pkg:nuget/Newtonsoft.Json@13.0.3"},
		{"cargo", "x", "1.0.0+build.1", "pkg:cargo/x@1.0.0%2Bbuild.1"},
	} {
		if got := PURL(c.eco, c.name, c.v); got != c.want {
			t.Errorf("PURL(%s, %s, %s) = %s, want %s", c.eco, c.name, c.v, got, c.want)
		}
	}
}

func TestParseChecksum(t *testing.T) {
	sha256 := strings.Repeat("ab", 32)
	for _, c := range []struct {
		eco, in string
		want    Hash
		ok      bool
	}{
		{"pypi", "sha256:" + strings.ToUpper(sha256), Hash{"SHA-256", sha256}, true},
		{"cargo", sha256, Hash{"SHA-256", sha256}, true},
		{"npm", "sha1-q83vEjRWeJq83vEjRWeJq83vEjQ=", Hash{"SHA-1", "abcdef123456789abcdef123456789abcdef1234"}, true},
		{"nuget", "q83vEjRWeJq83vEjRWeJq83vEjQ=", Hash{}, false}, // not 64 bytes
		{"go", "h1:abcdefg=", Hash{}, false},
		{"cargo", "nothex", Hash{}, false},
		{"pypi", "sha256:abcd", Hash{}, false}, // too short
		{"npm", "md5-abc", Hash{}, false},
	} {
		got, ok := ParseChecksum(c.eco, c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ParseChecksum(%s, %q) = %v %v, want %v %v", c.eco, c.in, got, ok, c.want, c.ok)
		}
	}
}

func doc() Doc {
	return Doc{Repo: "acme/widgets", Ref: "main", Commit: "abc123", URL: "https://forge.example/acme/widgets",
		Created: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Tool: "test",
		Deps: []Dep{
			{Key: "dep:cargo:serde", Ecosystem: "cargo", Name: "serde", Direct: true, Versions: []string{"1.0.200"}, VersionFrom: "locked",
				Checksums: map[string]string{"1.0.200": strings.Repeat("cd", 32)}, Registry: "public"},
			{Key: "dep:cargo:serde_derive", Ecosystem: "cargo", Name: "serde_derive", Versions: []string{"1.0.200"}, VersionFrom: "locked"},
			{Key: "dep:cargo:criterion", Ecosystem: "cargo", Name: "criterion", Direct: true, Scopes: []string{"dev"}, Versions: []string{"0.5.1"}},
			{Key: "dep:maven:org.example:bom", Ecosystem: "maven", Name: "org.example:bom", Direct: true, Scopes: []string{"import"}},
		},
		Edges: []Edge{{"dep:cargo:serde", "dep:cargo:serde_derive"}},
	}
}

func TestCycloneDX(t *testing.T) {
	b, err := CycloneDX(doc())
	if err != nil {
		t.Fatal(err)
	}
	again, _ := CycloneDX(doc())
	if string(b) != string(again) {
		t.Fatal("not deterministic")
	}
	var bom struct {
		Format                    string `json:"bomFormat"`
		SpecVersion, SerialNumber string
		Components                []struct {
			BOMRef  string `json:"bom-ref"`
			Name    string
			Group   string
			Version string
			Scope   string
			PURL    string
			Hashes  []struct{ Alg, Content string }
		}
		Dependencies []struct {
			Ref       string
			DependsOn []string
		}
	}
	if err := json.Unmarshal(b, &bom); err != nil {
		t.Fatal(err)
	}
	if bom.Format != "CycloneDX" || bom.SpecVersion != "1.6" || !strings.HasPrefix(bom.SerialNumber, "urn:uuid:") {
		t.Fatalf("header %+v", bom)
	}
	if len(bom.Components) != 4 {
		t.Fatalf("components %+v", bom.Components)
	}
	scopes, hashes := map[string]string{}, 0
	for _, c := range bom.Components {
		scopes[c.PURL] = c.Scope
		hashes += len(c.Hashes)
	}
	if scopes["pkg:cargo/serde@1.0.200"] != "required" || scopes["pkg:cargo/criterion@0.5.1"] != "optional" ||
		scopes["pkg:maven/org.example/bom"] != "excluded" || hashes != 1 {
		t.Fatalf("scopes %v, hashes %d", scopes, hashes)
	}
	on := map[string][]string{}
	for _, d := range bom.Dependencies {
		on[d.Ref] = d.DependsOn
	}
	if got := on["repo:acme/widgets"]; len(got) != 2 { // not the BOM
		t.Fatalf("the repo depends on %v", got)
	}
	if got := on["pkg:cargo/serde@1.0.200"]; len(got) != 1 || got[0] != "pkg:cargo/serde_derive@1.0.200" {
		t.Fatalf("serde depends on %v", got)
	}
}

func TestSPDX(t *testing.T) {
	b, err := SPDX(doc())
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		SPDXVersion, DocumentNamespace string
		Packages                       []struct {
			SPDXID, Name, VersionInfo string
			Checksums                 []struct{ Algorithm, ChecksumValue string }
			ExternalRefs              []struct{ ReferenceLocator string }
		}
		Relationships []struct{ SpdxElementId, RelationshipType, RelatedSpdxElement string }
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d.SPDXVersion != "SPDX-2.3" || !strings.HasPrefix(d.DocumentNamespace, "https://forge.example/acme/widgets/sbom/spdx/abc123-") {
		t.Fatalf("header %+v", d)
	}
	if len(d.Packages) != 5 {
		t.Fatalf("packages %+v", d.Packages)
	}
	types := map[string]int{}
	for _, r := range d.Relationships {
		types[r.RelationshipType]++
	}
	// DESCRIBES; the repo on serde; criterion for development; serde on
	// serde_derive. The BOM ships nothing.
	if types["DESCRIBES"] != 1 || types["DEPENDS_ON"] != 2 || types["DEV_DEPENDENCY_OF"] != 1 {
		t.Fatalf("relationships %v", types)
	}
	for _, p := range d.Packages {
		if p.Name == "serde" && (len(p.Checksums) != 1 || p.Checksums[0].Algorithm != "SHA256") {
			t.Fatalf("serde %+v", p)
		}
	}
}

func TestLicences(t *testing.T) {
	d := doc()
	d.Deps[0].Licences = map[string]string{d.Deps[0].Versions[0]: "MIT"}
	d.Deps[1].Licences = map[string]string{d.Deps[1].Versions[0]: "(Apache-2.0 OR MIT)"}
	b, err := CycloneDX(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"id": "MIT"`) || !strings.Contains(string(b), `"expression": "(Apache-2.0 OR MIT)"`) ||
		strings.Count(string(b), `"acknowledgement": "declared"`) != 2 {
		t.Fatalf("cyclonedx: %s", b)
	}
	s, err := SPDX(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(s), `"licenseDeclared": "MIT"`) || !strings.Contains(string(s), `"licenseDeclared": "(Apache-2.0 OR MIT)"`) ||
		!strings.Contains(string(s), `"licenseConcluded": "NOASSERTION"`) {
		t.Fatalf("spdx: %s", s)
	}
}
