package extract

import "strconv"

// Bounds on a file's codegraph.AttrStdImports, so it stays well under the
// server's attrs limit (16 KiB, which fails the whole ingest) whatever a
// file imports: no standard library has a package path near 64 bytes, and
// 128 distinct imports of one is far beyond real code.
const (
	MaxStdImports   = 128
	MaxStdImportLen = 64
)

// StdImports collects a file's standard library imports as
// codegraph.AttrStdImports lists them: "path:line", in the order added,
// each path once, bounded by MaxStdImports and MaxStdImportLen.
type StdImports struct {
	list []string
	seen map[string]bool
}

// Add records an import of path at line.
func (s *StdImports) Add(path string, line int) {
	if path == "" || len(path) > MaxStdImportLen || s.seen[path] || len(s.list) == MaxStdImports {
		return
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[path] = true
	s.list = append(s.list, path+":"+strconv.Itoa(line))
}

// List is what was added, or nil.
func (s *StdImports) List() []string { return s.list }
