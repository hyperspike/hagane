package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/mcp"
)

const clientReportUsage = `usage: codeboard client report [-o FILE|-] [--wait D] [--force] [--server URL] [--scope PATH] [--repo NAME] [DIR]

Fetch the code graph report of the checked-out branch of the repository
containing DIR (default .) and write it as Markdown: by default to the
repository's report path (.codeboard/config "report = PATH"), else
GRAPH_REPORT.md at the repository root.

  -o, --output FILE  write FILE instead; - for stdout
  --wait D           while the server is still computing hubs and
                     communities, ask again for up to D (default 1m; 0
                     takes the report as it is, with a note saying so)
  --force            overwrite FILE even when it is not a graph report

The file is replaced atomically, left alone when unchanged, and never
written through a symlink.`

func clientReportCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("client report", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientReportUsage) }
	server, scope, repoName := sessionFlags(fs)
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
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	cfg := client.SessionConfig{Dir: dir, Server: *server, Scope: *scope, Repo: *repoName, Getenv: os.Getenv,
		Mode: client.ModeWatch, Logger: logger, UserAgent: userAgent(), Version: mcp.Version}
	st, repo, err := client.ResolveSettings(cfg)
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
	syncer, err := client.NewSyncer(repo, st, os.Getenv, cfg.UserAgent, logger)
	if err != nil {
		return err
	}
	rep, err := fetchReport(ctx, syncer, head.Ref, *wait)
	if err != nil {
		return err
	}
	if rep.HeadCommit != head.Commit {
		fmt.Fprintf(stderr, "note: the server's %s graph is at %.12s, not the checked-out %.12s; `codeboard client sync` sends it\n",
			head.Ref, rep.HeadCommit, head.Commit)
	}
	if rep.AnalyticsPending {
		fmt.Fprintln(stderr, "note: the server is still computing hubs and communities; the report says so")
	}
	if output == "-" {
		_, err := io.WriteString(stdout, rep.Markdown)
		return err
	}
	root, name, err := reportTarget(repo.Root, output)
	if err != nil {
		return err
	}
	changed, err := client.WriteReportFile(root, name, []byte(rep.Markdown), *force)
	if err != nil {
		return err
	}
	path := filepath.Join(root, name)
	if changed {
		fmt.Fprintf(stderr, "wrote %s (commit %.12s)\n", path, rep.HeadCommit)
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

// fetchReport asks for ref's report, again while its analytics are pending,
// for up to wait.
func fetchReport(ctx context.Context, s *client.Syncer, ref string, wait time.Duration) (client.GraphReport, error) {
	deadline := time.Now().Add(wait)
	poll := 2 * time.Second
	for {
		rep, err := s.API.Report(ctx, s.Scope, s.RepoName, ref)
		if err != nil || !rep.AnalyticsPending || time.Now().Add(poll).After(deadline) {
			return rep, err
		}
		select {
		case <-ctx.Done():
			return rep, nil
		case <-time.After(poll):
		}
		poll = min(2*poll, 15*time.Second)
	}
}
