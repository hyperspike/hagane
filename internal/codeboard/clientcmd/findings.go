package clientcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	hagane "github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

const clientFindingsUsage = `usage: codeboard client findings upload --sarif FILE [--sarif FILE...] [--ref BRANCH] [--commit SHA]
       [--url URL] [--repo OWNER/REPO] [DIR]

Upload lint and security findings from SARIF files (gosec, semgrep, CodeQL,
checkov, ...) to Hagane for the branch of the repository containing DIR
(default .), so listGraphFindings (list_graph_findings) lists them, each in
its declaration. For each tool, the upload replaces the branch's earlier
findings. Results outside the repository are left out. Hagane must have
built the branch's graph. The token needs repo.findings.write: a writer's,
or an Actions job's with permissions: {security-events: write}. Agents
can't upload.

  --sarif FILE   a SARIF 2.1.0 log; repeat for several
  --ref BRANCH   the branch (default: the checked-out one; needed on a
                 detached HEAD, as in most CI checkouts)
  --commit SHA   the commit analysed (default: HEAD)

usage: codeboard client findings analyze [--upload] [--json] [--url URL] [--repo OWNER/REPO] [DIR]

Analyse the Go code of the checked-out commit with the client's own
analysers (go vet's that need no outside types, and Codeboard's security
rules: TLS verification off, SQL and shell scripts built from
non-constant values) and print the findings. With --upload, send them to
Hagane as the codeboard-go tool.

  --upload       upload the findings for the checked-out branch
  --json         print the findings as JSON`

// clientFindingsAnalyze is `codeboard client findings analyze`.
func clientFindingsAnalyze(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("client findings analyze", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientFindingsUsage) }
	hf := addHaganeFlags(fs)
	upload := fs.Bool("upload", false, "upload the findings")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return err
	}
	head, err := repo.Head()
	if err != nil {
		return err
	}
	res, err := client.AnalyzeCommit(ctx, repo, head.Commit, client.GoModCache(os.Getenv), nil)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res.Runs); err != nil {
			return err
		}
	} else {
		for _, r := range res.Runs {
			for _, f := range r.Findings {
				note := ""
				if f.Suppressed {
					note = " (suppressed)"
				}
				fmt.Fprintf(stdout, "%s:%d: %s [%s, %s]%s\n", f.Path, f.StartLine, f.Message, f.RuleID, f.Category, note)
			}
		}
	}
	n := 0
	for _, r := range res.Runs {
		n += len(r.Findings)
	}
	fmt.Fprintf(stderr, "%d findings in %d Go packages and %d other source files at %.12s (%s)\n", n, res.Packages, res.Files,
		head.Commit, res.Duration.Round(time.Millisecond))
	if !*upload {
		return nil
	}
	if head.Ref == "HEAD" {
		return errors.New("detached HEAD; check out the branch to upload")
	}
	return uploadFindings(ctx, hf, dir, head.Ref, head.Commit, "", findings.EncodeSARIF(res.Runs), stdout, stderr)
}

// uploadFindings sends one SARIF log for ref at commit (uploadGraphFindings),
// and says what Hagane did with each tool's findings.
func uploadFindings(ctx context.Context, hf haganeFlags, dir, ref, commit, root string, sarif map[string]any, stdout, stderr io.Writer) error {
	st, _, rest, err := hf.rest(dir)
	if err != nil {
		return err
	}
	body := hagane.GraphFindingsUpload{Ref: ref, CommitId: commit, Sarif: sarif}
	if root != "" {
		body.Root = &root
	}
	res, err := rest.UploadGraphFindingsWithResponse(ctx, st.Owner, st.Repo, body)
	if err != nil {
		return err
	}
	if res.JSON200 == nil {
		return fmt.Errorf("upload to %s: %d %s", st.FullName(), res.StatusCode(), strings.TrimSpace(string(res.Body)))
	}
	printUpload(stdout, *res.JSON200)
	if res.JSON200.CommitId != commit {
		fmt.Fprintf(stderr, "note: Hagane's %s graph is at %.12s, not %.12s; findings were placed in its declarations\n",
			ref, res.JSON200.CommitId, commit)
	}
	return nil
}

// printUpload says what Hagane did with each tool's findings.
func printUpload(stdout io.Writer, res hagane.GraphFindingsUploadResult) {
	for _, t := range res.Tools {
		fmt.Fprintf(stdout, "%s: %d stored (%d suppressed), %d replaced, %d skipped", t.Tool, t.Stored, t.Suppressed, t.Replaced, t.Skipped)
		if t.StyleSkipped > 0 {
			fmt.Fprintf(stdout, ", %d style left out", t.StyleSkipped)
		}
		if t.Baseline {
			fmt.Fprintln(stdout, "; the first upload, the baseline")
		} else {
			fmt.Fprintf(stdout, "; %d introduced, %d fixed\n", t.Introduced, t.Fixed)
		}
	}
}

func clientFindingsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "analyze" {
		return clientFindingsAnalyze(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "upload" {
		return fmt.Errorf("missing or unknown findings command\n%s", clientFindingsUsage)
	}
	fs := flag.NewFlagSet("client findings upload", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientFindingsUsage) }
	hf := addHaganeFlags(fs)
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
	repo, err := client.OpenRepo(dir)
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
	// One log of every file's runs, so a tool split across files is one
	// upload, not one replacing the other. Each file is checked here first.
	var runs []any
	for _, name := range files {
		b, err := os.ReadFile(name) //nolint:gosec // G304: the SARIF files the user named
		if err != nil {
			return err
		}
		if _, err := findings.ParseSARIF(bytes.NewReader(b), repo.Root); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var log struct {
			Runs []any `json:"runs"`
		}
		if err := json.Unmarshal(b, &log); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		runs = append(runs, log.Runs...)
	}
	sarif := map[string]any{"version": "2.1.0", "runs": runs}
	return uploadFindings(ctx, hf, dir, *ref, *commit, repo.Root, sarif, stdout, stderr)
}

// multiFlag collects a repeated flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
