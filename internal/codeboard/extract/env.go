package extract

import (
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Environment variables are graph nodes of kind EnvKind, one per name,
// keyed EnvKey(name). A variable belongs to no source file, so Link puts
// every variable some edge targets into one synthetic file, EnvPath. It is
// under a hidden directory, which SkipDir prunes, so no corpus file can
// collide with it.
//
// Extractors link to a variable by emitting an edge to EnvKey(name):
// EnvReads where code reads it (os.Getenv, process.env), EnvSets where code
// or configuration sets it (os.Setenv, a Compose or Actions env: entry).
// Link creates the node. Documents mention variables through Ref.Env,
// which resolves only to a variable some extractor linked, so a constant
// named in prose never becomes one. See
// docs/decisions/extraction-coverage.md.
const (
	EnvPath   = ".codeboard/env"
	EnvKind   = "env"
	EnvReads  = "references"
	EnvSets   = "configures"
	envPrefix = "env:"
	maxEnvLen = 255
)

var (
	envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// envMention is how prose names a variable: upper case with at least
	// one underscore (CODEBOARD_TOKEN), so words and constants like MAX
	// are not mentions.
	envMention = regexp.MustCompile(`^[A-Z][A-Z0-9]*_[A-Z0-9_]*[A-Z0-9]$`)
)

// EnvKey is the node key of environment variable name.
func EnvKey(name string) string { return envPrefix + name }

// EnvName reports whether s can name an environment variable in code: a
// letter or underscore, then letters, digits and underscores.
func EnvName(s string) bool { return len(s) <= maxEnvLen && envName.MatchString(s) }

// EnvMention returns the variable a code span in prose names, if it looks
// like one: NAME, $NAME, ${NAME} or NAME=value, with NAME upper case and
// containing an underscore.
func EnvMention(span string) (string, bool) {
	s := strings.TrimSpace(span)
	if strings.HasPrefix(s, "${") && strings.HasSuffix(s, "}") {
		s = s[2 : len(s)-1]
	} else {
		s = strings.TrimPrefix(s, "$")
	}
	if i := strings.IndexByte(s, '='); i > 0 {
		s = s[:i]
	}
	if len(s) > maxEnvLen || !envMention.MatchString(s) {
		return "", false
	}
	return s, true
}

// envFile is the synthetic file holding a node for every variable an edge
// in files targets, or ok false when there are none.
func envFile(files []codegraph.File) (codegraph.File, bool) {
	seen := map[string]bool{}
	var names []string
	for _, f := range files {
		if f.Path == EnvPath {
			return codegraph.File{}, false
		}
		for _, e := range f.Edges {
			name, ok := strings.CutPrefix(e.Dst, envPrefix)
			if ok && !seen[name] && EnvName(name) {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return codegraph.File{}, false
	}
	slices.Sort(names)
	out := codegraph.File{Path: EnvPath, Nodes: make([]codegraph.Node, len(names))}
	for i, n := range names {
		out.Nodes[i] = codegraph.Node{Key: EnvKey(n), Kind: EnvKind, Name: n, QualifiedName: n}
	}
	return out, true
}
