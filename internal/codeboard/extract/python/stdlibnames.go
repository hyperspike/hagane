package python

import (
	"maps"
	"slices"
)

// StdlibModules are the top-level modules of Python's standard library
// that std:python: patterns are recorded for, sorted.
func StdlibModules() []string { return slices.Sorted(maps.Keys(stdlib)) }
