package hags

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	hagane "github.com/hyperspike/hagane/client"
)

// workflowDirs are where Hagane reads workflows (internal/actions'
// WorkflowDirs), the first a commit has.
var workflowDirs = []string{".forgejo/workflows", ".gitea/workflows", ".github/workflows"}

// workflowLint checks workflow files before they're pushed, by Hagane's
// own parser (lintWorkflow): the files named, else every workflow file of
// the checkout. Each is sent with the checkout's others, so a ./ call
// reads them as they'll be pushed. Exit 1 when any has an error.
func (c *cmd) workflowLint(args []string) error {
	fs := c.flags("workflow lint", true, true)
	ref := fs.String("ref", "", "the branch, tag or commit the workflows are for (default: the default branch)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	root := c.Dir
	if top, err := c.git("rev-parse", "--show-toplevel"); err == nil {
		root = top
	}
	files, err := checkoutWorkflows(root)
	if err != nil {
		return err
	}
	var targets []hagane.LintWorkflowFile
	if len(pos) == 0 {
		targets = files
		if len(targets) == 0 {
			fmt.Fprintf(c.Stderr, "No workflow files in %s.\n", strings.Join(workflowDirs, ", "))
			return nil
		}
	}
	for _, p := range pos {
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(c.Dir, p)
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("%s isn't in the checkout at %s", p, root)
		}
		b, err := os.ReadFile(abs) // #nosec G304 -- the user's own file, named on their command line and checked inside the checkout
		if err != nil {
			return err
		}
		targets = append(targets, hagane.LintWorkflowFile{Path: filepath.ToSlash(rel), Content: string(b)})
	}
	results := map[string][]hagane.WorkflowProblem{}
	nerr, nwarn := 0, 0
	for _, f := range targets {
		others := slices.DeleteFunc(slices.Clone(files), func(o hagane.LintWorkflowFile) bool { return o.Path == f.Path })
		body := hagane.LintWorkflow{Path: f.Path, Content: f.Content, Workflows: &others}
		if *ref != "" {
			body.Ref = ref
		}
		var out hagane.WorkflowLint
		if err := c.do(http.MethodPost, rp+"/actions/lint", nil, body, &out); err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
		results[f.Path] = out.Problems
		for _, p := range out.Problems {
			if p.Severity == hagane.WorkflowProblemSeverityError {
				nerr++
			} else {
				nwarn++
			}
			if c.json {
				continue
			}
			at := f.Path
			if p.Line > 0 {
				at = fmt.Sprintf("%s:%d:%d", f.Path, p.Line, p.Column)
			}
			fmt.Fprintf(c.Stdout, "%s: %s: %s (%s)\n", at, p.Severity, p.Message, p.Rule)
		}
	}
	if c.json {
		if err := c.printJSON(results); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(c.Stderr, lintSummary(nerr, nwarn, len(targets)))
	}
	if nerr > 0 {
		return exitError(1)
	}
	return nil
}

// checkoutWorkflows are the workflow files under root, in every workflow
// directory: which one Hagane reads is the server's to say.
func checkoutWorkflows(root string) ([]hagane.LintWorkflowFile, error) {
	var out []hagane.LintWorkflowFile
	for _, d := range workflowDirs {
		es, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(d)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			if ext := filepath.Ext(e.Name()); e.IsDir() || ext != ".yml" && ext != ".yaml" {
				continue
			}
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(d), e.Name())) // #nosec G304 -- the checkout's own workflows
			if err != nil {
				return nil, err
			}
			out = append(out, hagane.LintWorkflowFile{Path: d + "/" + e.Name(), Content: string(b)})
		}
	}
	return out, nil
}

func lintSummary(nerr, nwarn, files int) string {
	plural := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	if nerr+nwarn == 0 {
		return "No problems in " + plural(files, "file") + "."
	}
	return fmt.Sprintf("%s and %s in %s.", plural(nerr, "error"), plural(nwarn, "warning"), plural(files, "file"))
}
