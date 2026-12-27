package sbom

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func vexDoc() Doc {
	return Doc{Repo: "acme/widgets", URL: "https://forge.test/acme/widgets", Commit: "abc123", Tool: "dev",
		Created: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
		Deps: []Dep{{Key: "dep:cargo:time", Ecosystem: "cargo", Name: "time", Direct: true, Versions: []string{"0.1.40"}}},
		Vulns: []Vuln{
			{ID: "RUSTSEC-2020-0071", Aliases: []string{"GHSA-wcg3-cvx6-7396", "CVE-2020-26235"}, Severity: "MODERATE",
				Scores: []string{"CVSS_V3 CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:N/I:N/A:H"}, URL: "https://osv.dev/vulnerability/RUSTSEC-2020-0071",
				Ecosystem: "cargo", Name: "time", Version: "0.1.40", Fixed: "0.2.23", Level: "imported", Why: "no use reaches the vulnerable symbols"},
		}}
}

func TestCycloneDXVEX(t *testing.T) {
	t.Parallel()
	d := vexDoc()
	a, err := CycloneDXVEX(d)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := CycloneDXVEX(d)
	if string(a) != string(b) {
		t.Fatal("not deterministic")
	}
	plain, _ := CycloneDX(d)
	var x, y struct {
		Serial string `json:"serialNumber"`
		Vulns  []struct {
			ID         string
			References []struct{ ID string }
			Ratings    []struct{ Severity, Method, Vector string }
			Recommend  string `json:"recommendation"`
			Analysis   struct{ State, Detail string }
			Affects    []struct{ Ref string }
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(a, &x); err != nil || json.Unmarshal(plain, &y) != nil {
		t.Fatal(err)
	}
	if x.Serial == y.Serial || y.Vulns != nil || strings.Contains(string(plain), "vulnerabilities") {
		t.Fatalf("the plain SBOM has no vulnerabilities and another serial: %s", plain)
	}
	v := x.Vulns[0]
	if len(x.Vulns) != 1 || v.Analysis.State != "in_triage" || v.Affects[0].Ref != "pkg:cargo/time@0.1.40" || len(v.References) != 2 ||
		v.Recommend != "Upgrade time to 0.2.23 or later." || len(v.Ratings) != 2 || v.Ratings[0].Severity != "medium" ||
		v.Ratings[1].Method != "CVSSv31" || !strings.HasPrefix(v.Ratings[1].Vector, "CVSS:3.1/") ||
		!strings.Contains(v.Analysis.Detail, "Imported") || !strings.Contains(v.Analysis.Detail, "No use reaches") {
		t.Fatalf("vuln %+v", v)
	}
	d.Vulns[0].Level = Reachable
	a, _ = CycloneDXVEX(d)
	if !strings.Contains(string(a), `"state": "exploitable"`) {
		t.Fatalf("reachable: %s", a)
	}
	// No matches is still a VEX: an empty list, not a missing one.
	d.Vulns = nil
	a, _ = CycloneDXVEX(d)
	if !strings.Contains(string(a), `"vulnerabilities": []`) {
		t.Fatalf("empty: %s", a)
	}
}

func TestOpenVEX(t *testing.T) {
	t.Parallel()
	d := vexDoc()
	a, err := OpenVEX(d)
	if err != nil {
		t.Fatal(err)
	}
	var x struct {
		Context    string `json:"@context"`
		ID         string `json:"@id"`
		Statements []struct {
			Vuln struct {
				Name    string
				Aliases []string
			} `json:"vulnerability"`
			Products []struct {
				ID   string `json:"@id"`
				Subs []struct {
					ID string `json:"@id"`
				} `json:"subcomponents"`
			}
			Status string
			Action string `json:"action_statement"`
		}
	}
	if err := json.Unmarshal(a, &x); err != nil || x.Context != "https://openvex.dev/ns/v0.2.0" || !strings.HasPrefix(x.ID, "urn:uuid:") {
		t.Fatalf("%v %s", err, a)
	}
	s := x.Statements[0]
	if s.Status != "under_investigation" || s.Action != "" || s.Vuln.Name != "RUSTSEC-2020-0071" ||
		s.Products[0].ID != "https://forge.test/acme/widgets@abc123" || s.Products[0].Subs[0].ID != "pkg:cargo/time@0.1.40" {
		t.Fatalf("statement %+v", s)
	}
	d.Vulns[0].Level = Reachable
	a, _ = OpenVEX(d)
	if !strings.Contains(string(a), `"status": "affected"`) || !strings.Contains(string(a), "Upgrade time to 0.2.23") {
		t.Fatalf("reachable: %s", a)
	}
}
