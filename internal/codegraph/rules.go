package codegraph

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Architecture rules (docs/decisions/code-graph-rules.md) are lines of the
// repository's RulesPath, checked against the module graph that cycles use:
// imports between Go packages, and between other languages' files, plus
// imports of dependency nodes. The extractor records each line as a rule
// node; parsing and evaluation are pure functions here, shared by the server
// (graph_rules) and the client (codeboard client rules check), so both give
// the same answer for the same tree.
const (
	RulesPath     = ".codeboard/rules"
	RulesLanguage = "codeboard_rules"
	RuleKind      = "rule"
	// maxRuleLine bounds one rule's text (a node's signature holds it).
	maxRuleLine = 2048
)

// Rule kinds.
const (
	RuleForbid       = "forbid"
	RuleForbidDirect = "forbid_direct"
	RuleAllow        = "allow"
	RuleAcyclic      = "acyclic"
	// RuleComponent declares a component: the modules its patterns match
	// (component NAME PATTERN...). Its check is drift: an import from one of
	// its modules into another component that no RuleDepends line allows,
	// or a module another component already claims.
	RuleComponent = "component"
	// RuleDepends lists the components a component may import
	// (depends A -> B C). It holds once its names are declared components.
	RuleDepends = "depends"
)

// Rule statuses.
const (
	RuleHolds    = "holds"
	RuleViolated = "violated"
	RuleInvalid  = "invalid"
)

