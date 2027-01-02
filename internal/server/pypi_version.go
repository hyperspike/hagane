package server

import (
	"regexp"
	"strconv"
	"strings"
)

// PEP 440 versions, for PyPI's index (docs/design/packages.md §3): parsed
// with the grammar's own permissive form, written in its normalized form,
// and ordered as pip orders them. Local versions (+abc) are refused, as
// PyPI refuses them.

var pep440 = regexp.MustCompile(`(?i)^\s*v?(?:(?P<epoch>[0-9]+)!)?(?P<release>[0-9]+(?:\.[0-9]+)*)` +
	`(?P<pre>[-_.]?(?P<pre_l>alpha|a|beta|b|preview|pre|c|rc)[-_.]?(?P<pre_n>[0-9]+)?)?` +
	`(?P<post>(?:-(?P<post_n1>[0-9]+))|(?:[-_.]?(?P<post_l>post|rev|r)[-_.]?(?P<post_n2>[0-9]+)?))?` +
	`(?P<dev>[-_.]?(?P<dev_l>dev)[-_.]?(?P<dev_n>[0-9]+)?)?` +
	`(?:\+(?P<local>[a-z0-9]+(?:[-_.][a-z0-9]+)*))?\s*$`)

// pyVersion is a parsed public version. -1 is a part that isn't there.
type pyVersion struct {
	epoch   uint64
	release []uint64
	pre     int // 0 none, 1 a, 2 b, 3 rc
	preN    uint64
	post    int64
	dev     int64
}

// parsePyVersion is v's parts; ok is false when it isn't PEP 440's, or
// is a local version.
func parsePyVersion(v string) (pyVersion, bool) {
	m := pep440.FindStringSubmatch(v)
	if m == nil || len(v) > 128 {
		return pyVersion{}, false
	}
	g := func(name string) string { return m[pep440.SubexpIndex(name)] }
	if g("local") != "" {
		return pyVersion{}, false
	}
	num := func(s string) (uint64, bool) {
		if s == "" {
			return 0, true
		}
		n, err := strconv.ParseUint(s, 10, 63)
		return n, err == nil
	}
	out := pyVersion{post: -1, dev: -1}
	var ok bool
	if out.epoch, ok = num(g("epoch")); !ok {
		return pyVersion{}, false
	}
	for _, r := range strings.Split(g("release"), ".") {
		n, ok := num(r)
		if !ok {
			return pyVersion{}, false
		}
		out.release = append(out.release, n)
	}
	if g("pre") != "" {
		switch strings.ToLower(g("pre_l")) {
		case "a", "alpha":
			out.pre = 1
		case "b", "beta":
			out.pre = 2
		default:
			out.pre = 3
		}
		if out.preN, ok = num(g("pre_n")); !ok {
			return pyVersion{}, false
		}
	}
	if g("post") != "" {
		n, ok := num(g("post_n1") + g("post_n2"))
		if !ok {
			return pyVersion{}, false
		}
		out.post = int64(n) // #nosec G115 -- num parses into 63 bits, so n fits
	}
	if g("dev") != "" {
		n, ok := num(g("dev_n"))
		if !ok {
			return pyVersion{}, false
		}
		out.dev = int64(n) // #nosec G115 -- num parses into 63 bits, so n fits
	}
	return out, true
}

// String is the version's normalized form (1.0rc1, 1!2.0.post1.dev3).
func (v pyVersion) String() string {
	var b strings.Builder
	if v.epoch != 0 {
		b.WriteString(strconv.FormatUint(v.epoch, 10) + "!")
	}
	for i, r := range v.release {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.FormatUint(r, 10))
	}
	if v.pre != 0 {
		b.WriteString([]string{"", "a", "b", "rc"}[v.pre] + strconv.FormatUint(v.preN, 10))
	}
	if v.post >= 0 {
		b.WriteString(".post" + strconv.FormatInt(v.post, 10))
	}
	if v.dev >= 0 {
		b.WriteString(".dev" + strconv.FormatInt(v.dev, 10))
	}
	return b.String()
}

// normalizePyVersion is v normalized; "" when it isn't a version PyPI takes.
func normalizePyVersion(v string) string {
	p, ok := parsePyVersion(v)
	if !ok {
		return ""
	}
	return p.String()
}

// comparePyVersions orders a and b as PEP 440 does; ones that don't parse
// sort first, by their text.
func comparePyVersions(a, b string) int {
	x, okx := parsePyVersion(a)
	y, oky := parsePyVersion(b)
	switch {
	case !okx || !oky:
		if okx != oky {
			if okx {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	}
	if c := cmpU(x.epoch, y.epoch); c != 0 {
		return c
	}
	// Trailing zeros don't count: 1.0 == 1.0.0.
	for i := range max(len(x.release), len(y.release)) {
		var p, q uint64
		if i < len(x.release) {
			p = x.release[i]
		}
		if i < len(y.release) {
			q = y.release[i]
		}
		if c := cmpU(p, q); c != 0 {
			return c
		}
	}
	// A dev release of a final one comes before its pre-releases; a final
	// release after them.
	preKey := func(v pyVersion) (int, uint64) {
		switch {
		case v.pre == 0 && v.post < 0 && v.dev >= 0:
			return -1, 0
		case v.pre == 0:
			return 4, 0
		}
		return v.pre, v.preN
	}
	pa, na := preKey(x)
	pb, nb := preKey(y)
	if c := cmpI(int64(pa), int64(pb)); c != 0 {
		return c
	}
	if c := cmpU(na, nb); c != 0 {
		return c
	}
	if c := cmpI(x.post, y.post); c != 0 {
		return c
	}
	// No dev part comes after any.
	dx, dy := x.dev, y.dev
	if dx < 0 {
		dx = 1 << 62
	}
	if dy < 0 {
		dy = 1 << 62
	}
	return cmpI(dx, dy)
}

func cmpU(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpI(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
