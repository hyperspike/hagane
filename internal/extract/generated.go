package extract

import (
	"bufio"
	"bytes"
	"strings"
)

// maxGeneratedHeader bounds how much of a file IsGenerated reads.
const maxGeneratedHeader = 4096

// IsGenerated reports whether a file's leading comments say a tool wrote
// it: "@generated" (prost, Buck, many JavaScript tools), or "generated"
// with "do not edit" or "do not modify" (protoc, sqlc, Go's convention,
// GraphQL codegen). Only the comment lines at the top count, after a
// shebang or blank lines, so a sentence about generated code further down
// does not. Generated declarations are real code but not where people make
// changes; analytics leave them out.
func IsGenerated(src []byte) bool {
	var header strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(src[:min(len(src), maxGeneratedHeader)]))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#!") {
			continue
		}
		if !isCommentLine(line) {
			break
		}
		header.WriteString(strings.ToLower(line))
		header.WriteByte(' ')
	}
	h := header.String()
	return strings.Contains(h, "@generated") ||
		(strings.Contains(h, "generated") && (strings.Contains(h, "do not edit") || strings.Contains(h, "do not modify")))
}

func isCommentLine(line string) bool {
	for _, p := range []string{"//", "#", "/*", "*", "--", ";", "<!--", `"""`, "'''"} {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return false
}
