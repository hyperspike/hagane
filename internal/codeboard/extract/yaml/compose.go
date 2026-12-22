package yaml

import (
	"path"
	"regexp"
	"slices"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Docker Compose files.

var (
	composeName = regexp.MustCompile(`^(?:docker-)?compose(?:\.[^/]+)?\.ya?ml$`)
	// imageRef is a plain image reference. Anything else (interpolated,
	// odd) stays out of signatures.
	imageRef = regexp.MustCompile(`^(?:[a-z0-9.-]+(?::[0-9]+)?/)?[a-z0-9._/-]+(?::[A-Za-z0-9._-]{1,128})?(?:@sha256:[a-f0-9]{64})?$`)
)

func isComposeName(base string) bool { return composeName.MatchString(base) }

func (d *doc) compose(root *goyaml.Node) {
	for _, inc := range items(get(root, "include")) {
		ps := []*goyaml.Node{inc}
		if inc.Kind == goyaml.MappingNode {
			ps = items(get(inc, "path"))
		}
		for _, p := range ps {
			if t, ok := fsPath(d.rel, p.Value); ok && p.Kind == goyaml.ScalarNode {
				d.ref(d.rel, "imports", t, "", p.Line)
			}
		}
	}
	d.composeObjectNodes(root)
	d.services = map[string]bool{}
	svcs := pairs(get(root, "services"))
	for _, s := range svcs {
		d.services[s.k.Value] = true
	}
	for _, s := range svcs {
		key := d.rel + "::services." + s.k.Value
		v := deref(s.v)
		var sig string
		if img := strOf(v, "image"); imageRef.MatchString(img) {
			sig = "image " + img
		} else if b := get(v, "build"); b != nil && sig == "" {
			sig = "build"
		}
		if !d.child(d.rel, codegraphNode(key, "service", s.k.Value, "services."+s.k.Value, sig, "", s.k.Line, endLine(s.v))) {
			continue
		}
		for _, n := range names(get(v, "depends_on")) {
			d.deps = append(d.deps, pending{src: key, name: n.name, line: n.line})
		}
		img := strOf(v, "image")
		if df := d.build(key, get(v, "build")); df != "" && img != "" {
			// image with build names the image the build produces.
			d.refs = append(d.refs, extract.Ref{Src: key, Path: df, Image: img})
		} else if img != "" && get(v, "build") == nil {
			d.refs = append(d.refs, extract.Ref{Src: key, Kind: "references", Line: get(v, "image").Line, Image: img})
		}
		d.envSets(key, get(v, "environment"))
		d.serviceObjects(key, v)
		for _, ef := range items(get(v, "env_file")) {
			if ef.Kind == goyaml.MappingNode {
				ef = get(ef, "path")
			}
			if p, ok := str(ef); ok {
				if t, ok := fsPath(d.rel, p); ok {
					d.ref(key, "references", t, "", ef.Line)
				}
			}
		}
		for _, vol := range items(get(v, "volumes")) {
			src, line := "", vol.Line
			switch vol.Kind {
			case goyaml.ScalarNode:
				src, _, _ = strings.Cut(vol.Value, ":")
			case goyaml.MappingNode:
				if strOf(vol, "type") == "bind" {
					src = strOf(vol, "source")
				}
			}
			if strings.HasPrefix(src, ".") {
				if t, ok := fsPath(d.rel, src); ok {
					d.ref(key, "references", t, "", line)
				}
			}
		}
		if ext := get(v, "extends"); ext != nil {
			svc, file := ext.Value, ""
			if ext.Kind == goyaml.MappingNode {
				svc, file = strOf(ext, "service"), strOf(ext, "file")
			}
			switch t, ok := fsPath(d.rel, file); {
			case file == "" && svc != "":
				if dst := d.rel + "::services." + svc; d.services[svc] {
					d.edge(key, dst, "references", codegraph.ProvenanceExtracted, confCertain, ext.Line)
				}
			case ok:
				// The fragment names the service node, else the file.
				d.ref(key, "references", t, "services."+svc, ext.Line)
			}
		}
	}
	d.composeInterpolation(root)
	d.composeHosts(root)
	d.composeCommands(root)
}

// contextDir resolves a build context relative to the Compose file. Unlike
// a file path it may be the repository root itself (context: ../.. from
// deploy/lan), but never outside it.
func contextDir(from, ctx string) (string, bool) {
	if t := path.Join(path.Dir(from), strings.TrimSpace(ctx)); t == "." && !strings.ContainsAny(ctx, "$\\") && !path.IsAbs(ctx) {
		return ".", true
	}
	return fsPath(from, ctx)
}

// build references the Dockerfile a service builds, and returns it.
func (d *doc) build(key string, b *goyaml.Node) string {
	if b == nil {
		return ""
	}
	ctx, file := ".", "Dockerfile"
	if s, ok := str(b); ok {
		ctx = s
	} else if b.Kind == goyaml.MappingNode {
		if c := strOf(b, "context"); c != "" {
			ctx = c
		}
		if get(b, "dockerfile_inline") != nil {
			return ""
		}
		if f := strOf(b, "dockerfile"); f != "" {
			file = f
		}
	} else {
		return ""
	}
	dir, ok := contextDir(d.rel, ctx)
	if !ok {
		return ""
	}
	if t, ok := joinPath(dir, file); ok {
		d.ref(key, "references", t, "", b.Line)
		// The Dockerfile's COPY sources are relative to this context.
		d.refs = append(d.refs, extract.Ref{Src: key, Path: t, Context: dir})
		// build.target names a stage.
		if tg := strOf(b, "target"); tg != "" && b.Kind == goyaml.MappingNode {
			d.ref(key, "references", t, tg, get(b, "target").Line)
		}
		return t
	}
	return ""
}

// resolveCompose links depends_on to services: in the same file
// (extracted), else in the other Compose files of the directory, which
// Compose merges with -f (inferred when one has it).
func (c *corpus) resolveCompose() {
	for _, d := range c.docs {
		for _, p := range d.deps {
			if d.services[p.name] {
				d.edge(p.src, d.rel+"::services."+p.name, "references", codegraph.ProvenanceExtracted, confCertain, p.line)
				continue
			}
			var cands []string
			for _, o := range c.docs {
				if o != d && o.services[p.name] && path.Dir(o.rel) == path.Dir(d.rel) {
					cands = append(cands, o.rel+"::services."+p.name)
				}
			}
			slices.Sort(cands)
			pick(d, p.src, cands, codegraph.ProvenanceInferred, confUnique, p.line)
		}
		d.deps = nil
	}
}
