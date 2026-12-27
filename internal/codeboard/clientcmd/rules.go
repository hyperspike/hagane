package clientcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

const clientRulesUsage = `usage: codeboard client rules check [--rev REV] [--baseline REV] [--limit N] [--json] [DIR]

Check the architecture rules in .codeboard/rules against the code graph of
the repository containing DIR (default .), extracted locally: no server is
needed, so it suits CI and pre-commit hooks. The rules are those of the tree
checked. See docs/decisions/code-graph-rules.md.

  --rev REV       check commit REV (a branch, tag or hash) instead of the
                  working tree
  --baseline REV  count violations REV also has as existing: only new ones
                  fail the check (a ratchet for repositories with old
                  violations)
  --limit N       violations listed per rule, new ones first (default 5;
                  0 for all)
  --json          print the result as JSON

Exit status: 0 when every rule holds (or only has baseline violations), 1
when a rule is invalid or has a new violation, 2 on error.`

// ErrRulesFailed makes the process exit 1 without printing an error.
var ErrRulesFailed = errors.New("architecture rules failed")

// ExitCoder is an error with its own exit status.
type ExitCoder interface{ ExitCode() int }

// rulesError is a rules check that could not run: exit 2, so CI can tell
// it from a failing check.
type rulesError struct{ err error }

func (e rulesError) Error() string { return e.err.Error() }
func (e rulesError) Unwrap() error { return e.err }
func (rulesError) ExitCode() int   { return 2 }

func clientRulesCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "check" {
		return fmt.Errorf("missing rules command\n%s", clientRulesUsage)
	}
	fs := flag.NewFlagSet("client rules check", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), clientRulesUsage) }
	rev := fs.String("rev", "", "commit to check instead of the working tree")
	baseline := fs.String("baseline", "", "revision whose violations already exist")
	limit := fs.Int("limit", 5, "violations listed per rule")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args[1:])
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return rulesError{err}
	}
	res, err := repo.CheckRules(ctx, client.RulesOptions{Rev: *rev, Baseline: *baseline, Limit: max(*limit, 0)})
	if err != nil {
		return rulesError{err}
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
	} else {
		writeRulesCheck(stdout, res)
	}
	if res.Summary.Failing() {
		return ErrRulesFailed
	}
	return nil
}

func writeRulesCheck(w io.Writer, res client.RulesCheck) {
	if len(res.Rules) == 0 {
		fmt.Fprintf(w, "no rules in %s (%s)\n", codegraph.RulesPath, res.Tree)
		return
	}
	for _, r := range res.Rules {
		fmt.Fprintf(w, "%s:%d: %s: %s", codegraph.RulesPath, r.Line, r.Status, r.Text)
		if r.Reason != "" {
			fmt.Fprintf(w, "  # %s", r.Reason)
		}
		fmt.Fprintln(w)
		if r.Error != "" {
			fmt.Fprintf(w, "    %s\n", r.Error)
		}
		for _, v := range r.Violations {
			mark := "new"
			if v.InBaseline {
				mark = "baseline"
			}
			switch {
			case len(v.Members) > 0:
				fmt.Fprintf(w, "    [%s] cycle among %s\n", mark, strings.Join(v.Members, ", "))
			case v.Why != "":
				fmt.Fprintf(w, "    [%s] %s\n", mark, v.Why)
			default:
				fmt.Fprintf(w, "    [%s] %s -> %s\n", mark, v.From, v.To)
			}
			for _, h := range v.Path {
				fmt.Fprintf(w, "      %s:%d  %s imports %s\n", h.File, h.Line, h.From, h.To)
			}
		}
		if n := r.Total - len(r.Violations); n > 0 {
			fmt.Fprintf(w, "    ... and %d more\n", n)
		}
	}
	if len(res.Unmapped) > 0 {
		fmt.Fprintf(w, "not in any component (%d): %s\n", len(res.Unmapped), strings.Join(res.Unmapped, ", "))
	}
	for _, pw := range res.PatternWarnings {
		fmt.Fprintf(w, "warning: %s\n", pw)
	}
	s := res.Summary
	fmt.Fprintf(w, "%d rules: %d hold, %d violated, %d invalid; %d new violations", s.Rules, s.Holds, s.Violated, s.Invalid, s.New)
	if res.Baseline != "" {
		fmt.Fprintf(w, " (baseline %.12s)", res.Baseline)
	}
	fmt.Fprintln(w)
}
