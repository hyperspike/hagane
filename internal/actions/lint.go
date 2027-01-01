package actions

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gitea.com/gitea/runner/act/model"
	"github.com/rhysd/actionlint"
	"github.com/robfig/cron/v3"
	"go.yaml.in/yaml/v4"

	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/actions/workflowpattern"
)

// Linting a workflow before it's pushed (docs/design/daily-use.md §5):
// what Hagane would refuse or ignore in it, at a line and column, read
// with the same parser and checks a run is planned with.

// Severities: an error fails the run (or GitHub refuses it), a warning
// is what probably isn't meant (an event Hagane never fires, a value only
// a trusted run would get).
const (
	LintError   = "error"
	LintWarning = "warning"
)

// Problem is one thing wrong with a workflow. Line and Column are 1-based;
// both are 0 for the whole file.
type Problem struct {
	Line, Column int
	Severity     string
	// Rule names the kind of check: syntax, key, on, needs, expression and
	// so on (docs/guides/actions-lint.md lists them).
	Rule    string
	Message string
}

// LintOptions are what the linter knows of the repo it's for.
type LintOptions struct {
	// Dir is the workflow directory Hagane reads at the ref linted
	// against, "" when the repo has none yet.
	Dir string
	// Called reads the workflow a call's uses: names. A *CallError is a
	// problem with the call; any other error leaves the call unchecked.
	// Nil follows no calls.
	Called func(uses string) ([]byte, error)
}

// MaxLintCalls is how many calls one lint follows.
const MaxLintCalls = 20

// Lint checks the workflow content at file.
func Lint(file string, content []byte, o LintOptions) []Problem {
	l := &linter{src: content, lines: strings.Split(string(content), "\n"), o: o}
	l.run(file)
	slices.SortStableFunc(l.out, func(a, b Problem) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return a.Column - b.Column
	})
	// An alias's copy of its anchor's nodes repeats their problems.
	seen := map[Problem]bool{}
	return slices.DeleteFunc(l.out, func(p Problem) bool {
		dup := seen[p]
		seen[p] = true
		return dup
	})
}

type linter struct {
	src   []byte
	lines []string
	o     LintOptions
	out   []Problem
	calls int
	read  map[string]lintCall // calls read, by uses:

	rootNode *yaml.Node
	jobsMap  *yaml.Node            // jobs:, when it's a mapping
	events   map[string]*yaml.Node // on:'s events, by name, at their keys
	jobs     map[string]*yaml.Node // jobs, by id, at their keys
}

func (l *linter) add(n *yaml.Node, severity, rule, format string, a ...any) {
	p := Problem{Severity: severity, Rule: rule, Message: fmt.Sprintf(format, a...)}
	if n != nil {
		p.Line, p.Column = n.Line, n.Column
	}
	l.out = append(l.out, p)
}

func (l *linter) errorf(n *yaml.Node, rule, format string, a ...any) {
	l.add(n, LintError, rule, format, a...)
}

func (l *linter) warnf(n *yaml.Node, rule, format string, a ...any) {
	l.add(n, LintWarning, rule, format, a...)
}

func (l *linter) errors() int {
	n := 0
	for _, p := range l.out {
		if p.Severity == LintError {
			n++
		}
	}
	return n
}

func (l *linter) run(file string) {
	if len(l.src) > MaxWorkflowSize {
		l.errorf(nil, "size", "the file is over %d KiB, so Hagane doesn't read it", MaxWorkflowSize>>10)
		return
	}
	l.checkPath(file)
	var raw yaml.Node
	if err := yaml.Unmarshal(l.src, &raw); err != nil {
		l.syntax(err)
		return
	}
	if raw.Kind == 0 || len(raw.Content) == 0 {
		l.errorf(nil, "syntax", "the file is empty")
		return
	}
	if l.mergeKeys(&raw); l.errors() > 0 {
		return
	}
	// Aliases expanded as the parser expands them, within its budget: an
	// alias's nodes are its anchor's, at the anchor's place.
	doc, err := jobparser.ResolveAliases(l.src)
	if err != nil {
		l.errorf(nil, "syntax", "expanding the aliases: %v", err)
		return
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		l.errorf(root, "syntax", "a workflow is a mapping, with on: and jobs:")
		return
	}
	l.root(root)
	l.plan()
}

// checkPath warns of a file Hagane won't read as a workflow.
func (l *linter) checkPath(file string) {
	if file == "" {
		return
	}
	dir := path.Dir(file)
	i := slices.Index(WorkflowDirs, dir)
	switch {
	case i < 0:
		l.warnf(nil, "path", "Hagane reads workflows only in %s, so this file isn't one", strings.Join(WorkflowDirs, ", "))
		return
	case !IsWorkflowFile(file):
		l.warnf(nil, "path", "only .yml and .yaml files are workflows")
	}
	j := slices.Index(WorkflowDirs, l.o.Dir)
	switch {
	case j < 0 || j == i:
	case j < i:
		l.warnf(nil, "path", "Hagane reads only the first workflow directory a commit has, and this one has %s: files in %s don't run", l.o.Dir, dir)
	default:
		l.warnf(nil, "path", "Hagane reads only the first workflow directory a commit has: adding %s means the workflows in %s stop running", dir, l.o.Dir)
	}
}

// syntax reports a YAML error at its mark.
func (l *linter) syntax(err error) {
	var le *yaml.LoadError
	var les *yaml.LoadErrors
	switch {
	case errors.As(err, &le):
		l.out = append(l.out, Problem{Line: le.Mark.Line, Column: le.Mark.Column, Severity: LintError, Rule: "syntax", Message: le.Message})
	case errors.As(err, &les) && len(les.Errors) > 0:
		for _, e := range les.Errors {
			l.out = append(l.out, Problem{Line: e.Mark.Line, Column: e.Mark.Column, Severity: LintError, Rule: "syntax", Message: e.Message})
		}
	default:
		l.errorf(nil, "syntax", "%v", err)
	}
}

