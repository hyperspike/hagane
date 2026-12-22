package findings

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestEncodeSARIFRoundTrips(t *testing.T) {
	runs := []Run{{Tool: "codeboard-go", Version: "1", Findings: []Finding{
		{RuleID: "tls", Level: LevelError, Category: Security, Path: "a/b.go", StartLine: 3, EndLine: 4, Message: "verification off"},
		// A correctness note: level alone would read back as style.
		{RuleID: "nilness", Level: LevelNote, Category: Correctness, Path: "c.go", StartLine: 1, EndLine: 1, Message: "m",
			Fingerprint: "k=v", Suppressed: true},
	}}}
	b, err := json.Marshal(EncodeSARIF(runs))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSARIF(bytes.NewReader(b), "/repo")
	if err != nil {
		t.Fatal(err)
	}
	runs[0].Findings[1].Fingerprint = "codeboard=k=v"
	if !reflect.DeepEqual(got, runs) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, runs)
	}
}
