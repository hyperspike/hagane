package export

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

func moduleDiff() codegraph.ModuleDiff {
	return codegraph.ModuleDiff{
		Base: codegraph.Graph{Repo: "codeboard", Ref: "main", HeadCommit: "0123456789abcdef0123"},
		Head: codegraph.Graph{Repo: "codeboard", Ref: "feature/x", HeadCommit: "fedcba9876543210fedc"},
		Counts: codegraph.ModuleDiffCounts{ModulesAdded: 2, ModulesRemoved: 1, ModulesChanged: 1, DependenciesAdded: 3,
			DependenciesRemoved: 1, RulesBroken: 1, RulesFixed: 1, OtherFiles: 2},
		Modules: []codegraph.DiffModule{
			{Key: "api", Status: codegraph.DiffChanged, Added: 2, Changed: 1},
			{Key: "cache", Status: codegraph.DiffAdded, Added: 3},
			{Key: "db", Status: codegraph.DiffUnchanged},
			{Key: "dep:go:example.com/redis", Status: codegraph.DiffAdded, External: true},
			{Key: "old", Status: codegraph.DiffRemoved, Removed: 4},
			{Key: "svc", Status: codegraph.DiffUnchanged},
		},
		Dependencies: []codegraph.DiffDependency{
			{From: "api", To: "db", Status: codegraph.DiffAdded, Breaks: []string{"forbid direct api -> db"}},
			{From: "svc", To: "cache", Status: codegraph.DiffAdded},
			{From: "svc", To: "dep:go:example.com/redis", Status: codegraph.DiffAdded},
			{From: "svc", To: "old", Status: codegraph.DiffRemoved, Fixes: []string{"forbid svc -> old"}},
		},
	}
}

func TestDiffMermaidGolden(t *testing.T) {
	var b bytes.Buffer
	if err := DiffMermaid(&b, moduleDiff()); err != nil {
		t.Fatal(err)
	}
	golden(t, "diff.mermaid", b.Bytes())
	var again bytes.Buffer
	_ = DiffMermaid(&again, moduleDiff())
	if !bytes.Equal(b.Bytes(), again.Bytes()) {
		t.Error("the same diff gives different text")
	}
}

func TestDiffMermaidEmpty(t *testing.T) {
	var b bytes.Buffer
	if err := DiffMermaid(&b, codegraph.ModuleDiff{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "no module-level changes") {
		t.Errorf("got %s", b.String())
	}
}

// Hostile module, rule and ref names stay inside their labels and
// comments: no quote, bracket, pipe, newline, HTML or directive gets out.
func TestDiffMermaidAdversarial(t *testing.T) {
	d := moduleDiff()
	d.Head.Ref = nasty
	d.Base.Ref = "%%{init: {'theme':'dark'}}%%\nclick m0 call alert()"
	for i := range d.Modules {
		d.Modules[i].Key += nasty
	}
	for i := range d.Dependencies {
		d.Dependencies[i].From += nasty
		d.Dependencies[i].To += nasty
		if len(d.Dependencies[i].Breaks) > 0 {
			d.Dependencies[i].Breaks[0] += nasty
		}
	}
	var b bytes.Buffer
	if err := DiffMermaid(&b, d); err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`^(%% [ -~]*|flowchart LR|  classDef [a-z]+ [-#:,;. a-zA-Z0-9]+|  m\d+(\["[^"\[\]|<>\n]*"\]|\(\["[^"\[\]|<>\n]*"\]\)):::[a-z]+|  m\d+ (-->|==>|-\.->)(\|"[^"|\n]*"\|)? m\d+|  linkStyle \d+ [-#:,. a-zA-Z0-9]+|  %% truncated[ -~]*)$`)
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	for _, l := range lines {
		// <br/> is the only markup the renderer writes itself.
		if !line.MatchString(strings.ReplaceAll(l, "<br/>", "")) {
			t.Errorf("unexpected line %q", l)
		}
	}
	// Only the renderer's own <br/> and arrows may hold < and >.
	if strings.ContainsAny(strings.NewReplacer("<br/>", "", "-->", "", "==>", "", "-.->", "").Replace(b.String()), "<>'`{}") {
		t.Errorf("markup escaped the labels:\n%s", b.String())
	}
	if got := strings.Count(b.String(), "\n  m"); got != len(d.Modules)+len(d.Dependencies) {
		t.Errorf("%d node and link lines, want %d", got, len(d.Modules)+len(d.Dependencies))
	}
}
