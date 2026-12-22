package extract

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Files that change together (docs/decisions/co-change.md). A
// change_pair node in the synthetic file HistoryPath stands for two files
// the history shows changing together; it has a ChangesWith edge to each.
// A "codeboard:mirrors <path>" comment states a pair directly: an
// extracted ChangesWith edge from the marking file to the file it names,
// under the marking file. ChangesWith is not a dependency kind.
const (
	HistoryPath    = codegraph.HistoryPath
	ChangePairKind = codegraph.ChangePairKind
	ChangesWith    = codegraph.ChangesWithKind
	cochangePrefix = "cochange:"
)

// Pair rule thresholds, measured in co-change.md.
const (
	// CoChangeWindow is how many commits (merges aside) the history covers.
	CoChangeWindow = 1000
	// coChangeMinHistory is the fewest counted commits that give pairs.
	coChangeMinHistory = 100
	// coChangeBulk: commits touching more files are not counted.
	coChangeBulk = 50
	// coChangeMinCommits is the fewest shared commits for a pair.
	coChangeMinCommits = 4
	// coChangeMinRatio (percent): shared commits over the commits of the
	// file that changed more, so each file usually changes when the other
	// does. A port, a copy or a translation changes with its original both
	// ways; a design record written beside busy code does not.
	coChangeMinRatio = 50
	// coChangeMinLift: how much more often the files change together than
	// chance would put them in one commit.
	coChangeMinLift = 3
	// coChangeHub: a file with more candidate partners is a hub and gets
	// none.
	coChangeHub = 10
	// coChangeExplained is how many dependency hops (file to file, either
	// direction) make a pair already explained by the graph.
	coChangeExplained = 3
	coChangeMaxConf   = 90
)

// Commit is one commit's diff with its (first) parent: the paths it
// changed, and of those the ones it added, as they are named at the commit
// being extracted (renames followed).
type Commit struct {
	Hash  string
	Paths []string
	Added []string
}

// lockFiles are left out of pairs: they change with every dependency
// bump, beside the manifest that says why.
var lockFiles = map[string]bool{"go.sum": true, "go.work.sum": true, "package-lock.json": true, "npm-shrinkwrap.json": true,
	"yarn.lock": true, "pnpm-lock.yaml": true, "bun.lockb": true, "Cargo.lock": true, "poetry.lock": true, "uv.lock": true,
	"Pipfile.lock": true, "Gemfile.lock": true, "composer.lock": true, "flake.lock": true, "Package.resolved": true,
	"pubspec.lock": true, "mix.lock": true, "packages.lock.json": true}

