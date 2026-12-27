package clientcmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/export"
)

const clientDiagramUsage = `usage: codeboard client diagram --base REV [--rev REV] [--format mermaid|svg] [--modules N] [--json] [DIR]

Draw what a change does to the architecture of the repository containing DIR
(default .), extracted locally: the modules it adds, removes or changes (Go
packages, other languages' files, dependencies), the dependencies between
modules it adds or removes, and the rules in .codeboard/rules it breaks or
fixes. Prints a Mermaid flowchart for a pull request comment, or a standalone
SVG; the same change always gives the same text. graph_diff with diagram draws two synced branches
the same way on the server. See docs/roadmap/archify-gaps.md, section 5.

  --base REV     the revision the change merges into, e.g. origin/main
  --rev REV      draw commit REV instead of the working tree
  --format F     mermaid (default) or svg
  --modules N    most modules drawn, rule chains and added or removed
                 modules first (default 40, max 150)
  --json         print the module diff and the diagram as JSON`

func clientDiagramCmd(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("client diagram", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientDiagramUsage) }
	base := fs.String("base", "", "revision the change merges into")
	rev := fs.String("rev", "", "commit to draw instead of the working tree")
	modules := fs.Int("modules", 0, "most modules drawn")
	format := fs.String("format", "mermaid", "mermaid or svg")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)
	if *base == "" {
		return fmt.Errorf("--base is required\n%s", clientDiagramUsage)
	}
	draw := map[string]func(io.Writer, codegraph.ModuleDiff) error{"mermaid": export.DiffMermaid, "svg": export.DiffSVG}[*format]
	if draw == nil {
		return fmt.Errorf("--format must be mermaid or svg\n%s", clientDiagramUsage)
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return err
	}
	d, _, err := repo.ModuleDiff(ctx, client.DiagramOptions{Base: *base, Rev: *rev, Modules: max(*modules, 0)})
	if err != nil {
		return err
	}
	d.Base.Repo, d.Head.Repo = filepath.Base(repo.Root), filepath.Base(repo.Root)
	if !*asJSON {
		return draw(stdout, d)
	}
	var b strings.Builder
	if err := draw(&b, d); err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(struct {
		Diff    any    `json:"module_diff"`
		Format  string `json:"format"`
		Diagram string `json:"diagram"`
	}{d, *format, b.String()})
}
