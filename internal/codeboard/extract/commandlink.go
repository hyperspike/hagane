package extract

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// commandIndex maps program command paths ("voucher admin") to their
// nodes, several when programs share a name.
type commandIndex struct {
	byPath map[string][]string
	roots  map[string]bool // first words
}

func (l *linker) commandIndex() *commandIndex {
	if l.commands != nil {
		return l.commands
	}
	ix := &commandIndex{byPath: map[string][]string{}, roots: map[string]bool{}}
	for _, f := range l.files {
		for _, n := range f.Nodes {
			// Spring Boot runners are commands no command line names:
			// they run when the application starts.
			if n.Kind == CommandKind && n.QualifiedName != "" && n.Attrs["framework"] != "spring-boot" {
				ix.byPath[n.QualifiedName] = append(ix.byPath[n.QualifiedName], n.Key)
				ix.roots[strings.Fields(n.QualifiedName)[0]] = true
			}
		}
	}
	l.commands = ix
	return ix
}

// commandLink resolves a command line to the program commands it runs.
// A word that is not a subcommand of the path so far (a flag, its value,
// an argument) is skipped; "--" ends the search.
func (l *linker) commandLink(r Ref) {
	ix := l.commandIndex()
	if len(ix.byPath) == 0 {
		return
	}
	for _, words := range commandWords(r.Command) {
		var keys []string
		switch {
		case words[0] == AnyProgram && len(words) > 1 && ix.roots[words[1]]:
			keys = ix.byPath[ix.walk(words[1], words[2:])]
		case words[0] == AnyProgram:
			// Arguments to an image's entrypoint: the program whose
			// subcommands they reach, when only one reaches deepest.
			best := 0
			for root := range ix.roots {
				p := ix.walk(root, words[1:])
				switch d := strings.Count(p, " "); {
				case d == 0 || d < best:
				case d > best:
					best, keys = d, slices.Clone(ix.byPath[p])
				default:
					keys = append(keys, ix.byPath[p]...)
				}
			}
			slices.Sort(keys)
		case ix.roots[words[0]]:
			keys = ix.byPath[ix.walk(words[0], words[1:])]
		}
		if len(keys) > maxCommandMatches {
			continue
		}
		for _, k := range keys {
			if len(keys) == 1 {
				l.edge(r, k, codegraph.ProvenanceInferred, linkUnique)
			} else {
				l.edge(r, k, codegraph.ProvenanceAmbiguous, linkAmbiguous)
			}
		}
	}
}

// maxCommandMatches bounds an ambiguous command line's links.
const maxCommandMatches = 3

// walk follows words from the program root through subcommand names,
// skipping flags and other words, to the deepest command path; "--" ends
// it.
func (ix *commandIndex) walk(root string, words []string) string {
	cur := root
	for _, w := range words {
		if w == "--" {
			break
		}
		if strings.HasPrefix(w, "-") {
			continue
		}
		if _, ok := ix.byPath[cur+" "+w]; ok {
			cur += " " + w
		}
	}
	return cur
}

// AnyProgram, first in a Ref.Command, stands for a program not named: a
// container's args, run by its image's entrypoint.
const AnyProgram = "*"

// ContainerCommand is the command line a container runs: its command and
// args, the script of sh -c, or, with no command, AnyProgram and the args.
func ContainerCommand(command, args []string) string {
	if len(command) == 0 {
		if len(args) == 0 {
			return ""
		}
		return AnyProgram + " " + strings.Join(args, " ")
	}
	words := append(slices.Clone(command), args...)
	if shells[path.Base(words[0])] {
		for i, w := range words[1:] {
			if w == "-c" && i+2 < len(words) {
				return words[i+2]
			}
		}
	}
	return strings.Join(words, " ")
}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true, "ksh": true}