// CoChange adds the synthetic history file of change pairs to files, from
// history (newest first, at most CoChangeWindow commits counted). A paired
// corpus file no extractor produced gets a bare file node, as a link to it
// would. With no pairs, files are returned unchanged with the reason.
func CoChange(opts Options, files []codegraph.File, history []Commit) ([]codegraph.File, string) {
	for _, f := range files {
		if f.Path == HistoryPath {
			return files, "history pairs already present"
		}
	}
	lang := map[string]string{}
	for _, f := range files {
		if slices.ContainsFunc(f.Nodes, func(n codegraph.Node) bool { return n.Key == f.Path }) {
			lang[f.Path] = f.Language
		}
	}
	fsys := FSOf(opts)
	bare := map[string]bool{} // corpus files without a node, checked once
	inCorpus := func(p string) bool {
		if lockFiles[path.Base(p)] {
			return false
		}
		if _, ok := lang[p]; ok {
			return true
		}
		if ok, done := bare[p]; done {
			return ok
		}
		bare[p] = corpusFile(opts, fsys, p)
		return bare[p]
	}
	if len(history) > CoChangeWindow {
		history = history[:CoChangeWindow]
	}
	count := map[string]int{}
	shared := map[[2]string]int{}
	counted := 0
	var commits [][]string // each counted commit's corpus paths, sorted
	for _, c := range history {
		if len(c.Paths) > coChangeBulk {
			continue
		}
		counted++
		var ps []string
		for _, p := range c.Paths {
			if inCorpus(p) {
				ps = append(ps, p)
			}
		}
		slices.Sort(ps)
		ps = slices.Compact(ps)
		commits = append(commits, ps)
		for i, a := range ps {
			count[a]++
			for _, b := range ps[i+1:] {
				shared[[2]string{a, b}]++
			}
		}
	}
	if counted < coChangeMinHistory {
		return files, fmt.Sprintf("%d commits of history counted, fewer than %d", counted, coChangeMinHistory)
	}
	explained := dependencyReach(files, coChangeExplained)
	type pair struct {
		a, b          string
		commits, conf int
	}
	var cands []pair
	partners := map[string]int{}
	for k, co := range shared {
		a, b := k[0], k[1]
		if co < coChangeMinCommits {
			continue
		}
		more := max(count[a], count[b])
		if co*100 < coChangeMinRatio*more || co*counted < coChangeMinLift*count[a]*count[b] {
			continue
		}
		if explained(a, b) || explained(b, a) {
			continue
		}
		cands = append(cands, pair{a, b, co, min(co*100/more, coChangeMaxConf)})
		partners[a]++
		partners[b]++
	}
	cands = slices.DeleteFunc(cands, func(p pair) bool { return partners[p.a] > coChangeHub || partners[p.b] > coChangeHub })
	// Two files in one directory pair only as each other's one partner
	// there: a copy (Dockerfile and Dockerfile.rootless). Siblings with
	// several are files a change swept through together.
	siblings := map[string]int{}
	for _, p := range cands {
		if path.Dir(p.a) == path.Dir(p.b) {
			siblings[p.a]++
			siblings[p.b]++
		}
	}
	cands = slices.DeleteFunc(cands, func(p pair) bool {
		return path.Dir(p.a) == path.Dir(p.b) && (siblings[p.a] > 1 || siblings[p.b] > 1)
	})
	churn := churnNodes(count, lang)
	if len(cands) == 0 && len(churn) == 0 {
		return files, "no files change together often enough"
	}
	slices.SortFunc(cands, func(x, y pair) int { return cmp.Or(strings.Compare(x.a, y.a), strings.Compare(x.b, y.b)) })
	cands2 := func(ps []pair) [][2]string {
		out := make([][2]string, len(ps))
		for i, p := range ps {
			out[i] = [2]string{p.a, p.b}
		}
		return out
	}
	out := codegraph.File{Path: HistoryPath}
	added := map[string]bool{}
	for _, p := range cands {
		for _, f := range []string{p.a, p.b} {
			if _, ok := lang[f]; !ok && !added[f] {
				added[f] = true
				files = append(files, codegraph.File{Path: f, Nodes: []codegraph.Node{{Key: f, Kind: "file", Name: path.Base(f)}}})
			}
		}
		// Confidence moves in steps of 10, so the file (and its hash) only
		// changes when a pair appears, goes, or moves a step.
		conf := p.conf / 10 * 10
		key := CoChangeKey(p.a, p.b)
		out.Nodes = append(out.Nodes, codegraph.Node{Key: key, Kind: ChangePairKind, Name: p.a + " ↔ " + p.b,
			Attrs: map[string]any{"files": []string{p.a, p.b}, "confidence": conf}})
		for _, f := range []string{p.a, p.b} {
			out.Edges = append(out.Edges, codegraph.Edge{Src: key, Dst: f, Kind: ChangesWith, Provenance: "inferred", Confidence: conf})
		}
	}
	changeSets(&out, cands2(cands), commits)
	out.Nodes = append(out.Nodes, churn...)
	slices.SortFunc(out.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	files = append(files, out)
	slices.SortFunc(files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	return files, ""
}

// Change frequency (docs/decisions/code-complexity.md, "Hotspots"): a
// ChurnKind node in HistoryPath for each extracted file changed in at least
// churnMinCommits of the commits counted, keyed ChurnKey. Its
// attrs.commits is the count rounded down to a power of two, so the history
// file changes only when a file crosses a step, not with every commit. It
// has no edges: the server joins it to the file's declarations by path.
const (
	ChurnKind       = codegraph.ChurnKind
	churnMinCommits = 4
)

// ChurnKey is the churn node key of file p.
func ChurnKey(p string) string { return codegraph.ChurnKey(p) }

// churnNodes are the churn nodes of the files in lang (those an extractor
// produced) from their commit counts, sorted by key.
func churnNodes(count map[string]int, lang map[string]string) []codegraph.Node {
	var out []codegraph.Node
	for p, n := range count {
		if _, ok := lang[p]; !ok || n < churnMinCommits {
			continue
		}
		step := 1
		for step*2 <= n {
			step *= 2
		}
		out = append(out, codegraph.Node{Key: ChurnKey(p), Kind: ChurnKind, Name: p,
			Attrs: map[string]any{"file": p, "commits": step}})
	}
	slices.SortFunc(out, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// corpusFile reports whether p is a regular corpus file outside skipped
// directories, as a bare file node requires.
func corpusFile(opts Options, fsys fs.FS, p string) bool {
	if p == "" || strings.HasPrefix(p, "../") || path.IsAbs(p) {
		return false
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		if SkipDir(d) {
			return false
		}
	}
	if opts.Include != nil && !opts.Include(p) {
		return false
	}
	st, err := fs.Stat(fsys, p)
	return err == nil && st.Mode().IsRegular()
}

// CoChangeKey is the change_pair node key of files a and b.
func CoChangeKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return cochangePrefix + a + "|" + b
}

// documentLanguages are files whose links to each other say nothing about
// keeping them in step: a translation links to its original (README.md to
// README.zh-CN.md), and they still have to change together. A document's
// link to code does explain a pair: the document describes that code.
var documentLanguages = map[string]bool{"markdown": true, "html": true, "mdoc": true}

// dependencyReach reports whether file a reaches file b in at most hops
// dependency edges (codegraph.DependencyKinds), counted between files.
// Links from one document to another don't count (documentLanguages).
func dependencyReach(files []codegraph.File, hops int) func(a, b string) bool {
	dep := map[string]bool{}
	for _, k := range codegraph.DependencyKinds {
		dep[k] = true
	}
	fileOf := map[string]string{}
	for _, f := range files {
		for _, n := range f.Nodes {
			fileOf[n.Key] = f.Path
		}
	}
	doc := map[string]bool{}
	for _, f := range files {
		doc[f.Path] = documentLanguages[f.Language]
	}
	next := map[string]map[string]bool{}
	for _, f := range files {
		for _, e := range f.Edges {
			s, d := fileOf[e.Src], fileOf[e.Dst]
			if !dep[e.Kind] || s == "" || d == "" || s == d || doc[s] && doc[d] {
				continue
			}
			if next[s] == nil {
				next[s] = map[string]bool{}
			}
			next[s][d] = true
		}
	}
	reach := map[string]map[string]bool{}
	return func(a, b string) bool {
		r, ok := reach[a]
		if !ok {
			r = map[string]bool{}
			frontier := []string{a}
			for range hops {
				var nf []string
				for _, x := range frontier {
					for y := range next[x] {
						if !r[y] {
							r[y] = true
							nf = append(nf, y)
						}
					}
				}
				frontier = nf
			}
			reach[a] = r
		}
		return r[b]
	}
}

// Change sets (docs/decisions/code-graph-groups.md): three or more files
// every two of which are a change pair, and which changed all together in
// at least coChangeMinCommits commits, are one change_set node with a
// member edge to each file. Each is a maximal clique of the pair graph
// (Bron-Kerbosch with pivoting; files have at most coChangeHub partners,
// so the graph is sparse). A clique the history never shows changing as a
// whole is left as its pairs.
const (
	ChangeSetKind   = codegraph.ChangeSetKind
	changeSetPrefix = "changeset:"
	maxChangeSet    = 12
)

func changeSets(out *codegraph.File, pairs [][2]string, commits [][]string) {
	adj := map[string]map[string]bool{}
	for _, p := range pairs {
		for _, x := range [][2]string{p, {p[1], p[0]}} {
			if adj[x[0]] == nil {
				adj[x[0]] = map[string]bool{}
			}
			adj[x[0]][x[1]] = true
		}
	}
	var cliques [][]string
	var bk func(r, p, x []string)
	bk = func(r, p, x []string) {
		if len(p) == 0 && len(x) == 0 {
			if len(r) >= 3 && len(r) <= maxChangeSet {
				cliques = append(cliques, slices.Sorted(slices.Values(r)))
			}
			return
		}
		pivot, best := "", -1
		for _, u := range append(slices.Clone(p), x...) {
			n := 0
			for _, v := range p {
				if adj[u][v] {
					n++
				}
			}
			if n > best {
				pivot, best = u, n
			}
		}
		for _, v := range slices.Clone(p) {
			if adj[pivot][v] {
				continue
			}
			var np, nx []string
			for _, w := range p {
				if adj[v][w] {
					np = append(np, w)
				}
			}
			for _, w := range x {
				if adj[v][w] {
					nx = append(nx, w)
				}
			}
			bk(append(slices.Clone(r), v), np, nx)
			p = slices.DeleteFunc(p, func(w string) bool { return w == v })
			x = append(x, v)
		}
	}
	all := make([]string, 0, len(adj))
	for f := range adj {
		all = append(all, f)
	}
	slices.Sort(all)
	bk(nil, all, nil)
	slices.SortFunc(cliques, func(a, b []string) int { return strings.Compare(strings.Join(a, "|"), strings.Join(b, "|")) })
	for _, c := range cliques {
		together, most := 0, 0
		count := map[string]int{}
		for _, ps := range commits {
			n := 0
			for _, f := range c {
				if _, ok := slices.BinarySearch(ps, f); ok {
					n++
					count[f]++
				}
			}
			if n == len(c) {
				together++
			}
		}
		if together < coChangeMinCommits {
			continue
		}
		for _, f := range c {
			most = max(most, count[f])
		}
		// As for pairs: the share of the busiest member's commits that
		// touched the whole set, in steps of 10.
		conf := min(together*100/most, coChangeMaxConf) / 10 * 10
		key := changeSetPrefix + strings.Join(c, "|")
		if len(key) > 1024 {
			sum := sha256.Sum256([]byte(key))
			key = changeSetPrefix + hex.EncodeToString(sum[:])
		}
		name := strings.Join(c, " + ")
		if len(name) > 512 {
			name = fmt.Sprintf("%s + %d other files", c[0], len(c)-1)
		}
		out.Nodes = append(out.Nodes, codegraph.Node{Key: key, Kind: ChangeSetKind, Name: name,
			Attrs: map[string]any{"files": c, "commits": together, "confidence": conf}})
		for _, f := range c {
			out.Edges = append(out.Edges, codegraph.Edge{Src: key, Dst: f, Kind: codegraph.MemberKind, Provenance: "inferred", Confidence: max(conf, 1)})
		}
	}
	sortFile(out)
}
