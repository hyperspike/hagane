package analyze

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

// Graph rules read the commit's whole extraction, across languages: what
// an entry point reaches through calls, and what deployment configuration
// sets that code never reads. They are deterministic from the extraction,
// so from the commit (docs/decisions/code-graph-findings.md).

// GraphTool names the findings Graph produces.
const GraphTool = "codeboard-graph"

// GraphVersion is the graph rules' version; bump it with any change to a
// rule or its messages.
const GraphVersion = "3"

// Graph rule ids.
const (
	RuleRawSQL       = "entry-reaches-raw-sql"
	RuleSecretUnread = "secret-configured-unread"
	reachesPrefix    = "entry-reaches-"
)

// reachable are the security rules whose findings are reported again,
// at the same level, when an entry point reaches them: the same mistake,
// with the request that leads to it.
var reachable = []string{SQLBuilt.Name, ShellBuilt.Name, "code-eval", "unsafe-deserialization"}

// GraphRules lists the graph rules by id, with their category.
func GraphRules() map[string]string {
	out := map[string]string{RuleRawSQL: findings.Security, RuleSecretUnread: findings.Correctness}
	for _, r := range reachable {
		out[reachesPrefix+r] = findings.Security
	}
	return out
}

// maxPathShown bounds the call chain a message names.
const maxPathShown = 6

// callEdges are the edges a request follows.
var callEdges = map[string]bool{"calls": true, "invokes": true, "indirect_call": true}

// codeLanguages are the languages whose files hold code that runs, as
// opposed to documents and configuration.
var codeLanguages = map[string]bool{"go": true, "python": true, "typescript": true, "javascript": true, "tsx": true,
	"rust": true, "java": true, "kotlin": true, "csharp": true, "swift": true, "c": true, "cpp": true, "bash": true,
	"lua": true, "zig": true, "ruby": true, "php": true, "make": true, "just": true, "dockerfile": true, "cmake": true}

type graphNode struct {
	codegraph.Node
	path, language string
}

func (n *graphNode) flag(name string) bool {
	v, _ := n.Attrs[name].(bool)
	return v
}

// short names n in a call chain: its key after the package or file
// ("Server.Handle"), so a method and the interface method it implements
// read apart.
func (n *graphNode) short() string {
	if _, after, ok := strings.Cut(n.Key, "::"); ok && after != "" {
		return after
	}
	return n.Name
}

// callable reports whether n is code a call can run: a function or
// method in a code file, not a test and not generated.
func (n *graphNode) callable() bool {
	return (n.Kind == "function" || n.Kind == "method") && codeLanguages[n.language] && !n.flag("test") &&
		!n.flag("generated")
}

type graphIndex struct {
	nodes map[string]*graphNode
	out   map[string][]codegraph.Edge // by source, sorted
	in    map[string][]codegraph.Edge // by destination, sorted
	// byPath are each file's callable nodes, for mapping a line to the
	// function holding it.
	byPath map[string][]*graphNode
}

func indexGraph(files []codegraph.File) *graphIndex {
	g := &graphIndex{nodes: map[string]*graphNode{}, out: map[string][]codegraph.Edge{}, in: map[string][]codegraph.Edge{},
		byPath: map[string][]*graphNode{}}
	for _, f := range files {
		for _, n := range f.Nodes {
			gn := &graphNode{Node: n, path: f.Path, language: f.Language}
			g.nodes[n.Key] = gn
			if gn.callable() {
				g.byPath[f.Path] = append(g.byPath[f.Path], gn)
			}
		}
	}
	for _, f := range files {
		for _, e := range f.Edges {
			g.out[e.Src] = append(g.out[e.Src], e)
			g.in[e.Dst] = append(g.in[e.Dst], e)
		}
	}
	order := func(a, b codegraph.Edge) int {
		return cmp.Or(strings.Compare(a.Src, b.Src), strings.Compare(a.Dst, b.Dst), strings.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Line, b.Line))
	}
	for _, es := range g.out {
		slices.SortFunc(es, order)
	}
	for _, es := range g.in {
		slices.SortFunc(es, order)
	}
	return g
}

