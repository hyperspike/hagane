package yaml

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rego"
)

// Kubernetes manifests, kustomizations and Helm charts.

var k8sKind = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)

// clusterScoped kinds have no namespace, so names match across the
// cluster.
var clusterScoped = map[string]bool{"ClusterRole": true, "ClusterRoleBinding": true, "Namespace": true,
	"PersistentVolume": true, "StorageClass": true, "CustomResourceDefinition": true, "PriorityClass": true,
	"IngressClass": true, "Node": true, "ValidatingWebhookConfiguration": true, "MutatingWebhookConfiguration": true,
	"ClusterIssuer": true}

// k8sObj is a manifest object.
type k8sObj struct {
	d                   *doc
	key, kind, name, ns string
	api                 string // apiVersion
	line                int
	// generated: a kustomize generator's ConfigMap or Secret, whose name
	// gets a hash suffix. patch: an object of a patch file.
	generated, patch bool
	labels, selector map[string]string // pod template labels; a Service's selector
	selLine          int
	refs             []k8sRef
}

// k8sRef is a by-name reference from an object.
type k8sRef struct {
	kind, name, ns string
	line           int
}

// k8sDoc adds a node for a manifest object (each item of a List).
func (c *corpus) k8sDoc(d *doc, root *goyaml.Node, depth int) {
	kind, api := strOf(root, "kind"), strOf(root, "apiVersion")
	if !k8sKind.MatchString(kind) || api == "" || depth > 2 {
		return
	}
	if its := get(root, "items"); strings.HasSuffix(kind, "List") && its != nil && its.Kind == goyaml.SequenceNode {
		for _, it := range items(get(root, "items")) {
			if it.Kind == goyaml.MappingNode {
				c.k8sDoc(d, it, depth+1)
			}
		}
		return
	}
	meta := get(root, "metadata")
	name, ns := strOf(meta, "name"), strOf(meta, "namespace")
	if name == "" || strings.ContainsAny(name, "{}$/ ") || strings.ContainsAny(ns, "{}$/ ") {
		return
	}
	if clusterScoped[kind] {
		ns = ""
	}
	id := kind + "/" + name
	if ns != "" {
		id = kind + "/" + ns + "/" + name
	}
	o := &k8sObj{d: d, key: d.rel + "::" + id, kind: kind, name: name, ns: ns, api: api, line: root.Line}
	if !d.child(d.rel, codegraphNode(o.key, "k8s_resource", name, id, api+" "+kind, "", root.Line, endLine(root))) {
		return
	}
	c.k8s = append(c.k8s, o)
	c.k8sIndex[kind+"/"+name] = append(c.k8sIndex[kind+"/"+name], o)
	if kind == "ConstraintTemplate" {
		c.constraintTemplate(o, root)
	}
	if kind == "CustomResourceDefinition" {
		c.crd(o, root)
	}
	o.gitOps(root)
	if kind == "PrometheusRule" {
		d.promRules(o.key, o.key+"/", getPath(root, "spec", "groups"))
	}

	tmpl := getPath(root, "spec", "template")
	if kind == "CronJob" {
		tmpl = getPath(root, "spec", "jobTemplate", "spec", "template")
	}
	switch {
	case kind == "Pod":
		o.labels = strMap(get(meta, "labels"))
	case tmpl != nil:
		o.labels = strMap(getPath(tmpl, "metadata", "labels"))
	}
	// Selectors of pods: a Service's, a NetworkPolicy's and a
	// PodDisruptionBudget's (an empty one selects every pod, so is none).
	var sel *goyaml.Node
	switch kind {
	case "Service":
		sel = getPath(root, "spec", "selector")
	case "NetworkPolicy":
		sel = getPath(root, "spec", "podSelector", "matchLabels")
	case "PodDisruptionBudget":
		sel = getPath(root, "spec", "selector", "matchLabels")
	case "APIService":
		if s := getPath(root, "spec", "service"); s != nil {
			o.refs = append(o.refs, svcRef(s, ns))
		}
	}
	if sel != nil {
		o.selector, o.selLine = strMap(sel), sel.Line
	}
	if kind == "RoleBinding" || kind == "ClusterRoleBinding" {
		if rr := get(root, "roleRef"); rr != nil {
			if k, n := strOf(rr, "kind"), strOf(rr, "name"); k != "" && n != "" {
				o.refs = append(o.refs, k8sRef{k, n, ns, rr.Line})
			}
		}
		for _, s := range items(get(root, "subjects")) {
			if strOf(s, "kind") == "ServiceAccount" && strOf(s, "name") != "" {
				sns := strOf(s, "namespace")
				if sns == "" {
					sns = ns
				}
				o.refs = append(o.refs, k8sRef{"ServiceAccount", strOf(s, "name"), sns, s.Line})
			}
		}
	}
	for _, p := range pairs(root) {
		if p.k.Value != "metadata" {
			o.walkRefs(p.v)
		}
	}
}

