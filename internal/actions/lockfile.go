package actions

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	lockfile "github.com/github/actions-lockfile/go/pkg/lockfile"

	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/rules"
)

// Workflow lockfiles (docs/design/workflow-lockfiles.md): GitHub's
// .github/workflows/actions.lock, which gh actions-lock writes. A workflow
// it has (onboarded) runs each action at the commit it records, so every
// action the workflow's steps use must be in it; one it hasn't runs as
// before, unless a workflow_lockfile rule requires it. The format is
// read by GitHub's own parser, github.com/github/actions-lockfile.

// LockfileName is the lockfile's name in a workflow directory.
const LockfileName = "actions.lock"

// MaxLockfileSize is the largest lockfile read: the parser's limit.
const MaxLockfileSize = lockfile.MaxParseSize

// Lockfile is a workflow directory's lockfile at a commit.
type Lockfile struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
}

// LockRule is a workflow_lockfile rule that applies to a run.
type LockRule struct {
	RulesetID, Ruleset string
	Params             rules.LockfileParams
	// Evaluate says it only reports.
	Evaluate bool
}

// LockRulesOf are the rules as Plan takes them.
func LockRulesOf(rs []rules.LockfileRule) []LockRule {
	out := make([]LockRule, len(rs))
	for i, r := range rs {
		out[i] = LockRule{RulesetID: r.RulesetID, Ruleset: r.Ruleset, Params: r.Params, Evaluate: r.Evaluate}
	}
	return out
}

// Lockfile problems' kinds: gh actions-lock's categories, where it has one
// (github/gh-actions-lock's docs/troubleshooting.md).
const (
	// LockUnreadable: the lockfile doesn't parse, so no workflow runs.
	LockUnreadable = "unreadable"
	// LockNotOnboarded: a workflow_lockfile rule requires the workflow,
	// and the lockfile hasn't it (or there's no lockfile).
	LockNotOnboarded = "not-onboarded"
	// LockNotPinned: a step uses an action the lockfile has no pin for, for
	// its workflow.
	LockNotPinned = "not-pinned"
	// LockIncomplete: the lockfile lists a pin for the workflow, or an
	// entry uses one, that it has no entry for.
	LockIncomplete = "incomplete-lockfile"
	// LockUnpinnable: an onboarded workflow's step uses an action in a
	// form the lockfile can't pin: an expression, or a URL.
	LockUnpinnable = "unpinnable"
	// LockHost: a pin is for a host other than github.com.
	LockHost = "host"
	// LockStaleWorkflow: the lockfile has a workflow that isn't there (a
	// warning).
	LockStaleWorkflow = "stale-workflow"
)

// LockProblem is one way a workflow and its lockfile disagree.
type LockProblem struct {
	Kind string
	// Lockfile is the lockfile's path, Workflow the workflow's.
	Lockfile, Workflow string
	// Job and Step (from 1) are where, when it's a step's.
	Job  string
	Step int
	// Uses is the step's uses:, when it's a step's.
	Uses string
	// Ruleset is the workflow_lockfile rule's, for LockNotOnboarded.
	RulesetID, Ruleset string
	// Warning says it stops nothing.
	Warning bool
	// Detail is what's wrong, as a sentence's end.
	Detail string
}

// Error is the problem as a run's error shows it.
func (p LockProblem) Error() string {
	var b strings.Builder
	if p.Job != "" {
		fmt.Fprintf(&b, "job %s", p.Job)
		if p.Step > 0 {
			fmt.Fprintf(&b, ", step %d", p.Step)
		}
		b.WriteString(": ")
	}
	b.WriteString(p.Detail)
	return b.String()
}

// lockErr is an onboarded workflow's problems, as a run's or call's error:
// one a line.
type lockErr []LockProblem

func (e lockErr) Error() string {
	lines := make([]string, len(e))
	for i, p := range e {
		lines[i] = p.Error()
	}
	return strings.Join(lines, "\n")
}

// LockProblems are the problems err holds, when it's a lockfile's.
func LockProblems(err error) []LockProblem {
	var le lockErr
	if errors.As(err, &le) {
		return le
	}
	return nil
}

// readLock parses l. A lockfile that doesn't parse is a problem for every
// workflow: which it has can't be known.
func readLock(l *Lockfile, workflow string) (*lockfile.File, *LockProblem) {
	f, err := lockfile.Parse(l.Content)
	if err != nil {
		return nil, &LockProblem{Kind: LockUnreadable, Lockfile: l.Path, Workflow: workflow,
			Detail: fmt.Sprintf("%s can't be read (%v): restore it from the default branch, then run gh actions-lock", l.Path, err)}
	}
	return &f, nil
}

