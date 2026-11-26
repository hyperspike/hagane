package protobuf

import (
	"path"
	"slices"
	"strings"
)

// bufRoots are the include roots a buf.yaml or buf.work.yaml at rel
// declares, as clean repository-relative directories:
//
//   - buf.yaml v2: each `modules[].path`, else the file's directory.
//   - buf.yaml v1 and v1beta1: each `build.roots[]`, else the directory.
//   - buf.work.yaml: each `directories[]`.
//
// Only those keys are read, by a small line scanner rather than a YAML
// library: the files are short and machine-written, and a key it misreads
// costs only an import edge's confidence.
func bufRoots(rel string, src []byte) []string {
	dir := path.Dir(rel)
	var vals []string
	work := strings.HasPrefix(path.Base(rel), "buf.work.")
	if work {
		vals = scanList(src, "directories", "")
	} else {
		vals = scanList(src, "modules", "path")
		if len(vals) == 0 {
			vals = scanList(src, "build", "roots")
		}
	}
	var roots []string
	for _, v := range vals {
		r := path.Join(dir, v)
		if r == ".." || strings.HasPrefix(r, "../") || path.IsAbs(v) {
			continue
		}
		roots = append(roots, r)
	}
	if len(roots) == 0 && !work {
		roots = append(roots, dir)
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}

// scanList returns, under the top-level key top, either its scalar list
// items (sub == "") or the values of sub: the `path:` keys of a list of
// mappings, or the scalar items of a nested list such as build.roots. Flow
// lists ([a, b]) are read too.
func scanList(src []byte, top, sub string) []string {
	var (
		out    []string
		in     bool // under top
		subInd = -1 // indent of the sub key when it opens a list
	)
	for _, ln := range strings.Split(string(src), "\n") {
		ln = strings.TrimRight(stripComment(ln), " \t\r")
		t := strings.TrimLeft(ln, " \t")
		if t == "" || t == "---" {
			continue
		}
		ind := len(ln) - len(t)
		if ind == 0 && !strings.HasPrefix(t, "-") {
			k, v, _ := strings.Cut(t, ":")
			in, subInd = strings.TrimSpace(k) == top, -1
			if in && sub == "" {
				out = append(out, flow(v)...)
			}
			continue
		}
		if !in {
			continue
		}
		item := strings.HasPrefix(t, "- ") || t == "-"
		body := t
		if item {
			body = strings.TrimSpace(t[1:])
		}
		switch {
		case sub == "":
			if item {
				out = append(out, unquote(body))
			}
		case subInd >= 0 && ind > subInd && item:
			out = append(out, unquote(body))
		default:
			k, v, ok := strings.Cut(body, ":")
			if !ok || strings.TrimSpace(k) != sub {
				if !item && subInd >= 0 && ind <= subInd {
					subInd = -1
				}
				continue
			}
			v = strings.TrimSpace(v)
			switch {
			case v == "":
				subInd = ind
				if item {
					subInd = ind + 2
				}
			case strings.HasPrefix(v, "["):
				out = append(out, flow(v)...)
			default:
				out = append(out, unquote(v))
			}
		}
	}
	var clean []string
	for _, v := range out {
		if v != "" {
			clean = append(clean, v)
		}
	}
	return clean
}

// flow reads a flow list value ("[a, 'b']"); anything else gives nothing.
func flow(v string) []string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v[1:len(v)-1], ",") {
		if p = unquote(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

// stripComment drops a # comment that starts the line or follows a space.
func stripComment(ln string) string {
	for i := 0; i < len(ln); i++ {
		if ln[i] == '#' && (i == 0 || ln[i-1] == ' ' || ln[i-1] == '\t') {
			return ln[:i]
		}
	}
	return ln
}