// enclosing is the innermost callable node of path holding line.
func (g *graphIndex) enclosing(path string, line int) *graphNode {
	var best *graphNode
	for _, n := range g.byPath[path] {
		if n.StartLine <= line && line <= n.EndLine && (best == nil || n.EndLine-n.StartLine < best.EndLine-best.StartLine) {
			best = n
		}
	}
	return best
}

// Entry classes, most exposed first: a function several classes reach is
// reported with the first class's chain.
const (
	classRequest  = iota // routes, rpcs, OpenAPI operations, MCP tools
	classConsumer        // queue, topic and event consumers, controllers
	classSchedule        // scheduled tasks, and commands a CronJob runs
	classCommand         // command-line subcommands
)

// entry is where outside input or time starts code running, and the code
// it runs first.
type entry struct {
	what     string // "route GET /x", "rpc pkg.Svc.M", "consumer orders (nats)"
	class    int
	handlers []string
}

// entries are the graph's entry points: HTTP routes, the implementations
// of protobuf rpcs and OpenAPI operations, MCP tools, consumers,
// schedules and program commands (extract.ConsumerKind, ScheduleKind,
// CommandKind), ordered by class, then key.
func (g *graphIndex) entries() []entry {
	var out []entry
	keys := make([]string, 0, len(g.nodes))
	for k := range g.nodes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	// runs are the callable nodes an entry node references or calls.
	runs := func(k string) []string {
		var hs []string
		for _, x := range g.out[k] {
			if t := g.nodes[x.Dst]; t != nil && t.callable() && (callEdges[x.Kind] || x.Kind == "references") &&
				!slices.Contains(hs, x.Dst) {
				hs = append(hs, x.Dst)
			}
		}
		return hs
	}
	framework := func(n *graphNode) string {
		if fw, _ := n.Attrs["framework"].(string); fw != "" {
			return " (" + fw + ")"
		}
		return ""
	}
	for _, k := range keys {
		n := g.nodes[k]
		if n.flag("test") || !codeLanguages[n.language] && n.Kind != "rpc" && n.Kind != "operation" {
			continue
		}
		e := entry{class: -1}
		switch n.Kind {
		case "route":
			e = entry{what: "route " + n.Name, class: classRequest, handlers: runs(k)}
		case "tool":
			e = entry{what: "MCP tool " + n.Name, class: classRequest, handlers: runs(k)}
		case "rpc", "operation":
			e = entry{what: n.Kind + " " + cmp.Or(n.QualifiedName, n.Name), class: classRequest}
			if n.Kind == "operation" {
				e.what = "operation " + n.Name
			}
			for _, x := range g.in[k] {
				if t := g.nodes[x.Src]; t != nil && t.callable() && x.Kind == "implements" {
					e.handlers = append(e.handlers, x.Src)
				}
			}
		case extract.ConsumerKind:
			e = entry{what: "consumer " + cmp.Or(n.QualifiedName, n.Name) + framework(n), class: classConsumer, handlers: runs(k)}
		case extract.ScheduleKind:
			e = entry{what: "schedule " + cmp.Or(n.QualifiedName, n.Name) + framework(n), class: classSchedule, handlers: runs(k)}
		case extract.CommandKind:
			e = entry{what: "command " + cmp.Or(n.QualifiedName, n.Name), class: classCommand, handlers: runs(k)}
			if job := g.cronJobRunning(k); job != "" {
				e.what, e.class = "CronJob "+job+" running command "+cmp.Or(n.QualifiedName, n.Name), classSchedule
			}
		}
		if e.class >= 0 && len(e.handlers) > 0 {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b entry) int { return cmp.Compare(a.class, b.class) })
	return out
}

