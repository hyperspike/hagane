package codegraph

import (
	"strconv"
	"strings"
)

// ExtractorNewer reports whether extractor a is a later version than b.
// Codeboard's extractors are named "codeboard/N" (extract.Version) and N
// only grows; any other name, or two names that are not both of that form,
// are not ordered, and ExtractorNewer is false.
//
// It stops clients on different builds from replacing each other's graph
// of the same commit: each replacement is a full ingest, and one session on
// an older binary alternating with one on a newer binary rewrote this
// repository's graph dozens of times a day.
func ExtractorNewer(a, b string) bool {
	na, okA := extractorNumber(a)
	nb, okB := extractorNumber(b)
	return okA && okB && na > nb
}

func extractorNumber(s string) (int, bool) {
	rest, ok := strings.CutPrefix(s, "codeboard/")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n >= 0
}
