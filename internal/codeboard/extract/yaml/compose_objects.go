package yaml

import (
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// More of Compose: top-level networks, volumes, secrets and configs as
// nodes that services reference; ${VAR} interpolation as reads of the
// host's environment; and service names in URLs and host:port values as
// inferred references between services.

// composeObjects are the top-level sections whose entries services name.
var composeObjects = []struct{ section, kind string }{
	{"networks", "network"}, {"volumes", "volume"}, {"secrets", "secret"}, {"configs", "config"},
}

// composeObjectNodes declares the top-level objects, before services
// reference them. File-backed secrets and configs reference their files.
func (d *doc) composeObjectNodes(root *goyaml.Node) {
	d.objects = map[string]bool{}
	for _, o := range composeObjects {
		for _, p := range pairs(get(root, o.section)) {
			key := d.rel + "::" + o.section + "." + p.k.Value
			v := deref(p.v)
			sig := o.kind + " " + p.k.Value
			if ext := get(v, "external"); ext != nil && (ext.Value == "true" || ext.Kind == goyaml.MappingNode) {
				sig += " (external)"
			}
			if !d.child(d.rel, codegraphNode(key, o.kind, p.k.Value, o.section+"."+p.k.Value, sig, "", p.k.Line, endLine(p.v))) {
				continue
			}
			d.objects[o.section+"."+p.k.Value] = true
			if f := strOf(v, "file"); f != "" {
				if t, ok := fsPath(d.rel, f); ok {
					d.ref(key, "references", t, "", get(v, "file").Line)
				}
			}
		}
	}
}

// useObject links a service to a top-level object it names, when the file
// declares it.
func (d *doc) useObject(svc, section, name string, line int) {
	if name != "" && d.objects[section+"."+name] {
		d.edge(svc, d.rel+"::"+section+"."+name, "references", codegraph.ProvenanceExtracted, confCertain, line)
	}
}

// serviceObjects links one service's networks, named volumes, secrets and
// configs.
func (d *doc) serviceObjects(key string, v *goyaml.Node) {
	nets := deref(get(v, "networks"))
	switch {
	case nets == nil:
	case nets.Kind == goyaml.SequenceNode:
		for _, n := range items(nets) {
			d.useObject(key, "networks", n.Value, n.Line)
		}
	default:
		for _, p := range pairs(nets) {
			d.useObject(key, "networks", p.k.Value, p.k.Line)
		}
	}
	for _, vol := range items(get(v, "volumes")) {
		var src string
		switch vol.Kind {
		case goyaml.ScalarNode:
			if s, _, ok := strings.Cut(vol.Value, ":"); ok {
				src = s
			}
		case goyaml.MappingNode:
			if t := strOf(vol, "type"); t == "" || t == "volume" {
				src = strOf(vol, "source")
			}
		}
		// A named volume, not a bind mount's path.
		if src != "" && !strings.ContainsAny(src[:1], "./~$") {
			d.useObject(key, "volumes", src, vol.Line)
		}
	}
	for _, section := range []string{"secrets", "configs"} {
		for _, it := range items(get(v, section)) {
			name := it.Value
			if it.Kind == goyaml.MappingNode {
				name = strOf(it, "source")
			}
			d.useObject(key, section, name, it.Line)
		}
	}
}

// interpolations calls fn for each variable a Compose value interpolates:
// ${NAME}, ${NAME:-default}, ${NAME:?error} and $NAME. $$ is a literal
// dollar sign.
func interpolations(s string, fn func(name string)) {
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 == len(s) {
			continue
		}
		if s[i+1] == '$' {
			i++
			continue
		}
		j := i + 1
		if s[j] == '{' {
			j++
		}
		k := j
		for k < len(s) && (s[k] == '_' || s[k] >= 'A' && s[k] <= 'Z' || s[k] >= 'a' && s[k] <= 'z' || k > j && s[k] >= '0' && s[k] <= '9') {
			k++
		}
		if k > j {
			fn(s[j:k])
		}
		i = k - 1
	}
}

// scalars calls fn on every scalar value under n (mapping values and
// sequence items, merge keys included; never mapping keys), to a bounded
// depth.
func scalars(n *goyaml.Node, depth int, fn func(*goyaml.Node)) {
	n = deref(n)
	if n == nil || depth > 16 {
		return
	}
	switch n.Kind {
	case goyaml.ScalarNode:
		fn(n)
	case goyaml.SequenceNode:
		for _, it := range n.Content {
			scalars(it, depth+1, fn)
		}
	case goyaml.MappingNode:
		for _, p := range pairs(n) {
			scalars(p.v, depth+1, fn)
		}
	}
}

