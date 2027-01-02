package actions

import (
	"math"
	"strconv"
	"strings"
)

// annotation is what a workflow command in a job's log says: ::error,
// ::warning or ::notice, with GitHub's properties (file, line, endLine,
// col, endColumn, title). It becomes an annotation of the job's check run.
type annotation struct {
	line                         int64 // the log's
	level, path, title, message  string
	start, end, startCol, endCol int
}

var commandLevel = map[string]string{"error": "failure", "warning": "warning", "notice": "notice"}

// parseCommand reads a log line as a workflow command, if it is one:
// "::error file=a.go,line=3,title=Vet::message".
func parseCommand(s string) (annotation, bool) {
	s = strings.TrimLeft(s, " \t")
	rest, ok := strings.CutPrefix(s, "::")
	if !ok {
		return annotation{}, false
	}
	head, msg, ok := strings.Cut(rest, "::")
	if !ok {
		return annotation{}, false
	}
	cmd, props, _ := strings.Cut(head, " ")
	level, ok := commandLevel[cmd]
	if !ok {
		return annotation{}, false
	}
	a := annotation{level: level, message: unescapeData(strings.TrimRight(msg, "\r\n"))}
	if a.message == "" {
		return annotation{}, false
	}
	num := func(v string) int {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > math.MaxInt32 { // a line or column the database can't hold is none
			return 0
		}
		return n
	}
	for _, kv := range strings.Split(props, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			continue
		}
		v = unescapeProperty(v)
		switch k {
		case "file":
			a.path = strings.TrimPrefix(strings.TrimPrefix(v, "./"), "/")
		case "line":
			a.start = num(v)
		case "endLine":
			a.end = num(v)
		case "col":
			a.startCol = num(v)
		case "endColumn":
			a.endCol = num(v)
		case "title":
			a.title = v
		}
	}
	if a.end < a.start {
		a.end = a.start
	}
	if a.start != a.end {
		a.startCol, a.endCol = 0, 0
	}
	if a.path == "" {
		a.start, a.end, a.startCol, a.endCol = 0, 0, 0, 0
	}
	return a, true
}

func unescapeData(s string) string {
	return strings.NewReplacer("%0D", "\r", "%0A", "\n", "%25", "%").Replace(s)
}

func unescapeProperty(s string) string {
	return strings.NewReplacer("%0D", "\r", "%0A", "\n", "%3A", ":", "%2C", ",", "%25", "%").Replace(s)
}

// annotationsIn are the workflow commands in a batch of a log's lines,
// the first at index first.
func annotationsIn(first int64, lines []string) []annotation {
	var out []annotation
	for i, l := range lines {
		if !strings.Contains(l, "::") {
			continue
		}
		if a, ok := parseCommand(l); ok {
			a.line = first + int64(i)
			out = append(out, a)
		}
	}
	return out
}