// mergeKeys reports <<: *anchor, which the parser refuses, as GitHub
// does. It doesn't follow aliases.
func (l *linter) mergeKeys(n *yaml.Node) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Tag == "!!merge" {
				l.errorf(n.Content[i], "syntax", "merge keys (<<) aren't supported: alias the whole value instead")
			}
		}
	}
	if n.Kind != yaml.AliasNode {
		for _, c := range n.Content {
			l.mergeKeys(c)
		}
	}
}

// deref follows an alias to its anchor's node.
func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// entry is a mapping's key and value.
type entry struct{ k, v *yaml.Node }

// mapping is n's entries, by key, reporting duplicate keys and any not
// in allowed (nil: any key). what names n in messages.
func (l *linter) mapping(n *yaml.Node, what string, allowed []string) map[string]entry {
	out := map[string]entry{}
	if n = deref(n); n == nil || n.Kind != yaml.MappingNode {
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], deref(n.Content[i+1])
		if _, ok := out[k.Value]; ok {
			l.errorf(k, "key", "%s has %s twice", what, k.Value)
			continue
		}
		if allowed != nil && !slices.Contains(allowed, k.Value) {
			l.errorf(k, "key", "%s has no key %s%s", what, k.Value, suggest(k.Value, allowed))
			continue
		}
		out[k.Value] = entry{k, v}
	}
	return out
}

// want reports n when it isn't of kind, and says whether it is. A
// ${{ }} scalar is let through: it's evaluated later.
func (l *linter) want(n *yaml.Node, what string, kinds ...yaml.Kind) bool {
	if n == nil || slices.Contains(kinds, n.Kind) || n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "${{") {
		return true
	}
	names := map[yaml.Kind]string{yaml.ScalarNode: "a value", yaml.SequenceNode: "a list", yaml.MappingNode: "a mapping"}
	var ws []string
	for _, k := range kinds {
		ws = append(ws, names[k])
	}
	l.errorf(n, "type", "%s should be %s", what, strings.Join(ws, " or "))
	return false
}