// constraintTemplate extracts a Gatekeeper ConstraintTemplate's Rego
// (spec.targets[].rego and libs) and records the constraint kind it
// declares: objects of that kind reference the template.
func (c *corpus) constraintTemplate(o *k8sObj, root *goyaml.Node) {
	if k := strOf(getPath(root, "spec", "crd", "spec", "names"), "kind"); k8sKind.MatchString(k) {
		c.templates[k] = append(c.templates[k], o)
	}
	embed := func(n *goyaml.Node, prefix string) {
		if n = deref(n); n == nil || n.Kind != goyaml.ScalarNode || n.Value == "" {
			return
		}
		base := n.Line - 1 // the Rego's first line is the scalar's
		if n.Style&(goyaml.LiteralStyle|goyaml.FoldedStyle) != 0 {
			base = n.Line // after the | line
		}
		nodes, edges, refs := rego.Embedded(o.d.rel, o.key, o.key+"/"+prefix+"/", n.Value, base)
		for _, x := range nodes {
			o.d.node(x)
		}
		for _, e := range edges {
			o.d.edge(e.Src, e.Dst, e.Kind, e.Provenance, e.Confidence, e.Line)
		}
		o.d.refs = append(o.d.refs, refs...)
	}
	for i, t := range items(getPath(root, "spec", "targets")) {
		sfx := ""
		if i > 0 {
			sfx = strconv.Itoa(i)
		}
		embed(get(t, "rego"), "rego"+sfx)
		for j, l := range items(get(t, "libs")) {
			embed(l, "lib"+sfx+"."+strconv.Itoa(j))
		}
	}
}

// walkRefs collects references to other objects by name under n.
func (o *k8sObj) walkRefs(n *goyaml.Node) {
	add := func(kind string, v *goyaml.Node, field string) {
		if s, ok := str(get(v, field)); ok && s != "" {
			o.refs = append(o.refs, k8sRef{kind, s, o.ns, v.Line})
		}
	}
	walkPairs(n, func(k, v *goyaml.Node) bool {
		switch k.Value {
		case "configMapRef", "configMapKeyRef", "configMap":
			add("ConfigMap", v, "name")
		case "secretRef", "secretKeyRef":
			add("Secret", v, "name")
		case "secret":
			add("Secret", v, "secretName")
			add("Secret", v, "name")
		case "persistentVolumeClaim":
			add("PersistentVolumeClaim", v, "claimName")
		case "containers", "initContainers", "ephemeralContainers":
			// What each container runs: a program's command.
			for _, it := range items(v) {
				if line := extract.ContainerCommand(words(get(it, "command")), words(get(it, "args"))); line != "" {
					o.d.refs = append(o.d.refs, extract.Ref{Src: o.key, Kind: "references", Line: it.Line, Command: line})
				}
			}
		case "image":
			// A container's image references the Dockerfile building it.
			if s, ok := str(v); ok && v.Kind == goyaml.ScalarNode {
				o.d.refs = append(o.d.refs, extract.Ref{Src: o.key, Kind: "references", Line: v.Line, Image: s})
			}
		case "imagePullSecrets":
			for _, it := range items(v) {
				add("Secret", it, "name")
			}
		case "serviceAccountName", "serviceAccount", "serviceName":
			if s, ok := str(v); ok && s != "" {
				kind := "ServiceAccount"
				if k.Value == "serviceName" {
					kind = "Service" // a StatefulSet's or v1beta1 Ingress backend's
				}
				o.refs = append(o.refs, k8sRef{kind, s, o.ns, v.Line})
			}
		case "backend", "defaultBackend":
			add("Service", get(v, "service"), "name")
		case "env":
			// A container's variables; envFrom names a ConfigMap or
			// Secret instead, handled above.
			if v.Kind == goyaml.SequenceNode {
				o.d.envSets(o.key, v)
			}
		case "clientConfig":
			// An admission or conversion webhook's service.
			if svc := get(v, "service"); svc != nil && strOf(svc, "name") != "" {
				o.refs = append(o.refs, svcRef(svc, o.ns))
			}
		case "parentRefs", "backendRefs":
			// Gateway API routes: Gateways they attach to and the
			// Services they route to, by default.
			def := "Gateway"
			if k.Value == "backendRefs" {
				def = "Service"
			}
			for _, it := range items(v) {
				kind := strOf(it, "kind")
				if kind == "" {
					kind = def
				}
				if n := strOf(it, "name"); k8sKind.MatchString(kind) && n != "" {
					ns := strOf(it, "namespace")
					if ns == "" {
						ns = o.ns
					}
					o.refs = append(o.refs, k8sRef{kind, n, ns, it.Line})
				}
			}
			return false
		case "scaleTargetRef":
			if kind := strOf(v, "kind"); k8sKind.MatchString(kind) {
				add(kind, v, "name")
			}
		}
		return true
	})
}

