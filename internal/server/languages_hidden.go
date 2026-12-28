package server

import (
	"cmp"
	"context"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/api"
)

// The language breakdown for an agent on a repo that hides files from it
// (docs/design/agent-hidden-files.md). gitdb's RepositoryService.Languages
// counts the whole tree and takes no paths, so Hagane counts the files the
// agent may see itself: it walks the tree a directory at a time, never
// into a hidden one, and sorts each file it may see by gitdb's rules
// (gitdb's internal/gitapi/repository.go, copied here). A file gitdb's
// rules would sort differently is at worst counted under another name; a
// hidden one is never counted.

// hiddenLanguagesMaxDirs bounds the walk. A tree with more directories is
// refused to an agent rather than counted in part.
const hiddenLanguagesMaxDirs = 5000

func (s *Server) hiddenLanguages(ctx context.Context, m *agenthide.Matcher, key RepoKey, commit string) ([]api.Language, error) {
	by := map[string]int64{}
	var total int64
	dirs, seen := []string{""}, 0
	for len(dirs) > 0 {
		d := dirs[0]
		dirs = dirs[1:]
		if seen++; seen > hiddenLanguagesMaxDirs {
			return nil, problem(http.StatusForbidden, "hidden_from_agents",
				"This repository hides files from agents and is too large to count its languages without them.")
		}
		token := ""
		for {
			t, _, err := s.git.TreeView(ctx, key, commit, d, token, 100, false)
			if err != nil {
				return nil, gitError(err)
			}
			for _, e := range t.Entries {
				if hiddenEntry(m, e) {
					continue
				}
				switch {
				case e.Type == api.Tree:
					dirs = append(dirs, e.Path)
				case e.Type == api.Blob && e.Mode != api.TreeEntryModeN120000 && !langVendored(e.Path):
					if l := languageOf(e.Path); l != "" {
						by[l] += e.Size
						total += e.Size
					}
				}
			}
			if token = t.NextCursor; token == "" {
				break
			}
		}
	}
	out := make([]api.Language, 0, len(by))
	for name, n := range by {
		l := api.Language{Name: name, Bytes: n}
		if total > 0 {
			l.Share = float64(n) / float64(total)
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b api.Language) int {
		if c := cmp.Compare(b.Bytes, a.Bytes); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out, nil
}

// gitdb's rules, as of gitdb 9fc6f2a.

var langVendorDirs = []string{"vendor/", "node_modules/", "third_party/", "dist/", ".git/"}

func langVendored(p string) bool {
	for _, d := range langVendorDirs {
		if strings.HasPrefix(p, d) || strings.Contains(p, "/"+d) {
			return true
		}
	}
	for _, suf := range []string{".min.js", ".min.css", ".pb.go", "_generated.go", ".lock", "-lock.json"} {
		if strings.HasSuffix(p, suf) {
			return true
		}
	}
	return false
}

var langByExt = map[string]string{
	".go": "Go", ".rs": "Rust", ".c": "C", ".h": "C", ".cc": "C++", ".cpp": "C++", ".cxx": "C++", ".hpp": "C++", ".hh": "C++",
	".java": "Java", ".kt": "Kotlin", ".kts": "Kotlin", ".scala": "Scala", ".clj": "Clojure", ".groovy": "Groovy",
	".js": "JavaScript", ".mjs": "JavaScript", ".cjs": "JavaScript", ".jsx": "JavaScript", ".ts": "TypeScript", ".tsx": "TypeScript",
	".vue": "Vue", ".svelte": "Svelte", ".py": "Python", ".rb": "Ruby", ".php": "PHP", ".pl": "Perl", ".pm": "Perl", ".lua": "Lua",
	".sh": "Shell", ".bash": "Shell", ".zsh": "Shell", ".ps1": "PowerShell", ".swift": "Swift", ".m": "Objective-C", ".mm": "Objective-C++",
	".cs": "C#", ".fs": "F#", ".vb": "Visual Basic", ".ex": "Elixir", ".exs": "Elixir", ".erl": "Erlang", ".hs": "Haskell", ".ml": "OCaml",
	".zig": "Zig", ".nim": "Nim", ".dart": "Dart", ".r": "R", ".jl": "Julia", ".sql": "SQL", ".proto": "Protocol Buffer",
	".html": "HTML", ".htm": "HTML", ".css": "CSS", ".scss": "SCSS", ".sass": "Sass", ".less": "Less",
	".tf": "HCL", ".hcl": "HCL", ".nix": "Nix", ".el": "Emacs Lisp", ".vim": "Vim Script", ".asm": "Assembly", ".s": "Assembly",
	".mk": "Makefile", ".cmake": "CMake", ".dockerfile": "Dockerfile",
}

var langByName = map[string]string{"Makefile": "Makefile", "GNUmakefile": "Makefile", "Dockerfile": "Dockerfile", "CMakeLists.txt": "CMake"}

func languageOf(p string) string {
	base := path.Base(p)
	if l, ok := langByName[base]; ok {
		return l
	}
	return langByExt[strings.ToLower(path.Ext(base))]
}