var (
	rootKeys = []string{"name", "run-name", "on", "permissions", "env", "defaults", "concurrency", "jobs"}
	jobKeys  = []string{"name", "needs", "runs-on", "permissions", "environment", "concurrency", "outputs", "env", "defaults", "if",
		"steps", "timeout-minutes", "strategy", "continue-on-error", "container", "services"}
	callKeys  = []string{"name", "uses", "with", "secrets", "needs", "if", "permissions", "strategy", "concurrency"}
	stepKeys  = []string{"id", "if", "name", "uses", "run", "shell", "with", "env", "continue-on-error", "timeout-minutes", "working-directory"}
	jobIDExpr = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

func (l *linter) root(root *yaml.Node) {
	l.rootNode = root
	top := l.mapping(root, "the workflow", rootKeys)
	on, ok := top["on"]
	if !ok {
		l.errorf(root, "on", "the workflow has no on:, so nothing runs it")
	} else {
		l.on(on.k, on.v)
	}
	if e, ok := top["permissions"]; ok {
		l.permissions(e.v)
	}
	if e, ok := top["concurrency"]; ok {
		l.concurrency(e.v)
	}
	if e, ok := top["defaults"]; ok {
		l.defaults(e.v)
	}
	if e, ok := top["env"]; ok {
		l.want(e.v, "env", yaml.MappingNode)
	}
	jobs, ok := top["jobs"]
	if !ok {
		l.errorf(root, "job", "the workflow has no jobs:")
	} else if l.want(jobs.v, "jobs", yaml.MappingNode) && jobs.v.Kind == yaml.MappingNode {
		l.jobsMap = jobs.v
		l.jobsSection(jobs.v)
	}
	l.exprs(root, scope{})
	l.trust()
}

// --- on: -------------------------------------------------------------------

// fired are the events Hagane starts runs for, with the filters each
// takes (detect.go's matches).
var fired = map[string][]string{
	"push":                {"branches", "branches-ignore", "tags", "tags-ignore", "paths", "paths-ignore"},
	"pull_request":        {"types", "branches", "branches-ignore", "paths", "paths-ignore"},
	"pull_request_target": {"types", "branches", "branches-ignore", "paths", "paths-ignore"},
	"merge_group":         {"types", "branches", "branches-ignore"},
	"release":             {"types"},
	"issues":              {"types"},
	"issue_comment":       {"types"},
	"repository_dispatch": {"types"},
	"workflow_run":        {"types", "workflows", "branches", "branches-ignore"},
	"workflow_dispatch":   {"inputs"},
	"workflow_call":       {"inputs", "outputs", "secrets"},
	"schedule":            nil,
	"agent_task":          {"agents"},
	"create":              {},
	"delete":              {},
	"fork":                {},
	"label":               {"types"},
	"check_run":           {"types"},
	"check_suite":         {"types"},
}

// unfired are GitHub's events Hagane has none of.
var unfired = []string{"branch_protection_rule", "deployment",
	"deployment_status", "discussion", "discussion_comment", "gollum", "milestone", "page_build",
	"project", "project_card", "project_column", "public", "pull_request_review", "pull_request_review_comment",
	"registry_package", "status", "watch"}

// eventTypes are the types: each event has on GitHub; noTypes are those
// Hagane has no event for.
var (
	eventTypes = map[string][]string{
		"pull_request": {"assigned", "unassigned", "labeled", "unlabeled", "opened", "edited", "closed", "reopened", "synchronize",
			"converted_to_draft", "ready_for_review", "locked", "unlocked", "review_requested", "review_request_removed",
			"auto_merge_enabled", "auto_merge_disabled", "milestoned", "demilestoned", "enqueued", "dequeued"},
		"issues": {"opened", "edited", "deleted", "transferred", "pinned", "unpinned", "closed", "reopened", "assigned",
			"unassigned", "labeled", "unlabeled", "locked", "unlocked", "milestoned", "demilestoned", "typed", "untyped"},
		"issue_comment": {"created", "edited", "deleted"},
		"release":       {"published", "unpublished", "created", "edited", "deleted", "prereleased", "released"},
		"merge_group":   {"checks_requested"},
		"workflow_run":  {"completed", "requested", "in_progress"},
		"label":         {"created", "edited", "deleted"},
		"check_run":     {"created", "completed", "rerequested", "requested_action"},
		"check_suite":   {"completed", "requested", "rerequested"},
	}
	noTypes = map[string][]string{"issues": {"transferred", "pinned", "unpinned"},
		"check_run": {"requested_action"}, "check_suite": {"requested", "rerequested"},
		// Hagane fires opened, synchronize, reopened, labeled, unlabeled,
		// edited, ready_for_review and converted_to_draft (server/actions.go).
		"pull_request": {"assigned", "unassigned", "closed", "locked", "unlocked", "review_requested", "review_request_removed",
			"auto_merge_enabled", "auto_merge_disabled", "milestoned", "demilestoned", "enqueued", "dequeued"}}
)

func init() {
	eventTypes["pull_request_target"] = eventTypes["pull_request"]
	noTypes["pull_request_target"] = noTypes["pull_request"]
}

func (l *linter) on(key, n *yaml.Node) {
	l.events = map[string]*yaml.Node{}
	event := func(name *yaml.Node) bool {
		_, ok := fired[name.Value]
		switch {
		case ok:
			if _, ok := l.events[name.Value]; ok {
				l.errorf(name, "on", "on: has %s twice", name.Value)
				return false
			}
			l.events[name.Value] = name
			return true
		case slices.Contains(unfired, name.Value):
			l.warnf(name, "on", "Hagane never starts a run for %s, so this workflow doesn't run on it", name.Value)
		default:
			l.errorf(name, "on", "%s isn't an event%s", name.Value, suggest(name.Value, slices.Collect(maps.Keys(fired))))
		}
		return false
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if event(n) && n.Value == "schedule" {
			l.errorf(n, "on", "schedule needs its crons: on: {schedule: [{cron: '...'}]}")
		}
	case yaml.SequenceNode:
		for _, e := range n.Content {
			if e = deref(e); l.want(e, "an event", yaml.ScalarNode) && event(e) && e.Value == "schedule" {
				l.errorf(e, "on", "schedule needs its crons: on: {schedule: [{cron: '...'}]}")
			}
		}
	case yaml.MappingNode:
		for name, e := range l.mapping(n, "on:", nil) {
			if event(e.k) {
				l.eventFilters(name, e.k, e.v)
			}
		}
	default:
		l.want(n, "on:", yaml.ScalarNode, yaml.SequenceNode, yaml.MappingNode)
	}
	if len(l.events) == 0 && l.errors() == 0 {
		l.warnf(key, "on", "none of on:'s events is one Hagane starts runs for, so this workflow never runs")
	}
}

func (l *linter) eventFilters(name string, key, n *yaml.Node) {
	if name == "schedule" {
		if !l.want(n, "schedule", yaml.SequenceNode) || n.Kind != yaml.SequenceNode {
			return
		}
		for _, c := range n.Content {
			m := l.mapping(c, "a schedule", []string{"cron"})
			e, ok := m["cron"]
			switch {
			case !ok:
				l.errorf(c, "cron", "a schedule is {cron: '...'}")
			case len(e.v.Value) > 255:
				l.errorf(e.v, "cron", "the cron is longer than 255 characters")
			default:
				if _, err := cron.ParseStandard(strings.TrimSpace(e.v.Value)); err != nil {
					l.errorf(e.v, "cron", "%q isn't a cron Hagane reads: %v", e.v.Value, err)
				}
			}
		}
		return
	}
	if n.Kind == yaml.ScalarNode && n.Value == "" || n.Tag == "!!null" {
		if name == "workflow_run" {
			l.warnf(key, "filter", "workflow_run needs workflows:, the runs it follows; without it this never runs")
		}
		return
	}
	if !l.want(n, name, yaml.MappingNode) {
		return
	}
	fs := l.mapping(n, name, fired[name])
	for _, kind := range []string{"branches", "tags", "paths"} {
		if a, ok := fs[kind]; ok {
			if _, ok := fs[kind+"-ignore"]; ok {
				l.errorf(a.k, "filter", "%s and %s-ignore can't both be given for one event", kind, kind)
			}
		}
	}
	for k, e := range fs {
		switch k {
		case "inputs", "outputs", "secrets":
			continue
		}
		vals := l.strings(e.v, k)
		switch {
		case strings.HasPrefix(k, "branches"), strings.HasPrefix(k, "tags"), strings.HasPrefix(k, "paths"):
			for _, v := range vals {
				if _, err := workflowpattern.CompilePatterns(v.Value); err != nil {
					l.errorf(v, "filter", "%q isn't a pattern: %v", v.Value, err)
				}
			}
		case k == "types" && eventTypes[name] != nil:
			for _, v := range vals {
				switch {
				case slices.Contains(noTypes[name], v.Value):
					l.warnf(v, "filter", "Hagane has no %s event of type %s", name, v.Value)
				case !slices.Contains(eventTypes[name], v.Value):
					l.errorf(v, "filter", "%s has no type %s%s", name, v.Value, suggest(v.Value, eventTypes[name]))
				}
			}
		}
	}
	if _, ok := fs["workflows"]; name == "workflow_run" && !ok {
		l.warnf(key, "filter", "workflow_run needs workflows:, the runs it follows; without it this never runs")
	}
	switch name {
	case "workflow_dispatch":
		if e, ok := fs["inputs"]; ok {
			l.dispatchInputs(e.v)
		}
	case "workflow_call":
		l.callSpec(fs)
	}
}

// strings is a filter's values: one, or a list.
func (l *linter) strings(n *yaml.Node, what string) []*yaml.Node {
	switch n.Kind {
	case yaml.ScalarNode:
		return []*yaml.Node{n}
	case yaml.SequenceNode:
		var out []*yaml.Node
		for _, v := range n.Content {
			if v = deref(v); l.want(v, what, yaml.ScalarNode) {
				out = append(out, v)
			}
		}
		return out
	}
	l.want(n, what, yaml.ScalarNode, yaml.SequenceNode)
	return nil
}

func (l *linter) dispatchInputs(n *yaml.Node) {
	if !l.want(n, "inputs", yaml.MappingNode) {
		return
	}
	ins := l.mapping(n, "inputs", nil)
	if len(ins) > MaxDispatchInputs {
		l.errorf(n, "on", "workflow_dispatch takes at most %d inputs", MaxDispatchInputs)
	}
	for name, e := range ins {
		m := l.mapping(e.v, "input "+name, []string{"description", "required", "default", "type", "options"})
		t, ok := m["type"]
		typ := "string"
		if ok {
			typ = t.v.Value
			if !slices.Contains([]string{"string", "boolean", "number", "choice", "environment"}, typ) {
				l.errorf(t.v, "on", "input %s's type %q isn't string, boolean, number, choice or environment", name, typ)
			}
		}
		opts, hasOpts := m["options"]
		switch {
		case typ == "choice" && !hasOpts:
			l.errorf(e.k, "on", "input %s is a choice, so it needs options:", name)
		case typ != "choice" && hasOpts:
			l.warnf(opts.k, "on", "options: is only for a choice input")
		}
		if d, ok := m["default"]; ok && typ == "choice" && hasOpts {
			var vs []string
			_ = opts.v.Decode(&vs)
			if !slices.Contains(vs, d.v.Value) {
				l.errorf(d.v, "on", "input %s's default %q isn't one of its options", name, d.v.Value)
			}
		}
	}
}

func (l *linter) callSpec(fs map[string]entry) {
	if e, ok := fs["inputs"]; ok && l.want(e.v, "inputs", yaml.MappingNode) {
		for name, in := range l.mapping(e.v, "inputs", nil) {
			m := l.mapping(in.v, "input "+name, []string{"description", "required", "default", "type"})
			t, ok := m["type"]
			switch {
			case !ok:
				l.errorf(in.k, "on", "workflow_call input %s needs a type: string, boolean or number", name)
			case !slices.Contains([]string{"string", "boolean", "number"}, t.v.Value):
				l.errorf(t.v, "on", "workflow_call input %s's type %q isn't string, boolean or number", name, t.v.Value)
			}
		}
	}
	if e, ok := fs["secrets"]; ok && l.want(e.v, "secrets", yaml.MappingNode) {
		for name, s := range l.mapping(e.v, "secrets", nil) {
			l.mapping(s.v, "secret "+name, []string{"description", "required"})
		}
	}
	if e, ok := fs["outputs"]; ok && l.want(e.v, "outputs", yaml.MappingNode) {
		for name, o := range l.mapping(e.v, "outputs", nil) {
			if _, ok := l.mapping(o.v, "output "+name, []string{"description", "value"})["value"]; !ok {
				l.errorf(o.k, "on", "output %s needs a value:", name)
			}
		}
	}
}

// --- jobs ------------------------------------------------------------------

func (l *linter) jobsSection(n *yaml.Node) {
	l.jobs = map[string]*yaml.Node{}
	jobs := l.mapping(n, "jobs", nil)
	if len(jobs) == 0 {
		l.errorf(n, "job", "the workflow has no jobs")
		return
	}
	for id, e := range jobs {
		if !jobIDExpr.MatchString(id) {
			l.errorf(e.k, "job", "%q isn't a job id: letters, digits, - and _, starting with a letter or _", id)
		}
		l.jobs[id] = e.k
	}
	needs := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		needs[id] = l.job(id, jobs[id].k, jobs[id].v)
	}
	l.cycles(needs)
}