// cronJobRunning names a Kubernetes CronJob whose container runs command
// node k (extract's command links), or "".
func (g *graphIndex) cronJobRunning(k string) string {
	for _, x := range g.in[k] {
		src := g.nodes[x.Src]
		if src == nil || x.Kind != "references" {
			continue
		}
		// The link's source is the CronJob or a node inside it.
		for _, cand := range []*graphNode{src, g.nodes[g.containerOf(x.Src)]} {
			if cand != nil && cand.Kind == "k8s_resource" && strings.HasPrefix(cand.QualifiedName, "CronJob/") {
				return strings.TrimPrefix(cand.QualifiedName, "CronJob/")
			}
		}
	}
	return ""
}

// containerOf is the node that contains k, or "".
func (g *graphIndex) containerOf(k string) string {
	for _, x := range g.in[k] {
		if x.Kind == "contains" {
			return x.Src
		}
	}
	return ""
}

// reach walks calls from the entry points, breadth first, class by class,
// so each callable node gets the shortest chain from the nearest entry of
// the most exposed class that reaches it.
// Entries and edges are walked in key order, so the chain is the same on
// every run.
type reach struct {
	from  map[string]string // node -> previous node on the chain ("" for a handler)
	entry map[string]int    // node -> index of its entry
}

func (g *graphIndex) reach(entries []entry) reach {
	r := reach{from: map[string]string{}, entry: map[string]int{}}
	// One walk per class, most exposed first: what a request reaches keeps
	// the request's chain even when a schedule reaches it in fewer steps.
	for class := classRequest; class <= classCommand; class++ {
		var queue []string
		for i, e := range entries {
			if e.class != class {
				continue
			}
			for _, h := range e.handlers {
				if _, seen := r.from[h]; !seen {
					r.from[h], r.entry[h] = "", i
					queue = append(queue, h)
				}
			}
		}
		for len(queue) > 0 {
			k := queue[0]
			queue = queue[1:]
			for _, x := range g.out[k] {
				if !callEdges[x.Kind] {
					continue
				}
				if t := g.nodes[x.Dst]; t == nil || !t.callable() {
					continue
				}
				if _, seen := r.from[x.Dst]; !seen {
					r.from[x.Dst], r.entry[x.Dst] = k, r.entry[k]
					queue = append(queue, x.Dst)
				}
			}
		}
	}
	return r
}

// chain describes how an entry reaches k: "route GET /x: a → b → k".
func (g *graphIndex) chain(r reach, entries []entry, k string) string {
	var names []string
	for cur := k; ; cur = r.from[cur] {
		names = append(names, g.nodes[cur].short())
		if r.from[cur] == "" {
			break
		}
	}
	slices.Reverse(names)
	if len(names) > maxPathShown {
		names = slices.Concat(names[:2], []string{fmt.Sprintf("(%d more)", len(names)-5)}, names[len(names)-3:])
	}
	return entries[r.entry[k]].what + ": " + strings.Join(names, " → ")
}

// Graph runs the graph rules over a commit's extraction. prior are the
// commit's other findings (Go and source rules), whose security findings
// an entry point may reach, and summaries the analyses' function
// summaries (FileFlow), which tell whether the entry's input flows to
// them. opts is the commit, read to tell whether it writes SQL with sqlc.
func Graph(opts extract.Options, files []codegraph.File, prior []findings.Finding, summaries []FileFlow) []findings.Finding {
	g := indexGraph(files)
	entries := g.entries()
	r := g.reach(entries)
	fl := g.flow(entries, summaries)
	out := []findings.Finding{}

	for _, f := range prior {
		if f.Suppressed || f.Category != findings.Security || !slices.Contains(reachable, f.RuleID) {
			continue
		}
		n := g.enclosing(f.Path, f.StartLine)
		if n == nil {
			continue
		}
		if _, ok := r.from[n.Key]; !ok {
			continue
		}
		msg := strings.TrimSuffix(f.Message, ".")
		level := cmp.Or(f.Level, findings.LevelWarn)
		switch s, ok := fl.reaching(f.Path, f.StartLine, f.RuleID); {
		case ok:
			// The entry's input itself reaches the line: the finding to fix
			// first.
			msg = fmt.Sprintf("%s; input flows to it from %s", msg, fl.describe(s))
			level = findings.LevelError
		case fl.known(f.Path, f.StartLine, f.RuleID):
			msg = fmt.Sprintf("%s; reached from %s, but no entry's input was seen to flow to it", msg,
				g.chain(r, entries, n.Key))
		default:
			msg = fmt.Sprintf("%s; reached from %s", msg, g.chain(r, entries, n.Key))
		}
		out = append(out, findings.Finding{RuleID: reachesPrefix + f.RuleID, Level: level, Category: findings.Security,
			Path: f.Path, StartLine: f.StartLine, EndLine: f.EndLine, Message: msg})
	}

	if usesSQLC(opts) {
		out = append(out, g.rawSQL(r, entries)...)
	}
	out = append(out, g.unreadSecrets()...)
	slices.SortFunc(out, func(a, b findings.Finding) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.StartLine, b.StartLine), strings.Compare(a.RuleID, b.RuleID),
			strings.Compare(a.Message, b.Message))
	})
	return out
}