// svcRef references the Service a {name, namespace} mapping names.
func svcRef(s *goyaml.Node, ns string) k8sRef {
	if n := strOf(s, "namespace"); n != "" {
		ns = n
	}
	return k8sRef{"Service", strOf(s, "name"), ns, s.Line}
}

func strMap(m *goyaml.Node) map[string]string {
	out := map[string]string{}
	for _, p := range pairs(m) {
		if s, ok := str(p.v); ok {
			out[p.k.Value] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// resolveK8s links references by name: the one candidate in the same file
// and namespace, else in the same namespace anywhere, is extracted; one
// candidate in any namespace is inferred; two or three are ambiguous,
// preferring those in the referrer's directory. A Service's selector links
// to the workloads whose pod labels it matches, inferred.
func (c *corpus) resolveK8s() {
	for _, o := range c.k8s {
		c.customResource(o)
		// A Gatekeeper constraint references its template.
		if ts := c.templates[o.kind]; o.kind != "ConstraintTemplate" && len(ts) > 0 {
			prov, conf := codegraph.ProvenanceExtracted, confCertain
			if len(ts) > 1 {
				prov, conf = codegraph.ProvenanceAmbiguous, confAmbig
			}
			for _, t := range ts[:min(len(ts), maxAmbiguous)] {
				o.d.edge(o.key, t.key, "references", prov, conf, 0)
			}
		}
		for _, r := range o.refs {
			if strings.ContainsAny(r.name, "{}$") {
				continue
			}
			var all, sameNS, sameFile []*k8sObj
			for _, t := range c.k8sIndex[r.kind+"/"+r.name] {
				if t == o || t.patch {
					continue
				}
				all = append(all, t)
				if clusterScoped[r.kind] || t.ns == r.ns {
					sameNS = append(sameNS, t)
					if t.d == o.d {
						sameFile = append(sameFile, t)
					}
				}
			}
			// A generated ConfigMap's real name has a hash suffix.
			certain := func(t *k8sObj) {
				if t.generated {
					o.d.edge(o.key, t.key, "references", codegraph.ProvenanceInferred, confUnique, r.line)
					return
				}
				o.d.edge(o.key, t.key, "references", codegraph.ProvenanceExtracted, confCertain, r.line)
			}
			switch {
			case len(sameFile) == 1:
				certain(sameFile[0])
			case len(sameNS) == 1:
				certain(sameNS[0])
			default:
				pool := sameNS
				if len(pool) == 0 {
					pool = all
				}
				pick(o.d, o.key, nearest(o, pool), codegraph.ProvenanceInferred, confUnique, r.line)
			}
		}
		if len(o.selector) == 0 {
			continue
		}
		var pool []*k8sObj
		for _, t := range c.k8s {
			if t != o && !t.patch && t.labels != nil && t.ns == o.ns && matches(o.selector, t.labels) {
				pool = append(pool, t)
			}
		}
		pick(o.d, o.key, nearest(o, pool), codegraph.ProvenanceInferred, confUnique, o.selLine)
	}
}

// nearest are the keys of the candidates in o's file, else in the
// nearest directory up from o's that holds any (a copy of the base next
// to an overlay, not one in release/), sorted.
func nearest(o *k8sObj, pool []*k8sObj) []string {
	return nearestKeys(o.d.rel, pool)
}

func nearestKeys(from string, pool []*k8sObj) []string {
	var out []string
	for _, t := range pool {
		if t.d.rel == from {
			out = append(out, t.key)
		}
	}
	for dir := path.Dir(from); len(out) == 0; dir = path.Dir(dir) {
		for _, t := range pool {
			if d := path.Dir(t.d.rel); dir == "." || d == dir || strings.HasPrefix(d, dir+"/") {
				out = append(out, t.key)
			}
		}
		if dir == "." {
			break
		}
	}
	slices.Sort(out)
	return out
}

func matches(sel, labels map[string]string) bool {
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// kustomization imports the resources, bases, components and patches a
// kustomization.yaml names.
func (d *doc) kustomization(root *goyaml.Node) {
	var imports []string
	for _, field := range []string{"resources", "bases", "components", "patchesStrategicMerge", "patches", "patchesJson6902", "crds"} {
		for _, it := range items(get(root, field)) {
			if it.Kind == goyaml.MappingNode {
				it = get(it, "path")
			}
			s, ok := str(it)
			if !ok || strings.Contains(s, "\n") || strings.Contains(s, "?") {
				continue
			}
			t, ok := fsPath(d.rel, s)
			if !ok {
				continue
			}
			if d.c.isDir(t) {
				if k := d.c.firstFile(t, "kustomization.yaml", "kustomization.yml", "Kustomization"); k != "" {
					t = k
				}
			}
			d.ref(d.rel, "imports", t, "", it.Line)
			if field == "resources" || field == "bases" || field == "components" {
				imports = append(imports, t)
			}
		}
	}
	d.c.kustomize(d, root, imports)
	// images: overrides name the images the bases run.
	for _, it := range items(get(root, "images")) {
		img := strOf(it, "newName")
		if img == "" {
			img = strOf(it, "name")
		}
		if img != "" {
			d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: "references", Line: it.Line, Image: img})
		}
	}
}

// skaffold declares the images a skaffold.yaml builds: each artifact's
// image from its context's Dockerfile (docker.dockerfile, default
// Dockerfile). Profiles' artifacts count too.
func (d *doc) skaffold(root *goyaml.Node) {
	builds := []*goyaml.Node{get(root, "build")}
	for _, p := range items(get(root, "profiles")) {
		builds = append(builds, get(p, "build"))
	}
	for _, b := range builds {
		for _, a := range items(get(b, "artifacts")) {
			img, ctx := strOf(a, "image"), strOf(a, "context")
			if img == "" {
				continue
			}
			if ctx == "" {
				ctx = "."
			}
			dir, ok := fsPath(d.rel, ctx)
			if path.Clean(ctx) == "." {
				dir, ok = path.Dir(d.rel), true
			}
			if !ok {
				continue
			}
			file := strOf(get(a, "docker"), "dockerfile")
			if file == "" {
				file = "Dockerfile"
			}
			if df, ok := joinPath(dir, file); ok {
				d.ref(d.rel, "references", df, "", a.Line)
				d.refs = append(d.refs, extract.Ref{Src: d.rel, Path: df, Context: dir},
					extract.Ref{Src: d.rel, Path: df, Image: img})
			}
		}
	}
}

// helmValues references the images a chart's values set: `image:` as a
// string, or as a mapping of registry and repository.
func (d *doc) helmValues(root *goyaml.Node) {
	walkPairs(root, func(k, v *goyaml.Node) bool {
		if k.Value != "image" {
			return true
		}
		v = deref(v)
		img := ""
		switch v.Kind {
		case goyaml.ScalarNode:
			img = v.Value
		case goyaml.MappingNode:
			if img = strOf(v, "repository"); img != "" {
				if reg := strOf(v, "registry"); reg != "" {
					img = reg + "/" + img
				}
			}
		}
		if img != "" {
			d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: "references", Line: v.Line, Image: img})
		}
		return false
	})
}