func (l *linter) job(id string, key, n *yaml.Node) []string {
	what := "job " + id
	if !l.want(n, what, yaml.MappingNode) {
		return nil
	}
	allowed := jobKeys
	call := valueOf(n, "uses") != nil
	if call {
		allowed = callKeys
	}
	m := l.mapping(n, what, nil)
	for k, e := range m {
		if !slices.Contains(allowed, k) {
			switch {
			case call && slices.Contains(jobKeys, k):
				l.errorf(e.k, "key", "%s calls a workflow, so it has no %s: the called workflow's jobs do", what, k)
			default:
				l.errorf(e.k, "key", "%s has no key %s%s", what, k, suggest(k, allowed))
			}
		}
	}
	var needs []string
	if e, ok := m["needs"]; ok {
		for _, v := range l.strings(e.v, "needs") {
			switch _, ok := l.jobs[v.Value]; {
			case v.Value == id:
				l.errorf(v, "needs", "%s needs itself", what)
			case !ok:
				l.errorf(v, "needs", "%s needs %s, which isn't a job%s", what, v.Value, suggest(v.Value, slices.Collect(maps.Keys(l.jobs))))
			default:
				needs = append(needs, v.Value)
			}
		}
	}
	if e, ok := m["permissions"]; ok {
		l.permissions(e.v)
	}
	if e, ok := m["concurrency"]; ok {
		l.concurrency(e.v)
	}
	if e, ok := m["strategy"]; ok {
		l.strategy(what, e.v)
	}
	if call {
		l.call(m)
		return needs
	}
	if _, ok := m["runs-on"]; !ok {
		l.errorf(key, "job", "%s has no runs-on:, so no runner takes it", what)
	}
	if e, ok := m["environment"]; ok {
		l.environment(e.v)
	}
	if e, ok := m["timeout-minutes"]; ok && e.v.Kind == yaml.ScalarNode && !strings.Contains(e.v.Value, "${{") {
		if t, err := strconv.ParseFloat(e.v.Value, 64); err != nil {
			l.errorf(e.v, "job", "timeout-minutes is a number of minutes")
		} else if t < 1 || t > MaxTimeout {
			l.warnf(e.v, "job", "Hagane gives a job between 1 and %d minutes; this one gets %d", MaxTimeout, MaxTimeout)
		}
	}
	if e, ok := m["defaults"]; ok {
		l.defaults(e.v)
	}
	if e, ok := m["container"]; ok {
		l.container("container", e.v)
	}
	if e, ok := m["services"]; ok && l.want(e.v, "services", yaml.MappingNode) {
		for name, s := range l.mapping(e.v, "services", nil) {
			l.container("service "+name, s.v)
		}
	}
	if e, ok := m["outputs"]; ok {
		l.want(e.v, "outputs", yaml.MappingNode)
	}
	steps, ok := m["steps"]
	switch {
	case !ok:
		l.errorf(key, "job", "%s has no steps:", what)
	case l.want(steps.v, "steps", yaml.SequenceNode) && steps.v.Kind == yaml.SequenceNode:
		if len(steps.v.Content) == 0 {
			l.errorf(steps.k, "job", "%s has no steps", what)
		}
		ids := map[string]bool{}
		for _, s := range steps.v.Content {
			l.step(what, deref(s), ids)
		}
	}
	return needs
}

