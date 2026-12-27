package clientcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/client"
)

const clientReportUsage = `usage: codeboard client report [-o FILE|-] [--wait D] [--force] [--url URL] [--repo OWNER/REPO] [DIR]

Fetch Hagane's code graph report of the checked-out branch of the
repository containing DIR (default .), as Hagane built it from the last
push, and write it as Markdown: by default to the
repository's report path (.codeboard/config "report = PATH"), else
GRAPH_REPORT.md at the repository root.

  -o, --output FILE  write FILE instead; - for stdout
  --wait D           while Hagane is still computing hubs and
                     communities, ask again for up to D (default 1m; 0
                     takes the report as it is, with a note saying so)
  --force            overwrite FILE even when it is not a graph report

The file is replaced atomically, left alone when unchanged, and never
written through a symlink.`

func clientReportCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("client report", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientReportUsage) }
	hf := addHaganeFlags(fs)
	var output string
	fs.StringVar(&output, "output", "", "file to write; - for stdout")
	fs.StringVar(&output, "o", "", "shorthand for --output")
	wait := fs.Duration("wait", time.Minute, "how long to wait for pending analytics")
	force := fs.Bool("force", false, "overwrite a file that is not a graph report")
	_ = fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	st, repo, rest, err := hf.rest(dir)
	if err != nil {
		return err
	}
	head, err := repo.Head()
	if err != nil {
		return err
	}
	if head.Ref == "HEAD" {
		return errors.New("detached HEAD; check out a branch to fetch its report")
	}
	md, commit, pending, err := client.FetchReport(ctx, rest, st, head.Ref, *wait)
	if err != nil {
		return err
	}
	if commit != head.Commit {
		fmt.Fprintf(stderr, "note: Hagane's %s graph is at %.12s, not the checked-out %.12s; push it and wait for the build\n",
			head.Ref, commit, head.Commit)
	}
	if pending {
		fmt.Fprintln(stderr, "note: Hagane is still computing hubs and communities; the report says so")
	}
	if output == "-" {
		_, err := io.WriteString(stdout, md)
		return err
	}
	root, name, err := reportTarget(repo.Root, output)
	if err != nil {
		return err
	}
	changed, err := client.WriteReportFile(root, name, []byte(md), *force)
	if err != nil {
		return err
	}
	path := filepath.Join(root, name)
	if changed {
		fmt.Fprintf(stderr, "wrote %s (commit %.12s)\n", path, commit)
	} else {
		fmt.Fprintf(stderr, "%s is up to date\n", path)
	}
	return nil
}

// reportTarget splits where the report goes into the directory it is
// written in and the file name: output, resolved against the working
// directory, or the repository's report path.
func reportTarget(repoRoot, output string) (root, name string, err error) {
	if output == "" {
		name, err := client.ReportFileFor(repoRoot, nil)
		if err != nil {
			return "", "", err
		}
		if name == "" {
			name = client.DefaultReportFile
		}
		return repoRoot, name, nil
	}
	abs, err := filepath.Abs(output)
	if err != nil {
		return "", "", err
	}
	return filepath.Dir(abs), filepath.Base(abs), nil
}
