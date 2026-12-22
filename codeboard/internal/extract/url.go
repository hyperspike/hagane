package extract

import (
	"net/url"
	"path"
	"strings"
)

// LocalLink resolves a link destination written in the file from (a
// Markdown link, an HTML href or src, a CSS url()) to a repository path and
// fragment. A destination is relative to from's directory, or to the
// repository root when it starts with "/"; an empty path is from itself.
// ok is false for external URLs (any scheme or host), template expressions
// and paths that leave the repository.
func LocalLink(from, dest string) (target, frag string, ok bool) {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "//") || strings.HasPrefix(dest, "data:") {
		return "", "", false
	}
	for _, t := range []string{"{{", "{%", "${", "<%"} {
		if strings.Contains(dest, t) {
			return "", "", false
		}
	}
	if u, err := url.Parse(dest); err != nil || u.Scheme != "" || u.Host != "" {
		return "", "", false
	}
	if i := strings.IndexByte(dest, '#'); i >= 0 {
		dest, frag = dest[:i], dest[i+1:]
	}
	if i := strings.IndexByte(dest, '?'); i >= 0 {
		dest = dest[:i]
	}
	if p, err := url.PathUnescape(dest); err == nil {
		dest = p
	}
	if f, err := url.PathUnescape(frag); err == nil {
		frag = f
	}
	switch {
	case dest == "":
		target = from
	case strings.HasPrefix(dest, "/"):
		target = path.Clean(strings.TrimPrefix(dest, "/"))
	default:
		target = path.Join(path.Dir(from), dest)
	}
	if target == "." || target == ".." || strings.HasPrefix(target, "../") {
		return "", "", false
	}
	return target, frag, true
}