// cycles reports jobs that need each other.
func (l *linter) cycles(needs map[string][]string) {
	state := map[string]int{}
	var visit func(id string, path []string) bool
	visit = func(id string, path []string) bool {
		switch state[id] {
		case 1:
			l.errorf(l.jobs[id], "needs", "jobs need each other: %s", strings.Join(append(path, id), " → "))
			return true
		case 2:
			return false
		}
		state[id] = 1
		for _, n := range needs[id] {
			if visit(n, append(path, id)) {
				state[id] = 2
				return true
			}
		}
		state[id] = 2
		return false
	}
	for _, id := range slices.Sorted(maps.Keys(needs)) {
		visit(id, nil)
	}
}

func (l *linter) permissions(n *yaml.Node) {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value != "read-all" && n.Value != "write-all" && n.Value != "" && n.Tag != "!!null" {
			l.errorf(n, "permissions", "permissions: %q isn't read-all or write-all", n.Value)
		}
	case yaml.MappingNode:
		known := append(PermissionKeys(), slices.Collect(maps.Keys(grantsNothing))...)
		for k, e := range l.mapping(n, "permissions", nil) {
			if !slices.Contains(known, k) {
				l.errorf(e.k, "permissions", "%q isn't a permission%s", k, suggest(k, known))
			}
			if v := e.v.Value; v != "read" && v != "write" && v != "none" {
				l.errorf(e.v, "permissions", "%s: %q isn't read, write or none", k, v)
			}
			if k == "id-token" && e.v.Value == "read" {
				l.warnf(e.v, "permissions", "id-token is write or none: read grants nothing")
			}
		}
	default:
		l.want(n, "permissions", yaml.ScalarNode, yaml.MappingNode)
	}
}

func (l *linter) concurrency(n *yaml.Node) {
	switch n.Kind {
	case yaml.ScalarNode:
		if len(n.Value) > MaxGroup {
			l.errorf(n, "job", "the concurrency group is longer than %d bytes", MaxGroup)
		}
	case yaml.MappingNode:
		m := l.mapping(n, "concurrency", []string{"group", "cancel-in-progress"})
		if g, ok := m["group"]; !ok {
			l.errorf(n, "job", "concurrency needs a group:")
		} else if len(g.v.Value) > MaxGroup {
			l.errorf(g.v, "job", "the concurrency group is longer than %d bytes", MaxGroup)
		}
	default:
		l.want(n, "concurrency", yaml.ScalarNode, yaml.MappingNode)
	}
}

func (l *linter) defaults(n *yaml.Node) {
	if r, ok := l.mapping(n, "defaults", []string{"run"})["run"]; ok {
		l.mapping(r.v, "defaults.run", []string{"shell", "working-directory"})
	}
}

func (l *linter) container(what string, n *yaml.Node) {
	if n.Kind == yaml.MappingNode {
		m := l.mapping(n, what, []string{"image", "credentials", "env", "ports", "volumes", "options"})
		if _, ok := m["image"]; !ok {
			l.errorf(n, "job", "%s needs an image:", what)
		}
		if c, ok := m["credentials"]; ok {
			l.mapping(c.v, what+"'s credentials", []string{"username", "password"})
		}
		return
	}
	l.want(n, what, yaml.ScalarNode, yaml.MappingNode)
}

func (l *linter) environment(n *yaml.Node) {
	name := n
	if n.Kind == yaml.MappingNode {
		m := l.mapping(n, "environment", []string{"name", "url"})
		e, ok := m["name"]
		if !ok {
			l.errorf(n, "environment", "environment needs a name:")
			return
		}
		name = e.v
	} else if !l.want(n, "environment", yaml.ScalarNode, yaml.MappingNode) {
		return
	}
	if !strings.Contains(name.Value, "${{") {
		if err := checkEnvironment(name.Value); err != nil {
			l.errorf(name, "environment", "%v", err)
		}
	}
}

func (l *linter) strategy(what string, n *yaml.Node) {
	m := l.mapping(n, what+"'s strategy", []string{"matrix", "fail-fast", "max-parallel"})
	mx, ok := m["matrix"]
	if !ok || mx.v.Kind != yaml.MappingNode {
		if ok {
			l.want(mx.v, "matrix", yaml.MappingNode)
		}
		return
	}
	for k, e := range l.mapping(mx.v, "the matrix", nil) {
		switch k {
		case "include", "exclude":
			if !l.want(e.v, k, yaml.SequenceNode) || e.v.Kind != yaml.SequenceNode {
				continue
			}
			for _, x := range e.v.Content {
				l.want(deref(x), "matrix "+k+"'s entries", yaml.MappingNode)
			}
		default:
			if l.want(e.v, "matrix "+k, yaml.SequenceNode) && e.v.Kind == yaml.SequenceNode && len(e.v.Content) == 0 {
				l.warnf(e.k, "job", "matrix %s is empty, so %s has no jobs", k, what)
			}
		}
	}
}

