package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/findings"
	"vouchersecurity.com/codeboard/internal/version"
)

const clientFindingsUsage = `usage: codeboard client findings upload --sarif FILE [--sarif FILE...] [--ref BRANCH] [--commit SHA]
       [--server URL] [--scope PATH] [--repo NAME] [DIR]

Upload lint and security findings from SARIF files (gosec, semgrep, CodeQL,
checkov, ...) for the branch of the repository containing DIR (default .),
so graph_findings lists them and todos can cite them
(docs/decisions/code-graph-findings.md). For each tool, the upload
replaces the branch's earlier findings. Paths are made relative to the
repository; results outside it, and note-level results that are not
security findings, are left out. The branch must have been synced.

  --sarif FILE   a SARIF 2.1.0 log; repeat for several
  --ref BRANCH   the branch (default: the checked-out one; needed on a
                 detached HEAD, as in most CI checkouts)
  --commit SHA   the commit analysed (default: HEAD)`

func clientFindingsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "upload" {
		return fmt.Errorf("missing or unknown findings command\n%s", clientFindingsUsage)
	}
	fs := flag.NewFlagSet("client findings upload", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientFindingsUsage) }
	server, scope, repoName := sessionFlags(fs)
	var files multiFlag
	fs.Var(&files, "sarif", "SARIF file (repeatable)")
	ref := fs.String("ref", "", "branch")
	commit := fs.String("commit", "", "commit analysed")
	_ = fs.Parse(args[1:])
	if len(files) == 0 {
		return fmt.Errorf("--sarif is required\n%s", clientFindingsUsage)
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	cfg := client.SessionConfig{Dir: dir, Server: *server, Scope: *scope, Repo: *repoName, Getenv: os.Getenv,
		Mode: client.ModeWatch, Logger: logger, UserAgent: userAgent(), Version: version.Version}
	st, repo, err := client.ResolveSettings(cfg)
	if err != nil {
		return err
	}
	head, err := repo.Head()
	if err != nil {
		return err
	}
	if *ref == "" {
		if head.Ref == "HEAD" {
			return errors.New("detached HEAD; name the branch with --ref")
		}
		*ref = head.Ref
	}
	if *commit == "" {
		*commit = head.Commit
	}
	var runs []findings.Run
	for _, name := range files {
		f, err := os.Open(name) //nolint:gosec // G304: the SARIF files the user named
		if err != nil {
			return err
		}
		rs, err := findings.ParseSARIF(f, repo.Root)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		runs = append(runs, rs...)
	}
	syncer, err := client.NewSyncer(repo, st, os.Getenv, cfg.UserAgent, logger)
	if err != nil {
		return err
	}
	res, err := syncer.UploadFindings(ctx, *ref, *commit, runs)
	if err != nil {
		return err
	}
	for _, t := range res.Tools {
		fmt.Fprintf(stdout, "%s: %d stored (%d suppressed), %d replaced, %d skipped", t.GetTool(), t.GetStored(),
			t.GetSuppressed(), t.GetReplaced(), t.GetSkipped())
		if t.GetBaseline() {
			fmt.Fprintln(stdout, "; the first upload, the baseline")
		} else {
			fmt.Fprintf(stdout, "; %d introduced, %d fixed\n", t.GetIntroduced(), t.GetFixed())
		}
	}
	if res.GraphCommit != *commit {
		fmt.Fprintf(stderr, "note: the server's %s graph is at %.12s, not %.12s; findings were mapped to its declarations\n",
			*ref, res.GraphCommit, *commit)
	}
	return nil
}

// multiFlag collects a repeated flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