// Rule is one parsed line of RulesPath.
type Rule struct {
	Line int    `json:"line"`
	Text string `json:"text"`
	Kind string `json:"kind,omitempty"`
	// Name is a component's name (RuleComponent).
	Name string `json:"name,omitempty"`
	// From and To are module key globs: forbid From -> To; allow To <- From
	// (only From may import To); acyclic From; component Name From. For
	// depends, they are component names: From (one) may import To.
	From []string `json:"from,omitempty"`
	To   []string `json:"to,omitempty"`
	// Except, on forbid, are module globs exempt from the rule: never
	// checked as importers, and an import chain through one does not count
	// (forbid internal/** -> std:go:os/exec except internal/shim).
	Except []string `json:"except,omitempty"`
	// WithTests counts imports from test code, which are otherwise left
	// out, as they are for cycles.
	WithTests bool   `json:"with_tests,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Error is why the line does not parse.
	Error string `json:"error,omitempty"`
}

// ID is the rule's identity without its line or reason, so a baseline
// survives the rule moving within the file or its comment changing.
func (r Rule) ID() string {
	id := r.Kind + " " + strings.Join(r.From, " ") + " > " + strings.Join(r.To, " ")
	if r.Name != "" {
		id = r.Kind + " " + r.Name + " " + strings.Join(r.From, " ")
	}
	if len(r.Except) > 0 {
		id += " except " + strings.Join(r.Except, " ")
	}
	if r.WithTests {
		id += " with tests"
	}
	return id
}

// ParseRules parses a rules file: one rule per line, blank lines and lines
// starting with # ignored, a trailing "# ..." being the rule's reason.
func ParseRules(text string) []Rule {
	var out []Rule
	for i, line := range strings.Split(text, "\n") {
		if r, ok := ParseRule(i+1, line); ok {
			out = append(out, r)
		}
	}
	return out
}

// ParseRule parses one line; ok is false for a blank or comment line.
func ParseRule(lineNo int, line string) (Rule, bool) {
	line = strings.TrimRight(line, "\r")
	body, reason := line, ""
	if i := commentStart(line); i >= 0 {
		body, reason = line[:i], strings.TrimSpace(line[i+1:])
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return Rule{}, false
	}
	r := Rule{Line: lineNo, Text: body, Reason: reason}
	if len(line) > maxRuleLine {
		r.Error = fmt.Sprintf("the line is longer than %d bytes", maxRuleLine)
		return r, true
	}
	f := strings.Fields(body)
	if n := len(f); n >= 2 && f[n-2] == "with" && f[n-1] == "tests" {
		r.WithTests = true
		f = f[:n-2]
	}
	if i := slices.Index(f, "except"); i >= 0 {
		r.Except = slices.Clone(f[i+1:])
		f = f[:i]
		// with tests may come before except, too.
		if n := len(f); n >= 2 && f[n-2] == "with" && f[n-1] == "tests" {
			r.WithTests = true
			f = f[:n-2]
		}
		switch {
		case len(f) == 0 || f[0] != "forbid":
			r.Error = "except applies to forbid only: forbid A -> B except C"
			return r, true
		case len(r.Except) == 0 || slices.Contains(r.Except, "except"):
			r.Error = "except needs patterns, once: forbid A -> B except C D"
			return r, true
		}
	}
	split := func(sep string) ([]string, []string, bool) {
		i := slices.Index(f, sep)
		if i < 0 || slices.Index(f[i+1:], sep) >= 0 {
			return nil, nil, false
		}
		return f[:i], f[i+1:], true
	}
	switch {
	case len(f) == 0:
		r.Error = "a rule needs a kind: forbid, allow, acyclic, component or depends"
	case f[0] == "forbid":
		f = f[1:]
		r.Kind = RuleForbid
		if len(f) > 0 && f[0] == "direct" {
			r.Kind, f = RuleForbidDirect, f[1:]
		}
		var ok bool
		if r.From, r.To, ok = split("->"); !ok || len(r.From) == 0 || len(r.To) == 0 {
			r.Error = "forbid needs one -> with patterns on both sides: forbid A -> B"
		}
	case f[0] == "allow":
		f = f[1:]
		var ok bool
		r.Kind = RuleAllow
		if r.To, r.From, ok = split("<-"); !ok || len(r.From) == 0 || len(r.To) == 0 {
			r.Error = "allow needs one <- with patterns on both sides: allow B <- A1 A2"
		}
	case f[0] == "acyclic":
		r.Kind, r.From = RuleAcyclic, f[1:]
		if len(r.From) == 0 {
			r.Error = "acyclic needs at least one pattern: acyclic A"
		}
	case f[0] == "component":
		r.Kind = RuleComponent
		switch {
		case len(f) < 3:
			r.Error = "component needs a name and at least one pattern: component NAME PATTERN..."
		case !validComponentName(f[1]):
			r.Error = fmt.Sprintf("component name %q: use letters, digits, '.', '_' and '-'", f[1])
		default:
			r.Name, r.From = f[1], f[2:]
		}
	case f[0] == "depends":
		r.Kind = RuleDepends
		f = f[1:]
		var ok bool
		switch r.From, r.To, ok = split("->"); {
		case r.WithTests:
			r.Error = "depends takes no 'with tests': put it on the component line"
		case !ok || len(r.From) != 1 || len(r.To) == 0:
			r.Error = "depends needs one component, ->, then the components it may import: depends A -> B C"
		}
		for _, n := range append(slices.Clone(r.From), r.To...) {
			if r.Error == "" && !validComponentName(n) {
				r.Error = fmt.Sprintf("component name %q: use letters, digits, '.', '_' and '-'", n)
			}
		}
		if r.Error == "" {
			return r, true // names, not patterns
		}
	default:
		r.Error = fmt.Sprintf("unknown rule kind %q: use forbid, allow, acyclic, component or depends", f[0])
	}
	if r.Error == "" {
		for _, p := range slices.Concat(r.From, r.To, r.Except) {
			if err := checkModuleGlob(p); err != nil {
				r.Error = err.Error()
				break
			}
		}
	}
	return r, true
}

// commentStart is the index of a # that starts a comment: at the start of
// the line or after white space, so a # inside a pattern is not one.
func commentStart(line string) int {
	for i := 0; i < len(line); i++ {
		if line[i] == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return i
		}
	}
	return -1
}

// validComponentName reports whether n can name a component: a word, so
// it cannot be mistaken for a pattern.
func validComponentName(n string) bool {
	if n == "" || n == "->" || n == "<-" {
		return false
	}
	word := func(c rune) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
	}
	return !strings.ContainsFunc(n, func(c rune) bool { return !word(c) })
}

func checkModuleGlob(p string) error {
	if p == "->" || p == "<-" {
		return fmt.Errorf("unexpected %s", p)
	}
	if name, ok := strings.CutPrefix(p, CratePrefix); ok {
		if name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("pattern %q: crate: takes a crate name, or a glob of one", p)
		}
		if _, err := path.Match(name, ""); err != nil {
			return fmt.Errorf("pattern %q: %v", p, err)
		}
		return nil
	}
	if pre, rest, ok := ecoPrefix(p); ok {
		if _, err := path.Match(pre, ""); err != nil {
			return fmt.Errorf("pattern %q: %v", p, err)
		}
		p = rest
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "**" {
			continue
		}
		if strings.Contains(seg, "**") {
			return fmt.Errorf("pattern %q: ** must be a whole path segment", p)
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("pattern %q: %v", p, err)
		}
	}
	return nil
}

// MatchModule matches a module key against a glob in which * stands for
// any run of characters within a segment and ** for any number of whole
// segments. Dependency keys (dep:go:github.com/x/y) match by their slash
// segments, too.
//
// In std:ECO:PATH and dep:ECO:NAME patterns the std:ECO: part is a
// segment of its own, so std:python:** matches every module of Python's
// standard library.
func MatchModule(pattern, key string) bool {
	if pp, prest, ok := ecoPrefix(pattern); ok {
		kp, krest, ok := ecoPrefix(key)
		if m, _ := path.Match(pp, kp); !ok || !m {
			return false
		}
		pattern, key = prest, krest
	}
	return matchModuleSegments(strings.Split(pattern, "/"), strings.Split(key, "/"))
}

// ecoPrefix splits a std: or dep: key or pattern into its "std:ECO:" part
// and the rest.
func ecoPrefix(s string) (prefix, rest string, ok bool) {
	if !strings.HasPrefix(s, StdPrefix) && !strings.HasPrefix(s, depPrefixKey) {
		return "", "", false
	}
	i := strings.IndexByte(s[4:], ':')
	if i < 0 || strings.Contains(s[:4+i], "/") {
		return "", "", false
	}
	return s[:4+i+1], s[4+i+1:], true
}

func matchModuleSegments(ps, ns []string) bool {
	for len(ps) > 0 {
		if ps[0] == "**" {
			for i := 0; i <= len(ns); i++ {
				if matchModuleSegments(ps[1:], ns[i:]) {
					return true
				}
			}
			return false
		}
		if len(ns) == 0 {
			return false
		}
		if ok, _ := path.Match(ps[0], ns[0]); !ok {
			return false
		}
		ps, ns = ps[1:], ns[1:]
	}
	return len(ns) == 0
}

// CratePrefix starts a pattern naming a Rust crate rather than a path:
// crate:api matches every file module of the crate named api (hyphens and
// underscores alike), and crate:api_* every crate whose name matches.
const CratePrefix = "crate:"

// matchCrate matches a module against a pattern, through crates (module
// key -> crate name) for a crate: pattern.
func matchCrate(crates map[string]string, pattern, key string) bool {
	name, ok := strings.CutPrefix(pattern, CratePrefix)
	if !ok {
		return MatchModule(pattern, key)
	}
	c, ok := crates[key]
	if !ok {
		return false
	}
	m, _ := path.Match(crateName(name), c)
	return m
}

// crateName is a crate's name as Rust code names it: hyphens become
// underscores.
func crateName(n string) string { return strings.ReplaceAll(n, "-", "_") }

// RustCrates maps each Rust file module (a key ending in .rs) to its
// crate: the crate whose manifest directory is the deepest one holding the
// file. manifests maps a Cargo manifest's path to the crate it declares.
func RustCrates(manifests map[string]string, modules []string) map[string]string {
	if len(manifests) == 0 {
		return nil
	}
	dirs := map[string]string{}
	for p, name := range manifests {
		dirs[path.Dir(p)] = crateName(name)
	}
	out := map[string]string{}
	for _, m := range modules {
		if !strings.HasSuffix(m, ".rs") {
			continue
		}
		for d := path.Dir(m); ; d = path.Dir(d) {
			if c, ok := dirs[d]; ok {
				out[m] = c
				break
			}
			if d == "." || d == "/" {
				break
			}
		}
	}
	return out
}

// isCargoManifest reports whether p is a Cargo manifest's path.
func isCargoManifest(p string) bool { return p == "Cargo.toml" || strings.HasSuffix(p, "/Cargo.toml") }

// crateOfKey is the crate name of a Cargo package node's key
// (crates/api/Cargo.toml::api).
func crateOfKey(key string) string {
	if i := strings.LastIndex(key, "::"); i >= 0 {
		return key[i+2:]
	}
	return ""
}

// ModuleEdge is one import between modules: From imports To, made by the
// import at File:Line. Test is set when the importing file is test code.
type ModuleEdge struct {
	From, To string
	File     string
	Line     int
	Test     bool
}

// ModuleGraph is the import graph rules are checked against.
type ModuleGraph struct {
	// Modules are every module that imports or is imported, plus any
	// others the caller knows of (packages without imports). Sorted.
	Modules []string
	Edges   []ModuleEdge
	// Std are imports of the standard library (StdImportEdges): edges to
	// std:<ecosystem>:<path> modules that only rules see. Module diffs,
	// diagrams and the report leave them out; strings and context would
	// crowd out every other module.
	Std []ModuleEdge
	// Crates maps each Rust file module to its crate's name, for crate:
	// patterns (RustCrates).
	Crates map[string]string
	// Units maps each file folded into a package to the package's key;
	// other files are their own modules. Rules do not need it; module
	// diffs use it to find the modules a change touches.
	Units map[string]string
}

// RuleResult is one rule checked against a module graph.
type RuleResult struct {
	Rule
	Status string `json:"status"`
	// Violations lists the problems found, at most the limit asked for;
	// Total counts them all. With a baseline, New counts those not in it.
	Violations []RuleViolation `json:"violations,omitempty"`
	Total      int             `json:"total"`
	New        int             `json:"new"`
}

// RuleViolation is one way a rule fails: an import chain from From to To
// (forbid, allow) or a cycle among Members (acyclic).
type RuleViolation struct {
	// Key identifies the violation across commits: the rule's ID and the
	// modules involved, never lines. Baselines compare keys.
	Key     string     `json:"key"`
	From    string     `json:"from,omitempty"`
	To      string     `json:"to,omitempty"`
	Members []string   `json:"members,omitempty"`
	Path    []CycleHop `json:"path"`
	// Why explains a component violation: which components the import
	// joins, or which component already claims the module.
	Why string `json:"why,omitempty"`
	// InBaseline marks a violation the baseline also has: an existing
	// problem rather than a new one.
	InBaseline bool `json:"in_baseline,omitempty"`
}

// RuleSummary counts rules by status. New counts violations not in the
// baseline (all of them without one).
type RuleSummary struct {
	Rules    int `json:"rules"`
	Holds    int `json:"holds"`
	Violated int `json:"violated"`
	Invalid  int `json:"invalid"`
	New      int `json:"new_violations"`
}

// Failing reports whether a check should fail: an invalid rule, or a
// violation the baseline does not have.
func (s RuleSummary) Failing() bool { return s.Invalid > 0 || s.New > 0 }

// Summarize counts results.
func Summarize(rs []RuleResult) RuleSummary {
	s := RuleSummary{Rules: len(rs)}
	for _, r := range rs {
		switch r.Status {
		case RuleHolds:
			s.Holds++
		case RuleViolated:
			s.Violated++
		case RuleInvalid:
			s.Invalid++
		}
		s.New += r.New
	}
	return s
}

// CheckRules evaluates rules against g. baseline, when not nil, is the set
// of violation keys the same rules give at the baseline ref
// (ViolationKeys): violations in it are marked and not counted as new.
// limit bounds the violations listed per rule (0: all).
func CheckRules(rules []Rule, g ModuleGraph, baseline map[string]bool, limit int) []RuleResult {
	ev := newRuleEval(g)
	ev.components = declareComponents(ev, rules)
	out := make([]RuleResult, 0, len(rules))
	for _, r := range rules {
		res := RuleResult{Rule: r}
		var vs []RuleViolation
		if r.Error == "" {
			vs, res.Error = ev.check(r)
		}
		switch {
		case res.Error != "":
			res.Status, vs = RuleInvalid, nil
		case len(vs) > 0:
			res.Status = RuleViolated
		default:
			res.Status = RuleHolds
		}
		res.Total = len(vs)
		for i := range vs {
			if baseline != nil && baseline[vs[i].Key] {
				vs[i].InBaseline = true
			} else {
				res.New++
			}
		}
		// New problems first, so a capped list still shows them.
		slices.SortStableFunc(vs, func(a, b RuleViolation) int {
			return cmp.Compare(boolInt(a.InBaseline), boolInt(b.InBaseline))
		})
		if limit > 0 && len(vs) > limit {
			vs = vs[:limit]
		}
		res.Violations = vs
		out = append(out, res)
	}
	return out
}

// ViolationKeys is the set of violation keys rules give against g: a
// baseline for CheckRules.
func ViolationKeys(rules []Rule, g ModuleGraph) map[string]bool {
	keys := map[string]bool{}
	for _, r := range CheckRules(rules, g, nil, 0) {
		for _, v := range r.Violations {
			keys[v.Key] = true
		}
	}
	return keys
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

type ruleEval struct {
	components *components
	modules    []string
	crates     map[string]string
	// adj[withTests] lists, per module, its first import of each other
	// module, by target.
	adj [2]map[string][]importEdge
}

func newRuleEval(g ModuleGraph) *ruleEval {
	ev := &ruleEval{crates: g.Crates}
	seen := map[string]bool{}
	add := func(m string) {
		if m != "" && !seen[m] {
			seen[m] = true
			ev.modules = append(ev.modules, m)
		}
	}
	for _, m := range g.Modules {
		add(m)
	}
	var prod, all []importEdge
	for _, e := range slices.Concat(g.Edges, g.Std) {
		add(e.From)
		add(e.To)
		if e.From == e.To {
			continue
		}
		ie := importEdge{e.From, e.To, e.File, e.Line}
		all = append(all, ie)
		if !e.Test {
			prod = append(prod, ie)
		}
	}
	slices.Sort(ev.modules)
	ev.adj[0], ev.adj[1] = adjacency(prod), adjacency(all)
	return ev
}

// adjacency keeps the first import (by file, then line) of each module
// pair, with neighbours in key order, so results are deterministic.
func adjacency(edges []importEdge) map[string][]importEdge {
	slices.SortFunc(edges, func(a, b importEdge) int {
		return cmp.Or(strings.Compare(a.from, b.from), strings.Compare(a.to, b.to), strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
	})
	adj := map[string][]importEdge{}
	for i, e := range edges {
		if i > 0 && edges[i-1].from == e.from && edges[i-1].to == e.to {
			continue
		}
		adj[e.from] = append(adj[e.from], e)
	}
	return adj
}

// matchAny matches a module against patterns, crate: ones included.
func (ev *ruleEval) matchAny(patterns []string, key string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return matchCrate(ev.crates, p, key) })
}

func (ev *ruleEval) matching(patterns []string) []string {
	var out []string
	for _, m := range ev.modules {
		if ev.matchAny(patterns, m) {
			out = append(out, m)
		}
	}
	return out
}

// unmatched names the first pattern that matches no module: a rule about a
// renamed package should fail loudly, not pass forever.
//
// A std: pattern is exempt: a rule forbidding os/exec holds best where no
// module imports it.
func (ev *ruleEval) unmatched(patterns []string) string {
	for _, p := range patterns {
		if strings.HasPrefix(p, StdPrefix) {
			continue
		}
		if !slices.ContainsFunc(ev.modules, func(m string) bool { return matchCrate(ev.crates, p, m) }) {
			return p
		}
	}
	return ""
}

func (ev *ruleEval) check(r Rule) ([]RuleViolation, string) {
	if r.Kind == RuleDepends {
		return nil, ev.components.checkDepends(r)
	}
	if first := ev.components.line[r.Name]; r.Kind == RuleComponent && first != r.Line {
		return nil, fmt.Sprintf("component %s is already declared on line %d", r.Name, first)
	}
	for _, side := range [][]string{r.From, r.To, r.Except} {
		if p := ev.unmatched(side); p != "" {
			return nil, fmt.Sprintf("pattern %q matches no module", p)
		}
	}
	adj := ev.adj[boolInt(r.WithTests)]
	id := r.ID()
	var out []RuleViolation
	hop := func(e importEdge) CycleHop { return CycleHop{From: e.from, To: e.to, File: e.file, Line: e.line} }
	switch r.Kind {
	case RuleForbidDirect:
		for _, a := range ev.matching(r.From) {
			if ev.matchAny(r.Except, a) {
				continue
			}
			for _, e := range adj[a] {
				if e.to != a && ev.matchAny(r.To, e.to) {
					out = append(out, RuleViolation{Key: id + "|" + a + ">" + e.to, From: a, To: e.to, Path: []CycleHop{hop(e)}})
				}
			}
		}
	case RuleForbid:
		for _, a := range ev.matching(r.From) {
			if ev.matchAny(r.Except, a) {
				continue
			}
			enter := func(m string) bool { return !ev.matchAny(r.Except, m) }
			for _, p := range reachable(adj, a, func(m string) bool { return m != a && ev.matchAny(r.To, m) }, enter) {
				b := p[len(p)-1].to
				path := make([]CycleHop, len(p))
				for i, e := range p {
					path[i] = hop(e)
				}
				out = append(out, RuleViolation{Key: id + "|" + a + ">" + b, From: a, To: b, Path: path})
			}
		}
	case RuleAllow:
		// Only From may import To directly; modules within To may import
		// each other.
		for _, x := range ev.modules {
			if ev.matchAny(r.From, x) || ev.matchAny(r.To, x) {
				continue
			}
			for _, e := range adj[x] {
				if ev.matchAny(r.To, e.to) {
					out = append(out, RuleViolation{Key: id + "|" + x + ">" + e.to, From: x, To: e.to, Path: []CycleHop{hop(e)}})
				}
			}
		}
	case RuleComponent:
		out = ev.components.drift(ev, r, adj, hop)
	case RuleAcyclic:
		var edges []importEdge
		for _, a := range ev.matching(r.From) {
			for _, e := range adj[a] {
				if ev.matchAny(r.From, e.to) {
					edges = append(edges, e)
				}
			}
		}
		for _, c := range findCycles(edges) {
			out = append(out, RuleViolation{Key: id + "|" + strings.Join(c.Members, ","), Members: c.Members, Path: c.Path})
		}
	default:
		return nil, "unknown rule kind " + r.Kind
	}
	return out, ""
}

// reachable walks breadth-first from start and returns, for every module
// target accepts, one shortest import chain to it, in the order reached.
//
// Modules enter rejects are reported when they are targets but not walked
// through.
func reachable(adj map[string][]importEdge, start string, target, enter func(string) bool) [][]importEdge {
	prev := map[string]importEdge{}
	visited := map[string]bool{start: true}
	queue := []string{start}
	var out [][]importEdge
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, e := range adj[v] {
			if visited[e.to] {
				continue
			}
			visited[e.to] = true
			prev[e.to] = e
			if enter(e.to) {
				queue = append(queue, e.to)
			}
			if target(e.to) {
				var p []importEdge
				for x := e.to; x != start; x = prev[x].from {
					p = append(p, prev[x])
				}
				slices.Reverse(p)
				out = append(out, p)
			}
		}
	}
	return out
}

// RuleSourceSkipped reports whether imports from a source node stay out of
// the module graph: manifests (go.mod, Cargo.toml, MSBuild props) declare
// dependencies rather than import them, and dependency nodes import each
// other only in lockfiles.
func RuleSourceSkipped(key, language string, manifest bool) bool {
	switch {
	case manifest, strings.HasPrefix(key, depPrefixKey):
		return true
	case language == "gomod", language == "gowork", language == "toml":
		return true
	}
	return path.Ext(key) == ".props"
}

// depPrefixKey is how dependency node keys start (extract.DependencyKey).
const depPrefixKey = "dep:"

// StdPrefix starts the module key of a standard library package:
// std:go:os/exec (StdKey).
const StdPrefix = "std:"

// StdEcosystems names, per language whose extractor records
// AttrStdImports, the ecosystem its std: keys use: std:go:os/exec,
// std:python:subprocess, std:rust:std/process.
var StdEcosystems = map[string]string{"go": "go", "python": "python", "rust": "rust"}

// StdKey is the module key of package p of ecosystem eco's standard
// library.
func StdKey(eco, p string) string { return StdPrefix + eco + ":" + p }

// external reports whether module key m is outside the repository: a
// dependency or a standard library package.
func external(m string) bool {
	return strings.HasPrefix(m, depPrefixKey) || strings.HasPrefix(m, StdPrefix)
}

// StdImportEdges are the edges from module from (a file, or the package it
// is folded into) to the standard library packages a file's
// AttrStdImports value v lists, in ecosystem eco, made at file. v is a
// []string from an extraction or a []any after JSON; malformed entries are
// skipped.
func StdImportEdges(eco, from, file string, test bool, v any) []ModuleEdge {
	var items []string
	switch x := v.(type) {
	case []string:
		items = x
	case []any:
		for _, i := range x {
			if s, ok := i.(string); ok {
				items = append(items, s)
			}
		}
	}
	var out []ModuleEdge
	for _, it := range items {
		p, l, ok := strings.Cut(it, ":")
		line, err := strconv.Atoi(l)
		if !ok || p == "" || err != nil || line < 0 {
			continue
		}
		out = append(out, ModuleEdge{From: from, To: StdKey(eco, p), File: file, Line: line, Test: test})
	}
	return out
}

// ModuleGraphFromFiles builds the module graph from an extraction, as the
// server builds it from the stored graph (moduleGraph), so the client's
// rules check and graph_rules agree.
func ModuleGraphFromFiles(files []File) ModuleGraph {
	type info struct {
		lang, kind     string
		test, manifest bool
	}
	nodes := map[string]info{}
	var contains []Edge
	for _, f := range files {
		for _, n := range f.Nodes {
			t, _ := n.Attrs["test"].(bool)
			m, _ := n.Attrs["manifest"].(bool)
			nodes[n.Key] = info{f.Language, n.Kind, t, m}
		}
		for _, e := range f.Edges {
			if e.Kind == "contains" {
				contains = append(contains, e)
			}
		}
	}
	// Package -> file containment folds files into packages, and makes the
	// package a module (CodePackageFiles on the server).
	unit := map[string]string{}
	g := ModuleGraph{Units: unit}
	for _, e := range contains {
		if nodes[e.Src].kind == "package" && nodes[e.Dst].kind == "file" {
			unit[e.Dst] = e.Src
			g.Modules = append(g.Modules, e.Src)
		}
	}
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Kind != "imports" {
				continue
			}
			src := nodes[e.Src]
			if RuleSourceSkipped(e.Src, src.lang, src.manifest) {
				continue
			}
			from, to := e.Src, e.Dst
			if u, ok := unit[from]; ok {
				from = u
			}
			if u, ok := unit[to]; ok {
				to = u
			}
			g.Edges = append(g.Edges, ModuleEdge{From: from, To: to, File: f.Path, Line: e.Line, Test: src.test})
		}
	}
	for _, f := range files {
		eco, ok := StdEcosystems[f.Language]
		if !ok {
			continue
		}
		for _, n := range f.Nodes {
			if v, ok := n.Attrs[AttrStdImports]; ok && n.Kind == "file" {
				from := n.Key
				if u, ok := unit[from]; ok {
					from = u
				}
				g.Std = append(g.Std, StdImportEdges(eco, from, f.Path, nodes[n.Key].test, v)...)
			}
		}
	}
	slices.Sort(g.Modules)
	g.Modules = slices.Compact(g.Modules)
	manifests := map[string]string{}
	for _, f := range files {
		if isCargoManifest(f.Path) {
			for _, n := range f.Nodes {
				if n.Kind == "package" {
					manifests[f.Path] = crateOfKey(n.Key)
				}
			}
		}
	}
	g.Crates = RustCrates(manifests, g.moduleKeys())
	return g
}

// moduleKeys is every module of g: Modules and both ends of every edge.
func (g ModuleGraph) moduleKeys() []string {
	keys := slices.Clone(g.Modules)
	for _, e := range g.Edges {
		keys = append(keys, e.From, e.To)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// RulesFromFiles returns the rules an extraction recorded, by line.
func RulesFromFiles(files []File) []Rule {
	var out []Rule
	for _, f := range files {
		if f.Path != RulesPath {
			continue
		}
		for _, n := range f.Nodes {
			if n.Kind == RuleKind {
				if r, ok := ParseRule(n.StartLine, n.Signature); ok {
					out = append(out, r)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Rule) int { return cmp.Compare(a.Line, b.Line) })
	return out
}

// components are a rules file's component declarations: which component
// owns each module, and which components each may import.
type components struct {
	// owner is the first component (by line) whose patterns match a
	// module; claims lists every component line that matches it.
	owner  map[string]string
	claims map[string][]string
	// line is each component's declaring line; allowed[a][b] means a
	// depends line lets a import b.
	line    map[string]int
	allowed map[string]map[string]bool
}

// declareComponents reads every valid component and depends line, so a
// depends line may come before the components it names.
func declareComponents(ev *ruleEval, rules []Rule) *components {
	c := &components{owner: map[string]string{}, claims: map[string][]string{}, line: map[string]int{},
		allowed: map[string]map[string]bool{}}
	byLine := slices.Clone(rules)
	slices.SortFunc(byLine, func(a, b Rule) int { return cmp.Compare(a.Line, b.Line) })
	for _, r := range byLine {
		if r.Kind != RuleComponent || r.Error != "" {
			continue
		}
		if _, dup := c.line[r.Name]; dup {
			continue // ruleEval.check reports it
		}
		c.line[r.Name] = r.Line
		for _, m := range ev.matching(r.From) {
			if _, taken := c.owner[m]; !taken {
				c.owner[m] = r.Name
			}
			c.claims[m] = append(c.claims[m], r.Name)
		}
	}
	for _, r := range byLine {
		if r.Kind == RuleDepends && r.Error == "" && c.checkDepends(r) == "" {
			if c.allowed[r.From[0]] == nil {
				c.allowed[r.From[0]] = map[string]bool{}
			}
			for _, b := range r.To {
				c.allowed[r.From[0]][b] = true
			}
		}
	}
	return c
}

// checkDepends names what is wrong with a depends line: a name no
// component line declares.
func (c *components) checkDepends(r Rule) string {
	for _, n := range append(slices.Clone(r.From), r.To...) {
		if _, ok := c.line[n]; !ok {
			return fmt.Sprintf("no component %q is declared", n)
		}
	}
	return ""
}

// drift lists component r's violations: each module it shares with a
// component declared before it, and each direct import from a module it
// owns into a module another component owns that no depends line allows.
// Modules no component matches are free: Unmapped lists them.
func (c *components) drift(ev *ruleEval, r Rule, adj map[string][]importEdge, hop func(importEdge) CycleHop) []RuleViolation {
	id := r.ID()
	var out []RuleViolation
	for _, m := range ev.matching(r.From) {
		if first := c.owner[m]; first != r.Name {
			out = append(out, RuleViolation{Key: id + "|claimed:" + m, From: m, Path: []CycleHop{},
				Why: fmt.Sprintf("%s is already in component %s (line %d)", m, first, c.line[first])})
			continue
		}
		for _, e := range adj[m] {
			to := c.owner[e.to]
			if to == "" || to == r.Name || c.allowed[r.Name][to] {
				continue
			}
			out = append(out, RuleViolation{Key: id + "|" + m + ">" + e.to, From: m, To: e.to, Path: []CycleHop{hop(e)},
				Why: fmt.Sprintf("%s imports component %s, which no 'depends %s -> %s' line allows", r.Name, to, r.Name, to)})
		}
	}
	return out
}

// Unmapped lists the repository's own modules (not dependencies) that no
// valid component line holds but that import, or are imported by, a module
// one does, when the rules declare any components: code next to the
// declared architecture but outside it. (Modules unconnected to it, such as
// documents and Dockerfile stages, are left out.) It is a list to look at,
// not a failure, so components can be declared one at a time.
func Unmapped(rules []Rule, g ModuleGraph) []string {
	ev := newRuleEval(g)
	c := declareComponents(ev, rules)
	if len(c.line) == 0 {
		return nil
	}
	owned := func(m string) bool { return c.owner[m] != "" }
	free := func(m string) bool { return !owned(m) && !external(m) }
	found := map[string]bool{}
	for from, es := range ev.adj[1] {
		for _, e := range es {
			if free(from) && owned(e.to) {
				found[from] = true
			}
			if free(e.to) && owned(from) {
				found[e.to] = true
			}
		}
	}
	out := []string{}
	for _, m := range ev.modules {
		if found[m] {
			out = append(out, m)
		}
	}
	return out
}