// usesStep is an action's uses: a docker:// image, a ./ path, or
// OWNER/REPO[/PATH]@REF.
var usesStep = regexp.MustCompile(`^(docker://.+|\./.*|[^/@\s]+/[^/@\s]+(/[^@\s]*)?@[^@\s]+)$`)

func (l *linter) step(job string, n *yaml.Node, ids map[string]bool) {
	if !l.want(n, "a step", yaml.MappingNode) {
		return
	}
	m := l.mapping(n, "a step of "+job, stepKeys)
	uses, isUses := m["uses"]
	_, isRun := m["run"]
	switch {
	case isUses && isRun:
		l.errorf(n, "step", "a step has uses: or run:, not both")
	case !isUses && !isRun:
		l.errorf(n, "step", "a step needs uses: or run:")
	case isUses:
		if !usesStep.MatchString(strings.TrimSpace(uses.v.Value)) && !strings.Contains(uses.v.Value, "${{") {
			l.errorf(uses.v, "uses", "%q isn't an action: OWNER/REPO@REF, OWNER/REPO/PATH@REF, ./PATH or docker://IMAGE", uses.v.Value)
		}
		for _, k := range []string{"shell", "working-directory"} {
			if e, ok := m[k]; ok {
				l.errorf(e.k, "step", "%s: is for run: steps", k)
			}
		}
	case isRun:
		if e, ok := m["with"]; ok {
			l.errorf(e.k, "step", "with: is for uses: steps")
		}
	}
	if e, ok := m["with"]; ok && l.want(e.v, "with", yaml.MappingNode) {
		for k, w := range l.mapping(e.v, "with", nil) {
			l.want(w.v, "with "+k, yaml.ScalarNode)
		}
	}
	if e, ok := m["id"]; ok {
		switch {
		case !jobIDExpr.MatchString(e.v.Value) && !strings.Contains(e.v.Value, "${{"):
			l.errorf(e.v, "step", "%q isn't a step id: letters, digits, - and _, starting with a letter or _", e.v.Value)
		case ids[e.v.Value]:
			l.errorf(e.v, "step", "%s has two steps with id %s", job, e.v.Value)
		}
		ids[e.v.Value] = true
	}
}

// --- calls -----------------------------------------------------------------

// lintCall is what LintOptions.Called gave for a uses:.
type lintCall struct {
	body []byte
	err  error
}

func (l *linter) call(m map[string]entry) {
	uses := m["uses"].v
	if _, err := ParseUses(strings.TrimSpace(uses.Value)); err != nil {
		l.errorf(uses, "call", "%v", err)
		return
	}
	secrets, hasSecrets := m["secrets"]
	var inherit bool
	var mapping map[string]string
	if hasSecrets {
		var err error
		if inherit, mapping, err = jobparser.ParseCallerSecrets(*secrets.v); err != nil {
			l.errorf(secrets.v, "call", "secrets: %v", err)
			return
		}
	}
	if l.o.Called == nil {
		return
	}
	key := strings.TrimSpace(uses.Value)
	r, ok := l.read[key]
	if !ok {
		if l.calls++; l.calls > MaxLintCalls {
			if l.calls == MaxLintCalls+1 {
				l.warnf(uses, "call", "only the first %d workflows called are checked", MaxLintCalls)
			}
			return
		}
		r.body, r.err = l.o.Called(key)
		if l.read == nil {
			l.read = map[string]lintCall{}
		}
		l.read[key] = r
	}
	body, err := r.body, r.err
	var ce *CallError
	switch {
	case errors.As(err, &ce):
		l.errorf(uses, "call", "%v", ce)
		return
	case err != nil:
		return
	}
	spec, err := jobparser.ParseWorkflowCallSpec(body)
	if err != nil {
		l.errorf(uses, "call", "%s: %v", uses.Value, err)
		return
	}
	given := map[string]entry{}
	if w, ok := m["with"]; ok && l.want(w.v, "with", yaml.MappingNode) {
		given = l.mapping(w.v, "with", nil)
	}
	names := slices.Sorted(maps.Keys(spec.Inputs))
	for k, e := range given {
		in, ok := spec.Inputs[k]
		if !ok {
			l.errorf(e.k, "call", "%s has no input %s%s", uses.Value, k, suggest(k, names))
			continue
		}
		if e.v.Kind != yaml.ScalarNode || strings.Contains(e.v.Value, "${{") {
			continue
		}
		switch in.Type {
		case jobparser.InputTypeBoolean:
			if e.v.Tag != "!!bool" {
				l.errorf(e.v, "call", "input %s is a boolean: true or false, unquoted", k)
			}
		case jobparser.InputTypeNumber:
			if e.v.Tag != "!!int" && e.v.Tag != "!!float" {
				l.errorf(e.v, "call", "input %s is a number, unquoted", k)
			}
		}
	}
	for _, k := range names {
		in := spec.Inputs[k]
		if _, ok := given[k]; !ok && in.Required && in.Default.IsZero() {
			l.errorf(uses, "call", "%s needs input %s", uses.Value, k)
		}
	}
	if inherit {
		return
	}
	declared := map[string]bool{}
	for k := range spec.Secrets {
		declared[strings.ToUpper(k)] = true
	}
	if hasSecrets {
		for k, e := range l.mapping(secrets.v, "secrets", nil) {
			if !declared[strings.ToUpper(k)] {
				l.errorf(e.k, "call", "%s has no secret %s", uses.Value, k)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(spec.Secrets)) {
		if _, ok := mapping[strings.ToUpper(k)]; spec.Secrets[k].Required && !ok {
			l.errorf(uses, "call", "%s needs secret %s (or secrets: inherit)", uses.Value, k)
		}
	}
}

// --- expressions -----------------------------------------------------------

// scope is where an expression is: which job, and what it needs.
type scope struct {
	job   string
	needs []string
	run   bool // a step's run:
	cond  bool // an if:, which is an expression without ${{ }} too
}

var (
	contexts = []string{"github", "gitea", "forgejo", "env", "job", "jobs", "steps", "runner", "secrets", "vars", "strategy",
		"matrix", "needs", "inputs", "infinity", "nan"}
	functions = []string{"contains", "startswith", "endswith", "format", "join", "tojson", "fromjson", "hashfiles",
		"always", "success", "failure", "cancelled"}
	// untrusted are what anyone who can open an issue or a pull request
	// writes, which a run: must take through env:, never inline.
	untrusted = regexp.MustCompile(`^(github|gitea|forgejo)\.(head_ref|event\.(issue\.(title|body)|pull_request\.(title|body|head\.(ref|label)|head\.repo\.default_branch)|comment\.body|review\.body|review_comment\.body|pages\.[^.]+\.page_name|head_commit\.(message|author\.(email|name))|commits\.[^.]+\.(message|author\.(email|name))|workflow_run\.(head_branch|head_commit\.(message|author\.(email|name))|display_title)|discussion\.(title|body)))$`)
)

// exprs checks every expression under n.
func (l *linter) exprs(n *yaml.Node, sc scope) {
	n = deref(n)
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			inner := sc
			inner.cond, inner.run = k.Value == "if", k.Value == "run" && sc.job != ""
			if n == l.jobsMap {
				inner = scope{job: k.Value, needs: l.needsOf(v)}
			}
			l.exprs(v, inner)
		}
	case yaml.SequenceNode:
		for _, v := range n.Content {
			l.exprs(v, sc)
		}
	case yaml.ScalarNode:
		if sc.cond && !strings.Contains(n.Value, "${{") && strings.TrimSpace(n.Value) != "" && n.Tag != "!!bool" {
			l.expr(n, 0, n.Value+"}}", sc)
			return
		}
		for off := 0; ; {
			i := strings.Index(n.Value[off:], "${{")
			if i < 0 {
				return
			}
			start := off + i + 3
			end := l.expr(n, start, n.Value[start:], sc)
			if end < 0 {
				return
			}
			off = start + end
		}
	}
}