// lockPlan is a workflow's lockfile as a run applies it.
type lockPlan struct {
	lock     *Lockfile
	file     *lockfile.File
	workflow string // the workflow's path in the lockfile's repo
	pins     []string
}

// openLock reads the lockfile for workflow (its path in its repo), under
// rules: nil when the lockfile hasn't it and nothing requires it (it runs
// as before). Problems in evaluate mode come back as evaluated, which stop
// nothing.
func openLock(l *Lockfile, workflow string, rs []LockRule) (lp *lockPlan, evaluated []LockProblem, err error) {
	var f *lockfile.File
	if l != nil {
		var bad *LockProblem
		if f, bad = readLock(l, workflow); bad != nil {
			return nil, nil, lockErr{*bad}
		}
		if pins, ok := f.LookupWorkflow(workflow); ok {
			return &lockPlan{lock: l, file: f, workflow: workflow, pins: pins}, nil, nil
		}
	}
	where := path.Join(path.Dir(workflow), LockfileName)
	if l != nil {
		where = l.Path
	}
	var blocking lockErr
	for _, r := range rs {
		if !r.Params.Targets(workflow) {
			continue
		}
		p := LockProblem{Kind: LockNotOnboarded, Lockfile: where, Workflow: workflow, RulesetID: r.RulesetID, Ruleset: r.Ruleset,
			Detail: fmt.Sprintf("ruleset %s requires %s to be in the workflow lockfile, %s, and it isn't: run gh actions-lock %s and commit the lockfile",
				r.Ruleset, workflow, where, workflow)}
		if r.Evaluate {
			p.Warning = true
			evaluated = append(evaluated, p)
			continue
		}
		blocking = append(blocking, p)
	}
	if len(blocking) > 0 {
		return nil, evaluated, blocking
	}
	return nil, evaluated, nil
}

// pinJobs pins each of jobs' steps to the commit the lockfile records, in
// place; a job that calls a workflow is left to its call (the called
// workflow's own repo's lockfile covers it, as on GitHub). Its error holds
// every problem.
func (lp *lockPlan) pinJobs(jobs []Job) error {
	var problems lockErr
	problems = append(problems, lp.checkPins()...)
	for i := range jobs {
		j := &jobs[i]
		if j.Uses != "" {
			continue
		}
		payload, names, ps, err := lp.pinJob(j.Key, j.Payload)
		if err != nil {
			return fmt.Errorf("job %s: %w", j.Key, err)
		}
		problems = append(problems, ps...)
		j.Payload, j.StepNames = payload, names
	}
	if len(problems) > 0 {
		return problems
	}
	return nil
}

// checkPins checks the workflow's pins are whole: each, and each its
// entries' uses: reach, has an entry, on a host Hagane fetches from. (The
// schema calls a workflow's list its transitive closure, but gh
// actions-lock lists the direct pins, and the rest are reached through
// dependencies' uses:, so that's how they're followed.)
func (lp *lockPlan) checkPins() []LockProblem {
	var out []LockProblem
	bad := func(kind, detail string) {
		out = append(out, LockProblem{Kind: kind, Lockfile: lp.lock.Path, Workflow: lp.workflow, Detail: detail})
	}
	seen := map[string]bool{}
	var visit func(key, from string)
	visit = func(key, from string) {
		if seen[key] {
			return
		}
		seen[key] = true
		dep, ok := lp.file.Dependencies[key]
		switch {
		case !ok && from == "":
			bad(LockIncomplete, fmt.Sprintf("%s lists %s for %s but has no entry for it: restore the lockfile, then run gh actions-lock --relock",
				lp.lock.Path, key, lp.workflow))
			return
		case !ok:
			bad(LockIncomplete, fmt.Sprintf("%s pins %s, which uses %s, and has no entry for %s: restore the lockfile, then run gh actions-lock --relock",
				lp.lock.Path, from, key, key))
			return
		}
		if dep.Hostname != "" && dep.Hostname != "github.com" {
			bad(LockHost, fmt.Sprintf("%s pins %s on %s, and Hagane fetches actions from github.com or its mirror: lock it against github.com",
				lp.lock.Path, key, dep.Hostname))
		}
		for _, u := range dep.Uses {
			visit(u, key)
		}
	}
	for _, key := range lp.pins {
		visit(key, "")
	}
	return out
}