// usesSQLC reports whether the commit has an sqlc configuration file.
func usesSQLC(opts extract.Options) bool {
	found := false
	_ = extract.WalkFiles(extract.FSOf(opts), opts, func(name string) bool {
		return name == "sqlc.yaml" || name == "sqlc.yml" || name == "sqlc.json"
	}, func(string) error {
		found = true
		return fs.SkipAll
	})
	return found
}

// rawSQL reports the functions an entry point reaches that name a table
// or view in SQL of their own, where the repository writes SQL with sqlc:
// a query that bypasses the reviewed, generated ones.
func (g *graphIndex) rawSQL(r reach, entries []entry) []findings.Finding {
	var out []findings.Finding
	keys := make([]string, 0, len(r.from))
	for k := range r.from {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		var tables []string
		line := 0
		for _, x := range g.out[k] {
			t := g.nodes[x.Dst]
			if x.Kind != "references" || t == nil || t.Kind != "table" && t.Kind != "view" {
				continue
			}
			if !slices.Contains(tables, t.Name) {
				tables = append(tables, t.Name)
			}
			if line == 0 || x.Line > 0 && x.Line < line {
				line = x.Line
			}
		}
		if len(tables) == 0 {
			continue
		}
		n := g.nodes[k]
		if line == 0 {
			line = n.StartLine
		}
		slices.Sort(tables)
		out = append(out, findings.Finding{RuleID: RuleRawSQL, Level: findings.LevelWarn, Category: findings.Security,
			Path: n.path, StartLine: line, EndLine: line,
			Message: fmt.Sprintf("%s writes SQL of its own (on %s) rather than through sqlc; reached from %s",
				n.Name, strings.Join(tables, ", "), g.chain(r, entries, k))})
	}
	return out
}

// secretName matches environment variable names that hold credentials.
var secretName = regexp.MustCompile(`(?i)(^|_)(PASSWORD|PASSWD|PASS|SECRET|TOKEN|API_?KEY|PRIVATE_KEY|CREDENTIALS?|AUTH_KEY)($|_)`)