func (l *linter) needsOf(job *yaml.Node) []string {
	job = deref(job)
	if job.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(job.Content); i += 2 {
		if job.Content[i].Value == "needs" {
			var out []string
			v := deref(job.Content[i+1])
			if v.Kind == yaml.ScalarNode {
				return []string{v.Value}
			}
			for _, x := range v.Content {
				out = append(out, deref(x).Value)
			}
			return out
		}
	}
	return nil
}

// expr checks the expression src (ending at its }}) at offset off of n's
// value, and says where its }} ends, relative to src; -1 when it doesn't.
func (l *linter) expr(n *yaml.Node, off int, src string, sc scope) int {
	_, end, lerr := actionlint.LexExpression(src)
	if lerr != nil {
		l.exprAt(n, off+lerr.Offset, LintError, "expression", "%s", lerr.Message)
		return -1
	}
	tree, perr := actionlint.NewExprParser().Parse(actionlint.NewExprLexer(src))
	if perr != nil {
		l.exprAt(n, off+perr.Offset, LintError, "expression", "%s", perr.Message)
		return end
	}
	actionlint.VisitExprNode(tree, func(node, parent actionlint.ExprNode, entering bool) {
		if !entering {
			return
		}
		switch x := node.(type) {
		case *actionlint.VariableNode:
			if !slices.Contains(contexts, x.Name) {
				l.exprAt(n, off+x.Token().Offset, LintError, "context", "%s isn't a context%s", x.Name, suggest(x.Name, contexts))
			}
		case *actionlint.FuncCallNode:
			if !slices.Contains(functions, strings.ToLower(x.Callee)) {
				l.exprAt(n, off+x.Token().Offset, LintError, "expression", "%s isn't a function%s", x.Callee, suggest(strings.ToLower(x.Callee), functions))
			}
		case *actionlint.ObjectDerefNode:
			if v, ok := x.Receiver.(*actionlint.VariableNode); ok && v.Name == "needs" && sc.job != "" && !slices.Contains(sc.needs, x.Property) {
				l.exprAt(n, off+v.Token().Offset, LintError, "needs", "needs.%s: job %s doesn't need %s", x.Property, sc.job, x.Property)
			}
		}
		if sc.run {
			if _, deeper := parent.(*actionlint.ObjectDerefNode); deeper {
				return
			}
			if _, deeper := parent.(*actionlint.IndexAccessNode); deeper {
				return
			}
			if p := exprPath(node); p != "" && untrusted.MatchString(p) {
				l.exprAt(n, off+node.Token().Offset, LintWarning, "injection",
					"%s is written by whoever opened the issue or pull request: inside run: it can run commands of theirs; pass it through env: instead", p)
			}
		}
	})
	return end
}

// exprPath is a property access as a dotted path (github.event.issue.title).
func exprPath(n actionlint.ExprNode) string {
	switch x := n.(type) {
	case *actionlint.VariableNode:
		return x.Name
	case *actionlint.ObjectDerefNode:
		if p := exprPath(x.Receiver); p != "" {
			return p + "." + x.Property
		}
	case *actionlint.ArrayDerefNode:
		if p := exprPath(x.Receiver); p != "" {
			return p + ".*"
		}
	case *actionlint.IndexAccessNode:
		if p := exprPath(x.Operand); p != "" {
			if s, ok := x.Index.(*actionlint.StringNode); ok {
				return p + "." + strings.ToLower(s.Value)
			}
			return p + ".*"
		}
	}
	return ""
}

// exprAt reports a problem at byte off of n's value.
func (l *linter) exprAt(n *yaml.Node, off int, severity, rule, format string, a ...any) {
	line, col := l.pos(n, off)
	l.out = append(l.out, Problem{Line: line, Column: col, Severity: severity, Rule: rule, Message: fmt.Sprintf(format, a...)})
}

