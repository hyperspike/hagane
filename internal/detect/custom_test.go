package detect

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/signals"
)

func TestCompile(t *testing.T) {
	good := Definition{Name: "Many archives", Kind: Distinct, Field: FieldRepo, Severity: High, Response: FreezeCredential,
		Match:  MatchDef{Classes: []string{signals.ArchiveDownload}, Outcome: signals.Allowed},
		Limits: []LimitDef{{Group: GroupCredential, WindowSeconds: 3600, Threshold: 10}}}
	r, err := Compile("many-archives", good, ent, &org)
	if err != nil || r.Limits[0].Window != time.Hour || r.Org == nil || r.Enterprise != ent {
		t.Fatalf("%+v %v", r, err)
	}
	for name, bad := range map[string]func(*Definition) string{
		"built-in id":      func(d *Definition) string { return "repo-fan-out" },
		"bad id":           func(d *Definition) string { return "Bad_Id" },
		"unknown class":    func(d *Definition) string { d.Match.Classes = []string{"git.everything"}; return "" },
		"first_seen field": func(d *Definition) string { d.Kind = FirstSeen; d.Field = FieldRepo; return "" },
		"window":           func(d *Definition) string { d.Limits[0].WindowSeconds = 10; return "" },
		"sequence no then": func(d *Definition) string { d.Kind, d.Field = Sequence, ""; return "" },
		"anonymous user":   func(d *Definition) string { d.Limits[0].Anonymous = true; return "" },
		"class_detail": func(d *Definition) string {
			d.Match.ClassDetail = map[string]map[string][]string{"git.access": {"kind": {"clone"}}}
			return ""
		},
	} {
		var d Definition
		b, _ := json.Marshal(good)
		_ = json.Unmarshal(b, &d)
		id := bad(&d)
		if id == "" {
			id = "x-rule"
		}
		if _, err := Compile(id, d, ent, nil); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
	// A custom rule reads its own enterprise's org's signals only.
	e := New([]Rule{r})
	var hits []Hit
	for i := range 12 {
		g := sig(signals.ArchiveDownload, t0.Add(time.Duration(i)*time.Second), func(g *signals.Signal) { g.RepoID = repo(i) })
		if i%2 == 1 {
			g.OrgID = nil
		}
		hits = append(hits, observe(t, e, none, g)...)
	}
	if len(hits) != 0 {
		t.Fatalf("half in the org: %+v", hits)
	}
	for i := 12; i < 20; i++ {
		hits = append(hits, observe(t, e, none, sig(signals.ArchiveDownload, t0.Add(time.Duration(i)*time.Second),
			func(g *signals.Signal) { g.RepoID = repo(i) }))...)
	}
	if len(hits) != 1 || hits[0].Rule.ID != "many-archives" {
		t.Fatalf("hits %+v", hits)
	}
}

func TestSigmaRoundTrip(t *testing.T) {
	for _, id := range []string{"repo-fan-out", "bulk-publicise", "create-then-publicise", "refusal-burst", "token-probe", "dormant-credential", "hosting-asn"} {
		b, _ := Builtin(id)
		out, err := ExportSigma(b)
		if id == "hosting-asn" {
			if err == nil {
				t.Errorf("%s (first_seen) exported", id)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		gotID, d, err := ImportSigma(out)
		if err != nil {
			t.Fatalf("%s: %v\n%s", id, err, out)
		}
		if gotID != id {
			t.Errorf("%s: id %s", id, gotID)
		}
		want := DefinitionOf(b)
		a, _ := json.Marshal(d)
		w, _ := json.Marshal(want)
		if string(a) != string(w) {
			t.Errorf("%s:\n got %s\nwant %s\n%s", id, a, w, out)
		}
	}
	// What's outside the subset is said, all of it.
	_, _, err := ImportSigma(`title: x
name: x-events
logsource: {product: windows}
detection:
  selection: {EventID: 4625}
  condition: selection | count() > 5
---
title: x
name: x
correlation: {type: value_sum, rules: [x-events], group-by: [host], timespan: 1h, condition: {gte: 5}}
`)
	if err == nil || !strings.Contains(err.Error(), "value_sum") || !strings.Contains(err.Error(), "logsource") ||
		!strings.Contains(err.Error(), "EventID") || !strings.Contains(err.Error(), "group-by host") {
		t.Fatalf("refusal %v", err)
	}
}
