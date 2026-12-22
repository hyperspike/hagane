package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/version"
)

const clientCheckUsage = `usage: codeboard client check [--base BRANCH] [--head BRANCH] [--min-level LEVEL] [--category LIST]
                             [--hotspots-block] [--json] [--server URL] [--scope PATH] [--repo NAME] [DIR]

Ask the server which problems a branch adds against the branch it merges
into, for CI: new architecture rule violations, new findings (from the
SARIF uploads of tools that uploaded to both branches; needs writer on the
scope), and new or more complex hotspots. Problems both branches have do
not count, so a repository with existing problems can turn the check on
and only ever improve.

Both branches must be synced (and their findings uploaded); the head's
graph is compared as the server holds it.

  --base BRANCH     the branch it merges into (default main or master)
  --head BRANCH     the branch to check (default the checked-out branch;
                    needed on a detached HEAD, as in most CI)
  --min-level L     lowest finding level that fails: error, warning
                    (default) or note
  --category LIST   finding categories that fail, comma-separated
                    (default security,correctness; style also exists)
  --hotspots-block  new and more complex hotspots fail too (default: listed only)
  --json            print the server's answer as JSON

Exit status: 0 when nothing new blocks, 1 when something does, 2 when the
check cannot run.`

// errCheckFailed makes the process exit 1 without printing an error.
var errCheckFailed = errors.New("check failed")

func clientCheckCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("client check", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientCheckUsage) }
	server, scope, repoName := sessionFlags(fs)
	base := fs.String("base", "", "the branch it merges into")
	headRef := fs.String("head", "", "the branch to check")
	minLevel := fs.String("min-level", "warning", "lowest finding level that fails")
	category := fs.String("category", "security,correctness", "finding categories that fail")
	hotspots := fs.Bool("hotspots-block", false, "new and worse hotspots fail")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	_ = fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	fail := func(err error) error { return rulesError{err} } // exit 2
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	cfg := client.SessionConfig{Dir: dir, Server: *server, Scope: *scope, Repo: *repoName, Getenv: os.Getenv,
		Mode: client.ModeWatch, Logger: logger, UserAgent: userAgent(), Version: version.Version}
	st, repo, err := client.ResolveSettings(cfg)
	if err != nil {
		return fail(err)
	}
	local, err := repo.Head()
	if err != nil {
		return fail(err)
	}
	head := strings.TrimSpace(*headRef)
	if head == "" {
		if local.Ref == "HEAD" {
			return fail(errors.New("detached HEAD; pass --head with the branch to check"))
		}
		head = local.Ref
	}
	syncer, err := client.NewSyncer(repo, st, os.Getenv, cfg.UserAgent, logger)
	if err != nil {
		return fail(err)
	}
	var cats []string
	for _, c := range strings.Split(*category, ",") {
		if c = strings.TrimSpace(c); c != "" {
			cats = append(cats, c)
		}
	}
	res, err := syncer.API.Check(ctx, &codeboardv1.CheckRequest{Scope: syncer.Scope, Repo: syncer.RepoName, Base: *base, Head: head,
		MinLevel: *minLevel, Categories: cats, HotspotsBlock: *hotspots})
	if err != nil {
		return fail(err)
	}
	if head == local.Ref && res.GetHeadCommit() != local.Commit {
		fmt.Fprintf(stderr, "note: the server's %s graph is at %.12s, not the checked-out %.12s; `codeboard client sync` sends it\n",
			head, res.GetHeadCommit(), local.Commit)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return fail(err)
		}
	} else {
		writeCheck(stdout, res)
	}
	if !res.GetPassed() {
		return errCheckFailed
	}
	return nil
}

func writeCheck(w io.Writer, res *codeboardv1.CheckResponse) {
	blocking := 0
	for _, p := range res.GetProblems() {
		if p.GetBlocking() {
			blocking++
		}
	}
	verdict := "passed"
	if !res.GetPassed() {
		verdict = "FAILED"
	}
	fmt.Fprintf(w, "%s (%.12s) against %s (%.12s): %s, %d new problem(s), %d blocking\n", res.GetHeadRef(), res.GetHeadCommit(),
		res.GetBaseRef(), res.GetBaseCommit(), verdict, res.GetProblemsTotal(), blocking)
	for _, p := range res.GetProblems() {
		mark := " "
		if p.GetBlocking() {
			mark = "x"
		}
		loc := p.GetPath()
		if p.GetLine() > 0 {
			loc += fmt.Sprintf(":%d", p.GetLine())
		}
		fmt.Fprintf(w, "[%s] %-7s %s", mark, p.GetKind(), oneLine(p.GetTitle()))
		if loc != "" {
			fmt.Fprintf(w, "  %s", oneLine(loc))
		}
		fmt.Fprintln(w)
		if d := p.GetDetail(); d != "" {
			fmt.Fprintf(w, "            %s\n", oneLine(d))
		}
	}
	for _, n := range res.GetNotes() {
		fmt.Fprintf(w, "note: %s\n", oneLine(n))
	}
}

// oneLine keeps repository-sourced text on one terminal line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == ' ' || r == ' ' || r == '\u0085' {
			return ' '
		}
		return r
	}, s)
}
