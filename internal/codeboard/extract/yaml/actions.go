package yaml

import (
	"path"
	"regexp"
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// GitHub Actions workflows and actions.

// interpreters are commands whose first operand is the script they run.
var interpreters = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true,
	"source": true, ".": true, "python": true, "python3": true, "perl": true, "ruby": true, "node": true, "pwsh": true}

// scriptPath is what a run line's script operand must look like: a
// relative path with an extension or a directory.
var scriptPath = regexp.MustCompile(`^(?:\./)?[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*$`)

func (d *doc) workflow(root *goyaml.Node) {
	d.nodes[0].Summary = clip(strings.TrimSpace(strOf(root, "name")), maxSummary)
	var on []string
	for _, t := range names(get(root, "on")) {
		on = append(on, t.name)
	}
	if len(on) > 0 {
		d.nodes[0].Signature = "on " + strings.Join(on, ", ")
	}
	d.envSets(d.rel, get(root, "env"))
	jobs := pairs(get(root, "jobs"))
	for _, j := range jobs {
		key := d.rel + "::jobs." + j.k.Value
		v := deref(j.v)
		if !d.child(d.rel, codegraphNode(key, "job", j.k.Value, "jobs."+j.k.Value, "",
			strings.TrimSpace(strOf(v, "name")), j.k.Line, endLine(j.v))) {
			continue
		}
		// A job calling a reusable workflow in this repository.
		if t, ok := rootPath(strOf(v, "uses")); ok {
			d.ref(key, "imports", t, "", get(v, "uses").Line)
		}
		d.envSets(key, get(v, "env"))
		d.steps(key, "jobs."+j.k.Value, v)
	}
	for _, j := range jobs {
		key := d.rel + "::jobs." + j.k.Value
		if _, ok := d.index[key]; !ok {
			continue
		}
		for _, n := range names(get(j.v, "needs")) {
			if dst := d.rel + "::jobs." + n.name; d.has(dst) {
				d.edge(key, dst, "references", codegraph.ProvenanceExtracted, confCertain, n.line)
			}
		}
	}
}

// steps adds a node per step with an id, under owner, and the actions and
// scripts steps use. Steps without an id have no stable key, so their
// edges come from owner.
func (d *doc) steps(owner, qual string, v *goyaml.Node) {
	wd := strOf(v, "working-directory")
	if wd == "" {
		wd = strOf(getPath(v, "defaults", "run"), "working-directory")
	}
	// docker/metadata-action steps name the images build-push-action tags.
	meta := map[string][]string{}
	var anyMeta []string
	for _, s := range items(get(v, "steps")) {
		if strings.HasPrefix(strOf(s, "uses"), "docker/metadata-action@") {
			imgs := listValue(strOf(get(s, "with"), "images"))
			meta[strOf(s, "id")] = imgs
			anyMeta = append(anyMeta, imgs...)
		}
	}
	for _, s := range items(get(v, "steps")) {
		src := owner
		if id := strOf(s, "id"); id != "" && !strings.Contains(id, "${{") {
			key := d.rel + "::" + qual + ".steps." + id
			if d.child(owner, codegraphNode(key, "step", id, qual+".steps."+id, "",
				strings.TrimSpace(strOf(s, "name")), s.Line, endLine(s))) {
				src = key
			}
		}
		d.envSets(src, get(s, "env"))
		if u := get(s, "uses"); u != nil {
			if t, ok := rootPath(u.Value); ok {
				if a := d.c.firstFile(t, "action.yml", "action.yaml"); a != "" {
					t = a
				}
				d.ref(src, "imports", t, "", u.Line)
			}
		}
		if strings.HasPrefix(strOf(s, "uses"), "docker/build-push-action@") {
			d.buildPush(src, get(s, "with"), meta, anyMeta)
		}
		if r := get(s, "run"); r != nil {
			dir := strOf(s, "working-directory")
			if dir == "" {
				dir = wd
			}
			d.runScripts(src, dir, r)
			d.runBuilds(src, dir, r)
		}
	}
}

// listValue splits an action input list: lines or commas.
func listValue(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' }) {
		if f = strings.TrimSpace(f); f != "" {
			// metadata-action allows "name=ghcr.io/x/y,enable=..." entries.
			f = strings.TrimPrefix(f, "name=")
			out = append(out, f)
		}
	}
	return out
}

var metaTags = regexp.MustCompile(`\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.tags\s*\}\}`)

