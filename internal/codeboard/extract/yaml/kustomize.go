package yaml

import (
	"maps"
	"path"
	"slices"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// kustomize beyond imports: generators are the ConfigMaps and Secrets they
// generate, patches and replacements reference the objects they target,
// and a local helmCharts chart is imported.

// kust is a kustomization, resolved once every file is read.
type kust struct {
	d *doc
	// imports are the files and kustomizations its resources, bases and
	// components name.
	imports []string
	// patches are its patch files, whose objects reference the base
	// objects they patch.
	patches []pending
	// targets are objects it names by kind and name: patch targets and
	// replacements' sources and targets.
	targets []k8sRef
	// component: a kind: Component, whose patches apply to the bases of
	// the kustomizations that include it.
	component bool
	closure   map[string]bool
}

// kustomize records what a kustomization generates, patches and replaces.
func (c *corpus) kustomize(d *doc, root *goyaml.Node, imports []string) {
	k := &kust{d: d, imports: imports, component: strOf(root, "kind") == "Component"}
	c.kusts = append(c.kusts, k)
	for _, gen := range []struct{ field, kind string }{{"configMapGenerator", "ConfigMap"}, {"secretGenerator", "Secret"}} {
		for _, g := range items(get(root, gen.field)) {
			c.generator(d, g, gen.kind)
		}
	}
	addPatch := func(n *goyaml.Node) {
		if s, ok := str(n); ok && !strings.Contains(s, "\n") {
			if t, ok := fsPath(d.rel, s); ok {
				k.patches = append(k.patches, pending{name: t, line: n.Line})
			}
		}
	}
	target := func(t *goyaml.Node) {
		if kind, name := strOf(t, "kind"), strOf(t, "name"); k8sKind.MatchString(kind) && name != "" && !strings.ContainsAny(name, "*?[") {
			k.targets = append(k.targets, k8sRef{kind, name, strOf(t, "namespace"), t.Line})
		}
	}
	for _, it := range items(get(root, "patchesStrategicMerge")) {
		addPatch(it)
	}
	for _, field := range []string{"patches", "patchesJson6902"} {
		for _, it := range items(get(root, field)) {
			if it.Kind != goyaml.MappingNode {
				continue
			}
			target(get(it, "target"))
			addPatch(get(it, "path"))
			// An inline strategic merge patch names its target itself.
			if pn := get(it, "patch"); get(it, "target") == nil && pn != nil {
				if s, ok := str(pn); ok && len(s) < MaxSource {
					if docs, ok := parse([]byte(s)); ok {
						for _, p := range docs {
							if kind, name := strOf(p, "kind"), strOf(get(p, "metadata"), "name"); k8sKind.MatchString(kind) && name != "" {
								k.targets = append(k.targets, k8sRef{kind, name, "", pn.Line})
							}
						}
					}
				}
			}
		}
	}
	for _, r := range items(get(root, "replacements")) {
		target(get(r, "source"))
		for _, t := range items(get(r, "targets")) {
			target(get(t, "select"))
		}
	}
	// helmCharts: a chart under helmGlobals.chartHome (default charts/).
	home := strOf(get(root, "helmGlobals"), "chartHome")
	if home == "" {
		home = "charts"
	}
	for _, h := range items(get(root, "helmCharts")) {
		name := strOf(h, "name")
		if name == "" || strings.ContainsAny(name, "/\\") || strings.Contains(strOf(h, "repo"), "://") {
			continue
		}
		if dir, ok := fsPath(d.rel, path.Join(home, name)); ok {
			if f := c.firstFile(dir, "Chart.yaml"); f != "" {
				d.ref(d.rel, "imports", f, "", h.Line)
			}
		}
	}
}

// generator adds the ConfigMap or Secret a generator generates, and
// references the files it reads (never their contents).
func (c *corpus) generator(d *doc, g *goyaml.Node, kind string) {
	name := strOf(g, "name")
	for _, field := range []string{"files", "envs", "env"} {
		for _, it := range items(get(g, field)) {
			s, ok := str(it)
			if !ok {
				continue
			}
			if _, p, ok := strings.Cut(s, "="); ok && field == "files" {
				s = p // key=path
			}
			if t, ok := fsPath(d.rel, s); ok {
				d.ref(d.rel, "references", t, "", it.Line)
			}
		}
	}
	if name == "" || strings.ContainsAny(name, "{}$/ ") {
		return
	}
	ns := strOf(g, "namespace")
	id := kind + "/" + name
	if ns != "" {
		id = kind + "/" + ns + "/" + name
	}
	o := &k8sObj{d: d, key: d.rel + "::" + id, kind: kind, name: name, ns: ns, line: g.Line, generated: true}
	if !d.child(d.rel, codegraphNode(o.key, "k8s_resource", name, id, "generated "+kind, "", g.Line, endLine(g))) {
		return
	}
	c.k8s = append(c.k8s, o)
	c.k8sIndex[kind+"/"+name] = append(c.k8sIndex[kind+"/"+name], o)
}

// resolveKustomize marks patch files' objects as patches and links them,
// and patch and replacement targets, to the objects of the
// kustomization's bases: extracted for one, ambiguous for two or three.
func (c *corpus) resolveKustomize() {
	byDoc := map[*doc][]*k8sObj{}
	for _, o := range c.k8s {
		byDoc[o.d] = append(byDoc[o.d], o)
	}
	byFile := map[string]*kust{}
	for _, k := range c.kusts {
		byFile[k.d.rel] = k
	}
	dirDocs := map[string][]string{}
	for _, d := range c.docs {
		dirDocs[path.Dir(d.rel)] = append(dirDocs[path.Dir(d.rel)], d.rel)
	}
	type patched struct {
		o     *k8sObj
		cands []string
		prov  string
		conf  int
	}
	var links []patched
	// patchFiles are every kustomization's patch files: their objects
	// are never the base objects patches target.
	patchFiles := map[string]bool{}
	for _, k := range c.kusts {
		k.closure = c.closure(k, byFile, dirDocs)
		for _, p := range k.patches {
			patchFiles[p.name] = true
		}
	}
	// A component's base is what the kustomizations including it include.
	compBase := map[*kust]map[string]bool{}
	for _, k := range c.kusts {
		for f := range k.closure {
			if x := byFile[f]; x != nil && x != k && x.component {
				if compBase[x] == nil {
					compBase[x] = map[string]bool{}
				}
				for g := range k.closure {
					compBase[x][g] = true
				}
			}
		}
	}
	for _, k := range c.kusts {
		base := maps.Clone(k.closure)
		// A component nothing includes: its targets' nearest copies,
		// inferred.
		loose := false
		if k.component {
			if b := compBase[k]; b != nil {
				maps.Copy(base, b)
			} else {
				loose = true
			}
		}
		prov, conf := codegraph.ProvenanceExtracted, confCertain
		if loose {
			prov, conf = codegraph.ProvenanceInferred, confUnique
		}
		var pf []*doc // its patch files
		for _, p := range k.patches {
			if pd := c.byPath[p.name]; pd != nil {
				pf = append(pf, pd)
				delete(base, pd.rel)
			}
		}
		// cands are the base objects of a kind and name.
		cands := func(kind, name string) []string {
			var pool []*k8sObj
			for _, t := range c.k8sIndex[kind+"/"+name] {
				if (loose || base[t.d.rel]) && !patchFiles[t.d.rel] {
					pool = append(pool, t)
				}
			}
			if loose {
				return nearestKeys(k.d.rel, pool)
			}
			out := make([]string, 0, len(pool))
			for _, t := range pool {
				out = append(out, t.key)
			}
			slices.Sort(out)
			return out
		}
		// A patch file's object patches the base object of its kind and
		// name; with none, it is an object of its own.
		for _, pd := range pf {
			for _, o := range byDoc[pd] {
				if cs := cands(o.kind, o.name); len(cs) > 0 {
					links = append(links, patched{o, cs, prov, conf})
				}
			}
		}
		for _, t := range k.targets {
			pick(k.d, k.d.rel, cands(t.kind, t.name), prov, conf, t.line)
		}
	}
	for _, l := range links {
		l.o.patch = true
		pick(l.o.d, l.o.key, l.cands, l.prov, l.conf, l.o.line)
	}
}

// closure is the set of files a kustomization includes: its own, and those
// of the resources, bases and components it imports, transitively.
func (c *corpus) closure(k *kust, byFile map[string]*kust, dirDocs map[string][]string) map[string]bool {
	seen := map[string]bool{k.d.rel: true}
	queue := slices.Clone(k.imports)
	for len(queue) > 0 && len(seen) < 10000 {
		f := queue[0]
		queue = queue[1:]
		if seen[f] {
			continue
		}
		seen[f] = true
		if x := byFile[f]; x != nil {
			queue = append(queue, x.imports...)
		}
		// A directory without a kustomization: its YAML files.
		queue = append(queue, dirDocs[f]...)
	}
	return seen
}

// gitOps imports the directory an Argo CD Application or a Flux
// Kustomization or HelmRelease deploys, when the corpus has it: its
// kustomization or chart, inferred, since the repository URL cannot be
// checked against this repository.
func (o *k8sObj) gitOps(root *goyaml.Node) {
	group, _, _ := strings.Cut(o.api, "/")
	spec := get(root, "spec")
	var paths []*goyaml.Node
	switch {
	case o.kind == "Application" && group == "argoproj.io":
		paths = append(paths, get(get(spec, "source"), "path"))
		for _, s := range items(get(spec, "sources")) {
			paths = append(paths, get(s, "path"))
		}
	case o.kind == "ApplicationSet" && group == "argoproj.io":
		paths = append(paths, getPath(spec, "template", "spec", "source", "path"))
	case o.kind == "Kustomization" && strings.HasPrefix(group, "kustomize.toolkit.fluxcd.io"):
		paths = append(paths, get(spec, "path"))
	case o.kind == "HelmRelease" && strings.HasPrefix(group, "helm.toolkit.fluxcd.io"):
		cs := getPath(spec, "chart", "spec")
		if k := strOf(get(cs, "sourceRef"), "kind"); k == "GitRepository" || k == "Bucket" {
			paths = append(paths, get(cs, "chart"))
		}
	}
	for _, n := range paths {
		s, ok := str(n)
		if !ok {
			continue
		}
		dir, ok := joinPath(".", strings.TrimPrefix(s, "./"))
		if s == "." || s == "./" {
			dir, ok = ".", true
		}
		if !ok || !o.d.c.isDir(dir) {
			continue
		}
		target := o.d.c.firstFile(dir, "kustomization.yaml", "kustomization.yml", "Kustomization", "Chart.yaml")
		if target == "" {
			target = dir
		}
		o.d.refs = append(o.d.refs, extract.Ref{Src: o.key, Kind: "imports", Line: n.Line, Path: target, Inferred: true})
	}
}
