package extract_test

import (
	"slices"
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/languages"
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
			got = append(got, strings.Join([]string{x.Src, x.Kind, x.Ecosystem, x.Package, x.Version, x.Target}, " "))
		}
	}
	slices.Sort(got)
	want := []string{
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