// buildPush references the Dockerfile docker/build-push-action builds and
// declares the images it tags (literal tags, or a metadata-action step's
// images).
func (d *doc) buildPush(src string, with *goyaml.Node, meta map[string][]string, anyMeta []string) {
	ctx := strOf(with, "context")
	if ctx == "" || strings.Contains(ctx, "${{") {
		ctx = "."
	}
	dir, ok := joinPath(".", ctx)
	if !ok {
		return
	}
	file := strOf(with, "file")
	var df string
	if file == "" {
		df, ok = joinPath(dir, "Dockerfile")
	} else {
		df, ok = joinPath(".", file) // relative to the workspace, not the context
	}
	if !ok || strings.Contains(df, "${{") {
		return
	}
	line := with.Line
	d.ref(src, "references", df, "", line)
	d.refs = append(d.refs, extract.Ref{Src: src, Path: df, Context: dir})
	var imgs []string
	tags := strOf(with, "tags")
	for _, m := range metaTags.FindAllStringSubmatch(tags, -1) {
		imgs = append(imgs, meta[m[1]]...)
	}
	for _, t := range listValue(tags) {
		if !strings.Contains(t, "${{") {
			imgs = append(imgs, t)
		}
	}
	if len(imgs) == 0 && strings.Contains(tags, "${{") {
		imgs = anyMeta
	}
	for _, img := range imgs {
		d.refs = append(d.refs, extract.Ref{Src: src, Path: df, Image: img})
	}
}

// runBuilds declares the images `docker build -t` in a run block tags.
func (d *doc) runBuilds(src, dir string, r *goyaml.Node) {
	base := "."
	if dir != "" {
		var ok bool
		if base, ok = joinPath(".", dir); !ok {
			return
		}
	}
	for i, ln := range strings.Split(r.Value, "\n") {
		d.refs = append(d.refs, extract.Ref{Src: src, Kind: "references", Line: r.Line + 1 + i, Command: ln})
		for _, t := range extract.CommandTargets(ln) {
			if t.Kind != extract.CommandDockerfile {
				continue
			}
			df, ok := joinPath(base, t.Path)
			if !ok {
				continue
			}
			d.ref(src, "references", df, "", r.Line+1+i)
			for _, img := range t.Images {
				d.refs = append(d.refs, extract.Ref{Src: src, Path: df, Image: img})
			}
		}
	}
}

// runScripts references the repository scripts a run block invokes: the
// first word of a line, or an interpreter's first operand.
func (d *doc) runScripts(src, dir string, r *goyaml.Node) {
	base := "."
	if dir != "" {
		var ok bool
		if base, ok = joinPath(".", dir); !ok {
			return
		}
	}
	lines := strings.Split(r.Value, "\n")
	first := r.Line
	if r.Style&(goyaml.LiteralStyle|goyaml.FoldedStyle) != 0 {
		first++
	}
	for i, ln := range lines {
		f := strings.Fields(ln)
		if len(f) == 0 {
			continue
		}
		cand := f[0]
		if interpreters[cand] {
			cand = ""
			for _, a := range f[1:] {
				if !strings.HasPrefix(a, "-") {
					cand = a
					break
				}
			}
		} else if !strings.HasPrefix(cand, "./") {
			continue
		}
		cand = strings.Trim(cand, `"'`)
		if cand == "" || !scriptPath.MatchString(cand) || !strings.Contains(cand, "/") && path.Ext(cand) == "" {
			continue
		}
		if t, ok := joinPath(base, cand); ok {
			d.ref(src, "references", t, "", first+i)
		}
	}
}

// action is an action metadata file (action.yml): the steps of a
// composite action, or a Docker action's Dockerfile.
func (d *doc) action(root *goyaml.Node) {
	name, desc := strings.TrimSpace(strOf(root, "name")), firstParagraph(strOf(root, "description"))
	if name != "" && desc != "" {
		name += ": "
	}
	d.nodes[0].Summary = clip(name+desc, maxSummary)
	runs := get(root, "runs")
	if u := strOf(runs, "using"); u != "" {
		d.nodes[0].Signature = "action using " + u
	}
	if img := get(runs, "image"); img != nil && !strings.Contains(img.Value, "://") {
		if t, ok := fsPath(d.rel, img.Value); ok {
			d.ref(d.rel, "references", t, "", img.Line)
		}
	}
	d.steps(d.rel, "runs", runs)
}