// pinJob pins one job's payload: the steps' uses: rewritten to the locked
// commits, and the names its steps had before (the run page names a step
// by the uses: its author wrote).
func (lp *lockPlan) pinJob(key string, payload []byte) ([]byte, []string, []LockProblem, error) {
	names := StepNames(payload)
	swf, err := jobparser.ReadSingle(payload)
	if err != nil {
		return nil, nil, nil, err
	}
	id, job := swf.Job()
	if job == nil {
		return payload, names, nil, nil
	}
	var problems []LockProblem
	changed := false
	for n, st := range job.Steps {
		pinned, p := lp.pin(st.Uses)
		if p != nil {
			p.Job, p.Step, p.Uses = key, n+1, st.Uses
			problems = append(problems, *p)
			continue
		}
		if pinned != st.Uses {
			st.Uses, changed = pinned, true
		}
	}
	if len(problems) > 0 || !changed {
		return payload, names, problems, nil
	}
	if err := swf.SetJob(id, job); err != nil {
		return nil, nil, nil, err
	}
	out, err := swf.Marshal()
	if err != nil {
		return nil, nil, nil, err
	}
	return out, names, nil, nil
}

// pin is uses: at its locked commit, or why it can't be. What the lockfile
// doesn't cover is left as it is: no uses: (a run: step), a docker://
// image, a local ./ action (whatever the workspace holds; the actions it
// uses are the runner's to fetch), and GitHub's $/ form, which the runners
// Hagane takes don't know.
func (lp *lockPlan) pin(uses string) (string, *LockProblem) {
	u := strings.TrimSpace(uses)
	switch {
	case u == "", strings.HasPrefix(u, "docker://"), strings.HasPrefix(u, "./"), strings.HasPrefix(u, "$/"):
		return uses, nil
	case strings.Contains(u, "${{"):
		return "", &LockProblem{Kind: LockUnpinnable, Lockfile: lp.lock.Path, Workflow: lp.workflow,
			Detail: "uses: is an expression, so the lockfile can't pin it: name the action and its version"}
	}
	ref := lockfile.ParseActionRef(u)
	if ref == nil {
		return "", &LockProblem{Kind: LockUnpinnable, Lockfile: lp.lock.Path, Workflow: lp.workflow,
			Detail: fmt.Sprintf("uses: %s isn't an OWNER/REPO@REF action, which is all the lockfile pins: name it that way, from the actions host", u)}
	}
	key := lockfile.IndexKey(ref.Owner, ref.Repo, ref.Ref)
	dep, ok := lp.file.Dependencies[key]
	if !ok || !slices.Contains(lp.pins, key) {
		return "", &LockProblem{Kind: LockNotPinned, Lockfile: lp.lock.Path, Workflow: lp.workflow,
			Detail: fmt.Sprintf("lockfile missing pin for %s: %s doesn't pin it for %s; run gh actions-lock and commit the workflow and the lockfile together",
				key, lp.lock.Path, lp.workflow)}
	}
	_, hex, _ := strings.Cut(dep.Commit, "-")
	return ref.FullName() + "@" + strings.ToLower(hex), nil
}

// CheckLockfile is what's wrong between wfs, a workflow directory's
// workflows at a commit, and the lockfile among them, as the run path
// would find it, for a check that runs before a run does (a linter, or a
// pull request's check). Warnings stop nothing.
func CheckLockfile(wfs []Workflow, rs []LockRule) []LockProblem {
	var out []LockProblem
	seen := map[string]bool{}
	var lock *Lockfile
	for _, wf := range wfs {
		key := cmp.Or(wf.LockKey, wf.Path)
		seen[key] = true
		if wf.Lock != nil {
			lock = wf.Lock
		}
		lp, evaluated, err := openLock(wf.Lock, key, rs)
		out = append(out, evaluated...)
		if err != nil {
			out = append(out, LockProblems(err)...)
			continue
		}
		if lp == nil {
			continue
		}
		jobs, err := jobsOf(wf.Content, nil, "standard", "trusted", Grants{}, nil)
		if err != nil {
			continue // the workflow's own mistake, which its run shows
		}
		out = append(out, LockProblems(lp.pinJobs(jobs))...)
	}
	if lock != nil {
		if f, bad := readLock(lock, ""); bad == nil {
			for _, w := range slices.Sorted(maps.Keys(f.Workflows)) {
				if !seen[w] {
					out = append(out, LockProblem{Kind: LockStaleWorkflow, Lockfile: lock.Path, Workflow: w, Warning: true,
						Detail: fmt.Sprintf("%s has %s, which isn't there: run gh actions-lock to prune it", lock.Path, w)})
				}
			}
		}
	}
	return dedupe(out)
}

// dedupe drops repeats: an unreadable lockfile is every workflow's.
func dedupe(ps []LockProblem) []LockProblem {
	out := ps[:0:0]
	seen := map[string]bool{}
	for _, p := range ps {
		k := p.Kind + "\x00" + p.Workflow + "\x00" + p.Error()
		if p.Kind == LockUnreadable {
			k = p.Kind + "\x00" + p.Lockfile
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}