// unreadSecrets reports secret-named environment variables that
// deployment configuration (not CI's, ciConfig) sets but no code reads: a leftover credential
// kept in every deployment, or a misspelling of the name the code reads.
// Only configuration that also sets a variable the repository's code
// reads counts, so a third-party image's own variables (a database
// container's POSTGRES_PASSWORD) are not reported.
func (g *graphIndex) unreadSecrets() []findings.Finding {
	read := map[string]bool{}
	var readNames []string
	type site struct {
		src, path string
		line      int
	}
	configured := map[string][]site{}
	for k, n := range g.nodes {
		if n.Kind != "env" {
			continue
		}
		for _, x := range g.in[k] {
			src := g.nodes[x.Src]
			if src == nil {
				continue
			}
			switch {
			case x.Kind == "references" && codeLanguages[src.language]:
				if !read[n.Name] {
					read[n.Name] = true
					readNames = append(readNames, n.Name)
				}
			case x.Kind == "configures" && configFile(src):
				configured[n.Name] = append(configured[n.Name], site{x.Src, src.path, x.Line})
			}
		}
	}
	slices.Sort(readNames)
	// ours are the configuring nodes that set something the code reads.
	ours := map[string]bool{}
	for name, sites := range configured {
		if read[name] {
			for _, s := range sites {
				ours[s.src] = true
			}
		}
	}
	var out []findings.Finding
	for name, sites := range configured {
		if read[name] || !secretName.MatchString(name) {
			continue
		}
		sites = slices.DeleteFunc(slices.Clone(sites), func(s site) bool { return !ours[s.src] })
		if len(sites) == 0 {
			continue
		}
		slices.SortFunc(sites, func(a, b site) int { return cmp.Or(strings.Compare(a.path, b.path), cmp.Compare(a.line, b.line)) })
		msg := fmt.Sprintf("%s is set here but no code in the repository reads it", name)
		if len(sites) > 1 {
			msg = fmt.Sprintf("%s is set here and in %d more places, but no code in the repository reads it", name, len(sites)-1)
		}
		if near := nearest(name, readNames); near != "" {
			msg += fmt.Sprintf("; the code reads %s", near)
		} else {
			msg += ": a credential kept where nothing needs it"
		}
		line := max(sites[0].line, 1)
		out = append(out, findings.Finding{RuleID: RuleSecretUnread, Level: findings.LevelWarn, Category: findings.Correctness,
			Path: sites[0].path, StartLine: line, EndLine: line, Message: msg})
	}
	return out
}

// configFile reports whether src, which configures a variable, is in
// deployment configuration (compose, Kubernetes manifests, Helm values,
// dotenv files, a Dockerfile): not code (a test's t.Setenv, a script's
// export for the tool it runs next) and not CI's (ciConfig).
func configFile(src *graphNode) bool {
	if src.flag("test") || ciConfig(src.path) {
		return false
	}
	return !codeLanguages[src.language] || src.language == "dockerfile"
}

// ciConfig reports whether p is CI configuration, whose variables are
// for the CI's actions and tools (a registry token, a signing key), not
// the repository's code.
func ciConfig(p string) bool {
	switch {
	case strings.HasPrefix(p, ".github/"), strings.HasPrefix(p, ".gitlab/"), strings.HasPrefix(p, ".circleci/"),
		strings.HasPrefix(p, ".buildkite/"), strings.HasPrefix(p, ".woodpecker"), strings.HasPrefix(p, ".forgejo/"),
		strings.HasPrefix(p, ".gitea/"), strings.HasPrefix(p, ".drone"), strings.HasPrefix(p, ".tekton/"):
		return true
	}
	switch path.Base(p) {
	case ".gitlab-ci.yml", "Jenkinsfile", "azure-pipelines.yml", "bitbucket-pipelines.yml", ".travis.yml", "cloudbuild.yaml":
		return true
	}
	return false
}

// nearest is the read name closest to name, within two edits, or "".
func nearest(name string, names []string) string {
	best, bestD := "", 3
	for _, n := range names {
		if d := editDistance(strings.ToUpper(name), strings.ToUpper(n), bestD); d < bestD {
			best, bestD = n, d
		}
	}
	return best
}

// editDistance is the Levenshtein distance of a and b, or limit when it is
// at least limit.
func editDistance(a, b string, limit int) int {
	if d := len(a) - len(b); d >= limit || -d >= limit {
		return limit
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		low := cur[0]
		for j := 1; j <= len(b); j++ {
			c := prev[j-1]
			if a[i-1] != b[j-1] {
				c = 1 + min(prev[j-1], prev[j], cur[j-1])
			}
			cur[j] = c
			low = min(low, c)
		}
		if low >= limit {
			return limit
		}
		prev, cur = cur, prev
	}
	return min(prev[len(b)], limit)
}
