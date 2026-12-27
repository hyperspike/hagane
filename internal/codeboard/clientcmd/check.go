package clientcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	hagane "github.com/hyperspike/hagane/client"
)

const clientCheckUsage = `usage: codeboard client check [--base BRANCH] [--head BRANCH] [--min-level LEVEL] [--category LIST]
                             [--json] [--url URL] [--repo OWNER/REPO] [DIR]

Ask Hagane which problems a branch adds against the branch it merges into,
for CI: new architecture rule violations, and new findings (from the SARIF
uploads of tools that uploaded to both branches; needs write on the repo).
Problems both branches have do not count, so a repository with existing
problems can turn the check on and only ever improve.

Hagane builds both branches' graphs from what is pushed (and their findings
must be uploaded); the head's graph is compared as Hagane holds it.

  --base BRANCH     the branch it merges into (default: the repository's
                    default branch)
  --head BRANCH     the branch to check (default the checked-out branch;
                    needed on a detached HEAD, as in most CI)
  --min-level L     lowest finding level that fails: error, warning
                    (default) or note
  --category LIST   finding categories that fail, comma-separated
                    (default security,correctness; style also exists)
  --json            print the problems as JSON

Exit status: 0 when nothing new blocks, 1 when something does, 2 when the
check cannot run.`

// ErrCheckFailed makes the process exit 1 without printing an error.
var ErrCheckFailed = errors.New("check failed")

// checkProblem is one new problem a check found.
type checkProblem struct {
	Kind     string `json:"kind"` // rule | finding
	Title    string `json:"title"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Blocking bool   `json:"blocking"`
}

// checkResult is a check's answer.
type checkResult struct {
	HeadRef    string         `json:"head_ref"`
	HeadCommit string         `json:"head_commit"`
	BaseRef    string         `json:"base_ref"`
	BaseCommit string         `json:"base_commit"`
	Passed     bool           `json:"passed"`
	Problems   []checkProblem `json:"problems"`
	Notes      []string       `json:"notes,omitempty"`
}

var levels = map[string]int{"note": 0, "warning": 1, "error": 2}

func clientCheckCmd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("client check", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientCheckUsage) }
	hf := addHaganeFlags(fs)
	base := fs.String("base", "", "the branch it merges into")
	headRef := fs.String("head", "", "the branch to check")
	minLevel := fs.String("min-level", "warning", "lowest finding level that fails")
	category := fs.String("category", "security,correctness", "finding categories that fail")
	asJSON := fs.Bool("json", false, "print the problems as JSON")
	_ = fs.Parse(args)
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	fail := func(err error) error { return rulesError{err} } // exit 2
	min, ok := levels[*minLevel]
	if !ok {
		return fail(fmt.Errorf("--min-level %q: error, warning or note", *minLevel))
	}
	var cats []string
	for _, c := range strings.Split(*category, ",") {
		if c = strings.TrimSpace(c); c != "" {
			cats = append(cats, c)
		}
	}
	st, repo, rest, err := hf.rest(dir)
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
	cp := &hagane.CompareGraphBranchesParams{Head: head, Limit: ptr(1)}
	if *base != "" {
		cp.Base = base
	}
	cmp, err := rest.CompareGraphBranchesWithResponse(ctx, st.Owner, st.Repo, cp)
	if err != nil {
		return fail(err)
	}
	if cmp.JSON200 == nil {
		return fail(fmt.Errorf("compare %s: %d %s", head, cmp.StatusCode(), strings.TrimSpace(string(cmp.Body))))
	}
	c := cmp.JSON200
	res := checkResult{HeadRef: c.HeadRef, HeadCommit: c.HeadCommitId, BaseRef: c.BaseRef, BaseCommit: c.BaseCommitId, Problems: []checkProblem{}}
	if c.Rules != nil {
		for _, v := range c.Rules.Introduced {
			p := checkProblem{Kind: "rule", Title: val(v.Rule), Line: val(v.Line), Detail: val(v.Why), Blocking: true}
			if p.Title == "" {
				p.Title = v.Key
			}
			if from, to := val(v.From), val(v.To); from != "" || to != "" {
				p.Detail = strings.TrimSpace(from + " -> " + to + "  " + p.Detail)
			}
			res.Problems = append(res.Problems, p)
		}
	}
	fl, err := rest.ListGraphFindingsWithResponse(ctx, st.Owner, st.Repo, &hagane.ListGraphFindingsParams{Ref: &head,
		Baseline: &res.BaseRef, Limit: ptr(500)})
	switch {
	case err != nil:
		return fail(err)
	case fl.StatusCode() == 403:
		res.Notes = append(res.Notes, "findings not checked: they need write on the repository")
	case fl.JSON200 == nil:
		return fail(fmt.Errorf("findings of %s: %d %s", head, fl.StatusCode(), strings.TrimSpace(string(fl.Body))))
	default:
		listed := 0
		for _, f := range fl.JSON200.Findings {
			if f.InBaseline {
				continue
			}
			listed++
			res.Problems = append(res.Problems, checkProblem{Kind: "finding", Title: f.Tool + " " + f.RuleId + ": " + val(f.Message),
				Path: f.Path, Line: val(f.StartLine), Detail: string(f.Severity) + ", " + string(f.Category),
				Blocking: levels[string(f.Severity)] >= min && slices.Contains(cats, string(f.Category))})
		}
		if n := val(fl.JSON200.New); n > listed {
			res.Notes = append(res.Notes, fmt.Sprintf("%d more new findings are not listed", n-listed))
		}
		for _, n := range fl.JSON200.NotCompared {
			res.Notes = append(res.Notes, fmt.Sprintf("%s not compared: %s", n.Tool, n.Reason))
		}
	}
	if head == local.Ref && res.HeadCommit != local.Commit {
		fmt.Fprintf(stderr, "note: Hagane's %s graph is at %.12s, not the checked-out %.12s; push it and wait for the build\n",
			head, res.HeadCommit, local.Commit)
	}
	res.Passed = !slices.ContainsFunc(res.Problems, func(p checkProblem) bool { return p.Blocking })
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return fail(err)
		}
	} else {
		writeCheck(stdout, res)
	}
	if !res.Passed {
		return ErrCheckFailed
	}
	return nil
}

func writeCheck(w io.Writer, res checkResult) {
	blocking := 0
	for _, p := range res.Problems {
		if p.Blocking {
			blocking++
		}
	}
	verdict := "passed"
	if !res.Passed {
		verdict = "FAILED"
	}
	fmt.Fprintf(w, "%s (%.12s) against %s (%.12s): %s, %d new problem(s), %d blocking\n", res.HeadRef, res.HeadCommit,
		res.BaseRef, res.BaseCommit, verdict, len(res.Problems), blocking)
	for _, p := range res.Problems {
		mark := " "
		if p.Blocking {
			mark = "x"
		}
		loc := p.Path
		if p.Line > 0 {
			loc += fmt.Sprintf(":%d", p.Line)
		}
		fmt.Fprintf(w, "[%s] %-7s %s", mark, p.Kind, oneLine(p.Title))
		if loc != "" {
			fmt.Fprintf(w, "  %s", oneLine(loc))
		}
		fmt.Fprintln(w)
		if p.Detail != "" {
			fmt.Fprintf(w, "            %s\n", oneLine(p.Detail))
		}
	}
	for _, n := range res.Notes {
		fmt.Fprintf(w, "note: %s\n", oneLine(n))
	}
}

// oneLine keeps repository-sourced text on one terminal line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' || r == '\u0085' {
			return ' '
		}
		return r
	}, s)
}
