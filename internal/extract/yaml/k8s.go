package yaml

import (
	"path"
	"regexp"
	"slices"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"vouchersecurity.com/codeboard/internal/codegraph"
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
	labels, selector    map[string]string // pod template labels; a Service's selector
	selLine             int
	refs                []k8sRef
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
	o := &k8sObj{d: d, key: d.rel + "::" + id, kind: kind, name: name, ns: ns}
	if !d.child(d.rel, codegraphNode(o.key, "k8s_resource", name, id, api+" "+kind, "", root.Line, endLine(root))) {
		return
	}
	c.k8s = append(c.k8s, o)
	c.k8sIndex[kind+"/"+name] = append(c.k8sIndex[kind+"/"+name], o)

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
	if kind == "Service" {
		if sel := getPath(root, "spec", "selector"); sel != nil {
			o.selector, o.selLine = strMap(sel), sel.Line
		}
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
		case "scaleTargetRef":
			if kind := strOf(v, "kind"); k8sKind.MatchString(kind) {
				add(kind, v, "name")
			}
		}
		return true
	})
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
		for _, r := range o.refs {
			if strings.ContainsAny(r.name, "{}$") {
				continue
			}
			var all, sameNS, sameFile []*k8sObj
			for _, t := range c.k8sIndex[r.kind+"/"+r.name] {
				if t == o {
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
			switch {
			case len(sameFile) == 1:
				o.d.edge(o.key, sameFile[0].key, "references", codegraph.ProvenanceExtracted, confCertain, r.line)
			case len(sameNS) == 1:
				o.d.edge(o.key, sameNS[0].key, "references", codegraph.ProvenanceExtracted, confCertain, r.line)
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
			if t != o && t.labels != nil && t.ns == o.ns && matches(o.selector, t.labels) {
				pool = append(pool, t)
			}
		}
		pick(o.d, o.key, nearest(o, pool), codegraph.ProvenanceInferred, confUnique, o.selLine)
	}
}

// nearest are the keys of the candidates in o's file, else its directory,
// else all of them, sorted.
func nearest(o *k8sObj, pool []*k8sObj) []string {
	var file, dir, all []string
	for _, t := range pool {
		all = append(all, t.key)
		if t.d == o.d {
			file = append(file, t.key)
		}
		if path.Dir(t.d.rel) == path.Dir(o.d.rel) {
			dir = append(dir, t.key)
		}
	}
	out := all
	if len(file) > 0 {
		out = file
	} else if len(dir) > 0 {
		out = dir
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
		}
	}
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
	for _, dep := range items(get(root, "dependencies")) {
		repo, ok := strings.CutPrefix(strOf(dep, "repository"), "file://")
		if !ok {
			continue
		}
		if dir, ok := fsPath(d.rel, repo); ok {
			d.ref(key, "imports", dir+"/Chart.yaml", strOf(dep, "name"), dep.Line)
		}
	}
}
