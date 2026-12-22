package export

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func flowFixture() (codegraph.Graph, codegraph.Subgraph) {
	g := codegraph.Graph{Repo: "shop", Ref: "main", HeadCommit: "0123456789abcdef"}
	n := func(key, qual, file string, line int) codegraph.NodeView {
		return codegraph.NodeView{Key: key, Kind: "function", QualifiedName: qual, File: file, StartLine: line}
	}
	root := n("api::Serve", "api.Serve", "api/api.go", 5)
	return g, codegraph.Subgraph{Root: root, Nodes: []codegraph.NodeView{root,
		n("cart::New", "cart.New", "cart/cart.go", 3), n("cart::helper", "cart.helper", "cart/cart.go", 9), n("db::Open", "db.Open", "db/db.go", 12)},
		Edges: []codegraph.EdgeView{
			{Src: "api::Serve", Dst: "cart::New", Kind: "calls", Provenance: codegraph.ProvenanceExtracted},
			{Src: "cart::New", Dst: "cart::helper", Kind: "calls", Provenance: codegraph.ProvenanceExtracted},
			{Src: "cart::New", Dst: "db::Open", Kind: "indirect_call", Provenance: "inferred"},
			{Src: "cart::New", Dst: "cart::helper", Kind: "references", Provenance: codegraph.ProvenanceExtracted}, // a second edge: one arrow
		}, Capped: true}
}

func TestFlowMermaidGolden(t *testing.T) {
	g, sg := flowFixture()
	var b bytes.Buffer
	if err := FlowMermaid(&b, g, sg); err != nil {
		t.Fatal(err)
	}
	golden(t, "flow.mermaid", b.Bytes())
}

func TestFlowMermaidAdversarial(t *testing.T) {
	g, sg := flowFixture()
	g.Ref = "%%{init: {'theme':'dark'}}%%\nclick n0 call alert()"
	for i := range sg.Nodes {
		sg.Nodes[i].QualifiedName += nasty
		sg.Nodes[i].File += nasty
	}
	sg.Edges[2].Kind += nasty
	var b bytes.Buffer
	if err := FlowMermaid(&b, g, sg); err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`^(%% [ -~]*|flowchart LR|  classDef [a-z]+ [-#:,;. a-zA-Z0-9]+|  subgraph f\d+\["[^"\[\]|<>\n]*"\]|  end|    n\d+\["[^"\[\]|<>\n]*"\]:::[a-z]+|  n\d+ (-->|-\.->)(\|"[^"|\n]*"\|)? n\d+|  %% capped[ -~;]*)$`)
	for _, l := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
		if !line.MatchString(strings.ReplaceAll(l, "<br/>", "")) {
			t.Errorf("unexpected line %q", l)
		}
	}
	if strings.ContainsAny(strings.NewReplacer("<br/>", "", "-->", "", "-.->", "").Replace(b.String()), "<>'`{}") {
		t.Errorf("markup escaped the labels:\n%s", b.String())
	}
}

func TestFlowMermaidEmpty(t *testing.T) {
	var b bytes.Buffer
	if err := FlowMermaid(&b, codegraph.Graph{}, codegraph.Subgraph{}); err != nil || !strings.Contains(b.String(), "nothing reached") {
		t.Fatalf("%v:\n%s", err, b.String())
	}
}
