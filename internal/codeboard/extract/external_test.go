package extract_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// External references: uses of third-party packages' symbols, recorded by
// their key in the dependency's own graph, with the version the nearest
// go.mod requires.
func TestGoExternalRefs(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.24\n\nrequire (\n\tgithub.com/spf13/cobra v1.8.1\n" +
			"\tsigs.k8s.io/controller-runtime v0.19.0\n)\n",
		"cmd/root.go": `package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"example.com/app/internal/util"
	"example.com/undeclared/x"
)

var Root = &cobra.Command{Use: "app", RunE: run}

func run(cmd *cobra.Command, args []string) error {
	fmt.Println(util.Name)
	cobra.CheckErr(nil)
	cobra.CheckErr(nil)
	_ = builder.ControllerManagedBy
	x.Do()
	return nil
}

func Execute() error { return Root.Execute() }
`,
		"internal/util/util.go": "package util\n\nconst Name = \"app\"\n",
		// A nested module requiring another version: its own go.mod wins.
		"tools/go.mod": "module example.com/tools\n\ngo 1.24\n\nrequire github.com/spf13/cobra v1.7.0\n",
		"tools/main.go": `package main

import "github.com/spf13/cobra"

func main() { _ = cobra.Command{Short: "t"} }
`,
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	var got []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			if g.NodeFile[x.Src] != f.Path {
				t.Errorf("%+v is on %s, not its source's file", x, f.Path)
			}
			l := strings.Join([]string{x.Src, x.Kind, x.Ecosystem, x.Package, x.Version, x.Target}, " ")
			if x.Bound != "" {
				l += " -> " + x.Bound
			}
			got = append(got, l)
		}
	}
	slices.Sort(got)
	want := []string{
		"cmd::Root binds go github.com/spf13/cobra v1.8.1 .::Command.RunE -> cmd::run",
		"cmd::Root references go github.com/spf13/cobra v1.8.1 .::Command",
		"cmd::Root references go github.com/spf13/cobra v1.8.1 .::Command.RunE",
		"cmd::Root references go github.com/spf13/cobra v1.8.1 .::Command.Use",
		"cmd::run calls go github.com/spf13/cobra v1.8.1 .::CheckErr",
		"cmd::run references go github.com/spf13/cobra v1.8.1 .::Command",
		"cmd::run references go sigs.k8s.io/controller-runtime v0.19.0 pkg/builder::ControllerManagedBy",
		"tools::main references go github.com/spf13/cobra v1.7.0 .::Command",
		"tools::main references go github.com/spf13/cobra v1.7.0 .::Command.Short",
	}
	if !slices.Equal(got, want) {
		t.Errorf("external refs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The first of the two CheckErr calls.
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			if x.Target == ".::CheckErr" && x.Line != 16 {
				t.Errorf("CheckErr line %d, want 16", x.Line)
			}
		}
	}
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40),
		Extractor: "codeboard/1", Full: true, Files: g.Files}); err != nil {
		t.Fatal(err)
	}
}

// Callbacks (docs/decisions/reference-graphs.md, step 5): a tenant binds
// its functions to a dependency's callback fields and arguments; in the
// dependency's own code, a call through a function-typed field is an
// invokes edge and a call of a parameter is recorded on the function.
func TestGoCallbacks(t *testing.T) {
	tenant := writeTree(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.24\n\nrequire connectrpc.com/connect v1.18.0\n",
		"srv/srv.go": `package srv

import "connectrpc.com/connect"

type svc struct{}

func (svc) Ingest() error { return nil }

func New(s svc) any {
	h := connect.NewUnaryHandler[int, int]("/x", s.Ingest)
	connect.NewUnaryHandler("/y", func() error { return nil })
	return h
}
`,
	})
	g := extracttest.RunAll(t, tenant, languages.All()...)
	var binds []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			if x.Kind == "binds" {
				binds = append(binds, x.Src+" "+x.Target+" -> "+x.Bound)
			}
		}
	}
	slices.Sort(binds)
	if want := []string{"srv::New .::NewUnaryHandler#1 -> srv::New", "srv::New .::NewUnaryHandler#1 -> srv::svc.Ingest"}; !slices.Equal(binds, want) {
		t.Errorf("binds %v, want %v", binds, want)
	}

	dep := writeTree(t, map[string]string{
		"go.mod": "module github.com/spf13/cobra\n\ngo 1.21\n",
		"command.go": `package cobra

type Command struct {
	RunE func() error
	Name string
}

func (c *Command) Execute() error { return c.execute() }

func (c *Command) execute() error {
	if c.RunE != nil {
		return c.RunE()
	}
	_ = c.Name
	return nil
}

func Wrap(name string, run func() error) func() error {
	return func() error { return run() }
}
`,
	})
	d := extracttest.RunAll(t, dep, languages.All()...)
	d.WantEdges(t, map[string]string{
		".::Command.execute -invokes-> .::Command.RunE":    codegraph.ProvenanceExtracted,
		".::Command.Execute -calls-> .::Command.execute":   codegraph.ProvenanceExtracted,
		".::Command.execute -references-> .::Command.Name": codegraph.ProvenanceExtracted,
	})
	if got, _ := d.Nodes[".::Wrap"].Attrs["invokes_params"].([]int); !slices.Equal(got, []int{1}) {
		t.Errorf("Wrap invokes_params %v, want [1]", d.Nodes[".::Wrap"].Attrs["invokes_params"])
	}
	if _, ok := d.Nodes[".::Command.Execute"].Attrs["invokes_params"]; ok {
		t.Error("Execute calls no parameter")
	}
}
