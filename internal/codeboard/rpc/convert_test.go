package rpc

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Extractors put ordinary Go values in attributes; they must survive the
// trip to protobuf and back.
func TestIngestRequestAttrs(t *testing.T) {
	in := codegraph.IngestInput{Scope: "s", Repo: "r", Ref: "main", Commit: "c", Extractor: "x", Files: []codegraph.File{{
		Path: "openapi.json", Nodes: []codegraph.Node{{Key: "op", Kind: "operation", Name: "op",
			Attrs: map[string]any{"tags": []string{"a", "b"}, "n": 3, "nested": map[string]string{"k": "v"}}}},
	}}}
	req, err := IngestRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	got := IngestInput(req).Files[0].Nodes[0].Attrs
	tags, _ := got["tags"].([]any)
	nested, _ := got["nested"].(map[string]any)
	if len(tags) != 2 || tags[1] != "b" || got["n"] != float64(3) || nested["k"] != "v" {
		t.Fatalf("attrs after the round trip: %#v", got)
	}
}
