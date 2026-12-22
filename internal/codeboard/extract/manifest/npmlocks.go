package manifest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// pnpm and Yarn lockfiles (docs/decisions/package-manifests.md, "Full
// trees from lockfiles"): the resolved version of each registry package,
// and the edges between packages, by name, like package-lock.json.
// Workspace, file, link, git, tarball and patched packages are not
// registry versions and are left out.

// npmRegistry classifies a resolved URL: public for npm's registry and
// Yarn's mirror of it, private for any other URL, "" when the lockfile
// does not say (pnpm records no registry for registry packages).
func npmRegistry(resolved string) string {
	switch {
	case resolved == "":
		return ""
	case strings.HasPrefix(resolved, "https://registry.npmjs.org/"), strings.HasPrefix(resolved, "https://registry.yarnpkg.com/"):
		return "public"
	}
	return "private"
}

// splitNameVersion splits "name@version" ("@scope/name@1.0.0") at the
// first @ after the name's scope, so "alias@npm:real@^1" is alias and
// "npm:real@^1".
func splitNameVersion(s string) (name, version string, ok bool) {
	i := strings.IndexByte(s[min(1, len(s)):], '@') + 1
	if i <= 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}

// pnpmLock reads pnpm-lock.yaml: lockfileVersion 5.x keys packages
// "/name/version_peers", 6.x "/name@version(peers)", and 9.x
// "name@version" with the dependencies under snapshots.
func (s *state) pnpmLock(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	type entry struct {
		Resolution struct {
			Integrity string `yaml:"integrity"`
			Tarball   string `yaml:"tarball"`
			Directory string `yaml:"directory"`
			Repo      string `yaml:"repo"`
			Type      string `yaml:"type"`
		} `yaml:"resolution"`
		Name                 string            `yaml:"name"`
		Version              string            `yaml:"version"`
		Dependencies         map[string]string `yaml:"dependencies"`
		OptionalDependencies map[string]string `yaml:"optionalDependencies"`
	}
	type doc struct {
		Version   any              `yaml:"lockfileVersion"`
		Packages  map[string]entry `yaml:"packages"`
		Snapshots map[string]entry `yaml:"snapshots"`
	}
	// pnpm 10 and later may write the lockfile of pnpm itself (its
	// packageManagerDependencies) as a first YAML document before the
	// project's: read every document.
	lock := doc{Packages: map[string]entry{}, Snapshots: map[string]entry{}}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var d doc
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.warnings = append(s.warnings, rel+": unparsable pnpm-lock.yaml")
			return
		}
		if d.Version != nil {
			lock.Version = d.Version
		}
		maps.Copy(lock.Packages, d.Packages)
		maps.Copy(lock.Snapshots, d.Snapshots)
	}
	v5 := false
	switch v := lock.Version.(type) {
	case float64:
		v5 = v < 6
	case int:
		v5 = v < 6
	case string:
		f, _ := strconv.ParseFloat(v, 64)
		v5 = f < 6
	}
	manifest := path.Join(path.Dir(rel), "package.json")
	parse := func(key string) (name, version string, ok bool) {
		key = strings.TrimPrefix(key, "/")
		if i := strings.IndexByte(key, '('); i > 0 {
			key = key[:i] // peers
		}
		if v5 {
			i := strings.LastIndexByte(key, '/')
			if i <= 0 {
				return "", "", false
			}
			name, version = key[:i], key[i+1:]
			if j := strings.IndexByte(version, '_'); j > 0 {
				version = version[:j]
			}
		} else if name, version, ok = splitNameVersion(key); !ok {
			return "", "", false
		}
		if strings.ContainsAny(version, ":/") || version == "" {
			return "", "", false // file:, link:, git and tarball versions
		}
		return name, version, true
	}
	edges := map[string]map[string]bool{}
	from := func(name string, e entry) {
		for _, deps := range []map[string]string{e.Dependencies, e.OptionalDependencies} {
			for dn, dv := range deps {
				if strings.HasPrefix(dv, "link:") || strings.HasPrefix(dv, "file:") {
					continue
				}
				if edges[name] == nil {
					edges[name] = map[string]bool{}
				}
				edges[name][dn] = true
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(lock.Packages)) {
		e := lock.Packages[k]
		name, version, ok := parse(k)
		if e.Name != "" && e.Version != "" { // a package pnpm keys by its URL
			name, version, ok = e.Name, e.Version, !strings.ContainsAny(e.Version, ":/")
		}
		r := e.Resolution
		if !ok || r.Directory != "" || r.Repo != "" || r.Type != "" || r.Tarball != "" && r.Integrity == "" {
			continue
		}
		s.locked(extract.Dependency{Ecosystem: extract.EcoNPM, Name: name, Manifest: manifest, Locked: version,
			Checksum: r.Integrity, Registry: npmRegistry(r.Tarball)})
		from(name, e)
	}
	for _, k := range slices.Sorted(maps.Keys(lock.Snapshots)) {
		if name, _, ok := parse(k); ok {
			from(name, lock.Snapshots[k])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(edges)) {
		for _, dn := range slices.Sorted(maps.Keys(edges[name])) {
			s.locked(extract.Dependency{Ecosystem: extract.EcoNPM, Name: dn, Manifest: manifest, From: name})
		}
	}
}

// yarnLock reads yarn.lock: Yarn 1's own format, or Yarn 2+ ("berry")
// YAML with a __metadata entry. Berry's checksum hashes Yarn's cache zip,
// not the registry tarball, so only Yarn 1's integrity is kept.
func (s *state) yarnLock(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	manifest := path.Join(path.Dir(rel), "package.json")
	type pkg struct {
		name, version, integrity, resolved string
		deps                               []string
	}
	var pkgs []pkg
	if bytes.Contains(b, []byte("\n__metadata:")) || bytes.HasPrefix(b, []byte("__metadata:")) {
		var lock map[string]struct {
			Version              string            `yaml:"version"`
			Resolution           string            `yaml:"resolution"`
			Dependencies         map[string]string `yaml:"dependencies"`
			OptionalDependencies map[string]string `yaml:"optionalDependencies"`
		}
		if yaml.Unmarshal(b, &lock) != nil {
			s.warnings = append(s.warnings, rel+": unparsable yarn.lock")
			return
		}
		for _, k := range slices.Sorted(maps.Keys(lock)) {
			e := lock[k]
			// "name@npm:1.2.3"; workspace:, patch:, file:, link:, portal:
			// and git resolutions are not registry versions.
			name, ref, ok := splitNameVersion(e.Resolution)
			v, isNPM := strings.CutPrefix(ref, "npm:")
			if k == "__metadata" || !ok || !isNPM || v != e.Version {
				continue
			}
			p := pkg{name: name, version: v}
			for _, deps := range []map[string]string{e.Dependencies, e.OptionalDependencies} {
				for dn := range deps {
					p.deps = append(p.deps, dn)
				}
			}
			pkgs = append(pkgs, p)
		}
	} else {
		var err error
		if pkgs, err = parseYarnClassic(b, func(name, version, integrity, resolved string, deps []string) pkg {
			return pkg{name, version, integrity, resolved, deps}
		}); err != nil {
			s.warnings = append(s.warnings, rel+": "+err.Error())
			return
		}
	}
	for _, p := range pkgs {
		s.locked(extract.Dependency{Ecosystem: extract.EcoNPM, Name: p.name, Manifest: manifest, Locked: p.version,
			Checksum: p.integrity, Registry: npmRegistry(p.resolved)})
		slices.Sort(p.deps)
		for _, dn := range slices.Compact(p.deps) {
			s.locked(extract.Dependency{Ecosystem: extract.EcoNPM, Name: dn, Manifest: manifest, From: p.name})
		}
	}
}

// parseYarnClassic reads Yarn 1's lockfile: an unindented line of specs
// ("name@^1.0.0", "name@^1.1.0":) per resolved package, with its fields
// indented two spaces and its dependencies four.
func parseYarnClassic[P any](b []byte, mk func(name, version, integrity, resolved string, deps []string) P) ([]P, error) {
	var out []P
	var name, version, integrity, resolved string
	var deps []string
	inDeps, have := false, false
	flush := func() {
		if have && name != "" && version != "" && !strings.HasPrefix(resolved, "file:") {
			out = append(out, mk(name, version, integrity, resolved, deps))
		}
		name, version, integrity, resolved, deps, inDeps, have = "", "", "", "", nil, false, false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	line := 0
	for sc.Scan() {
		line++
		t := sc.Text()
		trim := strings.TrimSpace(t)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(t) - len(strings.TrimLeft(t, " "))
		switch {
		case indent == 0:
			flush()
			if !strings.HasSuffix(trim, ":") {
				return nil, fmt.Errorf("line %d: not a yarn.lock entry", line)
			}
			spec, _, _ := strings.Cut(strings.TrimSuffix(trim, ":"), ",")
			n, rng, ok := splitNameVersion(strings.Trim(strings.TrimSpace(spec), `"`))
			if !ok {
				continue
			}
			// An alias, "alias@npm:real@^1", resolves the real package.
			if real, isNPM := strings.CutPrefix(rng, "npm:"); isNPM {
				if rn, _, ok := splitNameVersion(real); ok {
					n = rn
				}
			} else if strings.Contains(rng, ":") {
				continue // file:, link:, git and URL specs
			}
			name, have = n, true
		case indent == 2:
			inDeps = false
			key, val, _ := strings.Cut(trim, " ")
			val = strings.Trim(strings.TrimSpace(val), `"`)
			switch key {
			case "version":
				version = val
			case "integrity":
				integrity = val
			case "resolved":
				resolved = val
			case "dependencies:", "optionalDependencies:":
				inDeps = true
			}
		case inDeps:
			dn, _, _ := strings.Cut(trim, " ")
			deps = append(deps, strings.Trim(dn, `"`))
		}
	}
	flush()
	return out, sc.Err()
}