// pos is where byte off of n's value is in the file, as near as the
// scalar's style allows.
func (l *linter) pos(n *yaml.Node, off int) (int, int) {
	v := n.Value
	off = min(max(off, 0), len(v))
	before := v[:off]
	nl := strings.Count(before, "\n")
	inLine := utf8.RuneCountInString(before[strings.LastIndex(before, "\n")+1:]) // columns count characters, as YAML's do
	line := n.Line + nl
	switch n.Style {
	case yaml.LiteralStyle, yaml.FoldedStyle:
		line++
	case yaml.DoubleQuotedStyle, yaml.SingleQuotedStyle:
		if nl == 0 {
			return n.Line, n.Column + 1 + inLine
		}
	default:
		if nl == 0 {
			return n.Line, n.Column + inLine
		}
	}
	indent := 0
	if line-1 < len(l.lines) {
		s := l.lines[line-1]
		indent = len(s) - len(strings.TrimLeft(s, " \t"))
	}
	return line, indent + inLine + 1
}

// --- trust -----------------------------------------------------------------

// trust warns of what the run a trigger makes wouldn't be given.
func (l *linter) trust() {
	if l.jobsMap == nil {
		return
	}
	if _, ok := l.events["agent_task"]; ok {
		l.eachPermission(func(k, v *yaml.Node) {
			if v.Value == "write" || v.Value == "write-all" {
				l.warnf(v, "trust", "an agent_task run's token only reads, unless the branch's workflow policy grants %s writes", orAll(k))
			}
		})
	}
	if _, ok := l.events["pull_request_target"]; ok {
		l.eachStep(func(s *yaml.Node) {
			m := map[string]*yaml.Node{}
			for i := 0; i+1 < len(s.Content); i += 2 {
				m[s.Content[i].Value] = deref(s.Content[i+1])
			}
			if u := m["uses"]; u == nil || !strings.HasPrefix(u.Value, "actions/checkout@") {
				return
			}
			w := m["with"]
			if w == nil || w.Kind != yaml.MappingNode {
				return
			}
			for i := 0; i+1 < len(w.Content); i += 2 {
				if v := deref(w.Content[i+1]); w.Content[i].Value == "ref" && (strings.Contains(v.Value, "pull_request.head") || strings.Contains(v.Value, "head_ref")) {
					l.warnf(v, "trust", "pull_request_target runs with the repo's secrets and a token that writes: checking out the pull request's head runs its code with them")
				}
			}
		})
	}
}

func orAll(k *yaml.Node) string {
	if k == nil {
		return "all"
	}
	return k.Value
}

// eachPermission calls f with each permissions: entry (k nil for read-all
// or write-all), the workflow's and its jobs'.
func (l *linter) eachPermission(f func(k, v *yaml.Node)) {
	visit := func(n *yaml.Node) {
		if n = deref(n); n == nil {
			return
		}
		switch n.Kind {
		case yaml.ScalarNode:
			f(nil, n)
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				f(n.Content[i], deref(n.Content[i+1]))
			}
		}
	}
	visit(valueOf(l.rootNode, "permissions"))
	for i := 0; i+1 < len(l.jobsMap.Content); i += 2 {
		visit(valueOf(deref(l.jobsMap.Content[i+1]), "permissions"))
	}
}

func (l *linter) eachStep(f func(*yaml.Node)) {
	for i := 0; i+1 < len(l.jobsMap.Content); i += 2 {
		steps := valueOf(deref(l.jobsMap.Content[i+1]), "steps")
		if steps == nil || steps.Kind != yaml.SequenceNode {
			continue
		}
		for _, s := range steps.Content {
			if s = deref(s); s.Kind == yaml.MappingNode {
				f(s)
			}
		}
	}
}

// valueOf is mapping n's value for key, or nil.
func valueOf(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return deref(n.Content[i+1])
		}
	}
	return nil
}

// --- the planner -----------------------------------------------------------

// plan runs the workflow through what a run is planned with, for what
// the checks above don't cover: its message is the one a run would fail
// with. It's reported only when they found no error, which it would
// likely repeat without a line.
func (l *linter) plan() {
	if l.errors() > 0 {
		return
	}
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("the parser failed: %v", r)
			}
		}()
		w, err := jobparser.ReadWorkflow(l.src)
		if err != nil {
			return err
		}
		events, err := jobparser.ParseRawOn(&w.RawOn)
		if err != nil {
			return err
		}
		name := "workflow"
		if len(events) > 0 {
			name = events[0].Name
		}
		git := &model.GithubContext{Event: map[string]any{}, EventName: name, Ref: "refs/heads/main", RefName: "main", RefType: "branch",
			Workflow: workflowName(w.Name, "workflow.yml"), Repository: "owner/repo", RepositoryOwner: "owner", Actor: "someone"}
		if _, err := concurrencyOf(w.RawConcurrency, "", nil, git); err != nil {
			return err
		}
		_, err = jobsOf(l.src, git, "standard", "trusted", Grants{}, nil)
		return err
	}()
	if err == nil {
		return
	}
	at := l.rootNode
	msg := err.Error()
	for id, k := range l.jobs {
		if strings.Contains(msg, "job "+id+":") || strings.Contains(msg, fmt.Sprintf("job %q", id)) {
			at = k
			break
		}
	}
	l.errorf(at, "plan", "%s", msg)
}

// suggest is ", did you mean X?" for the nearest of names, when one is
// near.
func suggest(s string, names []string) string {
	best, bestD := "", 3
	for _, n := range names {
		if d := distance(strings.ToLower(s), strings.ToLower(n)); d < bestD || d == bestD && best != "" && n < best {
			best, bestD = n, d
		}
	}
	if best == "" || bestD > max(2, len(s)/3) || bestD >= len(s) {
		return ""
	}
	return "; did you mean " + best + "?"
}

// distance is the Levenshtein distance between a and b.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