// composeInterpolation links what each service, and the rest of the file,
// interpolates from the host's environment (the shell, or the project's
// .env file), as reads.
func (d *doc) composeInterpolation(root *goyaml.Node) {
	read := func(src string, n *goyaml.Node) {
		interpolations(n.Value, func(name string) {
			if extract.EnvName(name) {
				d.edge(src, extract.EnvKey(name), extract.EnvReads, codegraph.ProvenanceExtracted, confCertain, n.Line)
			}
		})
	}
	for _, p := range pairs(root) {
		if p.k.Value != "services" {
			scalars(p.v, 0, func(n *goyaml.Node) { read(d.rel, n) })
			continue
		}
		for _, s := range pairs(p.v) {
			key := d.rel + "::services." + s.k.Value
			scalars(s.v, 0, func(n *goyaml.Node) { read(key, n) })
		}
	}
}

// composeCommands references the program command each service runs:
// its entrypoint and command, or without an entrypoint the command as
// arguments to the image's (extract.ContainerCommand).
func (d *doc) composeCommands(root *goyaml.Node) {
	for _, s := range pairs(get(root, "services")) {
		v := deref(s.v)
		if line := extract.ContainerCommand(words(get(v, "entrypoint")), words(get(v, "command"))); line != "" {
			d.refs = append(d.refs, extract.Ref{Src: d.rel + "::services." + s.k.Value, Kind: "references", Line: s.k.Line,
				Command: line})
		}
	}
}

// composeHosts links a service to the services whose names (or network
// aliases, hostname or container_name) its environment, command,
// entrypoint or healthcheck uses as a host: postgres://u@db:5432/x,
// http://api:8080, cache:6379. The match is by name, so it is inferred.
func (d *doc) composeHosts(root *goyaml.Node) {
	svcs := pairs(get(root, "services"))
	hosts := map[string]string{}
	for _, s := range svcs {
		hosts[s.k.Value] = s.k.Value
	}
	for _, s := range svcs {
		v := deref(s.v)
		for _, f := range []string{"hostname", "container_name"} {
			if h := strOf(v, f); h != "" && hosts[h] == "" {
				hosts[h] = s.k.Value
			}
		}
		for _, n := range pairs(get(v, "networks")) {
			for _, a := range items(get(n.v, "aliases")) {
				if hosts[a.Value] == "" {
					hosts[a.Value] = s.k.Value
				}
			}
		}
	}
	for _, s := range svcs {
		key := d.rel + "::services." + s.k.Value
		v := deref(s.v)
		for _, f := range []string{"environment", "command", "entrypoint", "healthcheck"} {
			scalars(get(v, f), 0, func(n *goyaml.Node) {
				for _, h := range hostsIn(n.Value) {
					if t := hosts[h]; t != "" && t != s.k.Value {
						d.edge(key, d.rel+"::services."+t, "references", codegraph.ProvenanceInferred, confUnique, n.Line)
					}
				}
			})
		}
	}
}

// hostsIn are the hosts a value names: after a URL scheme or user info, or
// before a port.
func hostsIn(s string) []string {
	var out []string
	isHost := func(c byte) bool {
		return c == '-' || c == '_' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for i := 0; i < len(s); i++ {
		start := -1
		switch {
		case strings.HasPrefix(s[i:], "://"):
			start = i + 3
		case s[i] == '@':
			start = i + 1
		case i == 0 || s[i-1] == ' ' || s[i-1] == '=' || s[i-1] == ',':
			start = i // host:port as a whole word
		}
		if start < 0 || start >= len(s) {
			continue
		}
		j := start
		for j < len(s) && isHost(s[j]) {
			j++
		}
		if j == start {
			continue
		}
		h := s[start:j]
		after := s[j:]
		port := strings.HasPrefix(after, ":") && len(after) > 1 && after[1] >= '0' && after[1] <= '9'
		if start == i && !port {
			continue
		}
		if !port && j < len(s) && after[0] != '/' && after[0] != ':' {
			continue
		}
		out = append(out, h)
		i = j - 1
	}
	return out
}