// chart adds a Helm chart node and imports its file:// dependencies'
// charts.
func (d *doc) chart(root *goyaml.Node) {
	name := strOf(root, "name")
	if name == "" || strOf(root, "apiVersion") == "" || strings.ContainsAny(name, "{}$/ ") {
		return
	}
	key := d.rel + "::" + name
	sig := strings.TrimSpace("chart " + name + " " + strOf(root, "version"))
	if !d.child(d.rel, codegraphNode(key, "chart", name, name, sig, firstParagraph(strOf(root, "description")), root.Line, endLine(root))) {
		return
	}
	d.c.charts[name] = append(d.c.charts[name], path.Dir(d.rel))
	for _, dep := range items(get(root, "dependencies")) {
		repo, ok := strings.CutPrefix(strOf(dep, "repository"), "file://")
		if !ok {
			if n := strOf(dep, "name"); n != "" {
				d.c.depNames[path.Dir(d.rel)] = append(d.c.depNames[path.Dir(d.rel)], n)
			}
			continue
		}
		if dir, ok := fsPath(d.rel, repo); ok {
			d.ref(key, "imports", dir+"/Chart.yaml", strOf(dep, "name"), dep.Line)
			d.c.deps[path.Dir(d.rel)] = append(d.c.deps[path.Dir(d.rel)], dir)
		}
	}
}
